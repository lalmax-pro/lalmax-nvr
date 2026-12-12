package recorder

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/q191201771/lal/pkg/base"
	"github.com/q191201771/lal/pkg/rtmp"
	"github.com/stretchr/testify/require"
)

// Publish through a separate engine, not the in-process fixture server.
// Repeat a closed GOP so a late subscriber can join on the next IDR.
func TestEngineMatrix(t *testing.T) {
	if os.Getenv("V4_MATRIX") == "" {
		t.Skip("use soak-recording-v4.py --matrix")
	}
	var urls map[string]string
	require.NoError(t, json.Unmarshal([]byte(os.Getenv("V4_MATRIX")), &urls))
	for _, codec := range []string{"h264", "h265"} {
		for _, audio := range []string{"aac", "pcma", "pcmu", "opus"} {
			t.Run(codec+"_"+audio, func(t *testing.T) {
				ff := func(t *testing.T, args ...string) []byte {
					t.Helper()
					b, err := exec.Command("ffmpeg", append([]string{"-v", "error"}, args...)...).Output()
					require.NoError(t, err)
					return b
				}
				args := []string{"-f", "lavfi", "-i", "testsrc2=size=192x128:rate=25", "-f", "lavfi", "-i", "sine=sample_rate=48000", "-t", "1", "-bf", "2", "-g", "25", "-threads", "1", "-c:a", "aac"}
				if codec == "h265" {
					args = append(args, "-c:v", "libx265", "-x265-params", "pools=1:frame-threads=1:open-gop=0", "-movflags", "frag_keyframe+empty_moov+default_base_moof", "-f", "mp4", "-")
				} else {
					args = append(args, "-c:v", "libx264", "-f", "flv", "-")
				}
				data := ff(t, args...)
				source := t.TempDir() + "/source"
				require.NoError(t, os.WriteFile(source, data, 0600))
				hashes := func(t *testing.T, path string) []string {
					var out []string
					for _, line := range strings.Split(string(ff(t, "-i", path, "-map", "0:v", "-fps_mode", "passthrough", "-f", "framemd5", "-")), "\n") {
						if strings.HasPrefix(line, "0,") {
							out = append(out, line[strings.LastIndex(line, ","):])
						}
					}
					return out
				}
				expected := hashes(t, source)
				require.Len(t, expected, 25)
				if codec == "h265" {
					data = enhancedFixture(t, data)
				}
				var msgs []base.RtmpMsg
				var payload []byte
				require.ErrorIs(t, readFLV(bytes.NewReader(data), func(m base.RtmpMsg) error {
					if m.Header.MsgTypeId == 8 {
						if audio != "aac" {
							return nil
						}
						if m.Payload[1] == 1 {
							payload = append(payload, m.Payload[2:]...)
						}
					} else if m.Payload[1] == 2 {
						return nil
					}
					msgs = append(msgs, m)
					return nil
				}), io.EOF)
				step := uint32(1024)
				if audio != "aac" {
					step = 1000
					encoder, rate, n, id := "pcm_alaw", "8000", 160, base.RtmpSoundFormatG711A
					if audio == "pcmu" {
						encoder, id = "pcm_mulaw", base.RtmpSoundFormatG711U
					}
					extra := []string{}
					if audio == "opus" {
						encoder, rate, n, id = "libopus", "48000", 80, base.RtmpSoundFormatOpus
						extra = []string{"-b:a", "32k", "-vbr", "off"}
					}
					a := []string{"-f", "lavfi", "-i", "sine=sample_rate=" + rate, "-t", "1", "-map", "0:a", "-c:a", encoder}
					payload = ff(t, append(append(a, extra...), "-f", "data", "-")...)[:50*n]
					var mixed []base.RtmpMsg
					i := 0
					for _, m := range msgs {
						mixed = append(mixed, m)
						if _, ok := decodeUnit(codec, m); !ok {
							continue
						}
						for range 2 {
							mixed = append(mixed, packet(8, uint32(20*i), append([]byte{byte(id << 4)}, payload[i*n:(i+1)*n]...)))
							i++
						}
					}
					require.Equal(t, 50, i)
					msgs = mixed
				}
				name := codec + audio
				endpoint := func(proto string) string { return strings.Replace(urls[proto], "fixture", name, 1) }
				pub := rtmp.NewPushSession()
				require.NoError(t, pub.Push(endpoint("rtmp")))
				defer pub.Dispose()
				ctx, cancel := context.WithTimeout(context.Background(), 9*time.Second)
				defer cancel()
				done := make(chan error, 1)
				go func() {
					for i := uint32(0); ; i++ {
						for _, m := range msgs {
							select {
							case <-ctx.Done():
								done <- nil
								return
							default:
							}
							m.Header.Csid = int(m.Header.MsgTypeId)
							m.Header.MsgStreamId = 1
							m.Header.TimestampAbs += step * i
							if err := pub.WriteMsg(m); err != nil {
								done <- err
								return
							}
							if m.Header.MsgTypeId == 9 {
								time.Sleep(12 * time.Millisecond)
							}
						}
					}
				}()
				defer func() { cancel(); require.NoError(t, <-done) }()
				time.Sleep(110 * time.Millisecond)
				t.Run("pull", func(t *testing.T) {
					for _, proto := range []string{"rtmp", "flv", "fmp4"} {
						if proto == "fmp4" && (audio != "aac") {
							continue
						}
						t.Run(proto, func(t *testing.T) {
							t.Parallel()
							store, err := storage.NewManager(t.TempDir())
							require.NoError(t, err)
							s := &recSession{cameraID: name, store: store, segDur: time.Hour, audio: true, requireAudio: true}
							gate := pullGate{s: s, codec: codec, expectedAudio: audio, started: time.Now()}
							err = consumeInput(ctx, proto, endpoint(proto), func(m base.RtmpMsg, received time.Time) error {
								if s.frames >= 25 && m.Header.MsgTypeId == 9 {
									if _, ok := decodeUnit(codec, m); ok {
										return soakComplete
									}
								}
								return gate.acceptAt(m, received)
							})
							count := s.frames
							path := s.finalPath
							s.closeSegment()
							if proto == "fmp4" && os.Getenv("V4_ENGINE_CLASS") == "legacy" {
								require.ErrorIs(t, err, errInput)
								require.Zero(t, count)
								require.Empty(t, path)
								return
							}
							require.ErrorIs(t, err, soakComplete)
							require.NoError(t, s.writeErr)
							require.Equal(t, 25, count)
							ff(t, "-xerror", "-i", path, "-map", "0:v", "-map", "0:a", "-f", "null", "-")
							require.Equal(t, expected, hashes(t, path))
							actual := ff(t, "-i", path, "-map", "0:a", "-c:a", "copy", "-f", "data", "-")
							require.Greater(t, len(actual), len(payload)*85/100)
							if audio == "opus" {
								// The MP4 edit list excludes this exact 80 ms decoder pre-roll.
								priming := []byte{0xfb, 4, 0xff, 0xfe, 0xff, 0xfe, 0xff, 0xfe, 0xff, 0xfe}
								require.True(t, bytes.HasPrefix(actual, priming))
								actual = actual[len(priming):]
							}
							require.True(t, bytes.Contains(bytes.Repeat(payload, 3), actual), "changed audio payload")
							checkTimes(t, path)
						})
					}
				})
			})
		}
	}
}

