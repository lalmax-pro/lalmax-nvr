package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media/h264reader"
	"github.com/stretchr/testify/require"
)

// This opt-in test uses synthetic video and Opus (silent or offline-generated
// markers); it never opens a media device. SFU_NVR_SCREEN_AUDIO_TEST selects
// screen video and audio sources instead of camera and microphone.
func TestNVRSFUBridgeRecordingPlanEndToEnd(t *testing.T) {
	if os.Getenv("SFU_NVR_RECORDING_TEST") != "1" {
		t.Skip("set SFU_NVR_RECORDING_TEST=1 to run the NVR/FFmpeg integration")
	}
	t.Chdir(t.TempDir())
	dir := t.TempDir()
	videoPath := filepath.Join(dir, "source.h264")
	videoFilter := "testsrc2=size=160x96:rate=25:duration=1"
	recordFor := 3 * time.Second
	if os.Getenv("SFU_NVR_RECORDING_LONG_TEST") == "1" {
		recordFor = time.Minute
	}
	duration := os.Getenv("SFU_NVR_RECORDING_DURATION")
	segmented := duration != ""
	if segmented {
		parsed, err := time.ParseDuration(duration)
		require.NoError(t, err)
		require.GreaterOrEqual(t, parsed, time.Minute)
		recordFor = parsed
	}
	markers := segmented || os.Getenv("SFU_NVR_RECORDING_MARKERS_TEST") == "1"
	if markers {
		videoFilter = `color=c=black:s=160x96:r=25:d=1,drawbox=x=0:y=0:w=iw:h=ih:color=white:t=fill:enable='between(t,0.48,0.52)'`
	}
	cmd := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", videoFilter, "-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency", "-x264-params", "threads=1:slices=1:keyint=25:min-keyint=25:scenecut=0:repeat-headers=1", "-an", "-f", "h264", "-y", videoPath)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	raw, err := os.ReadFile(videoPath)
	require.NoError(t, err)
	reader, err := h264reader.NewReader(bytes.NewReader(raw))
	require.NoError(t, err)
	var sps, pps []byte
	var frames [][]byte
	for {
		nal, err := reader.NextNAL()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		switch nal.Data[0] & 31 {
		case 7:
			sps = nal.Data
		case 8:
			pps = nal.Data
		case 1, 5:
			frames = append(frames, nal.Data)
		}
	}
	require.NotEmpty(t, sps)
	require.NotEmpty(t, pps)
	require.Len(t, frames, 25)
	var audioPayloads [][]byte
	if markers {
		audioPath := filepath.Join(dir, "markers.opus")
		filter := `aevalsrc=if(between(t\,0.48\,0.50)\,0.5*sin(2*PI*1000*t)\,0):s=48000:d=1`
		cmd = exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", filter, "-ac", "2", "-c:a", "libopus", "-frame_duration", "20", "-b:a", "64k", "-y", audioPath)
		out, err = cmd.CombinedOutput()
		require.NoError(t, err, "%s", out)
		cmd = exec.Command("ffprobe", "-v", "error", "-select_streams", "a:0", "-show_packets", "-show_data", "-show_entries", "packet=data", "-of", "json", audioPath)
		out, err = cmd.CombinedOutput()
		require.NoError(t, err, "%s", out)
		var packets struct {
			Packets []struct {
				Data string `json:"data"`
			} `json:"packets"`
		}
		require.NoError(t, json.Unmarshal(out, &packets))
		require.GreaterOrEqual(t, len(packets.Packets), 50)
		for _, packet := range packets.Packets[:50] {
			var payload []byte
			for _, line := range strings.Split(strings.TrimSpace(packet.Data), "\n") {
				parts := strings.SplitN(line, ":", 2)
				require.Len(t, parts, 2)
				chunk, err := hex.DecodeString(strings.ReplaceAll(strings.TrimSpace(strings.SplitN(parts[1], "  ", 2)[0]), " ", ""))
				require.NoError(t, err)
				payload = append(payload, chunk...)
			}
			audioPayloads = append(audioPayloads, payload)
		}
	}

	cfg, cfgPath := testConfig(t)
	isolateEmbeddedMedia(t, cfg)
	cfg.Server.Listen = freeTCPAddr(t)
	cfg.Auth.Username = "admin"
	cfg.Auth.Password = "local-test-password"
	cfg.SFU.Enabled = true
	if segmented {
		cfg.Storage.SegmentDuration = "30s"
		cfg.Merge.Enabled = false
	} else if recordFor == time.Minute {
		cfg.Storage.SegmentDuration = "2m"
	}
	cfg.JT808.Enabled = false
	cfg.MQTT.Enabled = false
	disabled := false
	cfg.FTP.Enabled = &disabled
	cfg.DLNA.Enabled = &disabled
	cfg.RTMP.Enabled = &disabled
	cfg.SRT.Enabled = &disabled
	cfg.WHIP.Enabled = &disabled
	app, err := NewApp(cfg, cfgPath)
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { done <- app.Start() }()
	waitForTCP(t, cfg.Server.Listen)
	t.Cleanup(func() {
		_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("app shutdown: %v", err)
			}
		case <-time.After(35 * time.Second):
			t.Error("app did not stop")
		}
		signal.Reset(syscall.SIGTERM)
	})
	require.Eventually(t, func() bool { s := app.sfuRuntime.engine.Server(); return s != nil && s.Ready() }, 10*time.Second, 20*time.Millisecond)
	origin := "http://" + cfg.Server.Listen
	request := func(method, path, body string, want int, keys ...string) []byte {
		t.Helper()
		req, err := http.NewRequest(method, origin+path, strings.NewReader(body))
		require.NoError(t, err)
		req.SetBasicAuth(cfg.Auth.Username, "local-test-password")
		req.Header.Set("Content-Type", "application/json")
		if len(keys) != 0 {
			req.Header.Set("Idempotency-Key", keys[0])
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.Equal(t, want, resp.StatusCode, "%s", data)
		return data
	}
	var ticket struct {
		Ticket string `json:"ticket"`
	}
	require.NoError(t, json.Unmarshal(request(http.MethodPost, "/api/sfu/ticket", `{}`, http.StatusCreated), &ticket))
	require.NotEmpty(t, ticket.Ticket)
	headers := http.Header{"Origin": []string{origin}}
	ws, _, err := websocket.DefaultDialer.Dial("ws://"+cfg.Server.Listen+"/api/sfu/ws?ticket="+ticket.Ticket, headers)
	require.NoError(t, err)
	defer ws.Close()
	videoSource, audioSource := "camera", "microphone"
	if os.Getenv("SFU_NVR_SCREEN_AUDIO_TEST") == "1" {
		videoSource, audioSource = "screen", "screen"
	}
	require.NoError(t, ws.WriteJSON(map[string]any{"id": "video", "type": "publish", "kind": "video", "source": videoSource, "codec": "video/H264", "track_id": "video"}))
	videoPub := pacingRoomRead(t, ws, "video")
	require.Empty(t, videoPub.Error)
	require.NotNil(t, videoPub.Publication)
	require.NoError(t, ws.WriteJSON(map[string]any{"id": "audio", "type": "publish", "kind": "audio", "source": audioSource, "codec": "audio/opus", "track_id": "audio"}))
	audioPub := pacingRoomRead(t, ws, "audio")
	require.Empty(t, audioPub.Error)
	require.NotNil(t, audioPub.Publication)
	settings := webrtc.SettingEngine{}
	settings.SetIncludeLoopbackCandidate(true)
	settings.SetIPFilter(func(ip net.IP) bool { return ip.IsLoopback() })
	pc, err := webrtc.NewAPI(webrtc.WithSettingEngine(settings), webrtc.WithInterceptorRegistry(&interceptor.Registry{})).NewPeerConnection(webrtc.Configuration{})
	require.NoError(t, err)
	t.Cleanup(func() { _ = pc.Close() })
	video, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000, SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f"}, "video", "nvr-record")
	require.NoError(t, err)
	audio, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus, ClockRate: 48000, Channels: 2}, "audio", "nvr-record")
	require.NoError(t, err)
	videoSender, err := pc.AddTrack(video)
	require.NoError(t, err)
	audioSender, err := pc.AddTrack(audio)
	require.NoError(t, err)
	for _, sender := range []*webrtc.RTPSender{videoSender, audioSender} {
		go func(s *webrtc.RTPSender) {
			for {
				if _, _, err := s.ReadRTCP(); err != nil {
					return
				}
			}
		}(sender)
	}
	require.NoError(t, ws.WriteJSON(map[string]any{"id": "offer", "type": "offer", "sdp": pacingRoomOffer(t, pc)}))
	answer := pacingRoomRead(t, ws, "offer")
	require.Empty(t, answer.Error)
	require.NoError(t, pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: answer.SDP}))
	require.Eventually(t, func() bool { return pc.ConnectionState() == webrtc.PeerConnectionStateConnected }, 5*time.Second, 10*time.Millisecond)
	vParams, aParams := videoSender.GetParameters(), audioSender.GetParameters()
	require.Len(t, vParams.Encodings, 1)
	require.Len(t, aParams.Encodings, 1)
	stop, stopped := make(chan struct{}), make(chan struct{})
	mediaErrors := make(chan error, 1)
	var allowNextKeyframe atomic.Bool
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		payloader := &codecs.H264Payloader{}
		var vSeq, aSeq uint16
		vBase, aBase := uint32(90000), uint32(48000)
		if segmented {
			// Exercise both sequence and timestamp rollovers during the recording.
			vBase, aBase = math.MaxUint32-45*90000, math.MaxUint32-45*48000
			vSeq, aSeq = 64000, 64000
		}
		var i uint32
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				if i%2 == 0 {
					frame := frames[(i/2)%uint32(len(frames))]
					if frame[0]&31 == 5 && i != 0 && !allowNextKeyframe.Load() {
						i++
						continue
					}
					if frame[0]&31 == 5 {
						payloader.Payload(1200, sps)
						payloader.Payload(1200, pps)
					}
					payloads := payloader.Payload(1200, frame)
					for j, payload := range payloads {
						vSeq++
						if err := video.WriteRTP(&rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: vSeq, Timestamp: vBase + i*1800, Marker: j == len(payloads)-1}, Payload: payload}); err != nil {
							mediaErrors <- err
							return
						}
					}
				}
				aSeq++
				audioPayload := []byte{0xf8, 0xff, 0xfe}
				if markers {
					audioPayload = audioPayloads[i%uint32(len(audioPayloads))]
				}
				if err := audio.WriteRTP(&rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: aSeq, Timestamp: aBase + i*960, Marker: true}, Payload: audioPayload}); err != nil {
					mediaErrors <- err
					return
				}
				if i%10 == 0 {
					ntp := uint64(100+i/50)<<32 + (uint64(i%50)<<32)/50
					if err := pc.WriteRTCP([]rtcp.Packet{&rtcp.SenderReport{SSRC: uint32(vParams.Encodings[0].SSRC), NTPTime: ntp, RTPTime: vBase + i*1800}, &rtcp.SenderReport{SSRC: uint32(aParams.Encodings[0].SSRC), NTPTime: ntp, RTPTime: aBase + i*960}}); err != nil {
						mediaErrors <- err
						return
					}
				}
				i++
			}
		}
	}()
	t.Cleanup(func() { close(stop); <-stopped })
	require.Eventually(t, func() bool {
		snap := app.sfuRuntime.room.Snapshot()
		ready := map[string]bool{}
		for _, p := range snap.Publications {
			ready[p.ID] = p.RTPReady
		}
		return ready[videoPub.Publication.ID] && ready[audioPub.Publication.ID]
	}, 5*time.Second, 20*time.Millisecond)
	var bridge struct {
		ID       string `json:"id"`
		StreamID string `json:"stream_id"`
	}
	body, _ := json.Marshal(map[string]string{"publication_id": videoPub.Publication.ID, "audio_publication_id": audioPub.Publication.ID})
	inCall := os.Getenv("SFU_NVR_IN_CALL_RECORDING_TEST") == "1"
	plain := body
	if inCall {
		body, _ = json.Marshal(map[string]any{"publication_id": videoPub.Publication.ID, "audio_publication_id": audioPub.Publication.ID, "record": true})
	}
	key := "nvr-recording-test-request"
	require.NoError(t, json.Unmarshal(request(http.MethodPost, "/api/sfu/bridges/", string(body), http.StatusAccepted, key), &bridge))
	require.NotEmpty(t, bridge.ID)
	require.NotEmpty(t, bridge.StreamID)
	var resolved struct {
		ID            string `json:"id"`
		PublicationID string `json:"publication_id"`
	}
	require.NoError(t, json.Unmarshal(request(http.MethodGet, "/api/sfu/bridge-requests", "", http.StatusOK, key), &resolved))
	require.Equal(t, bridge.ID, resolved.ID)
	require.Equal(t, videoPub.Publication.ID, resolved.PublicationID)
	request(http.MethodGet, "/api/sfu/bridge-requests", "", http.StatusNotFound, "unknown-request")
	// Model a lost create response: recover and stop this request's bridge,
	// while another bridge for the same publication remains untouched.
	if inCall {
		notice := app.sfuRuntime.room.Snapshot().Recording
		require.NotNil(t, notice)
		require.Equal(t, videoPub.Publication.ID, notice.PublicationID)
		require.Zero(t, notice.StartedAt)
		body = plain
	}
	lostKey := "nvr-recording-test-lost-response"
	request(http.MethodPost, "/api/sfu/bridges/", string(body), http.StatusAccepted, lostKey)
	var recovered struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.Unmarshal(request(http.MethodGet, "/api/sfu/bridge-requests", "", http.StatusOK, lostKey), &recovered))
	require.NotEmpty(t, recovered.ID)
	require.NotEqual(t, bridge.ID, recovered.ID)
	request(http.MethodPost, "/api/sfu/bridges/"+recovered.ID+"/stop", "{}", http.StatusNoContent)
	require.Eventually(t, func() bool {
		var status struct {
			State string `json:"state"`
		}
		err := json.Unmarshal(request(http.MethodGet, "/api/sfu/bridges/"+recovered.ID, "", http.StatusOK), &status)
		return err == nil && (status.State == "stopped" || status.State == "failed")
	}, 5*time.Second, 50*time.Millisecond)
	request(http.MethodDelete, "/api/sfu/bridges/"+recovered.ID, "", http.StatusNoContent)
	var original struct {
		State string `json:"state"`
	}
	require.NoError(t, json.Unmarshal(request(http.MethodGet, "/api/sfu/bridges/"+bridge.ID, "", http.StatusOK), &original))
	require.Equal(t, "pending", original.State)
	require.Eventually(t, func() bool {
		ids, err := app.aliveRecordingStreams(context.Background())
		if err != nil {
			return false
		}
		for _, id := range ids {
			if id == bridge.StreamID {
				return true
			}
		}
		return false
	}, 8*time.Second, 30*time.Millisecond, "bridge did not publish to actual media engine")
	var plan struct {
		ID string `json:"id"`
	}
	if !inCall {
		planBody, _ := json.Marshal(map[string]any{"stream_id": bridge.StreamID, "name": "SFU test", "mode": "continuous", "enabled": true})
		require.NoError(t, json.Unmarshal(request(http.MethodPost, "/api/recording-plans", string(planBody), http.StatusCreated), &plan))
		require.NotEmpty(t, plan.ID)
	}
	info, err := app.mediaEngine.GetStream(context.Background(), bridge.StreamID)
	require.NoError(t, err)
	require.NotNil(t, info)
	require.Empty(t, info.VideoCodec, "the plan must precede codec availability")
	// Let the first reconciliation observe the active stream without a codec.
	time.Sleep(250 * time.Millisecond)
	allowNextKeyframe.Store(true)
	require.Eventually(t, func() bool {
		for _, id := range app.recTasks.RunningIDs() {
			if id == bridge.StreamID {
				return true
			}
		}
		return false
	}, 8*time.Second, 30*time.Millisecond, "plan did not start recorder")
	if inCall {
		require.Eventually(t, func() bool {
			notice := app.sfuRuntime.room.Snapshot().Recording
			return notice != nil && notice.StartedAt > 0
		}, 2*time.Second, 20*time.Millisecond)
	}
	t.Logf("recording for %s with %s segments", recordFor, cfg.Storage.SegmentDuration)
	listSegments := func() []model.Recording {
		t.Helper()
		var list struct {
			Rows  []model.Recording `json:"recordings"`
			Total int               `json:"total"`
		}
		data := request(http.MethodGet, "/api/recordings/?stream_id="+bridge.StreamID+"&order=asc", "", http.StatusOK)
		require.NoError(t, json.Unmarshal(data, &list))
		require.Len(t, list.Rows, list.Total)
		return list.Rows
	}
	finish := time.After(recordFor)
	var firstID string
	if segmented {
		select {
		case <-time.After(40 * time.Second):
			rows := listSegments()
			require.NotEmpty(t, rows, "first segment not indexed while the bridge was live")
			firstID = rows[0].ID
			t.Logf("first segment available during recording: %.3fs", rows[0].Duration)
		case err := <-mediaErrors:
			t.Fatal(err)
		}
	}
	select {
	case <-finish:
	case err := <-mediaErrors:
		t.Fatal(err)
	}
	var status struct {
		State string `json:"state"`
	}
	require.NoError(t, json.Unmarshal(request(http.MethodGet, "/api/sfu/bridges/"+bridge.ID, "", http.StatusOK), &status))
	require.Equal(t, "pending", status.State)
	sourceEnd := os.Getenv("SFU_NVR_SOURCE_END_TEST") == "1"
	if sourceEnd {
		require.NoError(t, ws.WriteJSON(map[string]any{"id": "unpublish-video", "type": "unpublish", "publication_id": videoPub.Publication.ID}))
		reply := pacingRoomRead(t, ws, "unpublish-video")
		require.Empty(t, reply.Error)
		require.Eventually(t, func() bool {
			err := json.Unmarshal(request(http.MethodGet, "/api/sfu/bridges/"+bridge.ID, "", http.StatusOK), &status)
			return err == nil && (status.State == "stopped" || status.State == "failed")
		}, 8*time.Second, 50*time.Millisecond, "source removal did not terminate bridge")
		request(http.MethodGet, "/api/sfu/bridges/"+bridge.ID+"/playback", "", http.StatusNotFound)
	} else if inCall {
		request(http.MethodPost, "/api/sfu/bridges/"+bridge.ID+"/stop", "{}", http.StatusNoContent)
	} else {
		request(http.MethodDelete, "/api/recording-plans/"+plan.ID, "", http.StatusOK)
	}
	require.Eventually(t, func() bool {
		for _, id := range app.recTasks.RunningIDs() {
			if id == bridge.StreamID {
				return false
			}
		}
		return true
	}, 8*time.Second, 30*time.Millisecond, "source or plan removal did not stop recorder")
	if inCall {
		require.Eventually(t, func() bool {
			wanted, _ := app.recPlanner.ShouldRecord(bridge.StreamID)
			return !wanted && app.sfuRuntime.room.Snapshot().Recording == nil
		}, 5*time.Second, 30*time.Millisecond)
	} else if sourceEnd {
		request(http.MethodDelete, "/api/recording-plans/"+plan.ID, "", http.StatusOK)
	} else {
		request(http.MethodPost, "/api/sfu/bridges/"+bridge.ID+"/stop", "{}", http.StatusNoContent)
		require.Eventually(t, func() bool {
			err := json.Unmarshal(request(http.MethodGet, "/api/sfu/bridges/"+bridge.ID, "", http.StatusOK), &status)
			return err == nil && status.State == "stopped"
		}, 5*time.Second, 50*time.Millisecond, "bridge did not release its publisher")
	}
	select {
	case err := <-mediaErrors:
		t.Fatal(err)
	default:
	}
	var files []string
	require.Eventually(t, func() bool {
		files, err = app.store.ListFiles(bridge.StreamID)
		return err == nil && len(files) > 0
	}, 5*time.Second, 50*time.Millisecond, "recording file did not appear: %v", err)
	if segmented {
		rows := listSegments()
		require.Len(t, rows, len(files))
		require.GreaterOrEqual(t, len(rows), 2)
		require.Equal(t, firstID, rows[0].ID)
		for i, row := range rows {
			require.Equal(t, bridge.StreamID, row.StreamID)
			require.Contains(t, files, row.FilePath)
			data := request(http.MethodGet, "/api/recordings/"+row.ID+"/download", "", http.StatusOK)
			require.Equal(t, row.FileSize, int64(len(data)))
			local, err := os.ReadFile(row.FilePath)
			require.NoError(t, err)
			require.True(t, bytes.Equal(local, data), "download mismatch for segment %d", i)
			if dst := os.Getenv("SFU_NVR_RECORDING_DIR"); dst != "" {
				f, err := os.OpenFile(filepath.Join(dst, fmt.Sprintf("segment-%04d.mp4", i)), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
				require.NoError(t, err)
				_, err = f.Write(data)
				closeErr := f.Close()
				require.NoError(t, err)
				require.NoError(t, closeErr)
			}
		}
		checkSFUSegments(t, rows, recordFor)
		return
	}
	cmd = exec.Command("ffprobe", "-v", "error", "-show_entries", "stream=codec_name", "-of", "csv=p=0", files[0])
	out, err = cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	require.Contains(t, string(out), "h264")
	require.Contains(t, string(out), "opus")
	var durations []float64
	for _, stream := range []struct {
		selector string
		minimum  int
	}{{"v:0", 10}, {"a:0", 10}} {
		cmd = exec.Command("ffprobe", "-v", "error", "-count_packets", "-select_streams", stream.selector, "-show_entries", "stream=nb_read_packets", "-of", "default=nw=1:nk=1", files[0])
		out, err = cmd.CombinedOutput()
		require.NoError(t, err, "%s", out)
		count, err := strconv.Atoi(strings.TrimSpace(string(out)))
		require.NoError(t, err, "%s", out)
		require.GreaterOrEqual(t, count, stream.minimum, "%s", stream.selector)
		if recordFor >= time.Minute {
			minimum := 1350
			if stream.selector == "a:0" {
				minimum = 2700
			}
			require.GreaterOrEqual(t, count, minimum, "%s", stream.selector)
			cmd = exec.Command("ffprobe", "-v", "error", "-select_streams", stream.selector, "-show_entries", "stream=duration", "-of", "default=nw=1:nk=1", files[0])
			out, err = cmd.CombinedOutput()
			require.NoError(t, err, "%s", out)
			duration, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
			require.NoError(t, err, "%s", out)
			require.GreaterOrEqual(t, duration, 55.0, "%s", stream.selector)
			t.Logf("%s: packets=%d, duration=%.3fs", stream.selector, count, duration)
			durations = append(durations, duration)
		}
	}
	if len(durations) == 2 {
		require.LessOrEqual(t, math.Abs(durations[0]-durations[1]), 0.3)
	}
	cmd = exec.Command("ffmpeg", "-v", "error", "-xerror", "-i", files[0], "-map", "0:v:0", "-map", "0:a:0", "-f", "null", "-")
	out, err = cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	if markers {
		checkSFUMarkers(t, files[0], 2)
	}
	if artifact := os.Getenv("SFU_NVR_RECORDING_MP4"); artifact != "" {
		data, err := os.ReadFile(files[0])
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(artifact, data, 0600))
	}
}

