// Package gbplay coordinates NVR live playback through application ports.
// SIP dialog ownership and cleanup stay in the protocol implementation.
package gbplay

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

type Binding struct {
	StreamID, CameraID string
}

type Camera struct {
	ID, Protocol string
	Archived     bool
}

type Bindings interface {
	GetBindingByCameraID(context.Context, string) (*Binding, error)
	GetStreamBinding(context.Context, string) (*Binding, error)
	GetCamera(context.Context, string) (*Camera, error)
	CheckCameraStreamBinding(context.Context, string, string) error
	SetCameraStreamIfUnbound(context.Context, string, string) error
	UpdateDefaultGB28181CameraName(context.Context, string, string, string) error
}

type CameraSync interface {
	SyncGB28181Camera(context.Context, string, string, bool) error
	CreateGB28181Camera(context.Context, string, string, string) error
}

// Dialog runs finalize for the exact dialog selected by Start. A failed finalize
// may roll back a dialog created by this request, never a reused one.
type Dialog struct {
	SSRC     string
	Finalize func(context.Context, func(context.Context) error) error
}

type Signaling interface {
	ChannelName(deviceID, channelID string) (string, bool)
	DeviceOnline(deviceID string) (bool, error)
	Start(Target, bool) (Dialog, error)
}

type Media interface {
	CameraURL(context.Context, string) string
	Ready(context.Context, string) (bool, error)
}

type Service struct {
	Bindings Bindings
	Cameras  CameraSync
	SIP      Signaling
	Media    Media
}

func (s Service) Available() bool { return s.SIP != nil }

func (s Service) MediaReady(ctx context.Context, streamID string) (bool, error) {
	if s.Media == nil {
		return false, nil
	}
	return s.Media.Ready(ctx, streamID)
}

func HasVideo(fps float64, lastFrame, now time.Time) bool {
	if fps > 0 {
		return true
	}
	if lastFrame.IsZero() {
		return false
	}
	age := now.Sub(lastFrame)
	return age >= 0 && age <= 15*time.Second
}

type Target struct {
	DeviceID, ChannelID, StreamID string
}

func (t Target) channelKey() string { return t.DeviceID + ":" + t.ChannelID }

type Result struct {
	StreamID, SSRC string
}

var (
	ErrUnavailable      = errors.New("GB28181 server not available")
	ErrChannelNotFound  = errors.New("GB28181 channel not found")
	ErrCamerasMissing   = errors.New("camera manager unavailable")
	ErrBindingsMissing  = errors.New("database unavailable")
	ErrBindingChanged   = errors.New("camera stream binding changed")
	ErrSessionConflict  = errors.New("GB28181 session conflict")
	ErrBindingConflict  = errors.New("stream already bound to another camera")
	ErrInvite           = errors.New("GB28181 INVITE failed")
	errCameraIDProtocol = errors.New("camera ID belongs to a different protocol")
)

type inviteError struct{ error }

func (e inviteError) Unwrap() error        { return e.error }
func (e inviteError) Is(target error) bool { return target == ErrInvite }

func (s Service) Manual(ctx context.Context, target Target, reuse bool) (Result, error) {
	if !s.Available() {
		return Result{}, ErrUnavailable
	}
	if _, found := s.SIP.ChannelName(target.DeviceID, target.ChannelID); !found {
		return Result{}, ErrChannelNotFound
	}
	if s.Cameras == nil {
		return Result{}, ErrCamerasMissing
	}
	if s.Bindings == nil {
		return Result{}, ErrBindingsMissing
	}
	requested := target.StreamID
	var err error
	target.StreamID, err = s.resolveStreamID(ctx, target.channelKey(), requested)
	if err != nil {
		return Result{}, err
	}
	if _, _, err := s.cameraForStream(ctx, target.channelKey(), target.StreamID); err != nil {
		return Result{StreamID: target.StreamID}, err
	}
	requireChannelBinding := requested == "" && target.StreamID != target.channelKey()
	return s.play(ctx, target, reuse, func(ctx context.Context) error {
		return s.syncCamera(ctx, target, requireChannelBinding)
	})
}

