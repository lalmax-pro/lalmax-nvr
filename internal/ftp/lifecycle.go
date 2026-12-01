package ftp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"

	ftpserverlib "github.com/fclairamb/ftpserverlib"
)

var errFTPMaintenance = errors.New("ftp: service is in maintenance")

type lifecycle struct {
	mu          sync.Mutex
	listener    net.Listener
	maintenance func() bool
	draining    bool
	writers     int
	writesDone  chan struct{}
	drainErr    error
}

type serverWithListener struct {
	*Server
	listener net.Listener
}

func (d serverWithListener) GetSettings() (*ftpserverlib.Settings, error) {
	settings, err := d.Server.GetSettings()
	if err == nil {
		settings.Listener = d.listener
	}
	return settings, err
}

// Start listens for clients until the app context is canceled or the server
// is drained. The app owns its listener so shutdown never races the library's
// listener bookkeeping.
func (s *Server) Start(ctx context.Context) error {
	addr := s.addr
	if addr == "" {
		addr = "0.0.0.0:2121"
	}
	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "tcp", addr)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("ftp: failed to listen on %s: %w", addr, err)
	}
	defer listener.Close()

	s.life.mu.Lock()
	if s.life.draining {
		s.life.mu.Unlock()
		return nil
	}
	if s.life.listener != nil {
		s.life.mu.Unlock()
		return errors.New("ftp: server is already listening")
	}
	s.life.listener = listener
	s.life.mu.Unlock()

	stop := context.AfterFunc(ctx, s.Close)
	defer stop()
	defer s.Close()
	return ftpserverlib.NewFtpServer(serverWithListener{Server: s, listener: listener}).ListenAndServe()
}

// SetMaintenance installs the app's reversible admission gate. Existing
// writes can complete while new clients, transfers and mutations are refused.
func (s *Server) SetMaintenance(maintenance func() bool) {
	s.life.mu.Lock()
	defer s.life.mu.Unlock()
	s.life.maintenance = maintenance
}

// Close stops accepting FTP connections and writes without waiting for work
// already in progress. Call Drain before closing the recording index.
func (s *Server) Close() {
	s.life.mu.Lock()
	defer s.life.mu.Unlock()
	s.life.draining = true
	if s.life.listener != nil {
		if err := s.life.listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			s.life.drainErr = errors.Join(s.life.drainErr, fmt.Errorf("close FTP listener: %w", err))
		}
		s.life.listener = nil
	}
}

// Drain waits for admitted writes to finish, including upload file
// synchronization and recording-index insertion.
func (s *Server) Drain(ctx context.Context) error {
	s.Close()
	s.life.mu.Lock()
	done := s.life.writesDone
	s.life.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return fmt.Errorf("FTP writes did not finish before shutdown: %w", ctx.Err())
		}
	}
	s.life.mu.Lock()
	defer s.life.mu.Unlock()
	return s.life.drainErr
}

func (s *Server) available() error {
	s.life.mu.Lock()
	defer s.life.mu.Unlock()
	return s.life.admitLocked()
}

func (l *lifecycle) admitLocked() error {
	if l.draining || (l.maintenance != nil && l.maintenance()) {
		return errFTPMaintenance
	}
	return nil
}

func (s *Server) beginWrite() error {
	s.life.mu.Lock()
	defer s.life.mu.Unlock()
	if err := s.life.admitLocked(); err != nil {
		return err
	}
	if s.life.writers == 0 {
		s.life.writesDone = make(chan struct{})
	}
	s.life.writers++
	return nil
}

func (s *Server) endWrite(err error) {
	s.life.mu.Lock()
	defer s.life.mu.Unlock()
	if err != nil && s.life.draining {
		// A failure from any upload being drained means the app cannot
		// publish a clean shutdown receipt.
		s.life.drainErr = errors.Join(s.life.drainErr, fmt.Errorf("finalize FTP write: %w", err))
	}
	s.life.writers--
	if s.life.writers == 0 {
		close(s.life.writesDone)
		s.life.writesDone = nil
	}
}
