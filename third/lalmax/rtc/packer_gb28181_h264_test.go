package rtc

import (
	"bytes"
	"testing"

	"github.com/pion/rtp"
	"github.com/q191201771/lal/pkg/avc"
	"github.com/q191201771/lal/pkg/base"
	"github.com/q191201771/lal/pkg/remux"
	"github.com/q191201771/lalmax/gb28181/mpegps"
)

func TestGB28181H264MarkerFollowsAccessUnit(t *testing.T) {
	annexB := func(nals ...[]byte) []byte {
		var out []byte
		for _, nal := range nals {
			out = append(out, 0, 0, 0, 1)
			out = append(out, nal...)
		}
		return out
	}
	sps := []byte{0x67, 0x42, 0xc0, 0x1e, 0xda, 0x02, 0x80, 0xbf, 0xe5, 0xc0, 0x44, 0, 0, 3, 0, 4, 0, 0, 3, 0, 0xc8, 0x3c, 0x58, 0xba, 0x80}
	pps := []byte{0x68, 0xce, 0x0f, 0xc8}
	largeSlice := append([]byte{0x65}, bytes.Repeat([]byte{0x88}, 3000)...)
	secondSlice := []byte{0x65, 0x23, 0x80}
	singleSlice := []byte{0x41, 0x88, 0x80}
	sei := []byte{0x06, 0x03, 0x01, 0xff, 0x80}

	for _, tc := range []struct {
		name string
		propagateHint bool
		wantFirstMarkers int
	}{
		{"gb28181", true, 1},
		{"legacy_per_message_control", false, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var encoder *H264RtpEncoder
			var output []*rtp.Packet
			messages := 0
			r := remux.NewAvPacket2RtmpRemuxer().WithOnRtmpMsg(func(msg base.RtmpMsg) {
				if msg.Header.MsgTypeId != base.RtmpTypeIdVideo {
					return
				}
				if msg.IsAvcKeySeqHeader() {
					if msg.Header.VideoAccessUnitContinues {
						t.Fatal("sequence header inherited the framing hint")
					}
					encoder = NewH264RtpEncoder(msg.Payload)
					return
				}
				if encoder == nil {
					t.Fatal("video before H.264 sequence header")
				}
				// SEI-only is not transmitted by the H.264 WHEP packer.
				pkts, err := encoder.Encode(msg.Clone())
				if len(msg.Payload) > 9 && avc.ParseNaluType(msg.Payload[9]) == avc.NaluTypeSei {
					if len(pkts) != 0 {
						t.Fatal("standalone SEI unexpectedly emitted RTP")
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				messages++
				output = append(output, pkts...)
			})
			r.WithOption(func(option *base.AvPacketStreamOption) {
				option.VideoFormat = base.AvPacketStreamVideoFormatAnnexb
			})
			demux := mpegps.NewPsDemuxer()
			demux.OnH264Nalu = func(nal []byte, pts, dts uint64, continues bool) {
				r.FeedAvPacket(base.AvPacket{
					PayloadType: base.AvPacketPtAvc, Payload: nal,
					Timestamp: int64(dts), Pts: int64(pts),
					VideoAccessUnitContinues: continues && tc.propagateHint,
				})
			}
			mux := mpegps.NewPsMuxer()
			sid := mux.AddStream(mpegps.PsStreamH264)
			mux.OnPacket = func(data []byte, _ uint64) {
				if err := demux.Input(data); err != nil {
					t.Fatal(err)
				}
			}
			frames := [][]byte{
				annexB(sps, pps, largeSlice, secondSlice, sei),
				annexB(singleSlice),
				annexB(singleSlice), // Advances PTS so the demuxer emits the prior frame.
			}
			for i, frame := range frames {
				ts := uint64(40 * (i + 1))
				if err := mux.Write(sid, frame, ts, ts); err != nil {
					t.Fatal(err)
				}
			}
			if messages != 3 || len(output) < 5 {
				t.Fatalf("expected 3 slice messages and fragmentation, got %d messages, %d packets", messages, len(output))
			}
			for i, pkt := range output {
				if i > 0 && pkt.SequenceNumber != output[i-1].SequenceNumber+1 {
					t.Fatalf("nonconsecutive sequence at packet %d", i)
				}
			}
			markers := 0
			firstSliceEnds := 0
			for _, pkt := range output[:len(output)-1] {
				if pkt.Timestamp != 3600 {
					t.Fatalf("first access unit RTP timestamp = %d, want 3600", pkt.Timestamp)
				}
				if pkt.Marker {
					markers++
				}
				if len(pkt.Payload) > 2 && pkt.Payload[0]&0x1f == 28 && pkt.Payload[1]&0x40 != 0 {
					firstSliceEnds++
					if pkt.Marker == tc.propagateHint {
						t.Fatal("FU-A end must be preserved independently of the access-unit marker")
					}
				}
			}
			end := output[len(output)-2]
			next := output[len(output)-1]
			if firstSliceEnds != 1 || markers != tc.wantFirstMarkers || !end.Marker || next.Timestamp != 7200 || !next.Marker {
				t.Fatalf("markers at first timestamp=%d, ends=%v/%v, next timestamp=%d", markers, end.Marker, next.Marker, next.Timestamp)
			}
		})
	}
}
