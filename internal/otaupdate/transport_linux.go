package otaupdate

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/lalmax-pro/lalmax-nvr/internal/upgrade"
	"golang.org/x/sys/unix"
)

type controlEngine interface {
	Status() (Status, error)
	Lookup(string) (Job, error)
	Submit(tag, digest, actor string) (Job, error)
	Preflight(context.Context, string, string) (Preflight, error)
	Cancel(string) error
}

type controlPeerKey struct{}

type authenticatedUnixConn struct {
	net.Conn
	cred *unix.Ucred
}

type appOnlyListener struct {
	*net.UnixListener
	uid uint32
}

func (l appOnlyListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.AcceptUnix()
		if err != nil {
			return nil, err
		}
		cred, err := peerCredential(conn)
		if err == nil && cred.Uid == l.uid && cred.Pid > 0 {
			return authenticatedUnixConn{Conn: conn, cred: cred}, nil
		}
		conn.Close()
	}
}

func peerCredential(conn net.Conn) (*unix.Ucred, error) {
	unixConn, ok := conn.(*net.UnixConn)
	if !ok {
		return nil, errors.New("the connection is not a Unix socket")
	}
	raw, err := unixConn.SyscallConn()
	if err != nil {
		return nil, err
	}
	var cred *unix.Ucred
	var sockErr error
	if err := raw.Control(func(fd uintptr) {
		cred, sockErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return nil, err
	}
	return cred, sockErr
}

func fileOwner(info os.FileInfo, uid uint32) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uid
}

// ListenControl exposes one fixed request surface to the running managed NVR.
func ListenControl(cfg LinuxConfig, updater *Updater, service *LinuxService) (*http.Server, net.Listener, error) {
	dir := filepath.Dir(cfg.Socket)
	if err := requireRootPath(dir, true); err != nil {
		return nil, nil, err
	}
	dirInfo, err := os.Stat(dir)
	if err != nil {
		return nil, nil, err
	}
	stat, ok := dirInfo.Sys().(*syscall.Stat_t)
	if !ok || stat.Gid != cfg.appGID || dirInfo.Mode().Perm() != 0750 {
		return nil, nil, errors.New("the updater socket directory must be root-owned, grouped to the NVR account, and mode 0750")
	}
	if err := clearStaleControlSocket(cfg.Socket); err != nil {
		return nil, nil, err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: cfg.Socket, Net: "unix"})
	if err != nil {
		return nil, nil, err
	}
	listener.SetUnlinkOnClose(true)
	if err := os.Chown(cfg.Socket, 0, int(cfg.appGID)); err != nil {
		listener.Close()
		return nil, nil, err
	}
	if err := os.Chmod(cfg.Socket, 0660); err != nil {
		listener.Close()
		return nil, nil, err
	}

	currentPeer := func(ctx context.Context, pid int32) bool {
		unit, err := service.snapshot(ctx)
		return err == nil && unit.up() && unit.pid == int(pid)
	}
	server := &http.Server{
		Handler: controlRoutes(updater, currentPeer),
		ConnContext: func(ctx context.Context, conn net.Conn) context.Context {
			return context.WithValue(ctx, controlPeerKey{}, conn.(authenticatedUnixConn).cred)
		},
		ReadHeaderTimeout: 3 * time.Second,
		ReadTimeout:       8 * time.Second,
		WriteTimeout:      100 * time.Second,
		IdleTimeout:       5 * time.Second,
		MaxHeaderBytes:    8 << 10,
	}
	return server, appOnlyListener{UnixListener: listener, uid: cfg.appUID}, nil
}

func clearStaleControlSocket(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSocket == 0 || !fileOwner(info, 0) {
		return errors.New("the configured updater socket path is occupied by another file")
	}
	conn, err := net.DialTimeout("unix", path, 200*time.Millisecond)
	if err == nil {
		conn.Close()
		return errors.New("an independent updater already serves this socket")
	}
	if !errors.Is(err, unix.ECONNREFUSED) && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("could not confirm that the updater socket was stale: %w", err)
	}
	return os.Remove(path)
}

