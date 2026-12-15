// Package cameradeps translates NVR resources to camera command ports.
package cameradeps

import (
	"context"

	"github.com/lalmax-pro/lalmax-nvr/internal/application/cameras"
	"github.com/lalmax-pro/lalmax-nvr/internal/camera"
	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
)

type Port struct {
	DB      storage.APIRepository
	Manager *camera.CameraManager
	Engine  media.Engine
}

func (p Port) StreamExists(ctx context.Context, id string) (bool, error) {
	info, err := p.Engine.GetStream(ctx, id)
	return info != nil, err
}
func (p Port) Camera(ctx context.Context, id string) (*cameras.State, error) {
	row, err := p.DB.GetCamera(ctx, id)
	if row == nil || err != nil {
		return nil, err
	}
	return &cameras.State{Archived: row.Archived}, nil
}
func (p Port) CurrentStream(ctx context.Context, id string) (string, error) {
	b, err := p.DB.GetBindingByCameraID(ctx, id)
	if b == nil || err != nil {
		return "", err
	}
	return b.StreamID, nil
}
func (p Port) Owner(ctx context.Context, id string) (string, error) {
	b, err := p.DB.GetStreamBinding(ctx, id)
	if b == nil || err != nil {
		return "", err
	}
	return b.CameraID, nil
}
func (p Port) SetCameraStreamIfCurrent(ctx context.Context, id, stream, old string) error {
	if p.Manager != nil {
		return p.Manager.SetCameraStreamIfCurrent(ctx, id, stream, old)
	}
	return p.DB.SetCameraStreamIfCurrent(ctx, id, stream, old)
}
func (p Port) Archive(ctx context.Context, id string) error {
	// Never retry a managed failure with a second independent DB write.
	if p.Manager != nil && p.Manager.GetCameraConfig(id) != nil {
		return p.Manager.ArchiveCamera(ctx, id)
	}
	if p.DB == nil {
		return nil
	}
	_, err := p.DB.ArchiveCameraRuntime(ctx, id)
	return err
}
func (p Port) Restore(ctx context.Context, id string) error {
	return p.Manager.RestoreArchivedCameraID(ctx, id)
}

func (p Port) ArchiveOffline(ctx context.Context, id string) error {
	if p.Manager != nil && p.Manager.GetCameraConfig(id) != nil {
		return p.Manager.ArchiveOfflineCamera(ctx, id)
	}
	_, err := p.DB.ArchiveOfflineCamera(ctx, id)
	return err
}

func (p Port) ReleaseOrphanBinding(ctx context.Context, stream, id string) error {
	return p.DB.ReleaseOrphanBinding(ctx, stream, id)
}

func (p Port) BindingSnapshot(ctx context.Context, key string, byStream bool) (context.Context, string, error) {
	var b *storage.StreamBinding
	var err error
	if byStream {
		b, err = p.DB.GetStreamBinding(ctx, key)
	} else {
		b, err = p.DB.GetBindingByCameraID(ctx, key)
	}
	if err != nil || b == nil {
		return ctx, "", err
	}
	value := b.StreamID
	if byStream {
		value = b.CameraID
	}
	return storage.WithBindingRevision(ctx, b.Revision), value, nil
}
