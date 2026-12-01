package transcode

import (
	"slices"
	"testing"
)

func testSpec(t *testing.T) JobSpec {
	t.Helper()
	return JobSpec{Profile: testProfile(t), InputURL: "rtsp://127.0.0.1:15544/live/source?token=secret", OutputURL: "rtmp://127.0.0.1:11935/live/derived?token=secret", VideoCodec: "H265", AudioCodec: "AAC", Threads: 2}
}
func TestFFmpegArgs(t *testing.T) {
	s := testSpec(t)
	args, err := FFmpegArgs(s)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{s.InputURL, s.OutputURL, "libx264", "aac", "1500k", "yuv420p"} {
		if !slices.Contains(args, want) {
			t.Fatalf("missing argument %q", want)
		}
	}
	if args[len(args)-1] != s.OutputURL {
		t.Fatal("output must be last")
	}
	filter := "scale=w='max(2,trunc(min(iw,min(1280,iw*720/ih))/2)*2)':h='max(2,trunc(min(ih,min(720,ih*1280/iw))/2)*2)',setsar=1"
	if i := slices.Index(args, "-vf"); i < 0 || i+1 >= len(args) || args[i+1] != filter {
		t.Fatal("expected the portable scale filter with even dimensions and no upscaling")
	}
	s.AudioCodec = ""
	args, err = FFmpegArgs(s)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(args, "-an") || slices.Contains(args, "-c:a") {
		t.Fatal("missing audio must not create an audio encoder")
	}
	s.VideoCodec = "h264"
	s.Profile.Video = VideoSpec{Codec: "copy"}
	args, err = FFmpegArgs(s)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(args, "-vf") {
		t.Fatal("copy must not filter")
	}
}
func TestFFmpegRejectsUnsafeSpec(t *testing.T) {
	for _, change := range []func(*JobSpec){
		func(s *JobSpec) { s.InputURL = "file:///etc/passwd" },
		func(s *JobSpec) { s.OutputURL = "/tmp/output.flv" },
		func(s *JobSpec) { s.OutputURL = "rtmp://localhost/live/x\n-y" },
		func(s *JobSpec) { s.Threads = 0 },
		func(s *JobSpec) { s.Profile.Backend = "gstreamer" },
	} {
		s := testSpec(t)
		change(&s)
		if _, err := FFmpegArgs(s); err == nil {
			t.Fatal("accepted invalid execution spec")
		}
	}
}

func TestHardwareEncoderNeverSilentlyFallsBack(t *testing.T) {
    spec := testSpec(t)
    spec.Profile.Video.Encoder = "h264_nvenc"
    args, err := FFmpegArgs(spec)
    if err != nil { t.Fatal(err) }
    if !slices.Contains(args, "h264_nvenc") || slices.Contains(args, "libx264") {
        t.Fatalf("hardware profile silently changed encoder: %v", args)
    }
    if !slices.Contains(args, "cbr") { t.Fatalf("NVENC CBR missing: %v", args) }
    spec.Profile.Video.Encoder = "h264_nvenc --evil"
    if _, err = FFmpegArgs(spec); err == nil {
        t.Fatal("accepted arbitrary encoder flags")
    }
    spec.Profile.Backend = "gstreamer"
    spec.Profile.Video.Encoder = "h264_nvenc"
    if err := spec.Profile.Validate(); err == nil {
        t.Fatal("accepted hardware encoder under unsupported backend")
    }
}