// Verify ordinary audio through the engine's native RTSP ingest and relay.
func TestEngineRTSPAudio(t *testing.T) {
	addr := os.Getenv("V4_RTSP_ADDR")
	if addr == "" {
		t.Skip("run soak-recording-v4.py --relay")
	}
	for _, video := range []string{"h264", "h265"} {
		for _, audio := range []string{"aac", "pcma", "pcmu"} {
			t.Run(video+"_"+audio, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
				defer cancel()
				url := "rtsp://" + addr + "/live/" + video + audio
				args := []string{"-v", "error", "-re", "-f", "lavfi", "-i", "testsrc2=size=192x128:rate=25", "-f", "lavfi", "-i", "sine=sample_rate=48000", "-threads", "1", "-g", "10", "-bf", "0"}
				if video == "h265" {
					args = append(args, "-c:v", "libx265", "-x265-params", "pools=1:frame-threads=1:open-gop=0:log-level=error")
				} else {
					args = append(args, "-c:v", "libx264", "-tune", "zerolatency")
				}
				args = append(args, "-c:a", map[string]string{"aac": "aac", "pcma": "pcm_alaw", "pcmu": "pcm_mulaw"}[audio])
				if audio != "aac" {
					args = append(args, "-ar", "8000")
				}
				src := t.TempDir() + "/source.bin"
				args = append(args, "-map", "0:v", "-map", "1:a", "-flags", "+global_header", "-f", "tee", "[f=rtsp:rtsp_transport=tcp]"+url+"|[select=a:f=data]"+src)
				pub := exec.CommandContext(ctx, "ffmpeg", args...)
				var log bytes.Buffer
				pub.Stderr = &log
				require.NoError(t, pub.Start())
				defer func() {
					cancel()
					_ = pub.Wait()
					if t.Failed() {
						t.Log(log.String())
					}
				}()
				time.Sleep(1200 * time.Millisecond)
				store := newHXStore(t)
				var rec model.Recorder
				if video == "h264" {
					rec = NewH264Recorder(H264Config{CameraID: "cam", AudioEnabled: true, RequireAudio: true, ExpectedAudio: audio, RTSPURL: url, RTSPTransport: "tcp", SegmentDur: time.Hour}, store)
				} else {
					rec = NewH265Recorder(H265Config{CameraID: "cam", AudioEnabled: true, RequireAudio: true, ExpectedAudio: audio, RTSPURL: url, RTSPTransport: "tcp", SegmentDur: time.Hour}, store)
				}
				require.NoError(t, rec.Start(ctx))
				time.Sleep(2100 * time.Millisecond)
				require.NoError(t, rec.Stop())
				require.NoError(t, pub.Process.Signal(os.Interrupt))
				files, err := filepath.Glob(filepath.Join(store.dir, "*.mp4"))
				require.NoError(t, err)
				require.Len(t, files, 1)
				out, err := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-xerror", "-i", files[0], "-map", "0:v", "-map", "0:a", "-f", "null", "-").CombinedOutput()
				require.NoError(t, err, string(out))
				actual, err := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-i", files[0], "-map", "0:a", "-c:a", "copy", "-f", "data", "-").Output()
				require.NoError(t, err)
				require.NotEmpty(t, actual)
				require.Eventually(t, func() bool { input, e := os.ReadFile(src); return e == nil && bytes.Contains(input, actual) }, 2*time.Second, 30*time.Millisecond)
			})
		}
	}
}
