package muxer

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lalmax-pro/lalmax-nvr/internal/merge"
)

// Minimal valid H.264 SPS (baseline profile 66, level 30)
var testSPS = []byte{0x67, 0x42, 0xc0, 0x1e, 0xd9, 0x00, 0xa0, 0x47, 0xfe, 0xc8}

// Minimal valid H.264 PPS
var testPPS = []byte{0x68, 0xce, 0x38, 0x80}

func TestNewMP4Muxer(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "test.mp4")

	m := NewMP4Muxer(path)
	require.NotNil(t, m)
	assert.Equal(t, path, m.filePath)
	assert.Nil(t, m.file)
}

func TestAddH264Track(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "test.mp4")

	m := NewMP4Muxer(path)
	require.NotNil(t, m)

	trackID, err := m.AddH264Track(testSPS, testPPS)
	require.NoError(t, err)
	assert.Equal(t, 1, trackID)

	// Adding a second track should return ID 2
	trackID2, err := m.AddH264Track(testSPS, testPPS)
	require.NoError(t, err)
	assert.Equal(t, 2, trackID2)
}

func TestWriteAndClose(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "output.mp4")

	m := NewMP4Muxer(path)

	trackID, err := m.AddH264Track(testSPS, testPPS)
	require.NoError(t, err)

	// Write a few dummy H.264 NAL units (IDR frame + non-IDR frames)
	// In Annex B format, each NAL starts with 0x00 0x00 0x00 0x01
	idrNAL := []byte{0x00, 0x00, 0x00, 0x01, 0x65, 0x88, 0x80, 0x40} // IDR slice
	nonIDRNAL := []byte{0x00, 0x00, 0x00, 0x01, 0x41, 0x9a, 0x24}    // non-IDR slice

	err = m.WriteSample(trackID, idrNAL, 0, 33*time.Millisecond)
	require.NoError(t, err)

	err = m.WriteSample(trackID, nonIDRNAL, 33*time.Millisecond, 33*time.Millisecond)
	require.NoError(t, err)

	err = m.WriteSample(trackID, nonIDRNAL, 66*time.Millisecond, 33*time.Millisecond)
	require.NoError(t, err)

	err = m.Close()
	require.NoError(t, err)

	// Verify the file exists and has content
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Greater(t, info.Size(), int64(0))

	// Read the file and verify ftyp box signature
	data, err := os.ReadFile(path)
	require.NoError(t, err)

	// MP4 files start with a box: [4-byte size][4-byte type]
	// ftyp box should be the first box
	require.GreaterOrEqual(t, len(data), 8)
	assert.True(t, bytes.HasPrefix(data[4:8], []byte("ftyp")),
		"File should start with ftyp box, got: %x", data[4:8])

	// Verify total duration
	assert.Equal(t, 99*time.Millisecond, m.Duration())
}

func TestEmptyClose(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "empty.mp4")

	m := NewMP4Muxer(path)

	// Close without writing any tracks or samples should be safe
	err := m.Close()
	require.NoError(t, err)

	// Duration should be zero
	assert.Equal(t, time.Duration(0), m.Duration())
}

func TestDuration(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "duration.mp4")

	m := NewMP4Muxer(path)
	assert.Equal(t, time.Duration(0), m.Duration())

	trackID, err := m.AddH264Track(testSPS, testPPS)
	require.NoError(t, err)

	// Before writing, duration is 0
	assert.Equal(t, time.Duration(0), m.Duration())

	// Write samples and check cumulative duration
	err = m.WriteSample(trackID, []byte{0x00, 0x00, 0x01, 0x65}, 0, 40*time.Millisecond)
	require.NoError(t, err)
	assert.Equal(t, 40*time.Millisecond, m.Duration())

	err = m.WriteSample(trackID, []byte{0x00, 0x00, 0x01, 0x41}, 40*time.Millisecond, 40*time.Millisecond)
	require.NoError(t, err)
	assert.Equal(t, 80*time.Millisecond, m.Duration())

	err = m.Close()
	require.NoError(t, err)
}

func TestWriteSampleInvalidTrack(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "invalid.mp4")

	m := NewMP4Muxer(path)
	trackID, err := m.AddH264Track(testSPS, testPPS)
	require.NoError(t, err)

	// Writing to a non-existent track should error
	err = m.WriteSample(trackID+99, []byte{0x00}, 0, 33*time.Millisecond)
	assert.Error(t, err)

	m.Close()
}

// testSPS720 is a known 1280x720 Baseline profile SPS.
// Profile 66, Level 30, pic_width_in_mbs=80, pic_height_in_map_units=45, frame_mbs_only=1.
var testSPS720 = []byte{0x67, 0x42, 0xc0, 0x1e, 0xf4, 0x02, 0x80, 0x2d, 0x80}

