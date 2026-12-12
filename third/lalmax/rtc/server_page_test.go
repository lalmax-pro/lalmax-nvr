package rtc

import (
	"os/exec"
	"strings"
	"testing"
)

// The built-in WHEP page must attach tracks even when browsers provide an
// RTCTrackEvent without streams. SDP negotiation alone is not evidence of
// a connected, decoding WebRTC session.
func TestBuiltInWHEPPlayerHandlesStreamlessRemoteTracks(t *testing.T) {
	html := buildWHEPPlayHTML()
	for _, required := range []string{
		"new MediaStream()",
		"pc.ontrack = onTrack",
		"attachTrack(event.track)",
		"media.addTrack(track)",
		"video.srcObject = media",
		"video.play()",
		"pc.getReceivers()",
		"pc.oniceconnectionstatechange",
		"pc.onconnectionstatechange",
		"pc.getStats()",
		"framesDecoded",
		"ICE: ",
	} {
		if !strings.Contains(html, required) {
			t.Errorf("built-in WHEP page missing %q", required)
		}
	}
	if strings.Contains(html, "video.srcObject=e.streams[0]") {
		t.Fatal("page still assumes streams[0] is always present")
	}
}

func TestBuiltInWHEPPlayerHidesDiagnosticsByDefault(t *testing.T) {
	html := buildWHEPPlayHTML()
	if !strings.Contains(html, "pre{display:none;") {
		t.Fatal("WHEP status diagnostics must be hidden by default")
	}
	if !strings.Contains(html, "new URLSearchParams(location.search).get('debug') === '1'") {
		t.Fatal("debug=1 query parameter must reveal WHEP diagnostics")
	}
	if strings.Count(html, "status.style.display = 'block';") != 1 ||
		!strings.Contains(html, "if (debug) status.style.display = 'block';") {
		t.Fatal("even on failure the diagnostic panel must only be shown in debug mode")
	}
	for _, required := range []string{
		`<p id="playback-error" role="alert" hidden></p>`,
		"playbackError.hidden = false",
		"response.status === 404",
		"流未就绪，正在自动重试。请确认设备正在推流。",
		"response.status === 401 || response.status === 403",
		"没有播放权限，请检查播放链接。",
		"暂时无法播放，请稍后重试。",
	} {
		if !strings.Contains(html, required) {
			t.Errorf("missing user-facing failure handling: %q", required)
		}
	}
}

// Hiding the WHEP diagnostic panel must not hide the WHIP publishing page logs.
func TestBuiltInWHIPPublisherKeepsDiagnosticsVisible(t *testing.T) {
	html := buildWHIPPublishHTML()
	if strings.Contains(html, "pre{display:none;") {
		t.Fatal("WHIP publisher status was unintentionally hidden")
	}
	if !strings.Contains(html, `<pre id="log">`) {
		t.Fatal("WHIP publisher logging area missing")
	}
}

func TestBuiltInWHEPPlayerReportsActualStateNotPrematureConnected(t *testing.T) {
	html := buildWHEPPlayHTML()
	if !strings.Contains(html, "SDP negotiated; waiting for media") {
		t.Fatal("page should describe SDP completion accurately")
	}
	if strings.Contains(html, "log('connected: '+location.href)") {
		t.Fatal("page must not announce WebRTC connected just after SDP")
	}
	if !strings.Contains(html, "WHEP HTTP ") {
		t.Fatal("page should report actual WHEP HTTP errors")
	}
}

func TestBuiltInWHEPPlayerFillsViewportWithoutStretchingVideo(t *testing.T) {
	html := buildWHEPPlayHTML()
	for _, required := range []string{
		"html,body{width:100%;height:100%;margin:0;overflow:hidden}",
		"main{position:fixed;inset:0;",
		"video{display:block;width:100%;height:100%;object-fit:contain;",
		"pre{display:none;position:absolute;",
	} {
		if !strings.Contains(html, required) {
			t.Errorf("built-in WHEP player missing viewport style %q", required)
		}
	}
	for _, restricted := range []string{
		"main{max-width:960px",
		"video{width:100%;background:#000;border-radius:12px}",
	} {
		if strings.Contains(html, restricted) {
			t.Errorf("built-in WHEP player still has constrained layout %q", restricted)
		}
	}
}

// Run the real inline script with stubbed browser APIs when Node is available.
func TestBuiltInWHEPPlayerRetriesUntilStreamIsReady(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node is needed to execute the WHEP player script")
	}
	_, after, ok := strings.Cut(buildWHEPPlayHTML(), "<script>")
	if !ok {
		t.Fatal("WHEP player has no inline script")
	}
	script, _, ok := strings.Cut(after, "</script>")
	if !ok {
		t.Fatal("WHEP player script is not closed")
	}
	cmd := exec.CommandContext(t.Context(), node, "testdata/whep_player_retry.cjs")
	cmd.Stdin = strings.NewReader(script)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("WHEP player test failed: %v\n%s", err, output)
	}
}
