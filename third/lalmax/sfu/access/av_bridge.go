package access

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/q191201771/lalmax/sfu"
	"github.com/q191201771/lalmax/sfu/bridge"
	"github.com/q191201771/lalmax/sfu/rtpforward"
)

// StartAVBridgeWithContexts combines two already subscribed publications
// owned by the same participant. The caller validates negotiated codecs and
// that both tracks share a sender clock; authorization is checked per track.
func (s *Session) StartAVBridgeWithContexts(authCtx, lifetimeCtx context.Context, audioID, videoID, target string, publisher bridge.Publisher) (<-chan error, error) {
	return s.startAV(authCtx, lifetimeCtx, audioID, videoID, target, publisher, nil)
}

// StartAVRecording can recover an interrupted audio input from the same
// participant and source while the original video publication is still live.
func (s *Session) StartAVRecording(authCtx, lifetimeCtx context.Context, audioID, videoID, target string, publisher bridge.Publisher, validate func(context.Context, sfu.Publication) error) (<-chan error, error) {
	if validate == nil {
		return nil, ErrInvalid
	}
	return s.startAV(authCtx, lifetimeCtx, audioID, videoID, target, publisher, validate)
}

func (s *Session) startAV(authCtx, lifetimeCtx context.Context, audioID, videoID, target string, publisher bridge.Publisher, validate func(context.Context, sfu.Publication) error) (<-chan error, error) {
	if authCtx == nil || lifetimeCtx == nil || audioID == "" || videoID == "" || audioID == videoID || target == "" || publisher == nil {
		return nil, ErrInvalid
	}
	if err := lifetimeCtx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, ErrClosed
	}
	snap, err := s.room.SnapshotSession(s.scope.ParticipantID, s.generation)
	if err != nil {
		return nil, err
	}
	var audio, video sfu.Publication
	for _, p := range snap.Publications {
		if p.ID == audioID {
			audio = p
		}
		if p.ID == videoID {
			video = p
		}
	}
	if audio.ID == "" || video.ID == "" {
		return nil, sfu.ErrPublicationNotFound
	}
	if audio.ParticipantID != video.ParticipantID || audio.Kind != "audio" || video.Kind != "video" || !strings.EqualFold(audio.Codec, "audio/opus") || !strings.EqualFold(video.Codec, "video/h264") {
		return nil, ErrBridgeCodec
	}
	for _, p := range []sfu.Publication{audio, video} {
		req := s.scope
		req.PublicationID, req.Kind, req.Source, req.Codec, req.TargetGroup = p.ID, p.Kind, p.Source, p.Codec, target
		for _, op := range []Operation{Subscribe, ManageBridge} {
			req.Operation = op
			if err = authorize(authCtx, s.policy, req); err != nil {
				return nil, err
			}
		}
		if s.bridges[p.ID] != nil {
			return nil, errors.New("sfu access: bridge already running")
		}
	}
	if err = lifetimeCtx.Err(); err != nil {
		return nil, err
	}
	aSub, err := s.room.OpenSubscriptionRTP(s.scope.ParticipantID, s.generation, audioID)
	if err != nil {
		return nil, err
	}
	vSub, err := s.room.OpenSubscriptionRTP(s.scope.ParticipantID, s.generation, videoID)
	if err != nil {
		aSub.Close()
		return nil, err
	}
	ctx, cancel := context.WithCancel(lifetimeCtx)
	binding := &bridgeBinding{cancel: cancel}
	if s.bridges == nil {
		s.bridges = make(map[string]*bridgeBinding)
	}
	s.bridges[audioID] = binding
	s.bridges[videoID] = binding
	var recoverAudio bridge.RecoverAudio
	currentAudio := audioID
	if validate != nil {
		recoverAudio = func() rtpforward.PacketSubscriber {
			snap, err := s.room.SnapshotSession(s.scope.ParticipantID, s.generation)
			if err != nil {
				return nil
			}
			for _, p := range snap.Publications {
				if p.Kind != "audio" || p.Source != audio.Source || p.ParticipantID != video.ParticipantID || !p.RTPReady || p.ID == currentAudio {
					continue
				}
				check, stop := context.WithTimeout(ctx, time.Second)
				defer stop()
				if validate(check, p) != nil {
					return nil
				}
				req := s.scope
				req.Operation, req.PublicationID, req.Kind, req.Source, req.Codec, req.TargetGroup = ManageBridge, p.ID, p.Kind, p.Source, p.Codec, target
				if authorize(check, s.policy, req) != nil || s.Subscribe(check, p.ID) != nil {
					return nil
				}
				next, err := s.room.OpenSubscriptionRTP(s.scope.ParticipantID, s.generation, p.ID)
				if err != nil {
					_ = s.Unsubscribe(check, p.ID)
					return nil
				}
				currentAudio = p.ID
				return next
			}
			return nil
		}
	}
	refs := func(ctx context.Context, videoSSRC uint32) (bridge.AVReferences, error) {
		if err := ctx.Err(); err != nil {
			return bridge.AVReferences{}, err
		}
		a, ok, err := s.room.SenderReportSession(s.scope.ParticipantID, s.generation, currentAudio)
		if err != nil || !ok || time.Since(a.ReceivedAt) > 10*time.Second {
			if validate == nil {
				if err != nil {
					return bridge.AVReferences{}, err
				}
				return bridge.AVReferences{}, bridge.ErrAVClockNotReady
			}
			a = sfu.SenderReport{}
		}
		if videoSSRC == 0 {
			return bridge.AVReferences{}, bridge.ErrAVClockNotReady
		}
		v, ok, err := s.room.SenderReportSSRCSession(s.scope.ParticipantID, s.generation, videoID, videoSSRC)
		if err != nil {
			return bridge.AVReferences{}, err
		}
		if !ok {
			return bridge.AVReferences{}, bridge.ErrAVClockNotReady
		}
		if time.Since(v.ReceivedAt) > 10*time.Second {
			return bridge.AVReferences{}, bridge.ErrAVClockNotReady
		}
		return bridge.AVReferences{Audio: bridge.ClockReference{NTP: a.NTP, RTP: a.RTP, Rate: audio.Negotiated.ClockRate}, Video: bridge.ClockReference{NTP: v.NTP, RTP: v.RTP, Rate: video.Negotiated.ClockRate}, AudioSSRC: a.SSRC, VideoSSRC: v.SSRC}, nil
	}
	result := make(chan error, 1)
	go func() {
		err := bridge.RunRecoverableAV(ctx, aSub, vSub, publisher, target, refs, recoverAudio)
		cancel()
		s.mu.Lock()
		for _, id := range []string{audioID, videoID} {
			if s.bridges[id] == binding {
				delete(s.bridges, id)
			}
		}
		s.mu.Unlock()
		result <- err
		close(result)
	}()
	return result, nil
}
