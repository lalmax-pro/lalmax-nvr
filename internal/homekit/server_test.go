package homekit

import (
	"context"
	"encoding/base64"
	"image/png"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lalmax-pro/lalmax-nvr/internal/snapshot"
	"github.com/stretchr/testify/require"
)

func TestSnapshotResource(t *testing.T) {
	controller := ""
	var audit activityLog
	called := 0
	handler := resource(t.Context(), func(string) string { return controller }, map[uint64]Config{2: {StreamID: "front"}, 3: {StreamID: "back"}}, func(ctx context.Context, c Config, s snapshot.Size) ([]byte, error) {
		called++

		require.Equal(t, snapshot.Size{Width: 320, Height: 180}, s)
		_, ok := ctx.Deadline()
		require.True(t, ok)
		return []byte(c.StreamID), nil
	}, &audit)
	check := func(body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		handler(w, httptest.NewRequest("POST", "/resource", strings.NewReader(body)))
		require.Equal(t, status, w.Code)
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		return w
	}
	good := `{"resource-type":"image","image-width":320,"image-height":180,"aid":2,"reason":0}`
	check(good, 401)
	controller = "private-controller"
	for _, bad := range []string{good + good, strings.Replace(good, "320", "-1", 1), strings.Replace(good, "180", "4097", 1), strings.Replace(good, "image", "video", 1), strings.Replace(good, `"aid":2`, `"aid":1`, 1), strings.Replace(good, `"aid":2,`, "", 1), strings.Replace(good, `"aid":2`, `"aid":4`, 1), strings.Repeat(" ", 4096) + good} {
		check(bad, 400)
	}
	require.Zero(t, called)
	w := check(good, 200)
	require.Equal(t, 1, called)
	require.Equal(t, "image/jpeg", w.Header().Get("Content-Type"))
	require.Equal(t, "front", w.Body.String())
	w = check(strings.Replace(good, `"aid":2`, `"aid":3`, 1), 200)
	require.Equal(t, "back", w.Body.String())
}

func TestSetupCode(t *testing.T) {
	require.Equal(t, "X-HM://0023OA633ABCD", setupURI("12345679", "ABCD"))
	e := &bridge{ctx: t.Context(), store: &store{record: record{Enabled: true, Pin: "12345679", SetupID: "ABCD", Keys: map[string][]byte{}}}}
	m := Manager{bridge: e}
	code, err := m.OpenPairing()
	require.NoError(t, err)
	require.Equal(t, "123-45-679", code.Pin)
	_, err = png.Decode(base64.NewDecoder(base64.StdEncoding, strings.NewReader(strings.TrimPrefix(code.QR, "data:image/png;base64,"))))
	require.NoError(t, err)
	e.store.record.Keys["test.pairing"] = []byte("paired")
	_, err = m.Setup()
	require.ErrorIs(t, err, ErrConflict)
}

func TestPreviewUsesRunningAccessory(t *testing.T) {
	lifetime, cancel := context.WithCancel(t.Context())
	defer cancel()
	cfg := Config{ID: "front", StreamID: "entrance", AppName: "live", Enabled: true}
	e := &bridge{store: &store{record: record{Cameras: []camera{{Config: cfg, AID: 2}}}}, ctx: lifetime}
	m := Manager{bridge: e}
	m.capture = func(ctx context.Context, c Config, size snapshot.Size) ([]byte, error) {
		require.Equal(t, cfg, c)
		require.Equal(t, snapshot.Size{Width: 640, Height: 360}, size)
		_, ok := ctx.Deadline()
		require.True(t, ok)
		return []byte("jpeg"), nil
	}
	data, err := m.Preview(t.Context(), "front")
	require.NoError(t, err)
	require.Equal(t, "jpeg", string(data))
	m.capture = func(ctx context.Context, c Config, size snapshot.Size) ([]byte, error) {
		cancel()
		<-ctx.Done()
		return []byte("stale"), nil
	}
	data, err = m.Preview(t.Context(), "front")
	require.Error(t, err)
	require.Empty(t, data)
	_, err = m.Preview(t.Context(), "front")
	require.ErrorIs(t, err, ErrConflict)
}
