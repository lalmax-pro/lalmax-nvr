package gb28181

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"time"

	"github.com/emiago/sipgo/sip"
)

const (
	stopPlaying uint32 = iota
	stopPending
	cleanupPending
	cleanupFailed
	stopComplete
)

// The HTTP wait is shorter than SIP Timer F. Leave the stack's transaction
// alive so it can retransmit and deliver a final response after HTTP returns.
type playCleanupTiming struct {
	wait, transaction, backoff, tombstone time.Duration
	newTimer                              func(time.Duration) (<-chan time.Time, func())
}

func (g *GB28181API) stopTiming() playCleanupTiming {
	if g.cleanupTiming != nil {
		return *g.cleanupTiming
	}
	return playCleanupTiming{wait: 5 * time.Second, transaction: sip.Timer_F + time.Second, backoff: time.Second, tombstone: sip.Timer_F}
}

type CleanupStatus struct {
	State        string `json:"state"`
	MediaStopped bool   `json:"media_stopped"`
	DialogClosed bool   `json:"dialog_closed"`
	Retryable    bool   `json:"retryable"`
}

func (s *CleanupStatus) Error() string { return "gb28181_" + s.State }

func (s *Streams) Lifecycle() *CleanupStatus {
	stage := s.stopStage.Load()
	mediaStopped := s.mediaStopped.Load()
	return &CleanupStatus{
		State:        [...]string{"playing", "stop_pending", "cleanup_pending", "cleanup_failed", "stopped"}[stage],
		MediaStopped: mediaStopped,
		DialogClosed: s.dialogClosed.Load(),
		Retryable:    stage == stopPending || stage == cleanupPending || (stage == cleanupFailed && !mediaStopped),
	}
}

func (s *Streams) isPlaying() bool {
	return s.stopStage.Load() == stopPlaying && !s.dialogClosed.Load()
}

// Each INVITE has a distinct Call-ID; the pointer is the map's generation
// token, and this stable digest identifies it in logs without exposing it.
func (s *Streams) generation() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(s.CallID)))[:20]
}

func (s *Streams) cleanupLog() *slog.Logger {
	gen := s.generation()
	return slog.With("device_id", s.DeviceID, "channel_id", s.ChannelID,
		"call_id_hash", gen, "generation", gen, "session_id", s.SessionID)
}

func (g *GB28181API) closePlayMedia(stream *Streams) error {
	if stream.mediaStopped.Load() {
		return nil
	}
	if err := g.stopPlayRTPReceiver(stream); err != nil {
		stream.cleanupLog().Warn("[GB28181][CLEANUP]", "phase", "receiver_stop", "result", "failed", "error", err)
		return err
	}
	stream.mediaStopped.Store(true)
	stream.cleanupLog().Info("[GB28181][CLEANUP]", "phase", "receiver_stop", "media_stopped", true, "result", "ok")
	return nil
}

// cancelCameraSyncs is called with cleanupMu held before a dialog leaves
// playing. Cancellation must reach pending SQL work before media is closed.
func (s *Streams) cancelCameraSyncs() {
	for _, cancel := range s.cameraSyncs {
		cancel(ErrPlaySessionEnded)
	}
	s.cameraSyncs = nil
}

// Incoming BYE and the outgoing transaction share the same cleanup ownership.
func (g *GB28181API) finishPlay(key string, stream *Streams) error {
	stream.cleanupMu.Lock()
	defer stream.cleanupMu.Unlock()
	if current, ok := g.streams.loadStream(key); !ok || current != stream {
		return nil
	}
	stream.cancelCameraSyncs()
	stream.dialogClosed.Store(true)
	if stream.stopStage.Load() != cleanupFailed {
		stream.stopStage.Store(cleanupPending)
	}
	if err := g.closePlayMedia(stream); err != nil {
		// A device-initiated BYE may be the first event to stop this
		// dialog. Even without an HTTP Stop, retry local cleanup.
		if stream.stopDone == nil {
			ctx, done, started := g.startCleanupWorker(stream)
			if started {
				go g.recoverPlayStop(ctx, key, stream, g.stopTiming(), nil, done)
			}
		}
		return fmt.Errorf("%w: %v", stream.Lifecycle(), err)
	}
	stream.stopStage.Store(stopComplete)
	g.streams.streams.CompareAndDelete(key, stream)
	if stream.stopCancel != nil {
		stream.stopCancel()
	}
	stream.cleanupLog().Info("[GB28181][STOP]", "phase", "cleanup_complete", "dialog_closed", true, "media_stopped", true)
	return nil
}

