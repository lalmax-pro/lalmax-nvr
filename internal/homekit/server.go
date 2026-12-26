package homekit

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"slices"
	"time"

	"github.com/brutella/hap/accessory"
	"github.com/brutella/hap/rtp"
	"github.com/brutella/hap/service"

	"github.com/lalmax-pro/lalmax-nvr/internal/snapshot"
	"github.com/lalmax-pro/lalmax-nvr/third/hap"
)

func (m *Manager) start(r record, ln *net.TCPListener) {
	b := &bridge{store: &store{repo: m.repo, record: r}}
	m.bridge = b
	if !r.Enabled {
		return
	}
	if ln == nil {
		var err error
		ln, err = net.ListenTCP("tcp", &net.TCPAddr{Port: r.Port})
		if err != nil {
			return
		}
	}
	ctx, cancel := context.WithCancel(m.ctx)
	b.ctx = ctx
	b.streams = make(map[string]*cameraStreams)
	hub := accessory.NewBridge(accessory.Info{
		Name: "Lalmax NVR " + r.Serial[:6], SerialNumber: r.Serial, Manufacturer: "lalmax-nvr", Model: "NVR Bridge", Firmware: "1.0.0",
	})
	hub.Id = 1
	var accessories []*accessory.A
	var srv *hap.Server
	sources := make(map[uint64]Config)
	for _, c := range r.Cameras {
		if !c.Enabled {
			continue
		}
		cam := accessory.NewCamera(accessory.Info{
			Name: c.Name, SerialNumber: c.ID, Manufacturer: "lalmax-nvr", Model: "IP Camera", Firmware: "1.0.0",
		})
		cam.Id = c.AID
		// The default camera also exposes the obsolete Camera Control service.
		cam.Ss = slices.DeleteFunc(cam.Ss, func(s *service.S) bool { return s == cam.Control.S })
		b.streams[c.ID] = configureStreams(ctx, cam, func(ctx context.Context, owner string, conn *net.UDPConn, offer rtp.SetupEndpoints, answer rtp.SetupEndpointsResponse, selected rtp.StreamConfiguration) (err error) {
			controller := srv.Controller(owner)
			if controller == "" || ctx.Err() != nil {
				return context.Canceled
			}
			defer func() {
				if err != nil && ctx.Err() == nil {
					m.audit.add("live_failed", controller, c.StreamID)
				} else {
					m.audit.add("live_stop", controller, c.StreamID)
				}
			}()
			sub, err := m.subscribe(ctx, c.Config)
			if err != nil {
				return err
			}
			defer sub.Close()
			m.audit.add("live_start", controller, c.StreamID)
			return sendMedia(ctx, sub, conn, offer, answer, selected, c.Audio)
		})
		sources[c.AID] = c.Config
		accessories = append(accessories, cam.A)
	}
	closeAll := func() {
		cancel()
		for _, streams := range b.streams {
			streams.stop()
		}
	}
	var err error
	srv, err = hap.NewServer(b.store, hub.A, accessories...)
	if err != nil {
		closeAll()
		ln.Close()
		return
	}
	// Do not advertise VPN tunnel addresses to local Home controllers.
	ifaces, _ := net.Interfaces()
	for _, iface := range ifaces {
		if iface.Flags&(net.FlagUp|net.FlagMulticast|net.FlagPointToPoint|net.FlagLoopback) == net.FlagUp|net.FlagMulticast {
			srv.Ifaces = append(srv.Ifaces, iface.Name)
		}
	}
	srv.Window = &m.window
	srv.Audit = func(event, controller string) { m.audit.add(event, controller, "") }
	srv.OnDisconnect = func(addr string) {
		for _, streams := range b.streams {
			streams.disconnect(addr)
		}
	}
	srv.Pin = r.Pin
	srv.SetupId = r.SetupID

	srv.ServeMux().HandleFunc("/resource", resource(ctx, srv.Controller, sources, m.capture, &m.audit))
	done := make(chan struct{})
	b.stop = func() { cancel(); <-done }
	go func() {
		defer close(done)
		defer closeAll()
		// Never return protocol errors or credentials to the settings API.
		_ = srv.Serve(ctx, ln)
	}()
}

func resource(parent context.Context, controller func(string) string, sources map[uint64]Config, capture SnapshotFunc, audit *activityLog) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		name := controller(r.RemoteAddr)
		if name == "" {
			audit.add("access_denied", "", "")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var req struct {
			Type   string `json:"resource-type"`
			Width  int    `json:"image-width"`
			Height int    `json:"image-height"`
			AID    uint64 `json:"aid"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF || req.Type != "image" ||
			req.Width < 1 || req.Height < 1 || req.Width > 4096 || req.Height > 4096 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		cfg, ok := sources[req.AID]
		if !ok {
			audit.add("access_denied", name, "")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		data, err := captureImage(r.Context(), parent, cfg, snapshot.Size{Width: req.Width, Height: req.Height}, capture)
		if err != nil {
			audit.add("snapshot_failed", name, cfg.StreamID)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		if _, err = w.Write(data); err != nil {
			audit.add("snapshot_failed", name, cfg.StreamID)
			return
		}
		audit.add("snapshot", name, cfg.StreamID)
	}
}

// Preview runs the same capture path as /resource. Do not hold the manager
// lock during I/O. Stopping or replacing the accessory cancels the capture.
func (m *Manager) Preview(ctx context.Context, id string) ([]byte, error) {
	m.mu.Lock()
	b := m.bridge
	b.store.mu.Lock()
	cameras := b.store.record.Cameras
	b.store.mu.Unlock()
	m.mu.Unlock()
	i := slices.IndexFunc(cameras, func(c camera) bool { return c.ID == id })
	if i < 0 {
		return nil, ErrMissing
	}
	if !b.running() || !cameras[i].Enabled {
		return nil, ErrConflict
	}
	return captureImage(ctx, b.ctx, cameras[i].Config, snapshot.Size{Width: 640, Height: 360}, m.capture)
}

func captureImage(ctx, lifetime context.Context, cfg Config, size snapshot.Size, capture SnapshotFunc) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	stop := context.AfterFunc(lifetime, cancel)
	defer stop()
	if err := lifetime.Err(); err != nil {
		return nil, err
	}
	data, err := capture(ctx, cfg, size)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := lifetime.Err(); err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, io.ErrUnexpectedEOF
	}
	return data, nil
}
