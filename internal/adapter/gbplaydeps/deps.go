// Package gbplaydeps adapts NVR persistence, SIP and media implementations
// to the GB28181 live-play use case.
package gbplaydeps

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/application/gbplay"
	"github.com/lalmax-pro/lalmax-nvr/internal/gb28181"
	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
)

// Repository is the existing persistence surface consumed by the translation.
type Repository interface {
	GetBindingByCameraID(context.Context, string) (*storage.StreamBinding, error)
	GetStreamBinding(context.Context, string) (*storage.StreamBinding, error)
	GetCamera(context.Context, string) (*storage.CameraRow, error)
	CheckCameraStreamBinding(context.Context, string, string) error
	SetCameraStreamIfUnbound(context.Context, string, string) error
	UpdateDefaultGB28181CameraName(context.Context, string, string, string) error
}

func Bindings(repo Repository) gbplay.Bindings {
	if repo == nil {
		return nil
	}
	return bindings{repo}
}

type bindings struct{ Repository }

func (b bindings) GetBindingByCameraID(ctx context.Context, id string) (*gbplay.Binding, error) {
	row, err := b.Repository.GetBindingByCameraID(ctx, id)
	return binding(row), err
}

func (b bindings) GetStreamBinding(ctx context.Context, id string) (*gbplay.Binding, error) {
	row, err := b.Repository.GetStreamBinding(ctx, id)
	return binding(row), err
}

func binding(row *storage.StreamBinding) *gbplay.Binding {
	if row == nil {
		return nil
	}
	return &gbplay.Binding{StreamID: row.StreamID, CameraID: row.CameraID}
}

func (b bindings) GetCamera(ctx context.Context, id string) (*gbplay.Camera, error) {
	row, err := b.Repository.GetCamera(ctx, id)
	if row == nil {
		return nil, err
	}
	return &gbplay.Camera{ID: row.ID, Protocol: row.Protocol, Archived: row.Archived}, err
}

func (b bindings) CheckCameraStreamBinding(ctx context.Context, cameraID, streamID string) error {
	return cameraError(b.Repository.CheckCameraStreamBinding(ctx, cameraID, streamID))
}

func (b bindings) SetCameraStreamIfUnbound(ctx context.Context, cameraID, streamID string) error {
	return cameraError(b.Repository.SetCameraStreamIfUnbound(ctx, cameraID, streamID))
}

type cameraSync struct{ gbplay.CameraSync }

func Cameras(inner gbplay.CameraSync) gbplay.CameraSync {
	if inner == nil {
		return nil
	}
	return cameraSync{inner}
}

func (c cameraSync) SyncGB28181Camera(ctx context.Context, cameraID, streamID string, archived bool) error {
	return cameraError(c.CameraSync.SyncGB28181Camera(ctx, cameraID, streamID, archived))
}

func (c cameraSync) CreateGB28181Camera(ctx context.Context, streamID, name, url string) error {
	return cameraError(c.CameraSync.CreateGB28181Camera(ctx, streamID, name, url))
}

type classified struct {
	error
	kind error
}

func (e classified) Is(target error) bool { return target == e.kind }
func (e classified) Unwrap() error        { return e.error }

func cameraError(err error) error {
	if errors.Is(err, storage.ErrCameraStreamBindingChanged) {
		return classified{err, gbplay.ErrBindingChanged}
	}
	return err
}

func sessionError(err error) error {
	if errors.Is(err, gb28181.ErrPlaySessionEnded) || errors.Is(err, gb28181.ErrPlayProvisioning) || errors.Is(err, gb28181.ErrPlayShared) {
		return classified{err, gbplay.ErrSessionConflict}
	}
	return err
}

type Signaling struct{ Server *gb28181.Server }

func (s Signaling) ChannelName(deviceID, channelID string) (string, bool) {
	store := s.Server.GetDeviceStore()
	if store == nil {
		return "", false
	}
	channel, ok := store.GetChannel(deviceID, channelID)
	if !ok || channel == nil {
		return "", false
	}
	return channel.Name, true
}

func (s Signaling) DeviceOnline(deviceID string) (bool, error) {
	store := s.Server.GetDeviceStore()
	if store == nil {
		return false, errors.New("GB28181 device store unavailable")
	}
	device, ok := store.Load(deviceID)
	return ok && device.Online(), nil
}

func (s Signaling) Start(target gbplay.Target, reuse bool) (gbplay.Dialog, error) {
	ssrc, prepare, err := s.Server.PlayOwned(&gb28181.PlayInput{
		DeviceID: target.DeviceID, ChannelID: target.ChannelID, InternalID: target.StreamID,
	}, reuse)
	if err != nil {
		return gbplay.Dialog{}, sessionError(err)
	}
	return gbplay.Dialog{
		SSRC: ssrc,
		Finalize: func(ctx context.Context, finish func(context.Context) error) error {
			return sessionError(prepare(ctx, finish))
		},
	}, nil
}

type Media struct{ Engine media.Engine }

func (m Media) CameraURL(ctx context.Context, streamID string) string {
	if m.Engine != nil {
		url, err := m.Engine.BuildPlayURL(ctx, media.PlayURLRequest{StreamID: streamID, AppName: "live", Protocol: "rtsp"})
		if err == nil && url != nil && url.URL != "" {
			return url.URL
		}
	}
	return fmt.Sprintf("rtsp://127.0.0.1:5544/live/%s", streamID)
}

func (m Media) Ready(ctx context.Context, streamID string) (bool, error) {
	if m.Engine == nil {
		return false, nil
	}
	info, err := m.Engine.GetStream(ctx, streamID)
	ready := err == nil && streamReady(info)
	if ready {
		slog.DebugContext(ctx, "GB28181 video active", "state", "media_active", "stream_id", streamID)
	}
	return ready, err
}

func streamReady(info *media.StreamInfo) bool {
	return info != nil && info.Active && info.Publisher != nil && gbplay.HasVideo(info.InFPS, info.LastFrameTime, time.Now())
}
