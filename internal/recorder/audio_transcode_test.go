package recorder

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/media"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/q191201771/lal/pkg/audiopipe"
	"github.com/q191201771/lal/pkg/base"
	"github.com/stretchr/testify/require"
)

// Both enable and disable must wait for the next file, including when the
// first input packet is shorter than an AAC frame.
func TestAudioTranscodeRecordingRotation(t *testing.T) {
	defer audiopipe.SetEnabled(audiopipe.Enabled())
	store, err := storage.NewManager(t.TempDir())
	require.NoError(t, err)
	sink := make(recordingSink, 4)
	s := &recSession{cameraID: "compat", audio: true, audioOnly: true, store: store, db: sink, segDur: time.Hour}
	var ms uint32
	send := func() {
		s.apply(base.RtmpMsg{Header: base.RtmpHeader{MsgTypeId: base.RtmpTypeIdAudio, TimestampAbs: ms}, Payload: append([]byte{0x72}, make([]byte, 160)...)})
		ms += 20
	}
	for _, on := range []bool{false, true, false, true} {
		audiopipe.SetEnabled(on)
		send()
		audiopipe.SetEnabled(!on)
		for i := 1; i < 25; i++ {
			send()
		}
		s.closeSegment()
		require.NoError(t, s.writeErr)
		require.Len(t, sink, 1)
		rec := <-sink
		require.Equal(t, 0.5, rec.Duration)
		data, err := os.ReadFile(rec.FilePath)
		require.NoError(t, err)
		if on {
			require.Equal(t, "aac", string(rec.Format))
			require.Contains(t, string(data), "mp4a")
		} else {
			require.Equal(t, "g711", string(rec.Format))
			require.Contains(t, string(data), "alaw")
		}
	}
}

func TestRecorderDrainsAudioOnPublisherStop(t *testing.T) {
	for _, codec := range []string{"h264", "h265"} {
		t.Run(codec, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			q := make(chan videoQueuedFrame, 2)
			sub := newHXSub()
			sub.errc = make(chan error)
			go func() {
				// Signal EOF before the converter has emitted its last two packets.
				select {
				case sub.errc <- media.ErrStreamStopped:
				case <-ctx.Done():
					return
				}
				for i := 0; i < 2; i++ {
					sub.ch <- media.MediaFrame{Kind: media.FrameAudio, Codec: "g711a", Data: make([]byte, 160), ReceivedAt: time.Now()}
				}
				close(sub.ch)
			}()
			var err error
			connected := true
			if codec == "h264" {
				r := NewH264Recorder(H264Config{AudioEnabled: true}, newHXStore(t))
				r.frameCh = q
				err = r.consumeVideoFrames(ctx, sub, codec, nil, &connected)
			} else {
				r := NewH265Recorder(H265Config{AudioEnabled: true}, newHXStore(t))
				r.frameCh = q
				err = r.consumeVideoFrames(ctx, sub, nil, &connected)
			}
			require.ErrorContains(t, err, "frame subscription ended")
			require.Len(t, q, 2)
		})
	}
}
