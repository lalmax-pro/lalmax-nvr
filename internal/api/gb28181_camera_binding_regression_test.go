package api

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/lalmax-pro/lalmax-nvr/internal/gb28181"
	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/stretchr/testify/require"
)

func TestGB28181PlayAfterPermanentCameraDelete(t *testing.T) {
	f := gb74NewFixture(t, gb74NewMediaEngine())
	const device = "32010000001327000714"
	f.seed(device, gb74Channel(device, "Permanent deletion"))
	h := f.handler()
	ctx := context.Background()
	id := gb28181.StreamID(device, device)
	body := fmt.Sprintf(`{"device_id":%q,"channel_id":%q}`, device, device)

	gb74Status(t, gb74Call(h.handleGB28181Play, http.MethodPost, "/play", body, nil), http.StatusOK)
	gb74Status(t, gb74Call(h.handleGB28181StopPlay, http.MethodPost, "/stop", body, nil), http.StatusOK)
	gb74Status(t, gb74Call(h.handlePermanentDeleteCamera, http.MethodDelete, "/permanent", "", map[string]string{"id": id}), http.StatusOK)

	row, err := f.db.GetCamera(ctx, id)
	require.NoError(t, err)
	require.Nil(t, row)
	binding, err := f.db.GetStreamBinding(ctx, id)
	require.NoError(t, err)
	require.Nil(t, binding)

	gb74Status(t, gb74Call(h.handleGB28181Play, http.MethodPost, "/play", body, nil), http.StatusOK)
	binding, err = f.db.GetStreamBinding(ctx, id)
	require.NoError(t, err)
	require.NotNil(t, binding)
	require.Equal(t, id, binding.CameraID)
	require.True(t, f.srv.IsStreamPlaying(id))
}

func TestGB28181PlayReclaimsLegacyCameraBinding(t *testing.T) {
	f := gb74NewFixture(t, gb74NewMediaEngine())
	const device = "32010000001327000715"
	f.seed(device, gb74Channel(device, "Legacy binding"))
	h := f.handler()
	ctx := context.Background()
	id := gb28181.StreamID(device, device)
	body := fmt.Sprintf(`{"device_id":%q,"channel_id":%q}`, device, device)

	require.NoError(t, f.db.UpsertCamera(ctx, id, "Legacy binding", "gb28181", "h264",
		"rtsp://127.0.0.1/live/legacy", "", "", true, "", "", ""))
	require.NoError(t, f.db.SetCameraStream(ctx, id, id))
	// Simulate an SQLite row left by versions that did not delete bindings.
	_, err := f.db.DB().ExecContext(ctx, "DELETE FROM cameras WHERE id = ?", id)
	require.NoError(t, err)
	binding, err := f.db.GetStreamBinding(ctx, id)
	require.NoError(t, err)
	require.NotNil(t, binding)
	require.Equal(t, id, binding.CameraID)

	gb74Status(t, gb74Call(h.handleGB28181Play, http.MethodPost, "/play", body, nil), http.StatusOK)
	camera, err := f.db.GetCamera(ctx, id)
	require.NoError(t, err)
	require.NotNil(t, camera)
	binding, err = f.db.GetStreamBinding(ctx, id)
	require.NoError(t, err)
	require.NotNil(t, binding)
	require.Equal(t, id, binding.CameraID)
	require.True(t, f.srv.IsStreamPlaying(id))
}

