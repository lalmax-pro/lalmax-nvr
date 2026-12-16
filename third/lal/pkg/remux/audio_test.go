package remux

import (
	"bytes"
	"testing"

	"github.com/q191201771/lal/pkg/audiopipe"
	"github.com/q191201771/lal/pkg/base"
	"github.com/q191201771/lal/pkg/mpegts"
)

type audioObserver struct {
	pmt             []byte
	n               int
	videoBoundaries int
	audioAtBoundary int
}

func (o *audioObserver) OnPatPmt(b []byte) { o.pmt = b }
func (o *audioObserver) OnTsPackets(_ []byte, f *mpegts.Frame, boundary bool) {
	if f.Sid == mpegts.StreamIdVideo && boundary {
		o.videoBoundaries++
		o.audioAtBoundary = o.n
	}
	if f.Sid == mpegts.StreamIdAudio {
		o.n++
	}
}

func TestAudioTranscodeTSCut(t *testing.T) {
	o := &audioObserver{}
	r := NewRtmp2MpegtsRemuxer(o)
	defer r.Dispose()
	r.spspps = []byte{1}
	r.audioBridge.codec = base.RtmpSoundFormatG711A
	if err := r.cacheAacSeqHeader(base.RtmpMsg{Payload: append([]byte{0xaf, 0}, audiopipe.AACConfig()...)}); err != nil {
		t.Fatal(err)
	}
	key := func(ms uint64) {
		r.onFrame(&mpegts.Frame{Sid: mpegts.StreamIdVideo, Pid: mpegts.PidVideo, Key: true, Dts: ms * 90, Raw: []byte{1}})
	}
	key(5000)
	r.audioCacheFrames = []byte{1}
	r.audioCacheFirstFramePts = 5800 * 90
	key(6000)
	if !r.audioCacheEmpty() || o.n != 1 || o.audioAtBoundary != 1 || o.videoBoundaries != 2 {
		t.Fatalf("previous PES must be emitted before the cut: %+v", o)
	}
	key(7000)
	if o.videoBoundaries != 3 {
		t.Fatal("empty audio cache suppressed IDR boundary")
	}
}

func TestAudioTranscodeTSReload(t *testing.T) {
	defer audiopipe.SetEnabled(audiopipe.Enabled())
	o := &audioObserver{}
	r := NewRtmp2MpegtsRemuxer(o)
	defer r.Dispose()
	msg := base.RtmpMsg{Header: base.RtmpHeader{MsgTypeId: base.RtmpTypeIdAudio, MsgLen: 161}, Payload: make([]byte, 161)}
	msg.Payload[0] = 0x72
	for _, on := range []bool{false, true, false, true} {
		audiopipe.SetEnabled(on)
		before := o.n
		for i := 0; i < 32; i++ {
			r.FeedRtmpMessage(msg)
			msg.Header.TimestampAbs += 20
		}
		r.FlushAudio()
		want := -1
		if on {
			want = int(base.RtmpSoundFormatAac)
		}
		if r.audioSeqHeaderCached() != on || !bytes.Equal(o.pmt, append(mpegts.PackPat(), mpegts.PackPmt(-1, want)...)) {
			t.Fatalf("wrong PMT or stale ASC, enabled=%t", on)
		}
		if on && o.n <= before {
			t.Fatal("missing AAC")
		}
		if !on && r.audioBridge.Active() {
			t.Fatal("encoder active while disabled")
		}
	}
}

func TestAudioSourceLifetime(t *testing.T) {
	defer audiopipe.SetEnabled(audiopipe.Enabled())
	audiopipe.SetEnabled(false)
	var source AudioSource
	defer source.End()
	push := func(ms uint32, data ...byte) *audiopipe.Frame {
		m := base.RtmpMsg{Header: base.RtmpHeader{MsgTypeId: base.RtmpTypeIdAudio, TimestampAbs: ms}, Payload: data}
		source.Attach(&m)
		return m.Audio
	}
	push(0, 0xaf, 0, 0x11, 0x88)
	if f := push(0, 0xaf, 1, 1); f != nil {
		t.Fatal("conversion active while disabled")
	}
	audiopipe.SetEnabled(true)
	if f := push(20, 0xaf, 1, 1); f == nil {
		t.Fatal("lost AAC config on reload")
	}
	first := source.stream
	push(40, 0xaf, 0, 0x11, 0x88)
	if source.stream != first {
		t.Fatal("duplicate ASC interrupted audio")
	}
	push(60, 0xaf, 0, 0x12, 0x10)
	push(80, 0xaf, 1, 1)
	if source.stream == first || first.Push(100, []byte{1}) != nil {
		t.Fatal("old AAC clock survived config change")
	}
	push(100, 0x70, 1)
	old := source.stream
	source.End()
	push(100, 0x70, 1)
	if source.stream == old {
		t.Fatal("publisher reused previous encoder")
	}
}

func TestAudioSourceStats(t *testing.T) {
	defer audiopipe.SetEnabled(audiopipe.Enabled())
	audiopipe.SetEnabled(true)
	var s AudioSource
	var first, second audiopipe.Reader
	video := base.RtmpMsg{Header: base.RtmpHeader{MsgTypeId: 9, TimestampAbs: ^uint32(0) - 4}, Payload: []byte{0x17, 1, 0, 0, 0, 1}}
	s.Attach(&video)
	for i, ms := range []uint32{0, 40, 40, 43, 63} {
		msg := base.RtmpMsg{Header: base.RtmpHeader{MsgTypeId: 8, TimestampAbs: ms}, Payload: make([]byte, 161)}
		msg.Payload[0] = 0x70
		s.Attach(&msg)
		if i == 0 && s.Stats() != nil {
			t.Fatal("unused source appears as transcoded")
		}
		for _, r := range []*audiopipe.Reader{&first, &second} {
			if _, err := r.Read(msg.Audio); err != nil {
				t.Fatal(err)
			}
		}
	}
	stats := s.Stats()
	if stats == nil || stats.Readers != 2 || stats.Encoders != 1 || stats.Starts != 1 || stats.InputCodec != "PCMA" || stats.OutputCodec != "AAC" || stats.Errors != 0 ||
		stats.PaddedFrames != 1 || stats.DroppedFrames != 1 || stats.TrimmedFrames != 1 || stats.SourceAVOffsetMS == nil || *stats.SourceAVOffsetMS != 68 {
		t.Fatalf("wrong shared stats: %+v", stats)
	}
	first.Close()
	if s.Stats().Readers != 1 || stats.Readers != 2 {
		t.Fatal("stats should be independent snapshots")
	}
	second.Close()
	if s.Stats().Readers != 0 || s.Stats().Encoders != 1 {
		t.Fatal("encoder should be idle")
	}
	s.End()
	if s.Stats() != nil {
		t.Fatal("stale publisher stats")
	}
}
