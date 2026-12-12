// Package cameras defines binding and visibility transitions. The resource
// owner serializes each conditional write with its runtime reconciliation.
package cameras

import (
	"context"
	"errors"
	"fmt"
)

type State struct{ Archived bool }
type Port interface {
	StreamExists(context.Context, string) (bool, error)
	Camera(context.Context, string) (*State, error)
	CurrentStream(context.Context, string) (string, error)
	Owner(context.Context, string) (string, error)
	SetCameraStreamIfCurrent(context.Context, string, string, string) error
	Archive(context.Context, string) error
	ArchiveOffline(context.Context, string) error
	ReleaseOrphanBinding(context.Context, string, string) error
	Restore(context.Context, string) error
}
type Service struct{ Port Port }

var (
	ErrReserved    = errors.New("stream reserved by archived camera")
	ErrNoStream    = errors.New("stream not found")
	ErrNoCamera    = errors.New("camera not found")
	ErrNoOwner     = errors.New("stream binding not found")
	ErrNoArchive   = errors.New("archived camera not found")
	ErrReadStream  = errors.New("failed to get stream")
	ErrReadCamera  = errors.New("failed to get camera")
	ErrReadBinding = errors.New("failed to get camera binding")
	ErrReadOwner   = errors.New("failed to get stream binding")
)

func (s Service) state(ctx context.Context, id string) (*State, error) {
	cam, err := s.Port.Camera(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrReadCamera, err)
	}
	return cam, nil
}

func (s Service) snapshot(ctx context.Context, key string, byStream bool) (context.Context, string, error) {
	if p, ok := s.Port.(interface {
		BindingSnapshot(context.Context, string, bool) (context.Context, string, error)
	}); ok {
		return p.BindingSnapshot(ctx, key, byStream)
	}
	if byStream {
		id, e := s.Port.Owner(ctx, key)
		return ctx, id, e
	}
	stream, e := s.Port.CurrentStream(ctx, key)
	return ctx, stream, e
}

func (s Service) Bind(ctx context.Context, id, stream string) error {
	exists, err := s.Port.StreamExists(ctx, stream)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrReadStream, err)
	}
	if !exists {
		return ErrNoStream
	}
	cam, err := s.state(ctx, id)
	if err != nil {
		return err
	}
	if cam == nil || cam.Archived {
		return ErrNoCamera
	}
	ctx, old, err := s.snapshot(ctx, id, false)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrReadBinding, err)
	}
	return s.Port.SetCameraStreamIfCurrent(ctx, id, stream, old)
}

// Unbinding restores the default stream; it must not steal the default
// from another camera or overwrite a concurrent rebind.
func (s Service) Unbind(ctx context.Context, stream string) (string, error) {
	ctx, id, err := s.snapshot(ctx, stream, true)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrReadOwner, err)
	}
	if id == "" {
		return "", ErrNoOwner
	}
	return id, s.Port.SetCameraStreamIfCurrent(ctx, id, id, stream)
}

// Archive returns false for an idempotent repeat so it is not audited twice.
func (s Service) Archive(ctx context.Context, id string) (bool, error) {
	cam, err := s.state(ctx, id)
	if err != nil {
		return false, err
	}
	if cam == nil {
		return false, ErrNoCamera
	}
	if cam.Archived {
		return false, nil
	}
	err = s.Port.Archive(ctx, id)
	return err == nil, err
}
func (s Service) Restore(ctx context.Context, id string) error {
	cam, err := s.state(ctx, id)
	if err != nil {
		return err
	}
	if cam == nil || !cam.Archived {
		return ErrNoArchive
	}
	return s.Port.Restore(ctx, id)
}

// DeleteOffline archives only a camera still using its own default stream.
// An alias is unbound conditionally; its camera remains active.
func (s Service) DeleteOffline(ctx context.Context, stream string) (bool, error) {
	cam, err := s.state(ctx, stream)
	if err != nil {
		return false, err
	}
	if cam != nil && !cam.Archived {
		err = s.Port.ArchiveOffline(ctx, stream)
		return err == nil, err
	}
	ctx, id, err := s.snapshot(ctx, stream, true)
	if err != nil || id == "" {
		return false, err
	}
	owner, err := s.state(ctx, id)
	if err != nil {
		return false, err
	}
	switch {
	case owner == nil:
		err = s.Port.ReleaseOrphanBinding(ctx, stream, id)
	case owner.Archived:
		return false, ErrReserved
	default:
		err = s.Port.SetCameraStreamIfCurrent(ctx, id, id, stream)
	}
	return err == nil, err
}
