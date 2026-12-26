// Package homekit publishes explicitly selected cameras through one NVR bridge.
package homekit

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/brutella/hap/accessory"
	"github.com/google/uuid"
	"github.com/skip2/go-qrcode"

	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/snapshot"
	"github.com/lalmax-pro/lalmax-nvr/third/hap"
)

type Config struct {
	ID       string `json:"id"`
	AppName  string `json:"app_name"`
	StreamID string `json:"stream_id"`
	Name     string `json:"name"`
	Enabled  bool   `json:"enabled"`
	Audio    bool   `json:"audio"`
}

type Status struct {
	Config
	Sessions int `json:"sessions"`
}

type BridgeStatus struct {
	Enabled bool   `json:"enabled"`
	Port    int    `json:"port"`
	Paired  bool   `json:"paired"`
	Running bool   `json:"running"`
	Error   string `json:"error,omitempty"`
}

type State struct {
	Bridge      BridgeStatus `json:"bridge"`
	Accessories []Status     `json:"accessories"`
}

type Setup struct {
	Pin string `json:"pin"`
	QR  string `json:"qr"`
}

type SnapshotFunc func(context.Context, Config, snapshot.Size) ([]byte, error)
type SubscribeFunc func(context.Context, Config) (media.FrameSubscription, error)

var (
	ErrInvalid  = errors.New("invalid HomeKit accessory")
	ErrConflict = errors.New("HomeKit accessory conflict")
	ErrMissing  = errors.New("HomeKit accessory not found")
)

type Manager struct {
	mu        sync.Mutex
	ctx       context.Context
	cancel    context.CancelFunc
	repo      Repository
	capture   SnapshotFunc
	subscribe SubscribeFunc
	bridge    *bridge
}

type bridge struct {
	ctx    context.Context
	store  *store
	stop   func()
	active map[string]func() int
}

