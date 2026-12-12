package recorder

import (
	"bytes"
	"context"
	"net"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/q191201771/lal/pkg/logic"
	jt "github.com/q191201771/lalmax/jt1078"
	maxlogic "github.com/q191201771/lalmax/logic"
	"github.com/stretchr/testify/require"
)

type jtFixture struct {
	*bridgeRecordingPublisher
	drained chan struct{}
}

func (f jtFixture) DelCustomizePubSession(logic.ICustomizePubSessionContext) { close(f.drained) }

func TestIssue259JTBurst(t *testing.T)      { testJTBurst(t, "tcp") }
func TestIssue259UDPRecording(t *testing.T) { testJTBurst(t, "udp") }

// Loopback JT ingest through remux, group, scheduler, GroupWriter and SQLite.
func testJTBurst(t *testing.T, network string) {
	t.Helper()
	ff, e := exec.LookPath("ffmpeg")
	if e != nil {
		t.Skip("requires ffmpeg")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	run := func(args ...string) []byte {
		t.Helper()
		out, err := exec.CommandContext(ctx, ff, append([]string{"-v", "error", "-xerror"}, args...)...).Output()
		require.NoError(t, err)
		return out
	}
	raw := run("-f", "lavfi", "-i", "testsrc2=size=96x64:rate=25", "-t", "2", "-c:v", "libx264", "-threads", "1", "-bf", "0", "-g", "25", "-x264-params", "aud=1:repeat-headers=1", "-f", "h264", "-")
	aud := []byte{0, 0, 0, 1, 9}
	units := bytes.Split(raw, aud)
	require.Len(t, units, 51)
	groups := maxlogic.GetGroupManagerInstance()
	key := maxlogic.NewStreamKey("live", "1003_1")
	group, created := groups.GetOrCreateGroup(key, "jt259", nil, 1, 256)
	require.True(t, created)
	defer func() { group.OnStop(); groups.RemoveGroupIfMatch(key, group) }()
	db, e := storage.New(filepath.Join(t.TempDir(), "jt.db"))
	require.NoError(t, e)
	defer db.Close()
	require.NoError(t, db.Init(ctx))
	require.NoError(t, db.UpsertCamera(ctx, "C", "C", "rtsp", "h264", "", "", "", true, "", "", ""))
	require.NoError(t, db.SetCameraStream(ctx, "C", key.StreamName))
	store, e := storage.NewManager(t.TempDir())
	require.NoError(t, e)
	w := NewGroupWriter(store, db, nil, nil, time.Minute)
	defer w.Close()
	w.SetShouldWrite(func(string) bool { return false })
	w.RequireAudio(true)
	w.AttachCamera(config.CameraConfig{ID: "C", StreamID: key.StreamName, Protocol: "rtsp", Encoding: "h264", AudioEnabled: true, Enabled: true})
	// Run the actual scheduler against SQLite; only the online stream list
	// and the app's camera-to-group wiring are fixture adapters.
	tasks := NewTaskManager(nil, store, db, nil, nil, time.Minute)
	defer tasks.StopAll()
	scheduler := NewRecordingScheduler(db)
	scheduler.SetTasks(tasks)
	scheduler.SetAliveStreams(func(context.Context) ([]string, error) { return []string{key.StreamName}, nil })
	scheduler.SetWriteSwitch(func(_ context.Context, stream string, on bool) (bool, bool) {
		require.Equal(t, key.StreamName, stream)
		w.SetStreamWriting("C", stream, on)
		return true, false
	})
	eventActive := false
	scheduler.SetEventActive(func(id string) bool { return eventActive && id == key.StreamName })
	check := func(want bool) {
		require.False(t, scheduler.check(ctx))
		attached, writing := w.State("C")
		require.True(t, attached)
		require.Equal(t, want, writing)
		require.Empty(t, tasks.RunningIDs())
	}
	check(false)
	require.NoError(t, db.UpsertRecordingPlan(ctx, &storage.RecordingPlan{StreamID: key.StreamName, Mode: storage.RecordingModeContinuous, Enabled: true}))
	check(true)
	generation := w.sessions["C"]
	eventActive = true
	check(true)
	require.NoError(t, db.UpsertRecordingPlan(ctx, &storage.RecordingPlan{StreamID: key.StreamName, Mode: storage.RecordingModeEvent, Enabled: true}))
	check(true)
	require.Same(t, generation, w.sessions["C"])
	host := jtFixture{&bridgeRecordingPublisher{group: group, ready: make(chan struct{})}, make(chan struct{})}
	var opts []jt.ServerOption
	if network == "udp" {
		opts = append(opts, jt.WithUDP("127.0.0.1:0", time.Second))
	}
	server := jt.NewServer("127.0.0.1:0", host, opts...)
	go server.Run(ctx)
	defer server.Shutdown()
	var addr net.Addr
	require.Eventually(t, func() bool {
		tcp, udp := server.Addrs()
		addr = tcp
		if network == "udp" {
			addr = udp
		}
		return addr != nil
	}, time.Second, time.Millisecond)
	conn, e := net.DialTimeout(network, addr.String(), time.Second)
	require.NoError(t, e)
	defer conn.Close()
	require.NoError(t, conn.SetDeadline(time.Now().Add(5*time.Second)))
	var seq uint16
	send := func(pt jt.PTType, kind jt.DataType, ms int, body []byte) {
		seq++
		packet := jt.Packet{Flag: jt.Flag{V: 2, CC: 1, M: 1, PT: pt}, Sim: "1003", LogicChannel: 1, DataType: kind, SubcontractType: jt.SubcontractTypeAtomic, Timestamp: uint64(10000 + ms), Seq: seq, Body: body}
		data, e := packet.Encode()
		require.NoError(t, e)
		_, e = conn.Write(data)
		require.NoError(t, e)
	}
	var want []byte
	for i := 0; i < 100; i++ {
		if network == "udp" {
			time.Sleep(time.Millisecond)
		} // Avoid overflowing the local socket buffer.
		if i%2 == 0 {
			kind := jt.DataTypeP
			if i%50 == 0 {
				kind = jt.DataTypeI
			}
			send(jt.PTH264, kind, i*20, append([]byte{0, 0, 0, 1, 9}, units[1+i/2]...))
		}
		data := bytes.Repeat([]byte{byte(i + 1)}, 160)
		want = append(want, data...)
		send(jt.PTG711A, jt.DataTypeA, i*20, append([]byte{0, 1, 80, 0}, data...))
	}
	require.NoError(t, conn.Close())
	select {
	case <-host.drained:
	case <-ctx.Done():
		t.Fatal("JT publisher did not drain")
	}
	eventActive = false
	check(false)
	w.Close()
	rows, e := db.ListRecordings(ctx, model.RecordingFilter{CameraID: "C", StreamID: key.StreamName})
	require.NoError(t, e)
	require.Len(t, rows, 1)
	rec := rows[0]
	require.Equal(t, 50, rec.FrameCount)
	require.Equal(t, 2.0, rec.Duration)
	require.Equal(t, 2*time.Second, rec.EndedAt.Sub(rec.StartedAt))
	run("-i", rec.FilePath, "-map", "0:v", "-map", "0:a", "-f", "null", "-")
	got := run("-i", rec.FilePath, "-map", "0:a", "-c", "copy", "-f", "alaw", "-")
	require.Len(t, got, 16000)
	require.True(t, bytes.Equal(want, got))
}