func (g *GB28181API) stopPlay(key string, stream *Streams) error {
	return g.stopPlayWithWait(key, stream, true)
}

func (g *GB28181API) stopPlayWithWait(key string, stream *Streams, wait bool) error {
	stream.cleanupMu.Lock()
	if current, ok := g.streams.loadStream(key); !ok || current != stream {
		stream.cleanupMu.Unlock()
		return nil
	}
	if stream.dialogClosed.Load() {
		stream.cleanupMu.Unlock()
		return g.finishPlay(key, stream)
	}
	if stream.stopStage.Load() != stopPlaying {
		if stream.stopStage.Load() == cleanupFailed && !stream.mediaStopped.Load() {
			if err := g.closePlayMedia(stream); err != nil {
				status := stream.Lifecycle()
				stream.cleanupMu.Unlock()
				return fmt.Errorf("%w: %v", status, err)
			}
		}
		if stream.cleanupExpired && stream.mediaStopped.Load() {
			g.streams.streams.CompareAndDelete(key, stream)
		}
		status := stream.Lifecycle()
		stream.cleanupMu.Unlock()
		return status
	}

	ctx, done, started := g.startCleanupWorker(stream)
	if !started {
		stream.cleanupMu.Unlock()
		return context.Canceled
	}
	timing := g.stopTiming()
	deadline, stopTimer := timing.timer(timing.wait)
	defer stopTimer()
	stream.cancelCameraSyncs()
	stream.stopStage.Store(stopPending)
	log := stream.cleanupLog()
	log.Info("[GB28181][STOP]", "phase", "begin", "stop_state", "stop_pending")
	log.Info("[GB28181][STOP]", "phase", "media_gate_closed")
	mediaErr := g.closePlayMedia(stream)
	stream.cleanupMu.Unlock()

	firstResult := make(chan error, 1)
	go g.recoverPlayStop(ctx, key, stream, timing, firstResult, done)
	if !wait {
		return mediaErr
	}
	var byeErr error
	select {
	case byeErr = <-firstResult:
	case <-ctx.Done():
	case <-deadline:
		stream.stopStage.CompareAndSwap(stopPending, cleanupPending)
		log.Warn("[GB28181][STOP]", "phase", "bye_timeout", "attempt", 1, "media_stopped", stream.mediaStopped.Load(), "dialog_closed", stream.dialogClosed.Load(), "stop_state", stream.Lifecycle().State)
	}
	if stream.stopStage.Load() == stopComplete {
		return nil
	}
	if mediaErr != nil {
		return fmt.Errorf("%w: %v", stream.Lifecycle(), mediaErr)
	}
	if byeErr != nil {
		return fmt.Errorf("%w: %v", stream.Lifecycle(), byeErr)
	}
	return stream.Lifecycle()
}

// startCleanupWorker reserves the worker with cleanupMu held. The caller
// starts it once the initial media stop has been attempted.
func (g *GB28181API) startCleanupWorker(stream *Streams) (context.Context, chan struct{}, bool) {
	parent, ok := g.reserveLifecycleWorker()
	if !ok {
		return nil, nil, false
	}
	ctx, cancel := context.WithCancel(parent)
	stream.stopDone = make(chan struct{})
	stream.stopCancel = cancel
	return ctx, stream.stopDone, true
}

func (g *GB28181API) reserveLifecycleWorker() (context.Context, bool) {
	g.cleanupWorkersMu.Lock()
	defer g.cleanupWorkersMu.Unlock()
	if g.cleanupShutdown {
		return nil, false
	}
	if g.cleanupCtx == nil {
		g.cleanupCtx, g.cleanupCancel = context.WithCancel(context.Background())
	}
	g.cleanupWorkers.Add(1)
	return g.cleanupCtx, true
}

