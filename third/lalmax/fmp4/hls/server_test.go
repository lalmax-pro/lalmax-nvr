package hls

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/q191201771/lal/pkg/audiopipe"
	"github.com/q191201771/lal/pkg/base"
	lalmaxconfig "github.com/q191201771/lalmax/config"
	"github.com/stretchr/testify/require"
)

func TestHlsSession_NotReadyReturnsRetryableStatus(t *testing.T) {
	gin.SetMode(gin.TestMode)
	session := NewHlsSessionWithAppName("live", "cam", lalmaxconfig.Fmp4HlsConfig{LowLatency: true})
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/live/hls/cam/index.m3u8", nil)

	session.HandleRequest(ctx)

	require.Equal(t, http.StatusServiceUnavailable, recorder.Code)
	require.Equal(t, "1", recorder.Header().Get("Retry-After"))
}

func TestHlsServer_OnDemand_LazySession(t *testing.T) {
	svr := NewHlsServer(lalmaxconfig.Fmp4HlsConfig{Enable: true, OnDemand: true})
	require.True(t, svr.OnDemandEnabled())

	svr.NewHlsSessionWithAppName("live", "eager")
	_, ok := svr.getSession("live", "eager")
	require.True(t, ok)

	svr2 := NewHlsServer(lalmaxconfig.Fmp4HlsConfig{Enable: true, OnDemand: true})
	_, ok = svr2.getSession("live", "lazy")
	require.False(t, ok)
	_, ok = svr2.ensureSession("live", "lazy")
	require.True(t, ok)
}

func TestHlsServer_EnsureSessionWithAppNameCreatesOnlyOnce(t *testing.T) {
	svr := NewHlsServer(lalmaxconfig.Fmp4HlsConfig{Enable: true, OnDemand: true})

	require.True(t, svr.EnsureSessionWithAppName("live", "cam"))
	require.False(t, svr.EnsureSessionWithAppName("live", "cam"))
	_, ok := svr.getSession("live", "cam")
	require.True(t, ok)
}

func TestHlsServer_SetEnabled_StopsSessions(t *testing.T) {
	svr := NewHlsServer(lalmaxconfig.Fmp4HlsConfig{Enable: true})
	svr.NewHlsSessionWithAppName("live", "cam-1")
	svr.SetEnabled(false)
	svr.NewHlsSessionWithAppName("live", "cam-2")

	var count int
	svr.sessions.Range(func(_, _ interface{}) bool {
		count++
		return true
	})
	require.Equal(t, 0, count)
	require.False(t, svr.conf.Enable)
}

func TestAudioTranscodeHLSReload(t *testing.T) {
	defer audiopipe.SetEnabled(audiopipe.Enabled())
	audiopipe.SetEnabled(false)
	svr := &HlsServer{conf: lalmaxconfig.Fmp4HlsConfig{Enable: true}}
	defer svr.cleanInvalidSessions()
	audio := base.RtmpMsg{Header: base.RtmpHeader{MsgTypeId: base.RtmpTypeIdAudio}, Payload: make([]byte, 161)}
	audio.Payload[0] = 0x82
	svr.NewHlsSession("g711")
	defer svr.OnStop("g711")
	svr.OnMsg("g711", audio)
	old, _ := svr.getSession("", "g711")
	svr.NewHlsSession("aac")
	defer svr.OnStop("aac")
	header := audio
	header.Payload = []byte{0xaf, 0, 0x11, 0x88}
	svr.OnMsg("aac", header)
	native, _ := svr.getSession("", "aac")
	for _, on := range []bool{true, false, true} {
		audiopipe.SetEnabled(on)
		for i := 0; i < 32; i++ {
			svr.OnMsg("g711", audio)
			audio.Header.TimestampAbs += 20
		}
		next, _ := svr.getSession("", "g711")
		require.NotSame(t, old, next)
		require.Equal(t, on, next.audioTrack != nil)
		require.Equal(t, on, next.convert)
		old = next
		svr.OnMsg("aac", header)
		same, _ := svr.getSession("", "aac")
		require.Same(t, native, same)
	}
}
