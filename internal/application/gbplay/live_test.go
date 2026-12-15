package gbplay

import (
	"context"
	"errors"
	"testing"
)

const (
	device  = "32010000001327000001"
	channel = "34020000001320000001"
	key     = device + ":" + channel
)

type aliasBindings struct {
	Bindings // unexpected calls (including writes) fail the test
	alias    string
}

func (b *aliasBindings) GetBindingByCameraID(context.Context, string) (*Binding, error) {
	return &Binding{CameraID: key, StreamID: b.alias}, nil
}

func (b *aliasBindings) GetStreamBinding(_ context.Context, stream string) (*Binding, error) {
	if stream != b.alias {
		return nil, nil
	}
	return &Binding{CameraID: key, StreamID: b.alias}, nil
}

func (*aliasBindings) GetCamera(_ context.Context, id string) (*Camera, error) {
	if id == key {
		return &Camera{ID: key, Protocol: "gb28181", Archived: true}, nil
	}
	return nil, nil
}

func (b *aliasBindings) CheckCameraStreamBinding(_ context.Context, cameraID, streamID string) error {
	if cameraID != key || streamID != b.alias {
		return ErrBindingChanged
	}
	return nil
}

type fakeSignaling struct {
	start func(Target, bool) (Dialog, error)
}

func (fakeSignaling) DeviceOnline(id string) (bool, error) { return id == device, nil }

func (fakeSignaling) ChannelName(id, ch string) (string, bool) {
	return "camera", id == device && ch == channel
}

func (s fakeSignaling) Start(target Target, reuse bool) (Dialog, error) {
	return s.start(target, reuse)
}

func TestOnDemandRevalidatesWithoutWritingCamera(t *testing.T) {
	ctx := context.Background()
	for _, rebind := range []bool{false, true} {
		name := "reuse_bound_alias"
		if rebind {
			name = "binding_changes_during_invite"
		}
		t.Run(name, func(t *testing.T) {
			b := &aliasBindings{alias: "old-alias"}
			expected := Target{DeviceID: device, ChannelID: channel, StreamID: b.alias}
			finalized := false
			s := Service{
				Bindings: b,
				SIP: fakeSignaling{start: func(got Target, reuse bool) (Dialog, error) {
					if got != expected || !reuse {
						t.Fatalf("started %+v with reuse=%t, want %+v with reuse", got, reuse, expected)
					}
					if rebind {
						b.alias = "new-alias"
					}
					return Dialog{Finalize: func(ctx context.Context, finish func(context.Context) error) error {
						finalized = true
						return finish(ctx)
					}}, nil
				}},
			}
			for _, id := range []string{key, "ordinary-rtmp"} {
				if target, err := s.Candidate(ctx, id); target != (Target{}) || err != nil {
					t.Fatalf("non-matching stream %q resolved to %+v, %v", id, target, err)
				}
			}
			target, err := s.Candidate(ctx, b.alias)
			if target != expected || err != nil {
				t.Fatalf("alias resolved to %+v, %v; want %+v", target, err, expected)
			}
			err = s.OnDemand(ctx, target)
			if !finalized || (rebind && !errors.Is(err, ErrBindingChanged)) || (!rebind && err != nil) {
				t.Fatalf("finalized=%t, err=%v, rebind=%t", finalized, err, rebind)
			}
		})
	}
}

type recoveryBindings struct {
	*aliasBindings
	archived bool
}

func (b recoveryBindings) GetCamera(_ context.Context, id string) (*Camera, error) {
	if id != key {
		return nil, nil
	}
	return &Camera{ID: key, Protocol: "gb28181", Archived: b.archived}, nil
}

func TestRecoveryRequiresLatestActiveBinding(t *testing.T) {
	b := &recoveryBindings{aliasBindings: &aliasBindings{alias: "alpha"}}
	s := Service{Bindings: b}
	check := func(stream string, want bool) {
		t.Helper()
		ok, err := s.RecoveryAllowed(context.Background(), Target{DeviceID: device, ChannelID: channel, StreamID: stream})
		if err != nil || ok != want {
			t.Fatalf("%s: allowed=%t err=%v", stream, ok, err)
		}
	}
	check("alpha", true)
	b.alias = "beta"
	b.alias = "gamma"
	check("alpha", false)
	check("beta", false)
	check("gamma", true)
	b.archived = true
	check("gamma", false)
}

type recordingMedia struct {
	Media
	ready bool
}

func (m *recordingMedia) Ready(context.Context, string) (bool, error) { return m.ready, nil }

func TestEnsureRecordingWithoutViewer(t *testing.T) {
	ctx := context.Background()
	b := &recoveryBindings{aliasBindings: &aliasBindings{alias: "alpha"}}
	m := &recordingMedia{}
	target := Target{DeviceID: device, ChannelID: channel, StreamID: "alpha"}
	count := 0
	wanted := true
	var during func()
	s := Service{Bindings: b, Media: m, SIP: fakeSignaling{start: func(got Target, reuse bool) (Dialog, error) {
		if !reuse || got != target {
			t.Fatalf("unexpected invite %+v reuse=%v", got, reuse)
		}
		count++
		if during != nil {
			during()
		}
		return Dialog{Finalize: func(ctx context.Context, v func(context.Context) error) error { return v(ctx) }}, nil
	}}}
	run := func(want int, expected error) {
		t.Helper()
		err := s.EnsureRecording(ctx, target, func() bool { return wanted })
		if !errors.Is(err, expected) || count != want {
			t.Fatalf("started %d, err %v", count, err)
		}
	}
	run(1, nil)
	m.ready = true
	run(1, nil)
	m.ready = false
	wanted = false
	run(1, nil)
	wanted = true
	b.archived = true
	run(1, ErrBindingChanged)
	b.archived = false
	during = func() { wanted = false }
	run(2, ErrBindingChanged)
	wanted = true
	during = func() { b.alias = "beta" }
	run(3, ErrBindingChanged)
	run(3, ErrBindingChanged)
}

func TestIssue259ChannelAlias(t *testing.T) {
	b := &aliasBindings{alias: device + ":34020000001320000002"}
	s := Service{Bindings: b}
	got, err := s.Candidate(t.Context(), b.alias)
	if err != nil || got != (Target{DeviceID: device, ChannelID: channel, StreamID: b.alias}) {
		t.Fatalf("candidate=%+v err=%v", got, err)
	}
}
