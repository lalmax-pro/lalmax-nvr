package hap

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type readHookConn struct {
	net.Conn
	read func([]byte) (int, error)
}

func (c readHookConn) Read(p []byte) (int, error) { return c.read(p) }

func encryptedFrames(t *testing.T, frames ...[]byte) []byte {
	t.Helper()
	s := &session{}
	var wire bytes.Buffer
	for _, frame := range frames {
		r, err := s.Encrypt(bytes.NewReader(frame))
		require.NoError(t, err)
		_, err = wire.ReadFrom(r)
		require.NoError(t, err)
	}
	return wire.Bytes()
}

func TestUpgradeDuringBackgroundRead(t *testing.T) {
	// net/http starts a one-byte read before the pair-verify handler
	// finishes. The first encrypted request can satisfy that pending read.
	want := []byte("GET /accessories HTTP/1.1\r\n\r\n")
	data := encryptedFrames(t, want)
	wire := bytes.NewReader(data)
	var c *conn
	c = newConn(readHookConn{read: func(p []byte) (int, error) {
		if wire.Len() == len(data) {
			c.Upgrade(&session{})
		}
		return wire.Read(p)
	}})
	got := make([]byte, len(want))
	_, err := io.ReadFull(c, got[:1])
	require.NoError(t, err)
	require.Equal(t, want[0], got[0])
	_, err = io.ReadFull(c, got[1:])
	require.NoError(t, err)
	require.Equal(t, want, got)
}

func TestReadEncryptedFrames(t *testing.T) {
	full := bytes.Repeat([]byte{'a'}, packetLengthMax)
	first, second := []byte("first"), []byte("second")
	data := encryptedFrames(t, full, first, second)
	end := 2 + packetLengthMax + 16 // length, payload and authentication tag
	for _, split := range []int{1, 20, end - 1, end} {
		wire := bytes.NewReader(data[:split])
		c := newConn(readHookConn{read: func(p []byte) (int, error) {
			if wire.Len() == 0 {
				return 0, os.ErrDeadlineExceeded
			}
			return wire.Read(p)
		}})
		c.Upgrade(&session{})
		// net/http can interrupt the background read partway through a
		// frame. A complete 1024-byte payload must return immediately.
		got := make([]byte, len(full))
		if split < end {
			_, err := c.Read(got)
			require.ErrorIs(t, err, os.ErrDeadlineExceeded)
			wire.Reset(data[split:])
		}
		_, err := io.ReadFull(c, got)
		require.NoError(t, err)
		require.Equal(t, full, got)
		if split == end {
			wire.Reset(data[split:])
		}
		// Both short frames may arrive in a single socket read.
		got = make([]byte, len(first)+len(second))
		_, err = io.ReadFull(c, got)
		require.NoError(t, err)
		require.Equal(t, "firstsecond", string(got))
	}
}

func TestRejectInvalidEncryptedFrame(t *testing.T) {
	oversized := binary.LittleEndian.AppendUint16(nil, packetLengthMax+1)
	badTag := encryptedFrames(t, []byte("request"))
	badTag[len(badTag)-1] ^= 1
	for _, data := range [][]byte{oversized, badTag} {
		local, peer := net.Pipe()
		require.NoError(t, peer.SetReadDeadline(time.Now().Add(time.Second)))
		c := newConn(readHookConn{Conn: local, read: bytes.NewReader(data).Read})
		c.Upgrade(&session{})
		n, err := c.Read(make([]byte, 10))
		require.Error(t, err)
		require.Zero(t, n)

		_, err = peer.Read(make([]byte, 1))
		require.ErrorIs(t, err, io.EOF)
		peer.Close()
	}
}
