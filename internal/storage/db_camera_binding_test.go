package storage

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCameraStreamExclusiveConcurrentClaim(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	for _, id := range []string{"cam-a", "cam-b"} {
		require.NoError(t, db.UpsertCamera(ctx, id, id, "rtsp", "h264", "", "", "", true, "", "", ""))
		require.NoError(t, db.SetCameraStream(ctx, id, id))
	}

	start := make(chan struct{})
	type result struct {
		id  string
		err error
	}
	results := make(chan result, 2)
	for _, id := range []string{"cam-a", "cam-b"} {
		go func() {
			<-start
			results <- result{id, db.SetCameraStreamIfCurrent(ctx, id, "shared", id)}
		}()
	}
	close(start)
	first, second := <-results, <-results
	if first.err != nil {
		first, second = second, first
	}
	require.NoError(t, first.err)
	require.ErrorIs(t, second.err, ErrStreamAlreadyBound)
	require.NoError(t, db.CheckCameraStreamBinding(ctx, first.id, "shared"))
	require.NoError(t, db.CheckCameraStreamBinding(ctx, second.id, second.id))
}

func TestCameraStreamConditionalUnbindDoesNotUndoRebind(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	const id = "cam"
	require.NoError(t, db.UpsertCamera(ctx, id, id, "rtsp", "h264", "", "", "", true, "", "", ""))
	require.NoError(t, db.SetCameraStreamIfCurrent(ctx, id, "alias-a", ""))
	require.NoError(t, db.SetCameraStreamIfCurrent(ctx, id, "alias-b", "alias-a"))
	require.ErrorIs(t, db.SetCameraStreamIfCurrent(ctx, id, id, "alias-a"), ErrCameraStreamBindingChanged)
	require.NoError(t, db.CheckCameraStreamBinding(ctx, id, "alias-b"))
	require.NoError(t, db.SetCameraStreamIfCurrent(ctx, id, id, "alias-b"))
	require.NoError(t, db.CheckCameraStreamBinding(ctx, id, id))
}

func TestIssue259BindingABA(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()
	require.NoError(t, db.UpsertCamera(ctx, "C", "C", "rtsp", "h264", "", "", "", true, "", "", ""))
	require.NoError(t, db.SetCameraStream(ctx, "C", "A"))
	b, e := db.GetStreamBinding(ctx, "A")
	require.NoError(t, e)
	require.NotEmpty(t, b.Revision)
	require.NoError(t, db.SetCameraStream(ctx, "C", "B"))
	require.NoError(t, db.SetCameraStream(ctx, "C", "A"))
	require.ErrorIs(t, db.SetCameraStreamIfCurrent(WithBindingRevision(ctx, b.Revision), "C", "C", "A"), ErrCameraStreamBindingChanged)
	require.NoError(t, db.CheckCameraStreamBinding(ctx, "C", "A"))
}
