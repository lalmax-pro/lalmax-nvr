package camera

import (
	"context"
	"errors"
	"strconv"
	"testing"

	"github.com/lalmax-pro/lalmax-nvr/internal/config"
	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/recorder"
	"github.com/stretchr/testify/require"
)

type retryEngine struct {
	inheritedRelay
	listErr error
}

func (e *retryEngine) ListStreams(context.Context) ([]media.StreamInfo, error) {
	return nil, e.listErr
}

func (e *retryEngine) StartPull(ctx context.Context, req media.StartPullRequest) (*media.StreamSession, error) {
	s, err := e.stubMediaEngine.StartPull(ctx, req)
	if err == nil {
		s.SessionID = strconv.Itoa(len(e.startPulls))
	}
	return s, err
}

func TestRTSPRetryOwnedPull(t *testing.T) {
	ctx := t.Context()
	cam := config.CameraConfig{ID: "cam", Protocol: "rtsp", URL: "rtsp://camera/main", Encoding: "h264", StreamID: "local", Enabled: true, PullRetryNum: -1}
	cm := cam2NewManager(&config.Config{Cameras: []config.CameraConfig{cam}})
	e := &retryEngine{}
	cm.SetMediaEngine(e)
	cm.reconcileRTSPPulls(ctx)
	require.Empty(t, e.startPulls, "no ownership")
	require.NoError(t, cm.startMediaPullLocked(ctx, cam))
	require.Equal(t, 0, e.startPulls[0].PullRetryNum)
	e.listErr = errors.New("unavailable")
	cm.reconcileRTSPPulls(ctx)
	e.listErr = nil
	e.activeStreams = map[string]bool{"local": true}
	cm.reconcileRTSPPulls(ctx)
	e.activeStreams = nil
	stale := cam
	stale.BindingRevision = "old"
	cm.retryRTSPHeld(ctx, stale, "local")
	require.Len(t, e.startPulls, 1)
	cm.reconcileRTSPPulls(ctx)
	require.Len(t, e.startPulls, 2)
	require.NoError(t, cm.StopCamera(ctx, cam.ID))
	require.Equal(t, []string{"local:2"}, e.stopPulls)
	cm.reconcileRTSPPulls(ctx)
	require.Len(t, e.startPulls, 2, "operator stop must persist")
}

func TestHealthStatusesDistinguishRetryFromStop(t *testing.T) {
	cam := config.CameraConfig{ID: "cam", Enabled: true, Protocol: "rtsp", Encoding: "h264", StreamID: "bound", PullRetryNum: -1}
	cm := cam2NewManager(&config.Config{Cameras: []config.CameraConfig{cam}})
	cm.SetGroupWriter(recorder.NewGroupWriter(nil, nil, nil, nil, 0))
	cm.pullSessions.Store([2]string{cam.ID, "old"}, "stale")
	require.Equal(t, model.StatusStopped, cm.HealthStatuses()[cam.ID])
	key := [2]string{cam.ID, cam.StreamID}
	cm.pullSessions.Store(key, "active")
	require.Equal(t, model.StatusReconnecting, cm.HealthStatuses()[cam.ID])
	require.NotContains(t, cm.Status(), cam.ID)
	cm.pullSessions.Delete(key)
	require.Equal(t, model.StatusStopped, cm.HealthStatuses()[cam.ID])
}
