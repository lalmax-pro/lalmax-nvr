package audiopipe

import (
	"bytes"
	"time"

	"github.com/lalmax-pro/go-audiokit/aac"
	"github.com/lalmax-pro/go-audiokit/api"
)

// AACToOpus consumes raw access units with a separate AudioSpecificConfig.
// The decoder's actual PCM layout can differ from the signalled channel count.
type AACToOpus struct {
	dec    *aac.Decoder
	enc    *api.PCMToOpusEncoder
	config []byte
	start  time.Duration
	sent   int64
}

func (c *AACToOpus) Close() {
	if c.dec != nil {
		c.dec.Close()
	}
	if c.enc != nil {
		_ = c.enc.Close()
	}
	*c = AACToOpus{}
}

func (c *AACToOpus) Push(pts time.Duration, asc, au []byte) ([]Packet, error) {
	if c.enc != nil {
		delta := pts - c.start - sampleTime(c.sent)
		// Up to one incomplete Opus packet can be waiting in the encoder.
		if !bytes.Equal(c.config, asc) || delta > 40*time.Millisecond || delta < -20*time.Millisecond {
			c.Close()
		}
	}
	if c.dec == nil {
		d, err := aac.NewDecoder(asc, au, true)
		if err != nil {
			return nil, err
		}
		c.dec = d
		c.config = bytes.Clone(asc)
		c.start = pts
	}
	pcm, err := c.dec.Decode(au)
	if err != nil {
		c.Close()
		return nil, err
	}
	if c.enc == nil {
		c.enc, err = api.NewPCMToOpusEncoder(api.PCMToOpusConfig{InputSampleRate: c.dec.SampleRate(), InputChannels: c.dec.Channels(), SampleRate: Rate, Channels: 1, BitDepth: 16, Bitrate: 32000})
		if err != nil {
			c.Close()
			return nil, err
		}
	}
	packets, err := c.enc.Encode(pcm)
	if err != nil {
		c.Close()
		return nil, err
	}
	out := make([]Packet, 0, len(packets))
	for _, b := range packets {
		out = append(out, Packet{Data: b, PTS: c.start + sampleTime(c.sent), Samples: 960})
		c.sent += 960
	}
	return out, nil
}
