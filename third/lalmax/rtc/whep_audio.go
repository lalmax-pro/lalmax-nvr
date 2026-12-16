package rtc

import (
	"bytes"
	"errors"
	"strings"
	"time"

	"github.com/pion/sdp/v3"
	"github.com/q191201771/lal/pkg/audiopipe"
	"github.com/q191201771/lal/pkg/base"
)

func canConvertAAC(msg base.RtmpMsg) bool {
	return audiopipe.Enabled() && len(msg.Payload) >= 4 && msg.IsAacSeqHeader()
}

// Look only in active receive-capable audio sections. An rtpmap on another
// m-line or an inactive transceiver cannot carry this track.
func wantsOpus(offer string) bool {
	var desc sdp.SessionDescription
	if desc.UnmarshalString(offer) != nil {
		return false
	}
	for _, m := range desc.MediaDescriptions {
		if m.MediaName.Media != "audio" || m.MediaName.Port.Value == 0 {
			continue
		}
		if _, ok := m.Attribute("inactive"); ok {
			continue
		}
		if _, ok := m.Attribute("sendonly"); ok {
			continue
		}
		for _, a := range m.Attributes {
			if a.Key != "rtpmap" {
				continue
			}
			f := strings.Fields(a.Value)
			if len(f) != 2 || !strings.EqualFold(f[1], "opus/48000/2") {
				continue
			}
			for _, pt := range m.MediaName.Formats {
				if f[0] == pt {
					return true
				}
			}
		}
	}
	return false
}

type whepAAC struct {
	asc    []byte
	reader audiopipe.Reader
	local  *audiopipe.Stream
}

func (w *whepAAC) close() {
	if w.local != nil {
		w.local.End()
		w.local = nil
	}
	w.reader.Close()
}

func (w *whepAAC) push(msg base.RtmpMsg, send func(base.RtmpMsg)) error {
	if len(msg.Payload) < 3 || msg.AudioCodecId() != base.RtmpSoundFormatAac {
		return errors.New("WHEP audio source changed")
	}
	if msg.IsAacSeqHeader() {
		if !bytes.Equal(w.asc, msg.Payload[2:]) {
			w.close()
			w.asc = bytes.Clone(msg.Payload[2:])
		}
		return nil
	}
	if msg.Audio == nil {
		if len(w.asc) < 2 {
			return errors.New("missing AAC configuration")
		}
		if w.local == nil {
			w.local = audiopipe.NewAACStream(w.asc)
		}
		msg.Audio = w.local.Push(msg.Dts(), msg.Payload[2:])
	} else if w.local != nil {
		w.close()
	}
	packets, err := w.reader.Read(msg.Audio)
	msg.Audio = nil
	if err != nil {
		return err
	}
	for _, p := range packets {
		msg.Payload = append([]byte{base.RtmpSoundFormatOpus << 4}, p.Data...)
		msg.Header.TimestampAbs = uint32(p.PTS / time.Millisecond)
		msg.Header.MsgLen = uint32(len(msg.Payload))
		send(msg)
	}
	return nil
}
