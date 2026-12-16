package muxer_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/lalmax-pro/lalmax-nvr/internal/muxer"
	"github.com/q191201771/lal/pkg/audiopipe"
	"github.com/q191201771/lal/pkg/avc"
	"github.com/q191201771/lal/pkg/base"
	"github.com/q191201771/lal/pkg/hls"
	"github.com/q191201771/lal/pkg/httpflv"
	"github.com/q191201771/lal/pkg/remux"
	"github.com/q191201771/lalmax/config"
	fhls "github.com/q191201771/lalmax/fmp4/hls"
	fm "github.com/q191201771/lalmax/fmp4/muxer"
	"github.com/stretchr/testify/require"
)

type fragments struct {
	bytes.Buffer
	t *testing.T
}

func (f *fragments) OnInitFmp4(data []byte) { f.Write(data) }
func (f *fragments) OnFmp4Packets(p *fm.MuxerPart, d time.Duration, end, video bool) {
	if !end {
		require.NoError(f.t, p.Encode(d, false))
	}
	f.Write(p.Bytes())
}

type tsObserver struct{ r *remux.Rtmp2MpegtsRemuxer }

func (o *tsObserver) OnHlsMakeTs(base.HlsMakeTsInfo) {}
func (o *tsObserver) OnFragmentOpen()                { o.r.FlushAudio() }

