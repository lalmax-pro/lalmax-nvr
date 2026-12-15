package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	jt "github.com/q191201771/lalmax/jt1078"
	"github.com/stretchr/testify/require"
)

// Start the real embedded engine, recording services and authenticated HTTP
// router, without starting unrelated discovery or file sharing listeners.
func TestIssue259JTHTTP(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("requires ffmpeg")
	}
	t.Chdir(t.TempDir())
	cfg, path := testConfig(t)
	isolateEmbeddedMedia(t, cfg)
	addr := freeTCPAddr(t)
	raw, err := os.ReadFile(cfg.Media.LalmaxConfigPath)
	require.NoError(t, err)
	const stream = "1003_1"
	conf := strings.Replace(string(raw), `"jt1078_config":{"enable":false}`, fmt.Sprintf(`"jt1078_config":{"enable":true,"addr":%q,"allowed_streams":["1003_1"],"udp_enable":false,"phone_len":6}`, addr), 1)
	require.NoError(t, os.WriteFile(cfg.Media.LalmaxConfigPath, []byte(conf), 0600))
	cfg.Auth.Password = "local-test-only"
	app, err := NewApp(cfg, path)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer func() { cancel(); require.NoError(t, app.Stop()) }()
	require.NoError(t, app.db.UpsertRecordingPlan(ctx, &storage.RecordingPlan{StreamID: stream, Mode: storage.RecordingModeContinuous, Enabled: true}))
	require.NoError(t, app.mediaEngine.Start(ctx))
	app.startRecording(ctx)
	srv := httptest.NewServer(app.httpServer.Handler)
	defer srv.Close()
	waitForTCP(t, addr)
	conn, err := net.DialTimeout("tcp", addr, time.Second)
	require.NoError(t, err)
	defer conn.Close()
	require.NoError(t, conn.SetDeadline(time.Now().Add(15*time.Second)))
	video, err := exec.CommandContext(ctx, ff, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=96x64:rate=25", "-t", "1", "-c:v", "libx264", "-threads", "1", "-bf", "0", "-g", "25", "-x264-params", "aud=1:repeat-headers=1", "-f", "h264", "-").Output()
	require.NoError(t, err)
	aud := []byte{0, 0, 0, 1, 9}
	frames := bytes.Split(video, aud)[1:]
	require.Len(t, frames, 25)
	var seq uint16
	send := func(pt jt.PTType, kind jt.DataType, i int, body []byte) {
		seq++
		p := jt.Packet{Flag: jt.Flag{V: 2, CC: 1, M: 1, PT: pt}, Sim: "1003", LogicChannel: 1, DataType: kind, SubcontractType: jt.SubcontractTypeAtomic, Timestamp: uint64(10000 + i*20), Seq: seq, Body: body}
		b, e := p.Encode()
		require.NoError(t, e)
		_, e = conn.Write(b)
		require.NoError(t, e)
	}
	for i := 0; i < 250; i++ {
		if i%50 == 0 {
			app.recSched.ReconcileNow()
		}
		if i%2 == 0 {
			kind := jt.DataTypeP
			if i%50 == 0 {
				kind = jt.DataTypeI
			}
			send(jt.PTH264, kind, i, append([]byte{0, 0, 0, 1, 9}, frames[i/2%25]...))
		}
		send(jt.PTG711A, jt.DataTypeA, i, append([]byte{0, 1, 80, 0}, bytes.Repeat([]byte{0xd5}, 160)...))
		time.Sleep(20 * time.Millisecond)
	}
	require.NoError(t, conn.Close())
	app.recSched.ReconcileNow()
	list := func(id string, archived bool) []model.Recording {
		req, e := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/recordings?camera_id="+stream+"&stream_id="+id+fmt.Sprintf("&archived=%t", archived), nil)
		require.NoError(t, e)
		req.SetBasicAuth("admin", "local-test-only")
		resp, e := srv.Client().Do(req)
		require.NoError(t, e)
		defer resp.Body.Close()
		require.Equal(t, 200, resp.StatusCode)
		var rows struct {
			Recordings []model.Recording
			Total      int
		}
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&rows))
		require.Equal(t, len(rows.Recordings), rows.Total)
		return rows.Recordings
	}
	var rows []model.Recording
	for until := time.Now().Add(7 * time.Second); time.Now().Before(until); {
		rows = list(stream, false)
		if len(rows) > 0 {
			break
		}
		app.recSched.ReconcileNow()
		time.Sleep(200 * time.Millisecond)
	}
	require.NotEmpty(t, rows)
	require.Empty(t, list("other", false))
	n, err := app.db.ArchiveAllRecordings(ctx, stream)
	require.NoError(t, err)
	require.Equal(t, int64(len(rows)), n)
	require.Empty(t, list(stream, false))
	archived := list(stream, true)
	require.Len(t, archived, len(rows))
	require.Empty(t, list("other", true))
	for _, r := range archived {
		require.True(t, r.Archived)
		control := func(method, suffix string, code int) {
			req, err := http.NewRequestWithContext(ctx, method, srv.URL+"/api/recordings/"+r.ID+suffix, nil)
			require.NoError(t, err)
			req.SetBasicAuth("admin", "local-test-only")
			resp, err := srv.Client().Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()
			require.Equal(t, code, resp.StatusCode)
		}
		control("POST", "/lock", 200)
		control("DELETE", "", 409)

		require.Equal(t, stream, r.CameraID)
		require.Equal(t, stream, r.StreamID)
		require.Positive(t, r.FrameCount)
		window := "?archived=true&start=" + r.StartedAt.UTC().Add(200*time.Millisecond).Format(time.RFC3339Nano) + "&end=" + r.EndedAt.UTC().Add(time.Second).Format(time.RFC3339) + "&stream_id="
		get := func(path string, status int) string {
			t.Helper()
			req, err := http.NewRequestWithContext(ctx, "GET", srv.URL+path, nil)
			require.NoError(t, err)
			req.SetBasicAuth("admin", "local-test-only")
			resp, err := srv.Client().Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			require.Equal(t, status, resp.StatusCode, string(body))
			return string(body)
		}
		timeline := "/api/recordings/timeline" + window
		require.Contains(t, get(timeline+stream+"&camera_id="+stream, 200), r.ID)
		require.NotContains(t, get(timeline+"other&camera_id="+stream, 200), r.ID)
		decode := func(path string) {
			t.Helper()
			out, e := exec.CommandContext(ctx, ff, "-v", "error", "-xerror", "-headers", "Authorization: Basic "+base64.StdEncoding.EncodeToString([]byte("admin:local-test-only"))+"\r\n", "-i", srv.URL+path, "-map", "0:v", "-map", "0:a", "-f", "null", "-").CombinedOutput()
			require.NoError(t, e, string(out))
		}
		decode("/api/recordings/" + r.ID + "/download")
		for _, name := range []string{"playlist.m3u8", "export.m3u8"} {
			base := "/api/cameras/" + stream + "/playback/" + name + window
			status := 200
			if name == "export.m3u8" {
				status = 404
			}
			require.NotContains(t, get(base+"other", status), r.ID)
			require.Contains(t, get(base+stream, 200), r.ID)
			decode(base + stream)
		}
		control("POST", "/unlock", 200)
		t.Logf("HTTP decoded %d frames, %.3f s", r.FrameCount, r.Duration)
	}

}