func controlRoutes(updater controlEngine, currentPeer func(context.Context, int32) bool) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, r *http.Request) {
		status, err := updater.Status()
		if err != nil {
			writeControlError(w, err)
			return
		}
		if status.Job != nil {
			view := publicJob(*status.Job)
			status.Job = &view
		}
		writeControlJSON(w, http.StatusOK, struct {
			Protocol int `json:"protocol"`
			Status
		}{Protocol: upgrade.UpdaterProtocol, Status: status})
	})
	mux.HandleFunc("GET /v1/tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		job, err := updater.Lookup(r.PathValue("id"))
		if err != nil {
			writeControlError(w, err)
			return
		}
		writeControlJSON(w, http.StatusOK, publicJob(job))
	})
	mux.HandleFunc("POST /v1/preflight", func(w http.ResponseWriter, r *http.Request) {
		req, err := parseInstallRequest(w, r)
		if err != nil {
			writeControlError(w, err)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
		defer cancel()
		result, err := updater.Preflight(ctx, req.Tag, req.Digest)
		if err != nil {
			writeControlError(w, err)
			return
		}
		writeControlJSON(w, http.StatusOK, result)
	})
	mux.HandleFunc("POST /v1/install", func(w http.ResponseWriter, r *http.Request) {
		req, err := parseInstallRequest(w, r)
		if err != nil {
			writeControlError(w, err)
			return
		}
		job, err := updater.Submit(req.Tag, req.Digest, req.Actor)
		if err != nil {
			writeControlError(w, err)
			return
		}
		writeControlJSON(w, http.StatusAccepted, publicJob(job))
	})
	mux.HandleFunc("POST /v1/tasks/{id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if err := updater.Cancel(id); err != nil {
			writeControlError(w, err)
			return
		}
		job, err := updater.Lookup(id)
		if err != nil {
			writeControlError(w, err)
			return
		}
		writeControlJSON(w, http.StatusOK, publicJob(job))
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peer, _ := r.Context().Value(controlPeerKey{}).(*unix.Ucred)
		if peer == nil || !currentPeer(r.Context(), peer.Pid) {
			writeControlJSON(w, http.StatusForbidden, map[string]string{"error": "the caller is not the managed NVR process"})
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func publicJob(job Job) Job {
	job.Baseline = nil
	return job
}

type installRequest struct {
	Tag    string `json:"tag"`
	Digest string `json:"digest"`
	Actor  string `json:"actor,omitempty"`
}

func parseInstallRequest(w http.ResponseWriter, r *http.Request) (installRequest, error) {
	var req installRequest
	body := http.MaxBytesReader(w, r.Body, 2048)
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF {
		return req, fmt.Errorf("%w: expected a JSON request with tag and digest", ErrInvalid)
	}
	_, digestErr := hex.DecodeString(req.Digest)
	if req.Tag == "" || len(req.Tag) > 80 || len(req.Digest) != 64 ||
		strings.ToLower(req.Digest) != req.Digest || digestErr != nil {
		return req, fmt.Errorf("%w: invalid release tag or artifact SHA-256", ErrInvalid)
	}
	if len(req.Actor) > 128 || strings.ContainsFunc(req.Actor, unicode.IsControl) {
		return req, fmt.Errorf("%w: invalid administrator identity", ErrInvalid)
	}
	return req, nil
}

func writeControlError(w http.ResponseWriter, err error) {
	code := http.StatusServiceUnavailable
	switch {
	case errors.Is(err, ErrInvalid):
		code = http.StatusBadRequest
	case errors.Is(err, ErrUnknown):
		code = http.StatusNotFound
	case errors.Is(err, ErrBusy), errors.Is(err, ErrTooLate), errors.Is(err, ErrRecoveryRequired):
		code = http.StatusConflict
	}
	if code >= 500 {
		slog.Warn("independent updater request failed", "error", err)
		err = errors.New("the independent updater could not complete the request")
	}
	writeControlJSON(w, code, map[string]string{"error": err.Error()})
}

func writeControlJSON(w http.ResponseWriter, code int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(value)
}