func New(ctx context.Context, repo Repository, capture SnapshotFunc, subscribe SubscribeFunc) (*Manager, error) {
	rows, err := repo.ListHomeKitRecords(ctx)
	if err != nil {
		return nil, err
	}
	r := record{NextAID: 2}
	if len(rows) > 0 {
		if len(rows) != 1 || json.Unmarshal([]byte(rows["bridge"]), &r) != nil || !r.valid() {
			return nil, ErrInvalid
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	m := &Manager{ctx: ctx, cancel: cancel, repo: repo, capture: capture, subscribe: subscribe}
	m.start(r, nil)
	return m, nil
}

func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cancel()
	b := m.bridge
	b.store.mu.Lock()
	b.store.retired = true
	b.store.mu.Unlock()
	if b.stop != nil {
		b.stop()
	}
}

func (r record) valid() bool {
	if uuid.Validate(r.Serial) != nil || r.Port < 0 || r.Port > 65535 || r.Enabled && r.Port == 0 ||
		len(r.Pin) != 8 || len(r.SetupID) != 4 || r.Keys == nil {
		return false
	}
	ids := make(map[string]bool)
	sources := make(map[[2]string]bool)
	previous := uint64(1)
	for _, c := range r.Cameras {
		source := [2]string{c.AppName, c.StreamID}
		if !c.Config.valid() || uuid.Validate(c.ID) != nil || ids[c.ID] || sources[source] || c.AID <= previous {
			return false
		}
		ids[c.ID], sources[source] = true, true
		previous = c.AID
	}
	return r.NextAID > previous
}

func (r record) paired() bool {
	for k := range r.Keys {
		if strings.HasSuffix(k, ".pairing") {
			return true
		}
	}
	return false
}

func (b *bridge) running() bool {
	return b.ctx != nil && b.ctx.Err() == nil
}

func (m *Manager) Status() State {
	m.mu.Lock()
	defer m.mu.Unlock()
	b := m.bridge
	b.store.mu.Lock()
	r := b.store.record
	status := BridgeStatus{Enabled: r.Enabled, Port: r.Port, Paired: r.paired(), Running: b.running()}
	b.store.mu.Unlock()
	if status.Enabled && !status.Running {
		status.Error = "HomeKit listener unavailable"
	}
	out := State{Bridge: status, Accessories: make([]Status, len(r.Cameras))}
	for i, c := range r.Cameras {
		out.Accessories[i].Config = c.Config
		if active := b.active[c.ID]; status.Running && active != nil {
			out.Accessories[i].Sessions = active()
		}
	}
	return out
}

func (c Config) valid() bool {
	return c.Name != "" && len(c.Name) <= 48 && strings.IndexFunc(c.Name, unicode.IsControl) < 0 &&
		c.AppName != "" && c.StreamID != "" && !strings.ContainsAny(c.StreamID+c.AppName, "/?#\\\x00\r\n")
}

func (m *Manager) SetEnabled(ctx context.Context, enabled bool) error {
	return m.update(ctx, func(r *record) error {
		r.Enabled = enabled
		return nil
	})
}

func (m *Manager) Save(ctx context.Context, c Config) error {
	c.Name = strings.TrimSpace(c.Name)
	if !c.valid() {
		return ErrInvalid
	}
	return m.update(ctx, func(r *record) error {
		for i, prev := range r.Cameras {
			same := prev.AppName == c.AppName && prev.StreamID == c.StreamID
			if prev.ID == c.ID {
				if !same {
					return ErrConflict
				}
				r.Cameras[i].Config = c
				return nil
			}
			if same {
				return ErrConflict
			}
		}
		if c.ID != "" {
			return ErrMissing
		}
		if r.NextAID == ^uint64(0) {
			return ErrConflict
		}
		c.ID = uuid.NewString()
		r.Cameras = append(r.Cameras, camera{Config: c, AID: r.NextAID})
		r.NextAID++
		return nil
	})
}

func (r *record) reset() {
	r.Serial = uuid.NewString()
	r.Keys = make(map[string][]byte)
	for prev := r.Pin; prev == r.Pin || hap.InvalidPins[r.Pin]; {
		r.Pin = randomCode("0123456789", 8)
	}
	r.SetupID = randomCode("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ", 4)
}

func (m *Manager) Reset(ctx context.Context) error {
	return m.update(ctx, func(r *record) error {
		if r.Serial == "" {
			return ErrConflict
		}
		r.reset()
		return nil
	})
}

func (m *Manager) Delete(ctx context.Context, id string) error {
	return m.update(ctx, func(r *record) error {
		i := slices.IndexFunc(r.Cameras, func(c camera) bool { return c.ID == id })
		if i < 0 {
			return ErrMissing
		}
		r.Cameras = slices.Delete(r.Cameras, i, i+1)
		return nil
	})
}

// Serialize edits with controller pairing writes. Retire the old store only
// after the database accepts the new configuration and before stopping HAP.
func (m *Manager) update(ctx context.Context, change func(*record) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ctx.Err() != nil {
		return os.ErrClosed
	}
	b := m.bridge
	st := b.store
	st.mu.Lock()
	r := st.record
	r.Cameras = slices.Clone(r.Cameras)
	if err := change(&r); err != nil {
		st.mu.Unlock()
		return err
	}
	if r.Enabled == st.record.Enabled && r.Serial == st.record.Serial && slices.Equal(r.Cameras, st.record.Cameras) && (!r.Enabled || b.running()) {
		st.mu.Unlock()
		return nil
	}
	if r.Serial == "" {
		r.reset()
	}
	var ln *net.TCPListener
	if r.Enabled && r.Port == 0 {
		var err error
		ln, err = net.ListenTCP("tcp", nil)
		if err != nil {
			st.mu.Unlock()
			return err
		}
		r.Port = ln.Addr().(*net.TCPAddr).Port
	}
	err := r.save(ctx, m.repo)
	st.retired = err == nil
	st.mu.Unlock()
	if err != nil {
		if ln != nil {
			ln.Close()
		}
		return err
	}
	if b.stop != nil {
		b.stop()
	}
	m.start(r, ln)
	return nil
}

func randomCode(alphabet string, size int) string {
	b := make([]byte, size)
	for i := range b {
		n, _ := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		b[i] = alphabet[n.Int64()]
	}
	return string(b)
}

func setupURI(pin, setupID string) string {
	code, _ := strconv.ParseUint(pin, 10, 32)
	payload := uint64(accessory.TypeBridge)<<31 | 2<<27 | code
	return "X-HM://" + fmt.Sprintf("%09s", strings.ToUpper(strconv.FormatUint(payload, 36))) + setupID
}

func (m *Manager) Setup() (Setup, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b := m.bridge
	b.store.mu.Lock()
	defer b.store.mu.Unlock()
	r := b.store.record
	if !b.running() || r.paired() {
		return Setup{}, ErrConflict
	}
	png, err := qrcode.Encode(setupURI(r.Pin, r.SetupID), qrcode.Medium, 256)
	if err != nil {
		return Setup{}, err
	}
	return Setup{Pin: r.Pin[:3] + "-" + r.Pin[3:5] + "-" + r.Pin[5:], QR: "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)}, nil
}
