package rtc

import (
	"bytes"
	"testing"

	"github.com/pion/rtp"
	"github.com/q191201771/lal/pkg/avc"
	"github.com/q191201771/lal/pkg/base"
	"github.com/q191201771/lal/pkg/hevc"
	"github.com/q191201771/lal/pkg/remux"
	"github.com/q191201771/lalmax/gb28181/mpegps"
)

func TestGB28181VideoMarkerFollowsAccessUnit(t *testing.T) {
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
	codecs := []struct {
		name string
		cid mpegps.PsStreamType
		payloadType base.AvPacketPt
		packer string
		config [][]byte
		largeHeader, secondSlice, singleSlice, trailingSEI []byte
		isSEI func([]byte) bool
		isFUEnd func([]byte) bool
	}{
		{"h264", mpegps.PsStreamH264, base.AvPacketPtAvc, PacketH264, [][]byte{sps, pps},
			[]byte{0x65}, []byte{0x65, 0x23, 0x80}, []byte{0x41, 0x88, 0x80}, []byte{0x06, 3, 1, 0xff, 0x80},
			func(n []byte) bool { return avc.ParseNaluType(n[0]) == avc.NaluTypeSei },
			func(p []byte) bool { return len(p) > 2 && p[0]&0x1f == 28 && p[1]&0x40 != 0 },
		},
		{"h265", mpegps.PsStreamH265, base.AvPacketPtHevc, PacketHEVC, [][]byte{fixtureVPS, fixtureSPS, fixturePPS},
			[]byte{0x26, 1}, []byte{0x26, 1, 0x23, 0x80}, []byte{0x02, 1, 0x88, 0x80}, []byte{0x50, 1, 3, 1, 0xff, 0x80},
			func(n []byte) bool { return hevc.ParseNaluType(n[0]) == hevc.NaluTypeSeiSuffix },
			func(p []byte) bool { return len(p) > 3 && hevc.ParseNaluType(p[0]) == 49 && p[2]&0x40 != 0 },
		},
	}
	for _, codec := range codecs {
		testGB28181VideoMarker(t, codec.name, func(t *testing.T, propagateHint bool, wantFirstMarkers int) {
			largeSlice := append(bytes.Clone(codec.largeHeader), bytes.Repeat([]byte{0x88}, 3000)...)
			keyNALs := append([][]byte(nil), codec.config...)
			keyNALs = append(keyNALs, largeSlice, codec.secondSlice, codec.trailingSEI)
			key := annexB(keyNALs...)
			var encoder *Packer
			var output []*rtp.Packet
			messages := 0
			r := remux.NewAvPacket2RtmpRemuxer().WithOnRtmpMsg(func(msg base.RtmpMsg) {
				if msg.Header.MsgTypeId != base.RtmpTypeIdVideo {
					return
				}
				if msg.IsVideoKeySeqHeader() {
					if msg.Header.VideoAccessUnitContinues {
						t.Fatal("sequence header inherited the framing hint")
					}
					encoder = NewPacker(codec.packer, msg.Payload)
					return
				}
				if encoder == nil {
					t.Fatal("video before sequence header")
				}
				// SEI-only is not transmitted by the WHEP packer.
				pkts, err := encoder.Encode(msg.Clone())
				if len(msg.Payload) > 9 && codec.isSEI(msg.Payload[9:]) {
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
			demux.OnVideoNalu = func(nal []byte, cid mpegps.PsStreamType, pts, dts uint64, continues bool) {
				if cid != codec.cid {
					t.Fatalf("unexpected codec %v", cid)
				}
				r.FeedAvPacket(base.AvPacket{
					PayloadType: codec.payloadType, Payload: nal,
					Timestamp: int64(dts), Pts: int64(pts),
					VideoAccessUnitContinues: continues && propagateHint,
				})
			}
			mux := mpegps.NewPsMuxer()
			sid := mux.AddStream(codec.cid)
			mux.OnPacket = func(data []byte, _ uint64) {
				if err := demux.Input(data); err != nil {
					t.Fatal(err)
				}
			}
			frames := [][]byte{
				key,
				annexB(codec.singleSlice),
				annexB(codec.singleSlice), // Advances PTS so the demuxer emits the prior frame.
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
			wantFirstSliceMarker := !propagateHint
			for _, pkt := range output[:len(output)-1] {
				if pkt.Timestamp != 3600 {
					t.Fatalf("first access unit RTP timestamp = %d, want 3600", pkt.Timestamp)
				}
				if pkt.Marker {
					markers++
				}
				if codec.isFUEnd(pkt.Payload) {
					firstSliceEnds++
					if pkt.Marker != wantFirstSliceMarker {
						t.Fatal("FU-A end must be preserved independently of the access-unit marker")
					}
				}
			}
			end := output[len(output)-2]
			next := output[len(output)-1]
			if firstSliceEnds != 1 || markers != wantFirstMarkers || !end.Marker || next.Timestamp != 7200 || !next.Marker {
				t.Fatalf("markers at first timestamp=%d, ends=%v/%v, next timestamp=%d", markers, end.Marker, next.Marker, next.Timestamp)
			}
		})
	}
}

func testGB28181VideoMarker(t *testing.T, name string, run func(*testing.T, bool, int)) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		t.Run("gb28181", func(t *testing.T) { run(t, true, 1) })
		t.Run("legacy_per_message_control", func(t *testing.T) { run(t, false, 2) })
	})
}
