//go:build wusim

package jt808

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/q191201771/lal/pkg/base"
	"github.com/q191201771/lal/pkg/httpflv"
	"github.com/q191201771/lal/pkg/logic"
	"github.com/q191201771/lal/pkg/remux"
	"github.com/q191201771/lalmax/jt1078"
	"github.com/stretchr/testify/require"
)

// Run with the unchanged wusim-core.jar from xiaowu-iot/wusim v0.2.0.
// No HTTP credentials, real devices or non-loopback listeners are involved.
func TestWuSimInterop(t *testing.T) {
	jar := os.Getenv("WUSIM_JAR")
	require.NotEmpty(t, jar, "set WUSIM_JAR to the published v0.2.0 wusim-core.jar")
	data, err := os.ReadFile(jar)
	require.NoError(t, err)
	require.Equal(t, "e77db2be6ebb740c9ecb675f1e1f04d211ea67839f8c9d23e07f2d22b196cde7", fmt.Sprintf("%x", sha256.Sum256(data)), "wrong WuSim CLI")
	for _, tool := range []string{"java", "ffprobe", "ffmpeg"} {
		_, err = exec.LookPath(tool)
		require.NoError(t, err)
	}
	root := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Second)
	defer cancel()
	// No network services are enabled in lal: capture its actual post-remux hook.
	lal := logic.NewLalServer(func(o *logic.Option) {
		o.ConfRawContent = []byte(`{"log":{"filename":"","is_to_stdout":true,"level":4}}`)
	})
	defer lal.Dispose()
	const shortSIM = "13800000001"
	const longSIM = "138000000010099"
	hooks := map[string]*wuSimHook{}
	for _, stream := range []string{shortSIM + "_1", longSIM + "_2", longSIM + "_3"} {
		hooks[stream] = &wuSimHook{make(chan base.RtmpMsg, 512), make(chan struct{}, 1)}
	}
	lal.WithOnHookSession(func(_ string, name string) logic.ICustomizeHookSessionContext {
		if h := hooks[name]; h != nil {
			return h
		}
		return nil
	})
	media := jt1078.NewServer("127.0.0.1:0", lal)
	// Tie media to the real signaling grant before either socket sees a client.
	mediaCtx, stopMedia := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); media.Run(mediaCtx) }()
	defer func() { stopMedia(); <-done }()
	var ma net.Addr
	require.Eventually(t, func() bool { ma, _ = media.Addrs(); return ma != nil }, 5*time.Second, 10*time.Millisecond)
	sig, err := NewServer(Config{Enabled: true, MediaIP: "127.0.0.1", MediaTCPPort: ma.(*net.TCPAddr).Port, AuthCode: "local-wusim-test", Timeout: "4s"})
	require.NoError(t, err)
	media.SetAuthorizer(sig)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	require.NoError(t, err)
	require.NoError(t, sig.startListener(listener))
	defer sig.Stop()

	startPeer := func(version, phone, count, dir string) (string, func()) {
		t.Helper()
		logPath := filepath.Join(dir, "wusim.log")
		log, err := os.Create(logPath)
		require.NoError(t, err)
		cmd := exec.CommandContext(ctx, "java", "-Djava.awt.headless=true", "-jar", jar, "sim", "--server", listener.Addr().String(), "--count", count, "--version", version, "--start-phone", phone, "--data-dir", dir, "--no-faults", "--no-safety", "--interval", "4s", "--heartbeat", "1s", "--io-threads", "1", "--duration", "70s", "--verbose")
		cmd.Stdout, cmd.Stderr = log, log
		if err := cmd.Start(); err != nil {
			log.Close()
			t.Fatal(err)
		}
		return logPath, func() {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			_ = log.Close()
			if t.Failed() {
				b, _ := os.ReadFile(logPath)
				if len(b) > 2800 {
					b = b[len(b)-2800:]
				}
				t.Logf("WuSim %s log tail:\n%s", version, b)
			}
		}
	}
	logPath, stopPeer := startPeer("mixed", shortSIM, "3", root)
	defer stopPeer()
	require.Eventually(t, func() bool {
		fleet := sig.ListTerminals()
		if len(fleet) != 3 {
			return false
		}
		for _, term := range fleet {
			if !term.Online || !term.Authenticated {
				return false
			}
		}
		return true
	}, 15*time.Second, 40*time.Millisecond)
	for i, term := range sig.ListTerminals() {
		require.Equal(t, fmt.Sprintf("1380000000%d", i+1), term.Key)
		require.Equal(t, fmt.Sprintf("粤BA%04d", i+1), term.Plate)
		require.Equal(t, "XWSIM", term.Maker)
		require.Equal(t, "VHSIM808", term.Model)
	}
	sim := shortSIM
	av, err := sig.QueryAV(sim)
	require.NoError(t, err)
	require.EqualValues(t, 6, av.AudioCodec)
	require.EqualValues(t, 98, av.VideoCodec)
	require.Equal(t, 320, av.AudioFrameLen)
	// Fixed past time avoids clock/date-dependent empty resource lists.
	start := time.Date(2025, 1, 12, 9, 0, 0, 0, time.Local)
	rows, err := sig.QueryResources(ResourceQuery{Key: sim, Channel: 1, Start: start, End: start.Add(15 * time.Minute)})
	require.NoError(t, err)
	require.NotEmpty(t, rows)
	for _, r := range rows {
		require.EqualValues(t, 1, r.Channel)
		require.Positive(t, r.Size)
	}

	// Four hours on all four cameras cannot fit one 1023-byte 808 body.
	// This also exercises WuSim's real 0x1205 subpackets and NVR reassembly.
	many, err := sig.QueryResources(ResourceQuery{Key: sim, Start: start, End: start.Add(4 * time.Hour)})
	require.NoError(t, err)
	require.Greater(t, len(many)*28+6, 1023)
	var channels [5]bool
	for _, r := range many {
		require.GreaterOrEqual(t, int(r.Channel), 1)
		require.LessOrEqual(t, int(r.Channel), 4)
		channels[r.Channel] = true
		require.Positive(t, r.Size)
	}
	require.Equal(t, [5]bool{false, true, true, true, true}, channels)

	name, err := sig.Play(PlayInput{Key: sim, Channel: 1, DataType: 0})
	require.NoError(t, err)
	require.Equal(t, "13800000001_1", name)
	captureWuSim(t, ctx, name, hooks[name])
	require.NoError(t, sig.StopPlay(StopPlayInput{Key: sim, Channel: 1}))
	require.False(t, sig.AllowStream(name))
	hooks[name].waitStopped(t)
	trace, err := os.ReadFile(logPath)
	require.NoError(t, err)
	for _, token := range []string{"replyMsgId=0x0200, result=0", "replyMsgId=0x0002, result=0", "平台时间（UTC）"} {
		require.Truef(t, bytes.Contains(trace, []byte(token)), "WuSim did not confirm %q", token)
	}
	t.Logf("JT808 mixed 2019/2013/2011 registered and authenticated; 0x8004, location and heartbeat ACK; AV=%+v; %d single-reply and %d fragmented-list resource entries", av, len(rows), len(many))

	// WuSim chooses a 6- or 10-byte media BCD header from the length of the
	// phone, not just the 808 version. Exercise both on the same NVR listener.
	_, stopLong := startPeer("2019", longSIM, "1", t.TempDir())
	defer stopLong()
	require.Eventually(t, func() bool {
		for _, term := range sig.ListTerminals() {
			if term.Key == longSIM && term.Authenticated {
				return true
			}
		}
		return false
	}, 12*time.Second, 30*time.Millisecond)
	name, err = sig.Playback(PlaybackInput{Key: longSIM, Channel: 2, Start: start, End: start.Add(10 * time.Minute)})
	require.NoError(t, err)
	require.Equal(t, longSIM+"_2", name)
	captureWuSim(t, ctx, name, hooks[name])
	require.NoError(t, sig.PlaybackControl(PlaybackControlInput{Key: longSIM, Channel: 2, Control: 2}))
	require.False(t, sig.AllowStream(name))
	hooks[name].waitStopped(t)

	name, err = sig.Play(PlayInput{Key: longSIM, Channel: 3, DataType: 2})
	require.NoError(t, err)
	require.Equal(t, longSIM+"_3", name)
	h := hooks[name]
	select {
	case <-h.samples:
	case <-time.After(5 * time.Second):
		t.Fatal("no talk uplink")
	}
	// The official peer halves and re-encodes received audio before echoing
	// it. Alternating signed samples distinguish the echo from WuSim's idle beep.
	marker := make([]byte, 320)
	for i := range marker {
		marker[i] = 0xa6
		if i%2 != 0 {
			marker[i] = 0x26
		}
	}
	require.NoError(t, media.Push(jt1078.Packet{
		Flag: jt1078.Flag{V: 2, PT: jt1078.PTG711A, M: 1},
		Sim:  longSIM, LogicChannel: 3, DataType: jt1078.DataTypeA,
		Timestamp: uint64(time.Now().UnixMilli()), Body: marker,
	}))
	deadline := time.After(5 * time.Second)
