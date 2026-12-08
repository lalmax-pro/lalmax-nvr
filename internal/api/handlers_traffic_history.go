package api

import (
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/media"
)

// Samples describe media sessions reported by the engine. Host NIC counters
// and hidden media groups are outside this view.
const trafficHistoryCap = int(24 * time.Hour / streamMetricInterval)

type trafficCounts struct {
	Publishers  int `json:"publishers"`
	Subscribers int `json:"subscribers"`
	UnknownIn   int `json:"unknown_in"`
	UnknownOut  int `json:"unknown_out"`
}

type trafficSample struct {
	Timestamp int64 `json:"ts"`
	InKbps    int64 `json:"in_kbps"`
	OutKbps   int64 `json:"out_kbps"`
	trafficCounts
}

type trafficDetail struct {
	InKbps  *int64 `json:"in_kbps"`
	OutKbps *int64 `json:"out_kbps"`
	trafficCounts
}

type trafficStream struct {
	StreamID string `json:"stream_id"`
	AppName  string `json:"app_name,omitempty"`
	trafficDetail
}

type trafficProtocol struct {
	Protocol string `json:"protocol"`
	trafficDetail
}

type trafficSnapshot struct {
	Sample    *trafficSample    `json:"sample"`
	Streams   []trafficStream   `json:"streams"`
	Protocols []trafficProtocol `json:"protocols"`
}

type trafficHistory struct {
	mu               sync.RWMutex
	points           []trafficSample
	next             int
	count            int
	latest           trafficSnapshot
	previousCounters map[trafficSessionKey]uint64
}

func (h *trafficHistory) add(snapshot trafficSnapshot, counters map[trafficSessionKey]uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.latest.Sample != nil && snapshot.Sample.Timestamp <= h.latest.Sample.Timestamp {
		return
	}
	if h.points == nil {
		h.points = make([]trafficSample, trafficHistoryCap)
	}
	h.points[h.next] = *snapshot.Sample
	h.next = (h.next + 1) % trafficHistoryCap
	if h.count < trafficHistoryCap {
		h.count++
	}
	h.latest = snapshot
	h.previousCounters = counters
}

func (h *trafficHistory) since(cutoff int64, stride int64) []trafficSample {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make([]trafficSample, 0)
	start := (h.next - h.count + trafficHistoryCap) % trafficHistoryCap
	var lastBucket int64 = -1
	for i := 0; i < h.count; i++ {
		p := h.points[(start+i)%trafficHistoryCap]
		if p.Timestamp < cutoff {
			continue
		}
		bucket := p.Timestamp / stride
		if len(out) == 0 || bucket != lastBucket {
			out = append(out, p)
			lastBucket = bucket
		} else {
			out[len(out)-1] = p
		}
	}
	return out
}

type trafficSessionKey struct {
	streamID, appName, sessionID string
	ingress                      bool
}

type trafficCounterSamples struct {
	previous map[trafficSessionKey]uint64
	current  map[trafficSessionKey]uint64
}

func (c trafficCounterSamples) rate(key trafficSessionKey, reported int, counter uint64) (int64, bool) {
	if key.sessionID != "" && counter > 0 {
		c.current[key] = counter
		// The engine uses zero both before a rate is available and when a
		// measured session has no traffic. Consecutive unchanged, nonzero
		// byte counters prove that this direction was measured and idle.
		if previous, ok := c.previous[key]; reported == 0 && ok && counter == previous {
			return 0, true
		}
	}
	return int64(reported), reported > 0
}

type trafficDirection struct {
	kbps     int64
	sessions int
	unknown  int
}

func (d *trafficDirection) add(rate int64, known bool) {
	d.sessions++
	if known {
		d.kbps += rate
	} else {
		d.unknown++
	}
}

func (d trafficDirection) sum() *int64 {
	if d.sessions > 0 && d.unknown == d.sessions {
		return nil
	}
	return &d.kbps
}

type trafficTally struct {
	in, out trafficDirection
}

func (t trafficTally) counts() trafficCounts {
	return trafficCounts{
		Publishers: t.in.sessions, Subscribers: t.out.sessions,
		UnknownIn: t.in.unknown, UnknownOut: t.out.unknown,
	}
}

func (t trafficTally) detail() trafficDetail {
	return trafficDetail{InKbps: t.in.sum(), OutKbps: t.out.sum(), trafficCounts: t.counts()}
}

