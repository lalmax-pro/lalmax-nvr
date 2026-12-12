package mpegps

import (
	"bytes"
	"testing"
)

var avcSwitchAU = []byte{
	0, 0, 0, 1, 0x67, 0x64, 0x80,
	0, 0, 1, 0x68, 0x80,
	0, 0, 1, 0x65, 0x80,
}

var hevcSwitchAU = []byte{
	0, 0, 1, 0x40, 1, 0x80,
	0, 0, 1, 0x42, 1, 0x80,
	0, 0, 1, 0x44, 1, 0x80,
	0, 0, 1, 0x26, 1, 0x80,
}

func TestPsVideoCodecSwitchWithoutNewMap(t *testing.T) {
	for _, tc := range []struct {
		name string
		from PsStreamType
		to   PsStreamType
		au   []byte
	}{
		{"AVC to HEVC", PsStreamH264, PsStreamH265, hevcSwitchAU},
		{"HEVC to AVC", PsStreamH265, PsStreamH264, avcSwitchAU},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := NewPsDemuxer()
			s := newPsStream(0xe0, tc.from)
			old := []byte{0, 0, 1, 0x41, 1, 0xaa}
			var output []byte
			var markers int
			d.OnVideoNalu = func(nal []byte, codec PsStreamType, pts, _ uint64, continues bool) {
				if codec != tc.to || pts != 1 {
					t.Fatalf("output codec=%#x pts=%d, want codec=%#x pts=1", codec, pts, tc.to)
				}
				output = append(output, nal...)
				if !continues {
					markers++
				}
			}
			for _, part := range [][]byte{old, tc.au[:2], tc.au[2:7], tc.au[7:]} {
				if err := d.demuxH26x(s, &PesPacket{Pts: 90, Dts: 90, PesPayload: part}); err != nil {
					t.Fatal(err)
				}
			}
			if len(output) != 0 || s.cid != tc.from {
				t.Fatal("codec changed before the PTS group was complete")
			}
			if err := d.demuxH26x(s, &PesPacket{Pts: 180, Dts: 180, PesPayload: old}); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(output, tc.au) || markers != 1 || s.cid != tc.to {
				t.Fatalf("mixed, missing or unmarked output: %x, markers=%d, codec=%#x", output, markers, s.cid)
			}
		})
	}
}

func TestPsVideoCodecSignatureRequiresCompleteUnambiguousRandomAccess(t *testing.T) {
	for _, tc := range []struct {
		name string
		buf  []byte
	}{
		{"HEVC params without IRAP", hevcSwitchAU[:18]},
		{"HEVC IRAP without params", hevcSwitchAU[18:]},
		{"AVC params without IDR", avcSwitchAU[:12]},
		{"both signatures", append(append([]byte(nil), avcSwitchAU...), hevcSwitchAU...)},
		{"invalid HEVC temporal id", bytes.ReplaceAll(hevcSwitchAU, []byte{1, 0x80}, []byte{0, 0x80})},
		{"trailing start code", []byte{0, 0, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if codec, _ := videoRandomAccessCodec(tc.buf); codec != PsStreamUnknow {
				t.Fatalf("incomplete or ambiguous input identified as %#x", codec)
			}
		})
	}
}

func TestPsVideoExplicitMapSwitchDropsOnlyOldCodecBuffer(t *testing.T) {
	d := NewPsDemuxer()
	if err := d.Input(ps6); err != nil {
		t.Fatal(err)
	}
	s := d.streamMap[0xe0]
	s.pts, s.dts, s.streamBuf = 90, 90, avcSwitchAU
	if err := d.Input(ps6); err != nil {
		t.Fatal(err)
	}
	if s.pts != 90 || !bytes.Equal(s.streamBuf, avcSwitchAU) {
		t.Fatal("repeated same-codec PSM discarded the buffered video")
	}
	h265Map := append([]byte(nil), ps6...)
	h265Map[12] = byte(PsStreamH265)
	if err := d.Input(h265Map); err != nil {
		t.Fatal(err)
	}
	if s.pts != 0 || s.dts != 0 || len(s.streamBuf) != 0 || s.cid != PsStreamH265 {
		t.Fatal("PSM codec change left old data buffered")
	}
}

func TestPSGapDiscardsPartialIDR(t *testing.T) {
	d := NewPsDemuxer()
	s := newPsStream(0xe0, PsStreamH264)
	d.streamMap[s.sid] = s
	s.streamBuf = avcSwitchAU[:10]
	d.cache = []byte{1, 2}
	d.Discontinuity()
	if len(s.streamBuf) != 0 || len(d.cache) != 0 {
		t.Fatal("partial data survived")
	}
	var received []byte
	d.OnFrame = func(b []byte, _ PsStreamType, _, _ uint64) { received = append(received, b...) }
	s.streamBuf = []byte{0, 0, 1, 0x41, 0x80}
	d.emitVideoNALs(s)
	if len(received) > 0 {
		t.Fatal("dependent frame leaked")
	}
	s.streamBuf = avcSwitchAU
	d.emitVideoNALs(s)
	if !bytes.Equal(received, avcSwitchAU) {
		t.Fatal(received)
	}
}