func TestGB28181PlayWithoutStreamIDIgnoresOrphanAlias(t *testing.T) {
	f := gb74NewFixture(t, gb74NewMediaEngine())
	const device = "32010000001327000722"
	const alias = "deleted-gb-camera"
	f.seed(device, gb74Channel(device, "Deleted GB28181 camera"))
	h := f.handler()
	ctx := context.Background()
	id := gb28181.StreamID(device, device)
	body := fmt.Sprintf(`{"device_id":%q,"channel_id":%q}`, device, device)

	require.NoError(t, f.db.UpsertCamera(ctx, id, "Deleted GB28181 camera", "gb28181", "h264",
		"rtsp://127.0.0.1/live/deleted", "", "", true, "", "", ""))
	require.NoError(t, f.db.SetCameraStream(ctx, id, alias))
	// Simulate a legacy camera deletion that left its alias in SQLite.
	_, err := f.db.DB().ExecContext(ctx, "DELETE FROM cameras WHERE id = ?", id)
	require.NoError(t, err)

	res := gb74Call(h.handleGB28181Play, http.MethodPost, "/play", body, nil)
	gb74Status(t, res, http.StatusOK)
	require.Equal(t, id, gb74JSON(t, res)["stream_id"])
	binding, err := f.db.GetStreamBinding(ctx, id)
	require.NoError(t, err)
	require.NotNil(t, binding)
	require.Equal(t, id, binding.CameraID)
	orphan, err := f.db.GetStreamBinding(ctx, alias)
	require.NoError(t, err)
	require.Nil(t, orphan)
	require.True(t, f.srv.IsStreamPlaying(id))
}

func TestGB28181EnsurePreservesAliasBinding(t *testing.T) {
	f := gb74NewFixture(t, gb74NewMediaEngine())
	const device = "32010000001327000716"
	const channel = "32010000001327000717"
	const alias = "bound-gb-camera"
	f.seed(device, gb74Channel(channel, "Bound GB28181 camera"))
	h := f.handler()
	ctx := context.Background()
	id := gb28181.StreamID(device, channel)
	body := fmt.Sprintf(`{"device_id":%q,"channel_id":%q}`, device, channel)

	gb74Status(t, gb74Call(h.handleGB28181Play, http.MethodPost, "/play", body, nil), http.StatusOK)
	f.engine.streamInfo = &media.StreamInfo{StreamID: alias}
	bind := fmt.Sprintf(`{"camera_id":%q}`, id)
	gb74Status(t, gb74Call(h.handleBindCamera, http.MethodPost, "/bind-camera", bind, map[string]string{"stream_id": alias}), http.StatusOK)

	ensure := fmt.Sprintf(`{"device_id":%q,"channel_id":%q,"stream_id":%q,"ensure":true}`, device, channel, alias)
	res := gb74Call(h.handleGB28181Play, http.MethodPost, "/play", ensure, nil)
	gb74Status(t, res, http.StatusOK)
	require.Equal(t, alias, gb74JSON(t, res)["stream_id"])

	binding, err := f.db.GetStreamBinding(ctx, alias)
	require.NoError(t, err)
	require.NotNil(t, binding)
	require.Equal(t, id, binding.CameraID)
	canonicalBinding, err := f.db.GetStreamBinding(ctx, id)
	require.NoError(t, err)
	require.Nil(t, canonicalBinding)
	camera, err := f.db.GetCamera(ctx, alias)
	require.NoError(t, err)
	require.Nil(t, camera)
	runtime := h.camMgr.GetCameraConfig(id)
	require.NotNil(t, runtime)
	require.Equal(t, alias, runtime.StreamID)
	require.True(t, f.srv.IsStreamPlaying(alias))
}

func TestGB28181PlayWithoutStreamIDPreservesAliasBinding(t *testing.T) {
	f := gb74NewFixture(t, gb74NewMediaEngine())
	const device = "32010000001327000720"
	const channel = "32010000001327000721"
	const alias = "device-page-gb-camera"
	f.seed(device, gb74Channel(channel, "GB28181 device page camera"))
	h := f.handler()
	ctx := context.Background()
	id := gb28181.StreamID(device, channel)
	body := fmt.Sprintf(`{"device_id":%q,"channel_id":%q}`, device, channel)

	initial := gb74Call(h.handleGB28181Play, http.MethodPost, "/play", body, nil)
	gb74Status(t, initial, http.StatusOK)
	require.Equal(t, id, gb74JSON(t, initial)["stream_id"])
	gb74Status(t, gb74Call(h.handleGB28181StopPlay, http.MethodPost, "/stop", body, nil), http.StatusOK)
	f.engine.streamInfo = &media.StreamInfo{StreamID: alias}
	bind := fmt.Sprintf(`{"camera_id":%q}`, id)
	gb74Status(t, gb74Call(h.handleBindCamera, http.MethodPost, "/bind-camera", bind, map[string]string{"stream_id": alias}), http.StatusOK)

	for _, action := range []string{"start", "restart"} {
		if action == "restart" {
			gb74Status(t, gb74Call(h.handleGB28181StopPlay, http.MethodPost, "/stop", body, nil), http.StatusOK)
		}
		res := gb74Call(h.handleGB28181Play, http.MethodPost, "/play", body, nil)
		gb74Status(t, res, http.StatusOK)
		require.Equal(t, alias, gb74JSON(t, res)["stream_id"], action)

		binding, err := f.db.GetStreamBinding(ctx, alias)
		require.NoError(t, err)
		require.NotNil(t, binding, action)
		require.Equal(t, id, binding.CameraID, action)
		canonicalBinding, err := f.db.GetStreamBinding(ctx, id)
		require.NoError(t, err)
		require.Nil(t, canonicalBinding, action)
		require.True(t, f.srv.IsStreamPlaying(alias), action)
	}
}