// Candidate resolves only the exact media URL requested. An obsolete default
// name must not wake a second stream (or start the alias at an unrelated URL).
// An alias must map back to a known-format GB camera via a consistent binding.
func (s Service) Candidate(ctx context.Context, streamID string) (Target, error) {
	if streamID == "" || s.Bindings == nil {
		return Target{}, nil
	}
	cameraID := streamID
	if _, _, ok := ParseChannelID(cameraID); !ok {
		binding, err := s.Bindings.GetStreamBinding(ctx, streamID)
		if err != nil {
			return Target{}, err
		}
		if binding == nil {
			return Target{}, nil
		}
		cameraID = binding.CameraID
	}

	deviceID, channelID, ok := ParseChannelID(cameraID)
	if !ok {
		return Target{}, nil
	}
	selected, err := s.resolveStreamID(ctx, cameraID, "")
	if err != nil || selected != streamID {
		return Target{}, err
	}
	if cameraID != streamID {
		if err := s.Bindings.CheckCameraStreamBinding(ctx, cameraID, streamID); err != nil {
			if errors.Is(err, ErrBindingChanged) {
				return Target{}, nil
			}
			return Target{}, err
		}
	}
	if _, _, err := s.cameraForStream(ctx, cameraID, streamID); err != nil {
		if errors.Is(err, ErrBindingConflict) || errors.Is(err, errCameraIDProtocol) {
			return Target{}, nil
		}
		return Target{}, err
	}
	return Target{DeviceID: deviceID, ChannelID: channelID, StreamID: streamID}, nil
}

// ParseChannelID recognizes the default stream ID of a GB28181 channel.
func ParseChannelID(key string) (deviceID, channelID string, ok bool) {
	dev, ch, ok := strings.Cut(key, ":")
	if !ok || !validSIPID(dev) || !validSIPID(ch) {
		return "", "", false
	}
	return dev, ch, true
}

func validSIPID(id string) bool {
	if len(id) != 20 {
		return false
	}
	for i := range len(id) {
		if id[i] < '0' || id[i] > '9' {
			return false
		}
	}
	return true
}

func (s Service) CheckOnline(target Target) error {
	if s.SIP == nil {
		return errors.New("GB28181 server disabled")
	}
	online, err := s.SIP.DeviceOnline(target.DeviceID)
	if err != nil {
		return err
	}
	if !online {
		return fmt.Errorf("GB28181 device %s not online", target.DeviceID)
	}
	if _, ok := s.SIP.ChannelName(target.DeviceID, target.ChannelID); !ok {
		return fmt.Errorf("unknown GB28181 channel %s", target.channelKey())
	}
	return nil
}

// OnDemand never provisions, unarchives or changes a camera. Revalidation
// under the SIP generation guard rolls back only a dialog this call created.
func (s Service) OnDemand(ctx context.Context, target Target) error {
	if err := s.CheckOnline(target); err != nil {
		return err
	}
	validate := func(ctx context.Context) error {
		current, err := s.Candidate(ctx, target.StreamID)
		if err != nil {
			return err
		}
		if current != target {
			return ErrBindingChanged
		}
		return ctx.Err()
	}
	if err := validate(ctx); err != nil {
		return err
	}
	_, err := s.play(ctx, target, true, validate)
	return err
}

func (s Service) play(ctx context.Context, target Target, reuse bool, validate func(context.Context) error) (Result, error) {
	result := Result{StreamID: target.StreamID}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	dialog, err := s.SIP.Start(target, reuse)
	if err != nil {
		return result, inviteError{err}
	}
	if err := dialog.Finalize(ctx, validate); err != nil {
		return result, err
	}
	result.SSRC = dialog.SSRC
	return result, nil
}

func (s Service) resolveStreamID(ctx context.Context, channelCameraID, requestedStreamID string) (string, error) {
	if requestedStreamID != "" {
		return requestedStreamID, nil
	}
	binding, err := s.Bindings.GetBindingByCameraID(ctx, channelCameraID)
	if err != nil {
		return "", err
	}
	if binding == nil || binding.StreamID == "" || binding.StreamID == channelCameraID {
		return channelCameraID, nil
	}
	// Older databases may still have bindings for permanently deleted cameras.
	camera, err := s.Bindings.GetCamera(ctx, channelCameraID)
	if err != nil {
		return "", err
	}
	if camera != nil && camera.Protocol == "gb28181" {
		return binding.StreamID, nil
	}
	return channelCameraID, nil
}

