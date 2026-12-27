// Modified for lalmax-nvr. See README.md for local changes.
package hap

import (
	"bufio"
	"bytes"
	"errors"
	"io/ioutil"
	"net"
	"sync"

	"github.com/brutella/hap/log"
)

type conn struct {
	net.Conn

	// Pair-Verify M4 must still be written in plaintext. Activate the
	// pending session when data for the next request arrives.
	smu     sync.Mutex
	pending *session
	ss      *session
	writeMu sync.Mutex

	readMu  sync.Mutex
	wire    *bufio.Reader
	readBuf []byte
}

func newConn(c net.Conn) *conn {
	return &conn{Conn: c, wire: bufio.NewReader(c)}
}

func (c *conn) Upgrade(s *session) {
	c.smu.Lock()
	c.pending = s
	c.smu.Unlock()
}

// Write writes bytes to the connection.
// The written bytes are encrypted when possible.
func (c *conn) Write(b []byte) (int, error) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	c.smu.Lock()
	ss := c.ss
	c.smu.Unlock()
	if ss == nil {
		return c.Conn.Write(b)
	}

	var buf bytes.Buffer
	buf.Write(b)
	enc, err := ss.Encrypt(&buf)

	if err != nil {
		log.Debug.Println("encryption failed:", err)
		err = c.Conn.Close()
		return 0, err
	}

	encB, err := ioutil.ReadAll(enc)
	if err != nil {
		return 0, err
	}
	_, err = c.Conn.Write(encB)
	if err != nil {
		return 0, err
	}

	return len(b), nil
}

func (c *conn) Read(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	c.readMu.Lock()
	defer c.readMu.Unlock()

	for len(c.readBuf) == 0 {
		// net/http can already be waiting for one byte when Upgrade runs.
		// Decide how to read it only after it arrives, without consuming it.
		if _, err := c.wire.Peek(1); err != nil {
			return 0, err
		}
		c.smu.Lock()
		if c.pending != nil {
			c.ss, c.pending = c.pending, nil
		}
		ss := c.ss
		c.smu.Unlock()
		if ss == nil {
			return c.wire.Read(b)
		}

		frame, err := ss.decryptFrame(c.wire)
		if err != nil {
			// net/http interrupts pending reads with a temporary deadline.
			var ne net.Error
			if !errors.Is(err, net.ErrClosed) && !(errors.As(err, &ne) && ne.Timeout()) {
				log.Debug.Println("decryption failed:", err)
				c.Conn.Close()
			}
			return 0, err
		}
		c.readBuf = frame
	}
	n := copy(b, c.readBuf)
	c.readBuf = c.readBuf[n:]
	return n, nil
}
