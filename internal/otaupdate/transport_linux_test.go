package otaupdate

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

type fakeControlEngine struct {
	job      Job
	prepared int
	admitted int
}

func (u *fakeControlEngine) Status() (Status, error) {
	return Status{Available: true, Job: &u.job}, nil
}

func (u *fakeControlEngine) Lookup(id string) (Job, error) {
	if id != u.job.ID {
		return Job{}, ErrUnknown
	}
	return u.job, nil
}

func (u *fakeControlEngine) Submit(tag, digest, actor string) (Job, error) {
	u.admitted++
	u.job = Job{ID: "example", Tag: tag, Digest: digest, Actor: actor, State: StateQueued}
	return u.job, nil
}

func (u *fakeControlEngine) Preflight(context.Context, string, string) (Preflight, error) {
	u.prepared++
	return Preflight{}, nil
}

func (u *fakeControlEngine) Cancel(id string) error {
	if id != u.job.ID {
		return ErrUnknown
	}
	u.job.State = StateCanceled
	return nil
}

func TestUpdaterControlProtectsFixedRequestSurface(t *testing.T) {
	engine := &fakeControlEngine{}
	routes := controlRoutes(engine, func(_ context.Context, pid int32) bool { return pid == 42 })
	request := func(method, path, body string, pid int32) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r = r.WithContext(context.WithValue(r.Context(), controlPeerKey{}, &unix.Ucred{Pid: pid}))
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, r)
		return w
	}

	if response := request(http.MethodGet, "/v1/status", "", 41); response.Code != http.StatusForbidden {
		t.Fatalf("wrong caller PID got %d", response.Code)
	}
	if response := request(http.MethodGet, "/v1/status", "", 42); response.Code != http.StatusOK ||
		!strings.Contains(response.Body.String(), `"protocol":1`) || !strings.Contains(response.Body.String(), `"available":true`) {
		t.Fatalf("status got %d %s", response.Code, response.Body.String())
	}
	digest := strings.Repeat("a", 64)
	valid := `{"tag":"v1.2.3","digest":"` + digest + `","actor":"Admin"}`
	invalid := []string{
		`{"tag":"v1.2.3","digest":"` + digest + `","path":"/tmp/evil"}`,
		`{"tag":"v1.2.3","digest":"nope","actor":"Admin"}`,
		valid + "{}",
		`{"tag":"v1.2.3","digest":"` + digest + `","actor":"Admin\nspoof"}`,
		strings.Repeat("x", 4096),
	}
	for _, body := range invalid {
		if response := request(http.MethodPost, "/v1/install", body, 42); response.Code != http.StatusBadRequest {
			t.Fatalf("invalid input got %d", response.Code)
		}
	}
	if engine.admitted != 0 {
		t.Fatal("an invalid install request reached the executor")
	}
	if response := request(http.MethodPost, "/v1/preflight", valid, 42); response.Code != http.StatusOK || engine.prepared != 1 {
		t.Fatalf("preflight got %d with %d calls", response.Code, engine.prepared)
	}
	if response := request(http.MethodPost, "/v1/install", valid, 42); response.Code != http.StatusAccepted || engine.admitted != 1 {
		t.Fatalf("install got %d with %d calls", response.Code, engine.admitted)
	}
	if response := request(http.MethodPost, "/v1/tasks/example/cancel", "", 42); response.Code != http.StatusOK ||
		!strings.Contains(response.Body.String(), `"state":"canceled"`) {
		t.Fatalf("cancel got %d %s", response.Code, response.Body.String())
	}
	if response := request(http.MethodGet, "/v1/tasks/missing", "", 42); response.Code != http.StatusNotFound {
		t.Fatalf("unknown task got %d", response.Code)
	}
	if response := request(http.MethodPost, "/v1/exec", valid, 42); response.Code != http.StatusNotFound {
		t.Fatalf("unregistered action got %d", response.Code)
	}
}

func TestUnixPeerCredential(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "nvr-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "test.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err := listener.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	client, err := net.DialTimeout("unix", path, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	conn, err := (appOnlyListener{UnixListener: listener, uid: uint32(os.Getuid())}).Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	peer := conn.(authenticatedUnixConn).cred
	if int(peer.Pid) != os.Getpid() || int(peer.Uid) != os.Getuid() {
		t.Fatalf("unexpected peer credentials %#v", peer)
	}
	if _, err := peerCredential(conn); err == nil {
		t.Fatal("authentication should only accept the original Unix connection")
	}
	if err := clearStaleControlSocket(path); err == nil {
		t.Fatal("refused to protect live socket")
	}
	if err := listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		t.Fatal(err)
	}
}
