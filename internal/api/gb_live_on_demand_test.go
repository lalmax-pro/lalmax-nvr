package api

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/lalmax-pro/lalmax-nvr/internal/adapter/gbplaydeps"
	"github.com/lalmax-pro/lalmax-nvr/internal/application/gbplay"
	"github.com/lalmax-pro/lalmax-nvr/internal/gb28181"
	"github.com/stretchr/testify/require"
)

func TestGBOnDemandUsesBoundAliasAndSharesManualSession(t *testing.T) {
	f := gb74NewFixture(t, nil)
	h := f.handler()
	ctx := context.Background()
	const device = "32010000001327000880"
	const channel = "32010000001327000881"
	const alias = "gb-live-shared-alias"
	id := gb28181.StreamID(device, channel)
	f.seed(device, gb74Channel(channel, "channel label"))
	require.NoError(t, f.db.UpsertCamera(ctx, id, "operator label", "gb28181", "h264", "rtsp://127.0.0.1/live/test", "", "", true, "", "", ""))
	require.NoError(t, f.db.SetCameraStream(ctx, id, alias))

	s := h.gbLivePlayback.(gbplay.Service)
	for _, key := range []string{id, "ordinary-push-stream"} {
		target, err := s.Candidate(ctx, key)
		require.NoError(t, err)
		require.Empty(t, target)
	}
	target, err := s.Candidate(ctx, alias)
	require.NoError(t, err)
	require.Equal(t, gbplay.Target{DeviceID: device, ChannelID: channel, StreamID: alias}, target)
	require.NoError(t, s.OnDemand(ctx, target))
	require.True(t, f.srv.IsStreamPlaying(alias))

	// Separate entry points and concurrent viewers must reuse the same dialog.
	var wg sync.WaitGroup
	failures := make(chan error, 5)
	for range cap(failures) {
		wg.Go(func() {
			failures <- s.OnDemand(ctx, target)
		})
	}
	wg.Wait()
	close(failures)
	for err := range failures {
		require.NoError(t, err)
	}
	body := fmt.Sprintf(`{"device_id":%q,"channel_id":%q,"ensure":true}`, device, channel)
	gb74Status(t, gb74Call(h.handleGB28181Play, http.MethodPost, "/play", body, nil), http.StatusOK)
	require.Equal(t, 1, f.engine.rtpCalls)
	require.Zero(t, f.engine.rtpStopCalls)
	require.NoError(t, f.db.CheckCameraStreamBinding(ctx, id, alias))
	row, err := f.db.GetCamera(ctx, alias)
	require.NoError(t, err)
	require.Nil(t, row)
}

type gbOnDemandRebinder struct {
	gbplay.Bindings
	beforeLookup func(context.Context)
}

func (r gbOnDemandRebinder) GetBindingByCameraID(ctx context.Context, id string) (*gbplay.Binding, error) {
	r.beforeLookup(ctx)
	return r.Bindings.GetBindingByCameraID(ctx, id)
}

func TestGBOnDemandRebindDuringInviteOnlyRollsBackNewDialog(t *testing.T) {
	for i, initial := range []string{"", "old-gb-alias"} {
		t.Run(fmt.Sprintf("initial=%s", initial), func(t *testing.T) {
			f := gb74NewFixture(t, nil)
			ctx := context.Background()
			device := fmt.Sprintf("3201000000132700089%d", i)
			const channel = "32010000001327000892"
			const replacement = "new-gb-alias"
			id := gb28181.StreamID(device, channel)
			f.seed(device, gb74Channel(channel, "rebind while playing"))
			require.NoError(t, f.db.UpsertCamera(ctx, id, "original", "gb28181", "h264", "rtsp://127.0.0.1/live/test", "", "", true, "", "", ""))
			stream := id
			if initial != "" {
				stream = initial
				require.NoError(t, f.db.SetCameraStream(ctx, id, initial))
			}
			s := f.handler().gbLivePlayback.(gbplay.Service)
			var changed atomic.Bool
			s.Bindings = gbOnDemandRebinder{Bindings: gbplaydeps.Bindings(f.db), beforeLookup: func(ctx context.Context) {
				if f.srv.IsStreamPlaying(stream) && changed.CompareAndSwap(false, true) {
					require.NoError(t, f.db.SetCameraStream(ctx, id, replacement))
				}
			}}
			target, err := s.Candidate(ctx, stream)
			require.NoError(t, err)
			require.Equal(t, stream, target.StreamID)
			require.ErrorIs(t, s.OnDemand(ctx, target), gbplay.ErrBindingChanged)
			require.True(t, changed.Load())
			require.False(t, f.srv.IsStreamPlaying(stream))
			require.Equal(t, 1, f.engine.rtpStopCalls)
			require.NoError(t, f.db.CheckCameraStreamBinding(ctx, id, replacement))
			next, err := s.Candidate(ctx, replacement)
			require.NoError(t, err)
			require.Equal(t, replacement, next.StreamID)
			require.NoError(t, s.OnDemand(ctx, next))
			require.True(t, f.srv.IsStreamPlaying(replacement))
			require.Equal(t, 2, f.engine.rtpCalls)
		})
	}
}