// testSPS1080 is a known 1920x1080 Baseline profile SPS.
// Profile 66, Level 40, pic_width_in_mbs=120, pic_height_in_map_units=68,
// frame_mbs_only=1, crop_bottom_minus1=4 (crop 8px for 4:2:0).
var testSPS1080 = []byte{0x67, 0x42, 0xc0, 0x28, 0xf4, 0x03, 0xc0, 0x11, 0x2f, 0x28}

func TestParseSPSResolution(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		sps        []byte
		wantWidth  int
		wantHeight int
	}{
		{
			name:       "existing testSPS (640x128)",
			sps:        testSPS,
			wantWidth:  640,
			wantHeight: 128,
		},
		{
			name:       "1280x720 Baseline",
			sps:        testSPS720,
			wantWidth:  1280,
			wantHeight: 720,
		},
		{
			name:       "1920x1080 Baseline with crop",
			sps:        testSPS1080,
			wantWidth:  1920,
			wantHeight: 1080,
		},
		{
			name:       "too short SPS returns 0,0",
			sps:        []byte{0x67, 0x42, 0xc0},
			wantWidth:  0,
			wantHeight: 0,
		},
		{
			name:       "empty SPS returns 0,0",
			sps:        []byte{},
			wantWidth:  0,
			wantHeight: 0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, h := parseSPSResolution(tt.sps)
			assert.Equal(t, tt.wantWidth, w)
			assert.Equal(t, tt.wantHeight, h)
		})
	}
}

func TestAddH264TrackParsesResolution(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "test.mp4")

	m := NewMP4Muxer(path)
	_, err := m.AddH264Track(testSPS720, testPPS)
	require.NoError(t, err)

	// Verify the track has parsed resolution.
	require.Len(t, m.tracks, 1)
	assert.Equal(t, 1280, m.tracks[0].width)
	assert.Equal(t, 720, m.tracks[0].height)
}

func TestMP4MuxerAudio(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "audio_video.mp4")

	m := NewMP4Muxer(path)

	// Add H.264 video track
	videoTrackID, err := m.AddH264Track(testSPS, testPPS)
	require.NoError(t, err)
	assert.Equal(t, 1, videoTrackID)

	// Add AAC audio track
	// AudioSpecificConfig for AAC-LC, 44100Hz, stereo: 0x12 0x10
	aacConfig := []byte{0x12, 0x10}
	audioTrackID, err := m.AddAudioTrack("aac", aacConfig)
	require.NoError(t, err)
	assert.Equal(t, 2, audioTrackID)

	// Write video samples
	idrNAL := []byte{0x00, 0x00, 0x00, 0x01, 0x65, 0x88, 0x80, 0x40}
	nonIDRNAL := []byte{0x00, 0x00, 0x00, 0x01, 0x41, 0x9a, 0x24}

	err = m.WriteSample(videoTrackID, idrNAL, 0, 33*time.Millisecond)
	require.NoError(t, err)
	err = m.WriteSample(videoTrackID, nonIDRNAL, 33*time.Millisecond, 33*time.Millisecond)
	require.NoError(t, err)

	// Write audio samples (raw AAC frames, no length prefix)
	aacFrame1 := []byte{0x21, 0x10, 0x05, 0x00, 0x00, 0x00, 0x00, 0x00}
	aacFrame2 := []byte{0x21, 0x10, 0x05, 0x01, 0x00, 0x00, 0x00, 0x00}

	err = m.WriteAudioSample(audioTrackID, aacFrame1, 0, 23*time.Millisecond)
	require.NoError(t, err)
	err = m.WriteAudioSample(audioTrackID, aacFrame2, 23*time.Millisecond, 23*time.Millisecond)
	require.NoError(t, err)

	err = m.Close()
	require.NoError(t, err)

	// Verify the file exists and has content
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Greater(t, info.Size(), int64(0))

	// Verify the file starts with ftyp box
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(data), 8)
	assert.True(t, bytes.HasPrefix(data[4:8], []byte("ftyp")),
		"File should start with ftyp box, got: %x", data[4:8])

	// Verify the muxer has 2 tracks
	assert.Len(t, m.tracks, 2)

	// Verify track types
	assert.False(t, m.tracks[0].isAudio, "track 0 should be video")
	assert.True(t, m.tracks[1].isAudio, "track 1 should be audio")

	// Verify total duration (video: 66ms, audio: 46ms → total 112ms)
	assert.Equal(t, 112*time.Millisecond, m.Duration())
}

