package vod

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/merge"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
)

// PlaylistItem is one recording included in a VOD playlist.
type PlaylistItem struct {
	Recording  *model.Recording
	Info       *merge.SegmentInfo
	Frags      []FragmentRange
	ResumeFrom string
}

// IsVODFormat reports whether the recording can be served as fMP4 VOD.
func IsVODFormat(format model.Format) bool {
	switch format {
	case model.FormatH264, model.FormatH265, "timelapse":
		return true
	default:
		return false
	}
}

// BuildPlaylist renders an HLS VOD media playlist covering the given items in time order.
// fragmentBase is a sprintf pattern with %s=recordingID.
func BuildPlaylist(cameraID string, items []PlaylistItem, fragmentBase string) string {
	var b strings.Builder
	b.WriteString("#EXTM3U\n")
	b.WriteString("#EXT-X-VERSION:7\n")
	b.WriteString("#EXT-X-PLAYLIST-TYPE:VOD\n")
	independent := true
	for _, it := range items {
		if it.Info != nil {
			for _, f := range it.Frags {
				if f.First < 0 || f.First >= len(it.Info.Samples) || !it.Info.Samples[f.First].IsKeyFrame {
					independent = false
				}
			}
		}
	}
	if independent {
		b.WriteString("#EXT-X-INDEPENDENT-SEGMENTS\n")
	}
	b.WriteString("#EXT-X-MEDIA-SEQUENCE:0\n")

	target := int(TargetFragmentDur.Seconds())
	if target < 1 {
		target = 6
	}
	for _, it := range items {
		for _, f := range it.Frags {
			sec := int(f.Duration.Seconds() + 0.999)
			if sec > target {
				target = sec
			}
		}
	}
	fmt.Fprintf(&b, "#EXT-X-TARGETDURATION:%d\n", target)

	shifts := playlistShifts(items)
	seen := false
	for i, it := range items {
		if it.Recording == nil || len(it.Frags) == 0 {
			continue
		}
		if seen {
			// Separate init MAP (and any wall-clock gap) requires a discontinuity.
			b.WriteString("#EXT-X-DISCONTINUITY\n")
		}
		seen = true
		if !it.Recording.StartedAt.IsZero() {
			start := it.Recording.StartedAt
			if it.Info != nil {
				start = start.Add(ticksToDuration(it.Frags[0].DecodeTime, videoTimescale(it.Info)))
			}
			fmt.Fprintf(&b, "#EXT-X-PROGRAM-DATE-TIME:%s\n", start.UTC().Format(time.RFC3339Nano))
		}
		recEsc := url.PathEscape(it.Recording.ID)
		initURI := strings.ReplaceAll(fragmentBase, "{recId}", recEsc) + "/init.mp4"
		fmt.Fprintf(&b, "#EXT-X-MAP:URI=\"%s\"\n", initURI)
		var suffix string
		if shifts != nil && shifts[i] != 0 {
			// The URL identifies the translated bytes even across export windows.
			suffix = fmt.Sprintf("?shift_ns=%d", shifts[i])
		}
		if it.ResumeFrom != "" {
			if suffix == "" {
				suffix = "?"
			} else {
				suffix += "&"
			}
			suffix += "resume_from=" + url.QueryEscape(it.ResumeFrom)
		}
		for _, f := range it.Frags {
			fmt.Fprintf(&b, "#EXTINF:%.3f,\n", f.Duration.Seconds())
			fmt.Fprintf(&b, "%s/f%d-%d.m4s%s\n", strings.ReplaceAll(fragmentBase, "{recId}", recEsc), f.First, f.Last, suffix)
		}
	}
	b.WriteString("#EXT-X-ENDLIST\n")
	_ = cameraID
	return b.String()
}
