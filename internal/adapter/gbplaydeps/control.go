package gbplaydeps

import (
	"github.com/lalmax-pro/lalmax-nvr/internal/application/gbplay"
	"github.com/lalmax-pro/lalmax-nvr/internal/gb28181"
	"time"
)

func (s Signaling) Stop(t gbplay.Target) error {
	return s.Server.StopPlay(&gb28181.StopPlayInput{DeviceID: t.DeviceID, ChannelID: t.ChannelID})
}
func (s Signaling) Catalog(t gbplay.Target, start, end time.Time) (*gbplay.Archive, error) {
	a, err := s.Server.QueryRecordInfo(t.DeviceID, t.ChannelID, start, end)
	if err != nil || a == nil {
		return nil, err
	}
	out := &gbplay.Archive{DayTotal: a.DayTotal, TimeNum: a.TimeNum}
	if a.Data != nil {
		out.Data = make([]gbplay.Day, len(a.Data))
	}
	for i, d := range a.Data {
		out.Data[i].Date = d.Date
		if d.Items != nil {
			out.Data[i].Items = make([]gbplay.Interval, len(d.Items))
		}
		for j, v := range d.Items {
			out.Data[i].Items[j] = gbplay.Interval{Start: v.Start, End: v.End}
		}
	}
	return out, nil
}
func (s Signaling) Playback(t gbplay.Target, start, end time.Time) (string, error) {
	return s.Server.Playback(&gb28181.PlaybackInput{DeviceID: t.DeviceID, ChannelID: t.ChannelID, InternalID: t.StreamID, StartTime: start, EndTime: end})
}
func (s Signaling) Speed(t gbplay.Target, speed float32) error {
	return s.Server.PlaySpeed(&gb28181.PlaySpeedInput{DeviceID: t.DeviceID, ChannelID: t.ChannelID, Speed: speed})
}
func (s Signaling) Seek(t gbplay.Target, offset int64) error {
	return s.Server.PlaySeek(&gb28181.PlaySeekInput{DeviceID: t.DeviceID, ChannelID: t.ChannelID, SeekTime: offset})
}
func (s Signaling) Pause(t gbplay.Target, resume bool) error {
	in := &gb28181.PlayPauseInput{DeviceID: t.DeviceID, ChannelID: t.ChannelID}
	if resume {
		return s.Server.PlayResume(in)
	}
	return s.Server.PlayPause(in)
}