func (h *Handler) sampleTrafficHistory(streams []media.StreamInfo, now int64) map[string]trafficStream {
	counters := trafficCounterSamples{current: make(map[trafficSessionKey]uint64)}
	if h.trafficHistory != nil {
		h.trafficHistory.mu.RLock()
		counters.previous = h.trafficHistory.previousCounters
		h.trafficHistory.mu.RUnlock()
	}

	var total trafficTally
	byStream := make(map[string]trafficStream, len(streams))
	byProtocol := make(map[string]trafficTally)
	snapshot := trafficSnapshot{
		Streams:   make([]trafficStream, 0, len(streams)),
		Protocols: make([]trafficProtocol, 0),
	}
	for _, stream := range streams {
		if h.isInternalMediaStream != nil && h.isInternalMediaStream(stream.StreamID) {
			continue
		}
		var tally trafficTally
		if pub := stream.Publisher; stream.Active && pub != nil {
			key := trafficSessionKey{stream.StreamID, stream.AppName, pub.SessionID, true}
			rate, known := counters.rate(key, pub.ReadBitrateKbits, pub.ReadBytesSum)
			tally.in.add(rate, known)
			total.in.add(rate, known)
			protocol := trafficProtocolKey(pub.Protocol)
			protocolTally := byProtocol[protocol]
			protocolTally.in.add(rate, known)
			byProtocol[protocol] = protocolTally
		}
		for _, sub := range stream.Subscribers {
			if media.IsInternalRecorderSession(sub.Protocol, sub.SessionID) {
				continue
			}
			key := trafficSessionKey{stream.StreamID, stream.AppName, sub.SessionID, false}
			rate, known := counters.rate(key, sub.WriteBitrateKbits, sub.WroteBytesSum)
			tally.out.add(rate, known)
			total.out.add(rate, known)
			protocol := trafficProtocolKey(sub.Protocol)
			protocolTally := byProtocol[protocol]
			protocolTally.out.add(rate, known)
			byProtocol[protocol] = protocolTally
		}
		row := trafficStream{StreamID: stream.StreamID, AppName: stream.AppName, trafficDetail: tally.detail()}
		byStream[stream.StreamID] = row
		if row.Publishers > 0 || row.Subscribers > 0 {
			snapshot.Streams = append(snapshot.Streams, row)
		}
	}

	if h.trafficHistory != nil {
		snapshot.Sample = &trafficSample{
			Timestamp: now, InKbps: total.in.kbps, OutKbps: total.out.kbps, trafficCounts: total.counts(),
		}
		for protocol, tally := range byProtocol {
			snapshot.Protocols = append(snapshot.Protocols, trafficProtocol{Protocol: protocol, trafficDetail: tally.detail()})
		}
		sort.Slice(snapshot.Protocols, func(i, j int) bool {
			return snapshot.Protocols[i].Protocol < snapshot.Protocols[j].Protocol
		})
		sort.Slice(snapshot.Streams, func(i, j int) bool {
			return snapshot.Streams[i].StreamID < snapshot.Streams[j].StreamID
		})
		h.trafficHistory.add(snapshot, counters.current)
	}
	return byStream
}

func trafficProtocolKey(protocol string) string {
	protocol = strings.ToLower(strings.TrimSpace(protocol))
	if protocol == "" {
		return "unknown"
	}
	return protocol
}

func (h *Handler) handleTrafficCurrent(w http.ResponseWriter, _ *http.Request) {
	if h.trafficHistory != nil {
		h.trafficHistory.mu.RLock()
		latest := h.trafficHistory.latest
		h.trafficHistory.mu.RUnlock()
		if latest.Sample != nil {
			writeJSON(w, http.StatusOK, latest)
			return
		}
	}
	writeJSON(w, http.StatusOK, trafficSnapshot{Streams: []trafficStream{}, Protocols: []trafficProtocol{}})
}

func (h *Handler) handleTrafficHistory(w http.ResponseWriter, r *http.Request) {
	if h.trafficHistory == nil {
		writeJSON(w, http.StatusOK, []trafficSample{})
		return
	}
	period := 15 * time.Minute
	switch r.URL.Query().Get("period") {
	case "5m":
		period = 5 * time.Minute
	case "30m":
		period = 30 * time.Minute
	case "1h":
		period = time.Hour
	case "6h":
		period = 6 * time.Hour
	case "24h":
		period = 24 * time.Hour
	}
	stride := int64(streamMetricInterval / time.Second)
	switch {
	case period >= 24*time.Hour:
		stride = 120
	case period >= 6*time.Hour:
		stride = 60
	case period >= time.Hour:
		stride = 30
	}
	writeJSON(w, http.StatusOK, h.trafficHistory.since(time.Now().Add(-period).Unix(), stride))
}
