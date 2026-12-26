package media

import (
	"bytes"
	"context"
	"image/jpeg"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/snapshot"
	"github.com/q191201771/lal/pkg/base"
	"github.com/q191201771/lal/pkg/httpflv"
	maxlogic "github.com/q191201771/lalmax/logic"
	"github.com/stretchr/testify/require"
)

func newSnapshotGroup(t *testing.T, app, id string) *maxlogic.Group {
	t.Helper()
	g, created := maxlogic.GetGroupManagerInstance().GetOrCreateGroup(maxlogic.NewStreamKey(app, id), id, nil, 2, 1)
	require.True(t, created)
	t.Cleanup(g.OnStop)
	return g
}

func TestSnapshotKeyframe(t *testing.T) {
	id := t.Name()
	g := newSnapshotGroup(t, "", id)
	header := base.RtmpMsg{Header: base.RtmpHeader{MsgTypeId: base.RtmpTypeIdVideo}, Payload: []byte{0x17, 0, 0, 0, 0, 1, 0x42, 0, 0x0a, 0xff, 0xe1, 0, 7, 0x67, 0x42, 0, 0x0a, 0xf8, 0x41, 0xa2, 1, 0, 4, 0x68, 0xce, 0x38, 0x80}}
	key := base.RtmpMsg{Header: header.Header, Payload: []byte{0x17, 1, 0, 0, 0, 0, 0, 0, 2, 0x65, 1, 0, 0, 0, 2, 0x65, 2}}
	engine := &EmbeddedLalmax{}
	read := func() Keyframe {
		t.Helper()
		frame, err := engine.SnapshotKeyframe("", id, time.Minute)
		require.NoError(t, err)
		return frame
	}
	g.OnMsg(header)
	_, err := engine.SnapshotKeyframe("", id, time.Minute)
	require.Error(t, err)
	g.OnMsg(key)
	_, err = engine.SnapshotKeyframe("other", id, time.Minute)
	require.Error(t, err, "legacy stream fallback must not cross app boundaries")
	first := read()
	require.NotEmpty(t, first.Generation)
	require.Equal(t, "h264", first.Codec)
	require.Equal(t, []byte{0, 0, 0, 1, 0x67, 0x42, 0, 0x0a, 0xf8, 0x41, 0xa2, 0, 0, 0, 1, 0x68, 0xce, 0x38, 0x80, 0, 0, 0, 1, 0x65, 1, 0, 0, 0, 1, 0x65, 2}, first.Data)
	first.Data[4] = 0
	require.Equal(t, byte(0x67), read().Data[4])
	key.Payload[len(key.Payload)-1] = 3
	g.OnMsg(key)
	g.OnMsg(base.RtmpMsg{Header: header.Header, Payload: []byte{0x27, 1, 0, 0, 0, 0, 0, 0, 1, 0x41}})
	next := read()
	require.Equal(t, first.Generation, next.Generation)
	require.Equal(t, byte(3), next.Data[len(next.Data)-1], "latest GOP even if its tail was truncated")
	require.False(t, next.ReceivedAt.IsZero())
	_, err = engine.SnapshotKeyframe("", id, time.Nanosecond)
	require.Error(t, err)
	header.Payload[len(header.Payload)-1]++
	g.OnMsg(header)
	_, err = engine.SnapshotKeyframe("", id, time.Minute)
	require.Error(t, err)
	g.OnMsg(key)
	changed := read()
	require.NotEqual(t, next.Generation, changed.Generation)
	g.OnStop()
	_, err = engine.SnapshotKeyframe("", id, time.Minute)
	require.Error(t, err)
	g = newSnapshotGroup(t, "", id)
	g.OnMsg(header)
	g.OnMsg(key)
	require.NotEqual(t, changed.Generation, read().Generation)
	key.Payload[9], key.Payload[15] = 0x41, 0x41
	g.OnMsg(key)
	_, err = engine.SnapshotKeyframe("", id, time.Minute)
	require.Error(t, err, "keyframe flag without a random access NAL")
}

func TestSnapshotKeyframeDecodes(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("requires FFmpeg")
	}
	for _, codec := range []string{"h264", "h265"} {
		t.Run(codec, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			encoder, params := "libx264", "slices=2"
			if codec == "h265" {
				encoder, params = "libx265", "pools=2:wpp=1:frame-threads=1:log-level=error:slices=2:repeat-headers=0"
			}
			input := filepath.Join(t.TempDir(), "frame.flv")
			out, err := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=192x128", "-frames:v", "1", "-c:v", encoder, "-threads", "1", "-"+encoder[3:]+"-params", params, input).CombinedOutput()
			if err != nil && (strings.Contains(string(out), "Unknown encoder") || strings.Contains(string(out), "not compatible with flv")) {
				t.Skip(string(out))
			}
			require.NoError(t, err, "%s", out)
			tags, err := httpflv.ReadAllTagsFromFlvFile(input)
			require.NoError(t, err)
			g := newSnapshotGroup(t, "live", codec+"-snapshot")
			for _, tag := range tags {
				msg := base.RtmpMsg{Header: base.RtmpHeader{MsgTypeId: tag.Header.Type}, Payload: tag.Payload()}
				g.OnMsg(msg)
				if msg.IsVideoKeyNalu() {
					break
				}
			}
			frame, err := (&EmbeddedLalmax{}).SnapshotKeyframe("live", g.Key().StreamName, time.Minute)
			require.NoError(t, err)
			require.Equal(t, codec, frame.Codec)
			data, err := snapshot.FromKeyframe(ctx, ffmpeg, frame.Codec, frame.Data, snapshot.Size{})
			require.NoError(t, err)
			img, err := jpeg.Decode(bytes.NewReader(data))
			require.NoError(t, err)
			require.Equal(t, 192, img.Bounds().Dx())
			require.Equal(t, 128, img.Bounds().Dy())
		})
	}
}