func checkSFUMarkers(t *testing.T, path string, minimum int) int {
	t.Helper()
	cmd := exec.Command("ffmpeg", "-v", "error", "-xerror", "-i", path, "-map", "0:v:0", "-fps_mode", "passthrough", "-pix_fmt", "gray", "-f", "rawvideo", "-")
	pixels, err := cmd.Output()
	require.NoError(t, err)
	const frameSize = 160 * 96
	require.Zero(t, len(pixels)%frameSize)
	cmd = exec.Command("ffprobe", "-v", "error", "-select_streams", "v:0", "-show_frames", "-show_entries", "frame=best_effort_timestamp_time", "-of", "json", path)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	var videoTimes struct {
		Frames []struct {
			Timestamp string `json:"best_effort_timestamp_time"`
		} `json:"frames"`
	}
	require.NoError(t, json.Unmarshal(out, &videoTimes))
	require.Len(t, videoTimes.Frames, len(pixels)/frameSize)
	var flashes []float64
	for i := 0; i < len(pixels)/frameSize; i++ {
		var sum int
		for _, value := range pixels[i*frameSize : (i+1)*frameSize] {
			sum += int(value)
		}
		at, err := strconv.ParseFloat(videoTimes.Frames[i].Timestamp, 64)
		require.NoError(t, err)
		if sum/frameSize > 200 && (len(flashes) == 0 || at-flashes[len(flashes)-1] > 0.2) {
			flashes = append(flashes, at)
		}
	}
	cmd = exec.Command("ffmpeg", "-v", "error", "-xerror", "-i", path, "-map", "0:a:0", "-af", "aresample=async=1:first_pts=0", "-ac", "1", "-f", "f32le", "-")
	pcm, err := cmd.Output()
	require.NoError(t, err)
	const sampleRate, window = 48000, 480
	var signals []float64
	for start := 0; start+window*4 <= len(pcm); start += window * 4 {
		var power float64
		for j := start; j < start+window*4; j += 4 {
			x := float64(math.Float32frombits(binary.LittleEndian.Uint32(pcm[j:])))
			power += x * x
		}
		at := float64(start/4) / sampleRate
		if math.Sqrt(power/window) > 0.03 && (len(signals) == 0 || at-signals[len(signals)-1] > 0.2) {
			signals = append(signals, at)
		}
	}
	if len(flashes) <= 4 {
		t.Logf("decoded markers: video=%v audio=%v", flashes, signals)
	}
	require.GreaterOrEqual(t, len(flashes), minimum)
	require.Equal(t, len(flashes), len(signals))
	for i := range flashes {
		require.InDelta(t, flashes[i], signals[i], 0.04, "decoded marker alignment")
		if i > 0 {
			require.InDelta(t, 1.0, flashes[i]-flashes[i-1], 0.04, "marker cadence")
		}
	}
	return len(flashes)
}

