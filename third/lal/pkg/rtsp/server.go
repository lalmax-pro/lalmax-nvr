// Copyright 2020, Chef.  All rights reserved.
// https://github.com/q191201771/lal
//
// Use of this source code is governed by a MIT-style license
// that can be found in the License file.
//
// Author: Chef (191201771@qq.com)

package rtsp

import (
	"crypto/tls"
	"errors"
	"net"
	"sync"

	"github.com/q191201771/lal/pkg/base"
)

type IServerObserver interface {
	// OnNewRtspSessionConnect @brief 使得上层有能力管理未进化到Pub、Sub阶段的Session
	OnNewRtspSessionConnect(session *ServerCommandSession)

	// OnDelRtspSession @brief 注意，对于已经进化到了Pub、Sub阶段的Session，该回调依然会被调用
	OnDelRtspSession(session *ServerCommandSession)

	///////////////////////////////////////////////////////////////////////////

	// OnNewRtspPubSession
	//
	// @brief  Announce阶段回调
	// @return 如果返回非nil，则表示上层要强制关闭这个推流请求
	//
	OnNewRtspPubSession(session *PubSession) error

	OnDelRtspPubSession(session *PubSession)

	///////////////////////////////////////////////////////////////////////////

	// OnNewRtspSubSessionDescribe
	//
	// @return 如果返回false，则表示上层要强制关闭这个拉流请求
	// @return sdp
	//
	OnNewRtspSubSessionDescribe(session *SubSession) (ok bool, sdp []byte)

	// OnNewRtspSubSessionPlay
	//
	// @brief Play阶段回调
	// @return ok  如果返回非nil，则表示上层要强制关闭这个拉流请求
	//
	OnNewRtspSubSessionPlay(session *SubSession) error

	OnDelRtspSubSession(session *SubSession)
}

type ServerAuthConfig struct {
	AuthEnable        bool              `json:"auth_enable"`
	AuthMethod        int               `json:"auth_method"`
	UserName          string            `json:"username"`
	PassWord          string            `json:"password"`
	DigestNonceIssuer DigestNonceIssuer `json:"-"`
	DigestVerifier    DigestVerifier    `json:"-"`
}

// DigestVerifier delegates RTSP Digest response validation to the embedding
// application's shared authentication module.
type DigestNonceIssuer func() (string, error)

type DigestVerifier func(method, username, password, authorization string) bool

type Server struct {
	addr     string
	observer IServerObserver

	mu       sync.Mutex
	ln       net.Listener
	disposed bool
	auth     ServerAuthConfig
}

func NewServer(addr string, observer IServerObserver, auth ServerAuthConfig) *Server {
	return &Server{
		addr:     addr,
		observer: observer,
		auth:     auth,
	}
}

// installListener atomically publishes a listener. Dispose may run while the
// socket is being bound; a late listener must never escape shutdown.
func (s *Server) installListener(ln net.Listener) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.disposed {
		return net.ErrClosed
	}
	if s.ln != nil {
		return errors.New("rtsp server listener already started")
	}
	s.ln = ln
	return nil
}

func (s *Server) Listen() error {
	ln, err := net.Listen(base.NetworkTcp, s.addr)
	if err != nil {
		return err
	}
	if err = s.installListener(ln); err != nil {
		_ = ln.Close()
		return err
	}
	Log.Infof("start rtsp server listen. addr=%s", s.addr)
	return nil
}

func (s *Server) ListenWithTLS(certFile, keyFile string) error {
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		Log.Errorf("start rtsps server listen failed. certFile=%s, keyFile=%s, err=%+v", certFile, keyFile, err)
		return err
	}
	tlsConfig := &tls.Config{Certificates: []tls.Certificate{cert}}
	ln, err := tls.Listen(base.NetworkTcp, s.addr, tlsConfig)
	if err != nil {
		return err
	}
	if err = s.installListener(ln); err != nil {
		_ = ln.Close()
		return err
	}
	Log.Infof("start rtsps server listen. addr=%s", s.addr)
	return nil
}

func (s *Server) RunLoop() error {
	s.mu.Lock()
	ln := s.ln
	s.mu.Unlock()
	if ln == nil {
		return net.ErrClosed
	}
	for {
		conn, err := ln.Accept()
		if err != nil {
			return err
		}
		go s.handleTcpConnect(conn)
	}
}

func (s *Server) Dispose() {
	s.mu.Lock()
	s.disposed = true
	ln := s.ln
	s.ln = nil
	s.mu.Unlock()
	if ln != nil {
		if err := ln.Close(); err != nil {
			Log.Error(err)
		}
	}
}

// ----- ServerCommandSessionObserver ----------------------------------------------------------------------------------

func (s *Server) OnNewRtspPubSession(session *PubSession) error {
	return s.observer.OnNewRtspPubSession(session)
}

func (s *Server) OnNewRtspSubSessionDescribe(session *SubSession) (ok bool, sdp []byte) {
	return s.observer.OnNewRtspSubSessionDescribe(session)
}

func (s *Server) OnNewRtspSubSessionPlay(session *SubSession) error {
	return s.observer.OnNewRtspSubSessionPlay(session)
}

func (s *Server) OnDelRtspPubSession(session *PubSession) {
	s.observer.OnDelRtspPubSession(session)
}

func (s *Server) OnDelRtspSubSession(session *SubSession) {
	s.observer.OnDelRtspSubSession(session)
}

// ---------------------------------------------------------------------------------------------------------------------

func (s *Server) handleTcpConnect(conn net.Conn) {
	session := NewServerCommandSession(s, conn, s.auth, false, "")
	s.observer.OnNewRtspSessionConnect(session)

	err := session.RunLoop()
	Log.Info(err)

	if session.pubSession != nil {
		s.observer.OnDelRtspPubSession(session.pubSession)
		_ = session.pubSession.Dispose()
	} else if session.subSession != nil {
		s.observer.OnDelRtspSubSession(session.subSession)
		_ = session.subSession.Dispose()
	}
	s.observer.OnDelRtspSession(session)
}