echo:
	for {
		select {
		case m := <-h.samples:
			if m.Header.MsgTypeId != base.RtmpTypeIdAudio || len(m.Payload) != 321 {
				continue
			}
			a := m.Payload[1:]
			if a[0]^a[1] != 0x80 || a[0] == 0xd5 || a[0] == 0x55 {
				continue
			}
			for i, v := range a {
				if v != a[i%2] {
					continue echo
				}
			}
			break echo
		case <-deadline:
			t.Fatal("no synthetic audio echo from the terminal")
		}
	}
	require.NoError(t, sig.StopPlay(StopPlayInput{Key: longSIM, Channel: 3}))
	require.False(t, sig.AllowStream(name))
	h.waitStopped(t)
	t.Log("JT1078 TCP long SIM: recorded playback 0x9201/0x9202 and full-duplex audio downlink/echo verified")
}

func captureWuSim(t *testing.T, ctx context.Context, name string, h *wuSimHook) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "capture.flv")
	var writer httpflv.FlvFileWriter
	require.NoError(t, writer.Open(path))
	defer writer.Dispose()
	require.NoError(t, writer.WriteFlvHeader())
	var video, audio, keys, wrongALaw int
	deadline := time.After(17 * time.Second)
	for keys < 2 || video < 40 || audio < 80 {
		select {
		case m := <-h.samples:
			require.NoError(t, writer.WriteTag(*remux.RtmpMsg2FlvTag(m)))
			switch m.Header.MsgTypeId {
			case base.RtmpTypeIdVideo:
				if !m.IsAvcKeySeqHeader() {
					video++
					if m.IsVideoKeyNalu() {
						keys++
					}
				}
			case base.RtmpTypeIdAudio:
				require.EqualValues(t, base.RtmpSoundFormatG711A, m.AudioCodecId())
				audio++
				if len(m.Payload)-1 != 320 {
					wrongALaw++
				}
			}
		case <-deadline:
			t.Fatalf("insufficient LAL output: %d video, %d key, %d audio", video, keys, audio)
		}
	}
	probe, err := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-count_frames", "-show_entries", "stream=codec_name,width,height,sample_rate,channels,nb_read_frames", "-of", "json", path).CombinedOutput()
	require.NoError(t, err, string(probe))
	var streams struct {
		Streams []struct {
			Codec                   string `json:"codec_name"`
			Width, Height, Channels int
			Rate                    string `json:"sample_rate"`
			Frames                  string `json:"nb_read_frames"`
		}
	}
	require.NoError(t, json.Unmarshal(probe, &streams))
	require.Len(t, streams.Streams, 2)
	var sawH264, sawG711 bool
	for _, s := range streams.Streams {
		switch s.Codec {
		case "h264":
			sawH264 = true
			require.Equal(t, 480, s.Width)
			require.Equal(t, 270, s.Height)
			n, err := strconv.Atoi(s.Frames)
			require.NoError(t, err)
			require.GreaterOrEqual(t, n, 40)
		case "pcm_alaw":
			sawG711 = true
			require.Equal(t, "8000", s.Rate)
			require.Equal(t, 1, s.Channels)
		}
	}
	require.True(t, sawH264 && sawG711, string(probe))
	out, err := exec.CommandContext(ctx, "ffmpeg", "-hide_banner", "-loglevel", "error", "-xerror", "-i", path, "-map", "0:v:0", "-map", "0:a:0", "-f", "null", "-").CombinedOutput()
	require.NoError(t, err, string(out))
	t.Logf("%s: LAL emitted %d H.264 frames (%d key), %d G.711A frames; ffprobe=%s", name, video, keys, audio, probe)
	require.Zero(t, wrongALaw, "WuSim sends 320 G.711 samples per 40 ms; output must not include its four-byte HiSilicon envelope")
}

type wuSimHook struct {
	samples chan base.RtmpMsg
	stopped chan struct{}
}

func (h *wuSimHook) OnMsg(m base.RtmpMsg) {
	select {
	case h.samples <- m.Clone():
	default:
	}
}
func (h *wuSimHook) OnStop() {
	select {
	case h.stopped <- struct{}{}:
	default:
	}
}

func (h *wuSimHook) waitStopped(t *testing.T) {
	t.Helper()
	select {
	case <-h.stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("signaling stop did not close 1078 publisher")
	}
}