func checkSFUSegments(t *testing.T, rows []model.Recording, target time.Duration) {
	t.Helper()
	total := 0.0
	for i, row := range rows {
		require.NotNil(t, row.Source)
		require.Equal(t, "mapped_dts", row.Source.Clock)
		require.NotEmpty(t, row.Source.SessionID)
		require.Equal(t, rows[0].Source.SessionID, row.Source.SessionID)
		require.Equal(t, rows[0].Source.WriterGeneration, row.Source.WriterGeneration)
		require.True(t, row.Source.VideoClock.Valid && row.Source.AudioClock.Valid)
		if i < len(rows)-1 {
			require.InDelta(t, 30.0, row.Duration, 0.1)
		}
		require.Empty(t, row.GapReason)
		if i > 0 {
			require.WithinDuration(t, rows[i-1].EndedAt, row.StartedAt, 50*time.Millisecond)
		}
		cmd := exec.Command("ffprobe", "-v", "error", "-count_packets", "-show_entries", "stream=codec_name,start_time,duration,nb_read_packets", "-of", "json", row.FilePath)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s", out)
		var probe struct {
			Streams []struct {
				Codec    string  `json:"codec_name"`
				Start    float64 `json:"start_time,string"`
				Duration float64 `json:"duration,string"`
				Packets  int     `json:"nb_read_packets,string"`
			} `json:"streams"`
		}
		require.NoError(t, json.Unmarshal(out, &probe))
		require.Len(t, probe.Streams, 2)
		video, audio := probe.Streams[0], probe.Streams[1]
		if video.Codec == "opus" {
			video, audio = audio, video
		}
		require.Equal(t, "h264", video.Codec)
		require.Equal(t, "opus", audio.Codec)
		require.Equal(t, row.FrameCount, video.Packets)
		require.InDelta(t, row.Duration, video.Duration, 0.05)
		require.InDelta(t, video.Start, audio.Start, 0.05)
		require.InDelta(t, video.Duration, audio.Duration, 0.08)
		require.InDelta(t, video.Duration*25, float64(video.Packets), 1)
		require.InDelta(t, video.Duration*50, float64(audio.Packets), 4)
		out, err = exec.Command("ffmpeg", "-v", "error", "-xerror", "-i", row.FilePath, "-map", "0:v:0", "-map", "0:a:0", "-f", "null", "-").CombinedOutput()
		require.NoError(t, err, "%s", out)
		count := checkSFUMarkers(t, row.FilePath, int(video.Duration))
		t.Logf("segment %d: video %.3fs, audio %.3fs, start delta %.3fs, markers %d", i, video.Duration, audio.Duration, audio.Start-video.Start, count)
		total += video.Duration
	}
	require.InDelta(t, target.Seconds(), total, max(3.0, target.Seconds()*0.01))
	t.Logf("%d segments, %.3fs decoded video timeline", len(rows), total)
}