func TestGB28181PlayRejectsDefaultStreamReboundDuringInvite(t *testing.T) {
	f := gb74NewFixture(t, gb74NewMediaEngine())
	const device = "32010000001327000725"
	const channel = "32010000001327000726"
	const alias = "newly-bound-gb-camera"
	f.seed(device, gb74Channel(channel, "Rebound GB28181 camera"))
	ctx := context.Background()
	id := gb28181.StreamID(device, channel)
	require.NoError(t, f.db.UpsertCamera(ctx, id, "Rebound GB28181 camera", "gb28181", "h264",
		"rtsp://127.0.0.1/live/rebound", "", "", true, "", "", ""))
	require.NoError(t, f.db.SetCameraStream(ctx, id, id))

	h := f.handler()
	rebound := false
	h.db = &gb74PlayBindingHook{
		APIRepository: f.db,
		beforeLookup: func(ctx context.Context, streamID string) error {
			// Rebind after the default stream's dialog starts and before
			// Play finishes preparing its camera binding.
			if streamID == id && !rebound && f.srv.IsStreamPlaying(id) {
				rebound = true
				return f.db.SetCameraStream(ctx, id, alias)
			}
			return nil
		},
	}
	gb74WireLivePlayback(h, f.db)
	body := fmt.Sprintf(`{"device_id":%q,"channel_id":%q}`, device, channel)
	res := gb74Call(h.handleGB28181Play, http.MethodPost, "/play", body, nil)
	require.True(t, rebound, "the binding change must occur during play")
	gb74Status(t, res, http.StatusConflict)

	binding, err := f.db.GetStreamBinding(ctx, alias)
	require.NoError(t, err)
	require.NotNil(t, binding)
	require.Equal(t, id, binding.CameraID)
	defaultBinding, err := f.db.GetStreamBinding(ctx, id)
	require.NoError(t, err)
	require.Nil(t, defaultBinding)
	require.False(t, f.srv.IsStreamPlaying(id))
	f.engine.mu.Lock()
	rtpStarts, rtpStops := f.engine.rtpCalls, f.engine.rtpStopCalls
	f.engine.mu.Unlock()
	require.Equal(t, 1, rtpStarts)
	require.Equal(t, 1, rtpStops)
}

type playRebindAfterBindingCheck struct {
	storage.APIRepository
	afterCheck func()
}

func (r *playRebindAfterBindingCheck) UpdateDefaultGB28181CameraName(ctx context.Context, id, channelID, name string) error {
	r.afterCheck()
	return r.APIRepository.UpdateDefaultGB28181CameraName(ctx, id, channelID, name)
}