func (s Service) cameraForStream(ctx context.Context, channelCameraID, streamID string) (*Camera, bool, error) {
	binding, err := s.Bindings.GetStreamBinding(ctx, streamID)
	if err != nil {
		return nil, false, err
	}
	if binding != nil {
		camera, err := s.Bindings.GetCamera(ctx, binding.CameraID)
		if err != nil {
			return nil, false, err
		}
		if camera != nil {
			if camera.Protocol != "gb28181" || (camera.ID != channelCameraID && camera.ID != streamID) {
				return nil, false, ErrBindingConflict
			}
			return camera, true, nil
		}
	}

	camera, err := s.Bindings.GetCamera(ctx, streamID)
	if err != nil {
		return nil, false, err
	}
	if camera != nil && camera.Protocol != "gb28181" {
		return nil, false, errCameraIDProtocol
	}
	return camera, false, nil
}

func (s Service) syncCamera(ctx context.Context, target Target, requireChannelBinding bool) error {
	channelID, streamID := target.ChannelID, target.StreamID
	channelCameraID := target.channelKey()
	existing, bound, err := s.cameraForStream(ctx, channelCameraID, streamID)
	if err != nil {
		return err
	}
	if requireChannelBinding && (!bound || existing.ID != channelCameraID) {
		return ErrBindingChanged
	}

	// Resolve channel name using both device ID and channel ID.
	// Channel IDs are not necessarily unique across different devices.
	defaultName := fmt.Sprintf("GB28181 %s", channelID)
	cameraName := defaultName

	if name, ok := s.SIP.ChannelName(target.DeviceID, channelID); ok {
		if name = strings.TrimSpace(name); name != "" {
			cameraName = name
		}
	}

	if existing != nil {
		if cameraName != defaultName {
			if err := s.Bindings.UpdateDefaultGB28181CameraName(ctx, existing.ID, channelID, cameraName); err != nil {
				return err
			}
		}
		if !bound {
			if err := s.Bindings.SetCameraStreamIfUnbound(ctx, existing.ID, streamID); err != nil {
				return err
			}
		}
		return s.Cameras.SyncGB28181Camera(ctx, existing.ID, streamID, existing.Archived)
	}

	cameraURL := ""
	if s.Media != nil {
		cameraURL = s.Media.CameraURL(ctx, streamID)
	}
	return s.Cameras.CreateGB28181Camera(ctx, streamID, cameraName, cameraURL)
}

// RecoveryAllowed checks a previously provisioned request, never a new
// candidate. Manual play can provision a camera named after the stream.
func (s Service) RecoveryAllowed(ctx context.Context, t Target) (bool, error) {
	if s.Bindings == nil {
		return false, ErrBindingsMissing
	}
	cam, bound, err := s.cameraForStream(ctx, t.channelKey(), t.StreamID)
	if errors.Is(err, ErrBindingConflict) || errors.Is(err, errCameraIDProtocol) {
		return false, nil
	}
	if err != nil || !bound || cam.Archived {
		return false, err
	}
	err = s.Bindings.CheckCameraStreamBinding(ctx, cam.ID, t.StreamID)
	if errors.Is(err, ErrBindingChanged) {
		return false, nil
	}
	return err == nil, err
}

// EnsureRecording borrows a live dialog without provisioning a camera or
// depending on a viewer. Recheck demand under the dialog generation guard:
// a pause, archive or rebind can race with the INVITE response.
func (s Service) EnsureRecording(ctx context.Context, t Target, wanted func() bool) error {
	if !wanted() || ctx.Err() != nil {
		return ctx.Err()
	}
	if err := s.CheckOnline(t); err != nil {
		return err
	}
	ready, err := s.MediaReady(ctx, t.StreamID)
	if err != nil || ready {
		return err
	}
	validate := func(ctx context.Context) error {
		ok, err := s.RecoveryAllowed(ctx, t)
		if err != nil {
			return err
		}
		if !ok || !wanted() {
			return ErrBindingChanged
		}
		return ctx.Err()
	}
	if err := validate(ctx); err != nil {
		return err
	}
	_, err = s.play(ctx, t, true, validate)
	return err
}