func TestG711AudioTrack(t *testing.T) {
	t.Helper()
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "g711_video.mp4")

	m := NewMP4Muxer(path)

	// Add H.264 video track
	videoTrackID, err := m.AddH264Track(testSPS, testPPS)
	require.NoError(t, err)
	assert.Equal(t, 1, videoTrackID)

	// Add G.711 μ-law audio track
	// config: 1 byte muLaw flag (1=μ-law) + 4 bytes sample rate (8000 = 0x00001F40)
	g711Config := []byte{0x01, 0x00, 0x00, 0x1F, 0x40}
	audioTrackID, err := m.AddAudioTrack("g711", g711Config)
	require.NoError(t, err)
	assert.Equal(t, 2, audioTrackID)

	// Write video samples
	idrNAL := []byte{0x00, 0x00, 0x00, 0x01, 0x28, 0x01, 0xAF, 0x09}
	err = m.WriteSample(videoTrackID, idrNAL, 0, 33*time.Millisecond)
	require.NoError(t, err)

	// Write G.711 audio samples (raw PCM, 8kHz, 8-bit)
	g711Data := make([]byte, 160) // 20ms at 8kHz
	for i := range g711Data {
		g711Data[i] = byte(i % 256)
	}
	err = m.WriteAudioSample(audioTrackID, g711Data, 0, 20*time.Millisecond)
	require.NoError(t, err)

	err = m.Close()
	require.NoError(t, err, "G.711 muxer Close must succeed")

	// Verify file
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Greater(t, info.Size(), int64(0))

	// Verify file starts with ftyp
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(data), 8)
	assert.True(t, bytes.HasPrefix(data[4:8], []byte("ftyp")))

	// Verify track types
	assert.Len(t, m.tracks, 2)
	assert.False(t, m.tracks[0].isAudio)
	assert.True(t, m.tracks[1].isAudio)
	assert.Equal(t, "g711", m.tracks[1].audioCodec)
	assert.True(t, m.tracks[1].g711MULaw)
	assert.Equal(t, 8000, m.tracks[1].g711Rate)
}

func TestAddAudioTrackInvalidCodec(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "test.mp4")

	m := NewMP4Muxer(path)

	// Unknown codecs must remain rejected.
	_, err := m.AddAudioTrack("unknown", []byte{0x00})
	assert.Error(t, err)
}

func TestWriteAudioSampleInvalidTrack(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "test.mp4")

	m := NewMP4Muxer(path)

	aacConfig := []byte{0x12, 0x10}
	audioTrackID, err := m.AddAudioTrack("aac", aacConfig)
	require.NoError(t, err)

	// Writing to a non-existent audio track should error
	err = m.WriteAudioSample(audioTrackID+99, []byte{0x00}, 0, 23*time.Millisecond)
	assert.Error(t, err)
}

func TestAudioOnlyMP4(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "audio_only.mp4")

	m := NewMP4Muxer(path)

	aacConfig := []byte{0x12, 0x10}
	audioTrackID, err := m.AddAudioTrack("aac", aacConfig)
	require.NoError(t, err)

	aacFrame := []byte{0x21, 0x10, 0x05, 0x00, 0x00, 0x00, 0x00, 0x00}
	err = m.WriteAudioSample(audioTrackID, aacFrame, 0, 23*time.Millisecond)
	require.NoError(t, err)
	err = m.WriteAudioSample(audioTrackID, aacFrame, 23*time.Millisecond, 23*time.Millisecond)
	require.NoError(t, err)

	err = m.Close()
	require.NoError(t, err)

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Greater(t, info.Size(), int64(0))
}

func TestStreamingMuxerDoesNotRetainPayload(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "stream.mp4")
	m := NewMP4Muxer(path)
	trackID, err := m.AddH264Track(testSPS, testPPS)
	require.NoError(t, err)

	payload := make([]byte, 64*1024)
	payload[0], payload[1], payload[2], payload[3], payload[4] = 0x00, 0x00, 0x00, 0x01, 0x65
	require.NoError(t, m.WriteSample(trackID, payload, 0, 33*time.Millisecond))
	require.Len(t, m.tracks[0].samples, 1)
	assert.Greater(t, m.tracks[0].samples[0].size, uint32(0))
	assert.Greater(t, m.tracks[0].samples[0].offset, int64(0))

	require.NoError(t, m.Close())
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Greater(t, info.Size(), int64(len(payload)))
}

