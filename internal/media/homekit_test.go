package media

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHomeKitExactStream(t *testing.T) {
	e := new(EmbeddedLalmax)
	newSnapshotGroup(t, "live", t.Name())
	_, err := e.SubscribeHomeKit(t.Context(), "other", t.Name())
	require.ErrorIs(t, err, ErrStreamStopped)
	sub, err := e.SubscribeHomeKit(t.Context(), "live", t.Name())
	require.NoError(t, err)
	require.NoError(t, sub.Close())
}