func (g *GB28181API) recoverPlayStop(ctx context.Context, key string, stream *Streams, timing playCleanupTiming, firstResult chan<- error, done chan struct{}) {
	defer g.cleanupWorkers.Done()
	defer close(done)
	defer stream.stopCancel()
	log := stream.cleanupLog()
	if firstResult == nil {
		timing.waitFor(ctx, timing.backoff)
	}
	for attempt := 1; attempt <= 2; attempt++ {
		var err error
		if attempt > 1 && !stream.dialogClosed.Load() && ctx.Err() == nil {
			stream.cleanupMu.Lock()
			if ctx.Err() == nil {
				err = g.closePlayMedia(stream)
			}
			stream.cleanupMu.Unlock()
		}
		if !stream.dialogClosed.Load() && ctx.Err() == nil {
			log.Info("[GB28181][STOP]", "phase", "bye_wait", "attempt", attempt)
			txctx, cancel := context.WithTimeout(ctx, timing.transaction)
			err = g.sendPlayBye(txctx, stream, attempt)
			cancel()
			if err != nil && ctx.Err() == nil {
				log.Warn("[GB28181][STOP]", "phase", "bye_transaction", "attempt", attempt, "result", "unconfirmed", "error", err)
			}
		}
		if stream.dialogClosed.Load() || (err == nil && ctx.Err() == nil) {
			err = g.finishPlay(key, stream)
		}
		if attempt == 1 {
			stream.stopStage.CompareAndSwap(stopPending, cleanupPending)
			if firstResult != nil {
				firstResult <- err
			}
		}
		if ctx.Err() != nil {
			break
		}
		if attempt == 1 {
			log.Warn("[GB28181][STOP]", "phase", "retry_scheduled", "attempt", 2, "error", err)
			if !timing.waitFor(ctx, timing.backoff) {
				break
			}
		}
	}

	stream.cleanupMu.Lock()
	current, exists := g.streams.loadStream(key)
	if !exists || current != stream {
		stream.cleanupMu.Unlock()
		return
	}
	stream.stopStage.Store(cleanupFailed)
	stream.cleanupMu.Unlock()
	log.Warn("[GB28181][CLEANUP]", "phase", "tombstone", "stop_state", "cleanup_failed",
		"media_stopped", stream.mediaStopped.Load(), "dialog_closed", stream.dialogClosed.Load())
	timing.waitFor(ctx, timing.tombstone)
	stream.cleanupMu.Lock()
	defer stream.cleanupMu.Unlock()
	if current, exists := g.streams.loadStream(key); exists && current == stream {
		stream.cleanupExpired = true
		// Keep the session ID available for later Stop calls if the
		// receiver could not be closed.
		if err := g.closePlayMedia(stream); err != nil {
			return
		}
		if g.streams.streams.CompareAndDelete(key, stream) {
			log.Warn("[GB28181][CLEANUP]", "phase", "expire", "dialog_closed", stream.dialogClosed.Load(), "media_stopped", stream.mediaStopped.Load())
		}
	}
}

func (t playCleanupTiming) timer(delay time.Duration) (<-chan time.Time, func()) {
	if t.newTimer != nil {
		return t.newTimer(delay)
	}
	timer := time.NewTimer(delay)
	return timer.C, func() { timer.Stop() }
}

func (t playCleanupTiming) waitFor(ctx context.Context, delay time.Duration) bool {
	deadline, stop := t.timer(delay)
	defer stop()
	select {
	case <-deadline:
		return true
	case <-ctx.Done():
		return false
	}
}

func (g *GB28181API) stopCleanupWorkers() {
	g.cleanupWorkersMu.Lock()
	g.cleanupShutdown = true
	if g.cleanupCancel != nil {
		g.cleanupCancel()
	}
	g.cleanupWorkersMu.Unlock()
	g.cleanupWorkers.Wait()
}

// byeReply identifies an issued transaction without retaining a full SIP message.
type byeReply struct {
	callID, from, to, branch string
	cseq                     uint32
}

func byeReplyKey(msg sip.Message) byeReply {
	if msg.CallID() == nil || msg.CSeq() == nil || msg.CSeq().MethodName != sip.BYE ||
		msg.From() == nil || msg.To() == nil || msg.Via() == nil {
		return byeReply{}
	}
	from, _ := msg.From().Params.Get("tag")
	to, _ := msg.To().Params.Get("tag")
	branch, _ := msg.Via().Params.Get("branch")
	return byeReply{string(*msg.CallID()), from, to, branch, msg.CSeq().SeqNo}
}

// sipgo calls this only for responses with no surviving transaction. A valid
// response may still prove that an old dialog is gone during its recovery TTL.
func (g *GB28181API) handleLatePlayByeResponse(resp *sip.Response) bool {
	reply := byeReplyKey(resp)
	if reply.branch == "" || !byeConfirmsRemoteDialogGone(resp.StatusCode) {
		return false
	}
	matched := false
	g.streams.streams.Range(func(key, value any) bool {
		stream := value.(*Streams)
		if stream.CallID != reply.callID {
			return true
		}
		stream.cleanupMu.Lock()
		matched = stream.byeReplies[0] == reply || stream.byeReplies[1] == reply
		stream.cleanupMu.Unlock()
		if matched {
			stream.cleanupLog().Info("[GB28181][STOP]", "phase", "late_bye_confirmed", "sip_status", resp.StatusCode, "cseq", reply.cseq)
			_ = g.finishPlay(key.(string), stream)
		}
		return !matched
	})
	return matched
}