func TestStreamingMuxerParseSegment(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "parse.mp4")
	m := NewMP4Muxer(path)
	videoID, err := m.AddH264Track(testSPS, testPPS)
	require.NoError(t, err)
	audioID, err := m.AddAudioTrack("aac", []byte{0x12, 0x10})
	require.NoError(t, err)

	idr := []byte{0x00, 0x00, 0x00, 0x01, 0x65, 0x88, 0x80, 0x40}
	p := []byte{0x00, 0x00, 0x00, 0x01, 0x41, 0x9a, 0x24}
	aac := []byte{0x21, 0x10, 0x05, 0x00}
	require.NoError(t, m.WriteSample(videoID, idr, 0, 33*time.Millisecond))
	require.NoError(t, m.WriteAudioSample(audioID, aac, 0, 23*time.Millisecond))
	require.NoError(t, m.WriteSample(videoID, p, 33*time.Millisecond, 33*time.Millisecond))
	require.NoError(t, m.WriteAudioSample(audioID, aac, 23*time.Millisecond, 23*time.Millisecond))
	require.NoError(t, m.Close())

	info, err := merge.ParseSegment(path)
	require.NoError(t, err)
	require.Equal(t, "h264", info.Codec)
	require.Equal(t, 2, info.SampleCount)
	require.True(t, info.HasAudio)
	require.Equal(t, 2, info.AudioSampleCount)
	require.True(t, info.Samples[0].IsKeyFrame)
	require.False(t, info.Samples[1].IsKeyFrame)
	require.Greater(t, info.Samples[0].Size, uint32(0))
	require.Greater(t, info.AudioSamples[0].Size, uint32(0))
}

func TestVideoTrackWritesSTSS(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "stss.mp4")
	m := NewMP4Muxer(path)
	videoID, err := m.AddH264Track(testSPS, testPPS)
	require.NoError(t, err)

	idr := []byte{0x65, 0x88, 0x80, 0x40}
	p := []byte{0x41, 0x9a, 0x24}
	require.NoError(t, m.WriteSample(videoID, idr, 0, 40*time.Millisecond))
	require.NoError(t, m.WriteSample(videoID, p, 40*time.Millisecond, 40*time.Millisecond))
	require.NoError(t, m.WriteTimedSample(videoID, idr, 80*time.Millisecond, 90*time.Millisecond, 40*time.Millisecond))
	require.NoError(t, m.Close())

	require.Equal(t, []uint32{1, 3}, stssSampleNumbers(t, path))
}

func TestAllKeyframesOmitSTSS(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "allkey.mp4")
	m := NewMP4Muxer(path)
	videoID, err := m.AddH264Track(testSPS, testPPS)
	require.NoError(t, err)
	idr := []byte{0x65, 0x88, 0x80, 0x40}
	require.NoError(t, m.WriteSample(videoID, idr, 0, 40*time.Millisecond))
	require.NoError(t, m.Close())
	require.Nil(t, stssSampleNumbers(t, path))
}

func stssSampleNumbers(t *testing.T, path string) []uint32 {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	i := bytes.Index(data, []byte("stss"))
	if i < 4 {
		return nil
	}
	body := data[i+4:]
	if len(body) < 8 {
		t.Fatalf("truncated stss")
	}
	count := binary.BigEndian.Uint32(body[4:8])
	nums := make([]uint32, count)
	for n := uint32(0); n < count; n++ {
		off := 8 + int(n)*4
		nums[n] = binary.BigEndian.Uint32(body[off : off+4])
	}
	return nums
}

func TestStripAnnexBPrefix(t *testing.T) {
	t.Parallel()
	assert.Equal(t, []byte{0x65, 0x88}, stripAnnexBPrefix([]byte{0x00, 0x00, 0x00, 0x01, 0x65, 0x88}))
	assert.Equal(t, []byte{0x65, 0x88}, stripAnnexBPrefix([]byte{0x00, 0x00, 0x01, 0x65, 0x88}))
	assert.Equal(t, []byte{0x65, 0x88}, stripAnnexBPrefix([]byte{0x65, 0x88}))
	assert.Empty(t, stripAnnexBPrefix([]byte{0x00, 0x00, 0x00, 0x01}))
}

func TestWriteVideoAccessUnitStoresAnEntirePicture(t *testing.T) {
	path := filepath.Join(t.TempDir(), "access-unit.mp4")
	m := NewMP4Muxer(path)
	trackID, err := m.AddH264Track(testSPS, testPPS)
	require.NoError(t, err)
	first := []byte{0x65, 0x88, 0x84}
	second := []byte{0x65, 0x09, 0x21}
	require.NoError(t, m.WriteVideoAccessUnit(trackID, [][]byte{first, second}, 0, 40*time.Millisecond))
	require.NoError(t, m.WriteVideoAccessUnit(trackID, [][]byte{{0x41, 0xa0}}, 40*time.Millisecond, 40*time.Millisecond))
	require.Len(t, m.tracks[0].samples, 2)
	sample := m.tracks[0].samples[0]
	require.True(t, sample.sync)
	require.EqualValues(t, 8+len(first)+len(second), sample.size)
	require.NoError(t, m.Close())

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	expected := binary.BigEndian.AppendUint32(nil, uint32(len(first)))
	expected = append(expected, first...)
	expected = binary.BigEndian.AppendUint32(expected, uint32(len(second)))
	expected = append(expected, second...)
	require.Equal(t, expected, data[sample.offset:sample.offset+int64(sample.size)])
	require.Equal(t, []uint32{1}, stssSampleNumbers(t, path))
}