// Exercise the output adapters with real H.264 and 8 kHz packets. Check the
// decoded audio, the sample entry, and the common time base across fragments.
func TestAudioCompatibilityOutputs(t *testing.T) {
	for _, tool := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool)
		}
	}
	defer audiopipe.SetEnabled(audiopipe.Enabled())
	dir := t.TempDir()
	run := func(tool string, args ...string) []byte {
		t.Helper()
		cmd := exec.Command(tool, append([]string{"-v", "error"}, args...)...)
		var log bytes.Buffer
		cmd.Stderr = &log
		b, err := cmd.Output()
		require.NoError(t, err, log.String())
		return b
	}
	src := filepath.Join(dir, "source.flv")
	run("ffmpeg", "-f", "lavfi", "-i", "testsrc2=s=160x96:r=25", "-t", "6", "-c:v", "libx264", "-g", "25", "-bf", "0", "-f", "flv", src)
	tags, err := httpflv.ReadAllTagsFromFlvFile(src)
	require.NoError(t, err)
	var video []base.RtmpMsg
	for _, tag := range tags {
		m := remux.FlvTag2RtmpMsg(tag)
		if m.Header.MsgTypeId == 9 && m.Payload[1] != 2 {
			video = append(video, m)
		}
	}
	require.Len(t, video, 151)
	sps, pps, err := avc.ParseSpsPpsFromSeqHeader(video[0].Payload)
	require.NoError(t, err)
	for law, name := range []string{"alaw", "mulaw"} {
		raw := run("ffmpeg", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=8000", "-t", "6", "-f", name, "-")
		for _, on := range []bool{false, true} {
			audiopipe.SetEnabled(on)
			out := filepath.Join(dir, fmt.Sprintf("%s-%t", name, on))
			require.NoError(t, os.Mkdir(out, 0700))
			file := filepath.Join(out, "record.mp4")
			rec := muxer.NewRecordingMuxer(file)
			v, err := rec.AddH264Track(sps, pps)
			require.NoError(t, err)
			a, err := rec.AddAudioTrack("g711", []byte{byte(law), 0, 0, 31, 64})
			require.NoError(t, err)
			observer := new(tsObserver)
			ts := hls.NewMuxer("cam", &hls.MuxerConfig{OutPath: out, FragmentDurationMs: 900, FragmentNum: 8}, observer)
			ts.Start()
			observer.r = remux.NewRtmp2MpegtsRemuxer(ts)
			fr := &fragments{t: t}
			http := fm.NewRtmp2Fmp4Remuxer(fr)
			hs := fhls.NewHlsSession("cam", config.Fmp4HlsConfig{SegmentCount: 7, SegmentDuration: 1})
			defer hs.OnStop()
			ll := fhls.NewHlsSession("low", config.Fmp4HlsConfig{LowLatency: true, PartDuration: 200, SegmentDuration: 1})
			defer ll.OnStop()
			var source remux.AudioSource
			push := func(m base.RtmpMsg) {
				observer.r.FeedRtmpMessage(m)
				http.Push(m)
				hs.OnMsg(m)
				ll.OnMsg(m)
			}
			push(video[0])
			j := 0
			for _, m := range video[1:] {
				d := time.Duration(m.Dts()) * time.Millisecond
				nals, err := avc.SplitNaluAvcc(m.Payload[5:])
				require.NoError(t, err)
				require.NoError(t, rec.WriteTimedVideoAccessUnit(v, nals, d, d, 40*time.Millisecond))
				push(m)
				for j < 300 && 80+j*20 < int(m.Dts())+40 {
					data := raw[j*160 : (j+1)*160]
					ms := uint32(80 + j*20)
					audio := base.RtmpMsg{Header: base.RtmpHeader{MsgTypeId: 8, TimestampAbs: ms, MsgLen: 161}, Payload: append([]byte{byte((7 + law) << 4)}, data...)}
					source.Attach(&audio)
					require.NoError(t, rec.WriteSourceAudio(a, data, time.Duration(ms)*time.Millisecond, 20*time.Millisecond, audio.Audio))
					push(audio)
					j++
				}
			}
			// Real FFmpeg RTMP publishers send AVC EndOfSequence before EOF.
			http.Push(base.RtmpMsg{Header: base.RtmpHeader{MsgTypeId: 9, TimestampAbs: 6000, MsgLen: 5}, Payload: []byte{0x17, 2, 0, 0, 0}})
			source.End()
			require.NoError(t, rec.Close())
			observer.r.Dispose()
			ts.Dispose()
			http.FlushLastSegment()
			frag := filepath.Join(out, "live.mp4")
			require.NoError(t, os.WriteFile(frag, fr.Bytes(), 0600))
			segments, err := filepath.Glob(filepath.Join(ts.OutPath(), "*.ts"))
			require.NoError(t, err)
			require.Greater(t, len(segments), 2)
			readHLS := func(session *fhls.HlsSession, path string) string {
				rr := httptest.NewRecorder()
				ctx, _ := gin.CreateTestContext(rr)
				c, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				ctx.Request = httptest.NewRequest("GET", "/"+path, nil).WithContext(c)
				session.HandleRequest(ctx)
				require.Equal(t, 200, rr.Code, path)
				return rr.Body.String()
			}
			get := func(path string) string { return readHLS(hs, path) }
			master := get("index.m3u8")
			llMaster := readHLS(ll, "index.m3u8")
			require.Equal(t, on, strings.Contains(llMaster, "mp4a.40.2"))
			probe := func(p string) string {
				return string(run("ffprobe", "-select_streams", "a:0", "-show_entries", "stream=codec_name,sample_rate,channels,start_time", "-of", "csv=p=0", p))
			}
			if !on {
				require.Contains(t, probe(file), "pcm_"+name)
				require.Equal(t, raw[:j*160], run("ffmpeg", "-i", file, "-map", "0:a:0", "-c:a", "copy", "-f", name, "-"))
				require.Empty(t, probe(frag))
				require.NotContains(t, master, "mp4a")
				require.NotContains(t, probe(segments[1]), "aac")
				continue
			}
			require.Contains(t, master, "mp4a.40.2")
			audioURL := regexp.MustCompile(`TYPE=AUDIO.*URI="([^"]+)"`).FindStringSubmatch(master)
			require.Len(t, audioURL, 2)
			llAudio := regexp.MustCompile(`TYPE=AUDIO.*URI="([^"]+)"`).FindStringSubmatch(llMaster)
			require.Len(t, llAudio, 2)
			llMedia := readHLS(ll, llAudio[1])
			require.Contains(t, llMedia, "#EXT-X-PART:")
			media := get(audioURL[1])
			init := regexp.MustCompile(`#EXT-X-MAP:URI="([^"]+)"`).FindStringSubmatch(media)
			require.Len(t, init, 2)
			audioSeg := regexp.MustCompile(`(?m)^[^#\n]+_seg[0-9]+\.mp4`).FindString(media)
			require.NotEmpty(t, audioSeg, media)
			playlistAudio := filepath.Join(out, "hls.mp4")
			require.NoError(t, os.WriteFile(playlistAudio, []byte(get(init[1])+get(audioSeg)), 0600))
			// The TS muxer adds a transport delay to both tracks. Check
			// their difference independently of the transport clock origin.
			start := func(stream string) float64 {
				v := run("ffprobe", "-select_streams", stream, "-show_entries", "stream=start_time", "-of", "csv=p=0", segments[0])
				values := strings.Fields(string(v))
				require.NotEmpty(t, values)
				at, err := strconv.ParseFloat(values[0], 64)
				require.NoError(t, err)
				return at
			}
			require.InDelta(t, 0.080, start("a:0")-start("v:0"), 0.001)
			for _, path := range []string{file, frag, segments[1], playlistAudio} {
				report := probe(path)
				t.Log(name, filepath.Base(path), report)
				require.Contains(t, report, "aac,48000,1")
				if path == file || path == frag {
					require.Contains(t, report, ",0.080000")
				}
				if path == playlistAudio {
					// gohlslib reserves ten seconds at the start for reordered video.
					require.Contains(t, report, ",10.080000")
				}
				pcm := run("ffmpeg", "-xerror", "-i", path, "-map", "0:a:0", "-f", "s16le", "-")
				require.Greater(t, len(pcm), 16000)
				require.NotEqual(t, make([]byte, len(pcm)), pcm)
			}
			b, err := os.ReadFile(file)
			require.NoError(t, err)
			idx := bytes.Index(b, []byte("mp4a"))
			require.Positive(t, idx)
			require.Equal(t, uint16(1), binary.BigEndian.Uint16(b[idx+20:]))
			require.Equal(t, uint16(48000), binary.BigEndian.Uint16(b[idx+28:]))
			times := strings.Fields(string(run("ffprobe", "-select_streams", "a", "-show_packets", "-show_entries", "packet=pts", "-of", "csv=p=0", frag)))
			require.Greater(t, len(times), 250)
			for k, pts := range times {
				require.Equal(t, fmt.Sprint(3840+k*1024), pts)
			}
		}
	}
}
