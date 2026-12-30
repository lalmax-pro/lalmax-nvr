package sdp

import "testing"

func TestVideoOnlyDoesNotImplyPCMU(t *testing.T) {
	const video = "v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=fixture\r\nt=0 0\r\nm=video 0 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\na=control:trackID=0\r\n"
	for _, tc := range []struct {
		name, audio string
		want        bool
	}{
		{"video only", "", false},
		{"static PCMU", "m=audio 0 RTP/AVP 0\r\na=control:trackID=1\r\n", true},
		{"explicit PCMU", "m=audio 0 RTP/AVP 0\r\na=rtpmap:0 PCMU/8000\r\na=control:trackID=1\r\n", true},
		{"PCMA", "m=audio 0 RTP/AVP 8\r\na=rtpmap:8 PCMA/8000\r\na=control:trackID=1\r\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, err := ParseSdp2LogicContext([]byte(video + tc.audio))
			if err != nil {
				t.Fatal(err)
			}
			if !ctx.IsVideoUnpackable() {
				t.Fatal("missing H.264 video")
			}
			if got := ctx.IsAudioUnpackable(); got != tc.want {
				t.Fatalf("IsAudioUnpackable() = %v, want %v", got, tc.want)
			}
		})
	}
}
