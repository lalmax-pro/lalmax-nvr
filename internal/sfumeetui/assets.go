// Package sfumeetui contains the shared local and NVR SFU Meet assets.
package sfumeetui

import "embed"

//go:embed web/index.html web/app.js web/media.js web/center.js web/diagnostics.js web/replay.js web/replay-worker.js web/style.css
var Assets embed.FS