func TestGB28181PlayRejectsRebindAfterBindingCheck(t *testing.T) {
	f := gb74NewFixture(t, gb74NewMediaEngine())
	const device = "32010000001327000727"
	const channel = "32010000001327000728"
	const alias = "gb-camera-rebound-after-check"
	f.seed(device, gb74Channel(channel, "Late rebind"))
	h := f.handler()
	ctx := context.Background()
	id := gb28181.StreamID(device, channel)
	body := fmt.Sprintf(`{"device_id":%q,"channel_id":%q}`, device, channel)

	gb74Status(t, gb74Call(h.handleGB28181Play, http.MethodPost, "/play", body, nil), http.StatusOK)
	gb74Status(t, gb74Call(h.handleGB28181StopPlay, http.MethodPost, "/stop", body, nil), http.StatusOK)
	f.engine.mu.Lock()
	startsBefore, stopsBefore := f.engine.rtpCalls, f.engine.rtpStopCalls
	f.engine.mu.Unlock()
	f.engine.streamInfo = &media.StreamInfo{StreamID: alias}
	rebound := false
	h.db = &playRebindAfterBindingCheck{
		APIRepository: f.db,
		afterCheck: func() {
			// Play has already accepted the default binding. Commit the new
			// alias through the same handler that also updates runtime config.
			require.True(t, f.srv.IsStreamPlaying(id))
			bind := fmt.Sprintf(`{"camera_id":%q}`, id)
			gb74Status(t, gb74Call(h.handleBindCamera, http.MethodPost, "/api/streams/"+alias+"/bind-camera", bind, map[string]string{"stream_id": alias}), http.StatusOK)
			rebound = true
		},
	}
	gb74WireLivePlayback(h, f.db)
	res := gb74Call(h.handleGB28181Play, http.MethodPost, "/play", body, nil)
	h.db = f.db
	gb74WireLivePlayback(h, f.db)
	require.True(t, rebound)

	binding, err := f.db.GetStreamBinding(ctx, alias)
	require.NoError(t, err)
	require.NotNil(t, binding)
	require.Equal(t, id, binding.CameraID)
	defaultBinding, err := f.db.GetStreamBinding(ctx, id)
	require.NoError(t, err)
	require.Nil(t, defaultBinding)
	runtime := h.camMgr.GetCameraConfig(id)
	require.NotNil(t, runtime)
	require.Equal(t, alias, runtime.StreamID)
	require.Equal(t, http.StatusConflict, res.Code, "body=%s, default stream playing=%t", res.Body.String(), f.srv.IsStreamPlaying(id))
	require.False(t, f.srv.IsStreamPlaying(id))
	f.engine.mu.Lock()
	rtpStarts, rtpStops := f.engine.rtpCalls, f.engine.rtpStopCalls
	f.engine.mu.Unlock()
	require.Equal(t, startsBefore+1, rtpStarts)
	require.Equal(t, stopsBefore+1, rtpStops)

	retry := gb74Call(h.handleGB28181Play, http.MethodPost, "/play", body, nil)
	gb74Status(t, retry, http.StatusOK)
	require.Equal(t, alias, gb74JSON(t, retry)["stream_id"])
	require.True(t, f.srv.IsStreamPlaying(alias))
}

func TestGB28181PlayRejectsBindingOwnedByAnotherCamera(t *testing.T) {
	f := gb74NewFixture(t, gb74NewMediaEngine())
	const device = "32010000001327000718"
	const otherDevice = "32010000001327000719"
	f.seed(device, gb74Channel(device, "New GB28181 camera"))
	h := f.handler()
	ctx := context.Background()
	id := gb28181.StreamID(device, device)
	owner := gb28181.StreamID(otherDevice, otherDevice)
	body := fmt.Sprintf(`{"device_id":%q,"channel_id":%q}`, device, device)
	require.NoError(t, f.db.UpsertCamera(ctx, owner, "Other GB28181 camera", "gb28181", "h264",
		"rtsp://127.0.0.1/live/owner", "", "", true, "", "", ""))
	require.NoError(t, f.db.SetCameraStream(ctx, owner, id))

	gb74Status(t, gb74Call(h.handleGB28181Play, http.MethodPost, "/play", body, nil), http.StatusConflict)
	f.engine.mu.Lock()
	rtpCalls := f.engine.rtpCalls
	f.engine.mu.Unlock()
	require.Zero(t, rtpCalls)

	binding, err := f.db.GetStreamBinding(ctx, id)
	require.NoError(t, err)
	require.NotNil(t, binding)
	require.Equal(t, owner, binding.CameraID)
	camera, err := f.db.GetCamera(ctx, id)
	require.NoError(t, err)
	require.Nil(t, camera)
}
