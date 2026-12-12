package gb28181

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"github.com/lalmax-pro/lalmax-nvr/internal/media"
)

// The initial RTP receiver must outlive WHEP's 12s video-codec wait.
const initialGB28181RTPTimeout = 25 * time.Second

// PlayInput contains parameters for starting a GB28181 play session.
type PlayInput struct {
	DeviceID     string
	ChannelID    string
	StreamMode   int8   // 0=UDP, 1=TCP passive, 2=TCP active
	InternalID   string // internal stream ID for lalmax
	StreamNumber int    // 码流编号: 0=主码流, 1=子码流 (GB28181-2022)
}

// PlaybackInput contains parameters for starting a GB28181 playback (historical) session.
type PlaybackInput struct {
	DeviceID   string
	ChannelID  string
	StreamMode int8   // 0=UDP, 1=TCP passive, 2=TCP active
	InternalID string // internal stream ID for lalmax
	StartTime  time.Time
	EndTime    time.Time
}

// InviteResult contains the result of a SIP INVITE transaction.
type InviteResult struct {
	LocalIdentity, RemoteIdentity sip.Uri
	SSRC                          string
	CallID                        string
	FromTag                       string
	ToTag                         string
	RemoteURI                     string
	InviteCSeq                    uint32
	Transport                     string
}

// PlaySpeedInput contains parameters for changing playback speed.
type PlaySpeedInput struct {
	DeviceID  string
	ChannelID string
	Speed     float32 // 0.5, 1, 2, 4
}

// PlaySeekInput contains parameters for seeking in playback.
type PlaySeekInput struct {
	DeviceID  string
	ChannelID string
	SeekTime  int64 // seconds from start
}

// PlayPauseInput contains parameters for pausing playback.
type PlayPauseInput struct {
	DeviceID  string
	ChannelID string
}

// StopPlayInput contains parameters for stopping a play session.
type StopPlayInput struct {
	DeviceID  string
	ChannelID string
}

// matchesIncomingBye checks the remote-to-local orientation of the dialog.
func matchesIncomingBye(req *sip.Request, stream *Streams, localID string) bool {
	from, to, call := req.From(), req.To(), req.CallID()
	if from == nil || to == nil || call == nil || stream.CallID == "" || string(*call) != stream.CallID {
		return false
	}
	fromTag, _ := from.Params.Get("tag")
	toTag, _ := to.Params.Get("tag")
	if stream.LocalIdentity.Host != "" && stream.RemoteIdentity.Host != "" && fromTag != "" && toTag != "" {
		return fromTag == stream.ToTag && toTag == stream.FromTag &&
			from.Address.User == stream.RemoteIdentity.User && to.Address.User == stream.LocalIdentity.User
	}
	remoteUser, localUser := from.Address.User, to.Address.User
	if (remoteUser != stream.DeviceID && remoteUser != stream.ChannelID) ||
		(localUser != localID && localUser != stream.ChannelID) {
		return false
	}
	if (fromTag != "" && fromTag != stream.ToTag) || (toTag != "" && toTag != stream.FromTag) {
		return false
	}
	if fromTag == "" || toTag == "" {
		return (remoteUser == stream.DeviceID && localUser == stream.ChannelID) ||
			(stream.DeviceID == stream.ChannelID && remoteUser == stream.DeviceID && localUser == localID)
	}
	return true
}

func (g *GB28181API) handlerBye(req *sip.Request, tx sip.ServerTransaction) {
	status, reason := 481, "Call/Transaction Does Not Exist"
	g.streams.streams.Range(func(key, value any) bool {
		stream := value.(*Streams)
		if !matchesIncomingBye(req, stream, g.cfg.ID) {
			return true
		}
		log := stream.cleanupLog()
		status, reason = 200, "OK"
		if err := g.finishPlay(key.(string), stream); err != nil {
			log.Warn("[GB28181][BYE] RTP cleanup failed", "result", "matched")
		} else {
			log.Info("[GB28181][BYE] dialog closed", "result", "matched")
		}
		return false
	})
	if status == 481 {
		slog.Info("[GB28181][BYE] dialog not found", "result", "unmatched")
	}
	if err := tx.Respond(sip.NewResponseFromRequest(req, status, reason, nil)); err != nil {
		slog.Warn("[GB28181][BYE] response failed", "sip_status", status)
	}
}

// Play explicitly starts or restarts a GB28181 stream.
func (g *GB28181API) Play(in *PlayInput) (string, error) {
	return g.play(in, false, nil)
}

// EnsurePlay reuses an existing session instead of restarting it.
// Media readiness must be checked separately.
func (g *GB28181API) EnsurePlay(in *PlayInput) (string, error) {
	return g.play(in, true, nil)
}

// ErrPlayShared prevents automatic alias changes from evicting viewers.
var ErrPlayShared = errors.New("GB28181 previous stream still has viewers")

// ErrPlayProvisioning means the initial camera configuration has not committed.
var ErrPlayProvisioning = errors.New("gb28181_play_provisioning")

// ErrPlaySessionEnded means this dialog closed or was replaced before the camera write.
var ErrPlaySessionEnded = errors.New("GB28181 SIP dialog ended during setup")

// PreparePlayCamera runs configuration for the selected dialog. All writes
// (including the archive transaction) must use the supplied context.
type PreparePlayCamera func(context.Context, func(context.Context) error) error

// playOwned returns a camera-sync guard for the exact generation selected.
func (g *GB28181API) playOwned(in *PlayInput, reuse bool) (string, PreparePlayCamera, error) {
	var prepare PreparePlayCamera
	ssrc, err := g.play(in, reuse, &prepare)
	return ssrc, prepare, err
}

// preparePlayCamera registers cancellation under the cleanup lock, but runs
// database and CameraManager work outside it. Stop and peer BYE cancel the
// SQL transaction context before closing media. A commit already admitted by
// database/sql can succeed; don't turn that successful write into a stale 409.
func (g *GB28181API) preparePlayCamera(key string, stream *Streams, owned bool, remember func()) PreparePlayCamera {
	return func(ctx context.Context, syncCamera func(context.Context) error) error {
		stream.cleanupMu.Lock()
		if current, ok := g.streams.loadStream(key); !ok || current != stream || !stream.isPlaying() {
			stream.cleanupMu.Unlock()
			return ErrPlaySessionEnded
		}
		syncCtx, cancel := context.WithCancelCause(ctx)
		if stream.cameraSyncs == nil {
			stream.cameraSyncs = make(map[context.Context]context.CancelCauseFunc)
		}
		stream.cameraSyncs[syncCtx] = cancel
		stream.cleanupMu.Unlock()
		defer cancel(nil)

		err := syncCtx.Err()
		if err == nil {
			err = syncCamera(syncCtx)
		}
		stream.cleanupMu.Lock()
		delete(stream.cameraSyncs, syncCtx)
		if err != nil && errors.Is(context.Cause(syncCtx), ErrPlaySessionEnded) {
			err = ErrPlaySessionEnded
		}
		if err == nil && owned {
			stream.configPending.Store(false)
		}
		stream.cleanupMu.Unlock()
		if err == nil && remember != nil {
			remember()
		}
		// Keep configPending set until cleanup starts if the first write
		// failed, so another request cannot reuse a dialog being rolled back.
		if err != nil && owned && stream.configPending.Load() && !errors.Is(err, ErrPlaySessionEnded) {
			return errors.Join(err, g.stopPlay(key, stream))
		}
		return err
	}
}

func (g *GB28181API) play(in *PlayInput, reuseExisting bool, prepare *PreparePlayCamera) (string, error) {
	log := slog.With("device_id", in.DeviceID, "channel_id", in.ChannelID)
	log.Info("starting play", "reuse_existing", reuseExisting)

	ch, ok := g.store.GetChannel(in.DeviceID, in.ChannelID)
	if !ok {
		return "", ErrChannelNotExist
	}

	ch.device.playMutex.Lock()
	defer ch.device.playMutex.Unlock()
	return g.playLocked(ch, in, reuseExisting, prepare, !reuseExisting)
}

// The caller holds the device's playMutex.
func (g *GB28181API) playLocked(ch *Channel, in *PlayInput, reuseExisting bool, prepare *PreparePlayCamera, explicit bool) (string, error) {
	log := slog.With("device_id", in.DeviceID, "channel_id", in.ChannelID)
	if !ch.device.messagingSnapshot().online {
		return "", ErrDeviceOffline
	}

	key := playStreamKey(in.DeviceID, in.ChannelID)
	if in.InternalID == "" {
		in.InternalID = StreamID(in.DeviceID, in.ChannelID)
	}
	existing, hasExisting := g.streams.loadStream(key)
	if hasExisting && existing.stopStage.Load() != stopPlaying {
		if current, present := g.streams.loadStream(key); !present || current != existing {
			hasExisting = false
		} else {
			state := existing.Lifecycle()
			log.Info("[GB28181][PLAY]", "phase", "cleanup_conflict", "old_generation", existing.generation(),
				"blocked_by_cleanup_pending", true, "stop_state", state.State, "result", "blocked")
			return "", state
		}
	}
	if hasExisting && reuseExisting && existing.configPending.Load() {
		return "", ErrPlayProvisioning
	}
	if hasExisting && reuseExisting && existing.InternalID != "" && existing.InternalID != in.InternalID {
		if g.mediaEngine == nil {
			return "", fmt.Errorf("media engine unavailable")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 750*time.Millisecond)
		info, err := g.mediaEngine.GetStream(ctx, existing.InternalID)
		cancel()
		if err != nil {
			return "", fmt.Errorf("query previous media status: %w", err)
		}
		if hasLiveViewers(info) {
			return "", ErrPlayShared
		}
	}
	if hasExisting && reuseExisting && existing.isPlaying() &&
		(existing.InternalID == "" || existing.InternalID == in.InternalID) {
		reuse := func() (string, error) {
			if prepare != nil {
				*prepare = g.preparePlayCamera(key, existing, false, nil)
			}
			return existing.SSRC, nil
		}
		if g.mediaEngine == nil {
			return "", fmt.Errorf("media engine unavailable")
		}
		info, err := g.mediaEngine.GetStream(context.Background(), in.InternalID)
		if err != nil {
			return "", fmt.Errorf("query media status: %w", err)
		}
		// Match the API readiness rule: FPS is a sampled metric and may be
		// zero even while the publisher is delivering frames. Do not tear down
		// a live SIP dialog just because one sampled counter is zero.
		if info != nil && info.Active && info.Publisher != nil &&
			(info.InFPS > 0 || (!info.LastFrameTime.IsZero() &&
				time.Since(info.LastFrameTime) >= 0 && time.Since(info.LastFrameTime) <= 15*time.Second)) {
			g.recoveryAttempts.Delete(key)
			return reuse()
		}
		// Give a newly invited device time to publish before initiating
		// another INVITE. One slow/missing media snapshot is not a fault.
		if !existing.StartedAt.IsZero() && time.Since(existing.StartedAt) < 45*time.Second {
			log.Debug("GB28181 publisher pending; keeping existing session", "session_id", existing.SessionID)
			return reuse()
		}
		if last, ok := g.recoveryAttempts.Load(key); ok {
			if at, ok := last.(time.Time); ok && time.Since(at) < 60*time.Second {
				// Cooldown is a non-fatal state. Return the current session and
				// allow the dashboard to continue polling instead of returning 500.
				log.Debug("GB28181 recovery cooling down", "session_id", existing.SessionID)
				return reuse()
			}
		}
		log.Warn("GB28181 publisher unavailable beyond grace period; restarting", "session_id", existing.SessionID)
	}
	// Never silently downgrade SIP signaling to UDP when transport is unknown.
	// RTP StreamMode is independent and remains unchanged.
	transport := strings.ToUpper(strings.TrimSpace(ch.device.messagingSnapshot().transport))
	if transport != "TCP" && transport != "UDP" {
		log.Warn("[GB28181][PLAY]", "phase", "sip_route", "result", "unavailable")
		return "", fmt.Errorf("GB28181 SIP transport unknown for %s; awaiting REGISTER or a matching signaling route", in.DeviceID)
	}
	if hasExisting {
		if reuseExisting {
			g.recoveryAttempts.Store(key, time.Now())
		}
		if err := g.stopPlay(key, existing); err != nil {
			return "", fmt.Errorf("stop previous RTP receiver: %w", err)
		}
	}

	// Step 1: Open RTP server on lalmax
	if g.mediaEngine == nil {
		return "", fmt.Errorf("media engine unavailable")
	}
	log.Debug("opening RTP server on lalmax")
	protocol := "udp"
	if in.StreamMode == 1 || in.StreamMode == 2 {
		protocol = "tcp"
	}

	ssrc := g.streams.getSSRC(g.cfg.GetDomain())
	rtpReq := media.StartRTPReceiveRequest{
		SSRC:     ssrc,
		StreamID: in.InternalID,
		AppName:  "rtp",
		Protocol: protocol,
		Timeout:  initialGB28181RTPTimeout,
	}
	// Single port mode: use configured port
	if g.cfg.MediaPort > 0 {
		rtpReq.Port = g.cfg.MediaPort
	}

	rtpSession, err := g.mediaEngine.StartRTPReceive(context.Background(), rtpReq)
	if err != nil {
		if strings.Contains(err.Error(), "already exists") || strings.Contains(err.Error(), "-300") {
			log.Info("RTP stream already exists, retrying")
			time.Sleep(500 * time.Millisecond)
			rtpSession, err = g.mediaEngine.StartRTPReceive(context.Background(), rtpReq)
			if err != nil {
				return "", fmt.Errorf("open RTP server failed: %w", err)
			}
		} else {
			return "", fmt.Errorf("open RTP server failed: %w", err)
		}
	}

	// Step 2: Send SIP INVITE
	log.Debug("sending SIP INVITE", "port", rtpSession.Port)
	var stream *Streams
	inviteResult, err := g.sipPlayInvite(ch, in, rtpSession.Port, ssrc, rtpSession.SessionID, func(result *InviteResult) {
		stream = g.trackPlayDialog(key, in.DeviceID, in.ChannelID, in.InternalID, rtpSession.SessionID, result, prepare != nil)
	})
	if err != nil && stream == nil {
		log.Error("INVITE failed", "err", err)
		_ = g.mediaEngine.StopRTPReceive(context.Background(), rtpSession.SessionID)
		return "", err
	}
	if err != nil {
		// The peer confirmed the dialog. Retain both identifiers until
		// the same bounded BYE/receiver cleanup as a normal Stop completes.
		return "", errors.Join(err, g.stopPlayWithWait(key, stream, false))
	}
	if !stream.isPlaying() {
		return "", ErrPlaySessionEnded
	}
	if prepare != nil {
		var remember func()
		if explicit {
			request := *in
			remember = func() {
				dev := ch.device
				dev.playMutex.Lock()
				defer dev.playMutex.Unlock()
				if current, ok := g.streams.loadStream(key); ok && current == stream && current.isPlaying() {
					dev.liveRequests.Store(request.ChannelID, &request)
				}
			}
		}
		*prepare = g.preparePlayCamera(key, stream, true, remember)
	} else if explicit {
		request := *in
		ch.device.liveRequests.Store(in.ChannelID, &request)
	}
	stream.cleanupLog().Info("[GB28181][PLAY]", "phase", "invite", "result", "ok", "stream_id", in.InternalID, "new_generation", stream.generation())
	return inviteResult.SSRC, nil
}

// Playback initiates a GB28181 INVITE for historical video playback.
func (g *GB28181API) Playback(in *PlaybackInput) (string, error) {
	log := slog.With("device_id", in.DeviceID, "channel_id", in.ChannelID,
		"start", in.StartTime.Format(time.RFC3339), "end", in.EndTime.Format(time.RFC3339))
	log.Info("starting playback")

	ch, ok := g.store.GetChannel(in.DeviceID, in.ChannelID)
	if !ok {
		return "", ErrChannelNotExist
	}

	ch.device.playMutex.Lock()
	defer ch.device.playMutex.Unlock()

	if !ch.device.IsOnline {
		return "", ErrDeviceOffline
	}

	// Historical playback replaces explicit live demand, never auto-resume it.
	ch.device.liveRequests.Delete(in.ChannelID)
	ch.device.liveOfflineViewers.Delete(in.ChannelID)
	// Stop existing stream if any
	key := "play:" + in.DeviceID + ":" + in.ChannelID
	if existing, ok := g.streams.loadStream(key); ok {
		log.Debug("stopping existing stream before playback")
		if err := g.stopPlay(key, existing); err != nil {
			return "", err
		}
	}

	// Step 1: Open RTP server on lalmax
	protocol := "udp"
	if in.StreamMode == 1 || in.StreamMode == 2 {
		protocol = "tcp"
	}

	ssrc := g.streams.getSSRC(g.cfg.GetDomain())
	playbackReq := media.StartRTPReceiveRequest{
		SSRC:     ssrc,
		StreamID: in.InternalID,
		AppName:  "rtp",
		Protocol: protocol,
		Timeout:  10 * time.Second,
	}
	// Single port mode: use configured port
	if g.cfg.MediaPort > 0 {
		playbackReq.Port = g.cfg.MediaPort
	}

	rtpSession, err := g.mediaEngine.StartRTPReceive(context.Background(), playbackReq)
	if err != nil {
		if strings.Contains(err.Error(), "already exists") || strings.Contains(err.Error(), "-300") {
			time.Sleep(500 * time.Millisecond)
			rtpSession, err = g.mediaEngine.StartRTPReceive(context.Background(), playbackReq)
			if err != nil {
				return "", fmt.Errorf("open RTP server failed: %w", err)
			}
		} else {
			return "", fmt.Errorf("open RTP server failed: %w", err)
		}
	}

	// Step 2: Send SIP INVITE with Playback mode
	var stream *Streams
	inviteResult, err := g.sipPlaybackInvite(ch, in, rtpSession.Port, ssrc, rtpSession.SessionID, func(result *InviteResult) {
		stream = g.trackPlayDialog(key, in.DeviceID, in.ChannelID, in.InternalID, rtpSession.SessionID, result, false)
	})
	if err != nil && stream == nil {
		log.Error("Playback INVITE failed", "err", err)
		_ = g.mediaEngine.StopRTPReceive(context.Background(), rtpSession.SessionID)
		return "", err
	}
	if err != nil {
		return "", errors.Join(err, g.stopPlayWithWait(key, stream, false))
	}
	if !stream.isPlaying() {
		return "", ErrPlaySessionEnded
	}

	log.Info("playback started", "ssrc", inviteResult.SSRC, "port", rtpSession.Port)
	return inviteResult.SSRC, nil
}

// Publish the complete dialog before ACK, so a BYE arriving immediately
// afterwards can close exactly this receiver. Never reinsert it after ACK.
func (g *GB28181API) trackPlayDialog(key, deviceID, channelID, streamID, sessionID string, result *InviteResult, configPending bool) *Streams {
	stream := &Streams{
		DeviceID: deviceID, ChannelID: channelID, InternalID: streamID,
		SessionID: sessionID, SSRC: result.SSRC, CallID: result.CallID,
		LocalIdentity: result.LocalIdentity, RemoteIdentity: result.RemoteIdentity,
		FromTag: result.FromTag, ToTag: result.ToTag, RemoteURI: result.RemoteURI,
		InviteCSeq: result.InviteCSeq, Transport: result.Transport, StartedAt: time.Now(),
	}
	stream.configPending.Store(configPending)
	g.streams.storeStream(key, stream)
	return stream
}

// PlaySpeed changes the playback speed via SIP INFO.
func (g *GB28181API) PlaySpeed(in *PlaySpeedInput) error {
	key := "play:" + in.DeviceID + ":" + in.ChannelID
	stream, ok := g.streams.loadStream(key)
	if !ok {
		return fmt.Errorf("no active playback for %s:%s", in.DeviceID, in.ChannelID)
	}

	if stream.CallID == "" || stream.RemoteURI == "" {
		return fmt.Errorf("playback session missing dialog info")
	}

	// wvp format: PLAY RTSP/1.0 with Application/MANSRTSP content type
	infoBody := fmt.Sprintf("PLAY RTSP/1.0\r\nCSeq: %d\r\nScale: %.6f\r\n",
		time.Now().Unix()%100000000, in.Speed)

	return g.sendSIPInfo(stream, infoBody, "Application", "MANSRTSP")
}

// PlaySeek seeks to a position in playback via SIP INFO.
func (g *GB28181API) PlaySeek(in *PlaySeekInput) error {
	key := "play:" + in.DeviceID + ":" + in.ChannelID
	stream, ok := g.streams.loadStream(key)
	if !ok {
		return fmt.Errorf("no active playback for %s:%s", in.DeviceID, in.ChannelID)
	}

	if stream.CallID == "" || stream.RemoteURI == "" {
		return fmt.Errorf("playback session missing dialog info")
	}

	// wvp format for seek
	infoBody := fmt.Sprintf("PLAY RTSP/1.0\r\nCSeq: %d\r\nRange: npt=%d.000-\r\n",
		time.Now().Unix()%100000000, in.SeekTime)

	return g.sendSIPInfo(stream, infoBody, "Application", "MANSRTSP")
}

// PlayPause pauses playback via SIP INFO.
func (g *GB28181API) PlayPause(in *PlayPauseInput) error {
	key := "play:" + in.DeviceID + ":" + in.ChannelID
	stream, ok := g.streams.loadStream(key)
	if !ok {
		return fmt.Errorf("no active playback for %s:%s", in.DeviceID, in.ChannelID)
	}

	if stream.CallID == "" || stream.RemoteURI == "" {
		return fmt.Errorf("playback session missing dialog info")
	}

	infoBody := fmt.Sprintf("PAUSE RTSP/1.0\r\nCSeq: %d\r\nPauseTime: now\r\n",
		time.Now().Unix()%100000000)

	return g.sendSIPInfo(stream, infoBody, "Application", "MANSRTSP")
}

// PlayResume resumes playback via SIP INFO.
func (g *GB28181API) PlayResume(in *PlayPauseInput) error {
	key := "play:" + in.DeviceID + ":" + in.ChannelID
	stream, ok := g.streams.loadStream(key)
	if !ok {
		return fmt.Errorf("no active playback for %s:%s", in.DeviceID, in.ChannelID)
	}

	if stream.CallID == "" || stream.RemoteURI == "" {
		return fmt.Errorf("playback session missing dialog info")
	}

	infoBody := fmt.Sprintf("PLAY RTSP/1.0\r\nCSeq: %d\r\nRange: npt=now-\r\n",
		time.Now().Unix()%100000000)

	return g.sendSIPInfo(stream, infoBody, "Application", "MANSRTSP")
}

// sendSIPInfo sends a SIP INFO request to the device for playback control.
func (g *GB28181API) sendSIPInfo(stream *Streams, body string, contentType string, contentSubType string) error {
	dev, ok := g.store.Load(stream.DeviceID)
	if !ok {
		return fmt.Errorf("device not found: %s", stream.DeviceID)
	}

	// Use device address for SIP INFO
	recipient := sip.Uri{
		Scheme: "sip",
		User:   stream.ChannelID,
		Host:   getHost(dev.Address),
		Port:   getPort(dev.Address),
	}

	req := sip.NewRequest(sip.INFO, recipient)
	req.SetBody([]byte(body))
	req.AppendHeader(sip.NewHeader("Content-Type", contentType+"/"+contentSubType))

	// Set Call-ID from the INVITE dialog
	callID := sip.CallIDHeader(stream.CallID)
	req.AppendHeader(&callID)

	// Set From/To with tags from the INVITE dialog
	req.AppendHeader(&sip.FromHeader{
		Address: sip.Uri{Scheme: "sip", User: g.cfg.ID, Host: g.cfg.Host},
		Params:  sip.HeaderParams(sip.NewParams()),
	})
	if stream.FromTag != "" {
		req.From().Params.Add("tag", stream.FromTag)
	}

	req.AppendHeader(&sip.ToHeader{
		Address: sip.Uri{Scheme: "sip", User: stream.ChannelID, Host: getHost(dev.Address)},
		Params:  sip.HeaderParams(sip.NewParams()),
	})
	if stream.ToTag != "" {
		req.To().Params.Add("tag", stream.ToTag)
	}

	stream.cleanupMu.Lock()
	defer stream.cleanupMu.Unlock()
	if !stream.isPlaying() {
		return stream.Lifecycle()
	}
	req.AppendHeader(&sip.CSeqHeader{SeqNo: stream.nextLocalCSeq(), MethodName: sip.INFO})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	slog.Info("[SIP] INFO sending",
		"recipient", recipient.String(),
		"call_id", stream.CallID,
		"from_tag", stream.FromTag,
		"to_tag", stream.ToTag,
		"body", body)

	resp, err := g.client.Do(ctx, req)
	if err != nil {
		slog.Error("[SIP] INFO send failed", "error", err)
		return fmt.Errorf("SIP INFO failed: %w", err)
	}

	slog.Info("[SIP] INFO response", "status", resp.StatusCode, "reason", resp.Reason)
	if !resp.IsSuccess() {
		return fmt.Errorf("SIP INFO rejected: %d %s", resp.StatusCode, resp.Reason)
	}

	return nil
}

// StopPlay stops a GB28181 play session by sending BYE.
func (g *GB28181API) StopPlay(in *StopPlayInput) error {
	key := playStreamKey(in.DeviceID, in.ChannelID)
	if dev, found := g.store.Load(in.DeviceID); found {
		dev.playMutex.Lock()
		defer dev.playMutex.Unlock()
		dev.liveRequests.Delete(in.ChannelID)
		dev.liveOfflineViewers.Delete(in.ChannelID)
	}
	stream, ok := g.streams.loadStream(key)
	if !ok {
		return nil
	}
	return g.stopPlay(key, stream)
}

// stopPlayRTPReceiver is idempotent: an RTP receiver may have timed out
// before its SIP dialog is closed. Only the exact lalmax 1003 condition is
// accepted as "already gone"; transport failures and other errors must block
// a new INVITE so that state cannot silently diverge.
func (g *GB28181API) stopPlayRTPReceiver(stream *Streams) error {
	if stream.SessionID == "" || g.mediaEngine == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := g.mediaEngine.StopRTPReceive(ctx, stream.SessionID)
	if media.IsRTPReceiveSessionNotFound(err) {
		slog.Info("GB28181 RTP receiver already absent; local session can be released",
			"session_id", stream.SessionID, "device_id", stream.DeviceID)
		return nil
	}
	if err != nil {
		return fmt.Errorf("stop RTP receiver: %w", err)
	}
	return nil
}

// A remote SIP 481 means the dialog is already gone, so local cleanup is safe.
func byeConfirmsRemoteDialogGone(status int) bool {
	return status >= 200 && status < 300 || status == 481
}

// nextLocalCSeq is called with cleanupMu held.
func (s *Streams) nextLocalCSeq() uint32 {
	if s.localCSeq == 0 {
		s.localCSeq = s.InviteCSeq
	}
	s.localCSeq++
	return s.localCSeq
}

func (g *GB28181API) sendPlayBye(ctx context.Context, stream *Streams, attempt int) error {
	if stream.CallID == "" || stream.FromTag == "" || stream.ToTag == "" {
		return fmt.Errorf("missing confirmed SIP dialog for %s:%s", stream.DeviceID, stream.ChannelID)
	}
	dev, ok := g.store.Load(stream.DeviceID)
	if !ok {
		return fmt.Errorf("device unavailable for BYE: %s", stream.DeviceID)
	}
	dev.registerWithKeepaliveMutex.Lock()
	address, deviceTransport := dev.Address, dev.Transport
	dev.registerWithKeepaliveMutex.Unlock()
	recipient := sip.Uri{Scheme: "sip", User: stream.ChannelID, Host: getHost(address), Port: getPort(address)}
	if stream.RemoteURI != "" {
		var uri sip.Uri
		if err := sip.ParseUri(stream.RemoteURI, &uri); err == nil {
			recipient = uri
		}
	}
	req := sip.NewRequest(sip.BYE, recipient)
	transport := stream.Transport
	if transport == "" {
		transport = strings.ToUpper(deviceTransport)
	}
	if transport == "TCP" || transport == "UDP" {
		req.SetTransport(transport)
	}
	req.AppendHeader(&sip.FromHeader{Address: sip.Uri{Scheme: "sip", User: g.cfg.ID, Host: g.cfg.Host}, Params: sip.HeaderParams(sip.NewParams())})
	req.From().Params.Add("tag", stream.FromTag)
	req.AppendHeader(&sip.ToHeader{Address: sip.Uri{Scheme: "sip", User: stream.ChannelID, Host: getHost(address)}, Params: sip.HeaderParams(sip.NewParams())})
	req.To().Params.Add("tag", stream.ToTag)
	if stream.LocalIdentity.Host != "" {
		req.From().Address = stream.LocalIdentity
	}
	if stream.RemoteIdentity.Host != "" {
		req.To().Address = stream.RemoteIdentity
	}
	callID := sip.CallIDHeader(stream.CallID)
	req.AppendHeader(&callID)
	if g.client == nil {
		return fmt.Errorf("SIP BYE client unavailable")
	}
	req.SetBody(nil)
	stream.cleanupMu.Lock()
	if stream.dialogClosed.Load() || ctx.Err() != nil {
		stream.cleanupMu.Unlock()
		return context.Canceled
	}
	req.AppendHeader(&sip.CSeqHeader{SeqNo: stream.nextLocalCSeq(), MethodName: sip.BYE})
	if err := sipgo.ClientRequestBuild(g.client, req); err != nil {
		stream.cleanupMu.Unlock()
		return err
	}
	reply := byeReplyKey(req)
	stream.byeReplies[attempt-1] = reply
	stream.cleanupMu.Unlock()

	stream.cleanupLog().Info("[GB28181][STOP]", "phase", "bye_send", "attempt", attempt, "cseq", reply.cseq)
	resp, err := g.client.Do(ctx, req)
	if err != nil {
		return fmt.Errorf("SIP BYE: %w", err)
	}
	if resp == nil || reply.branch == "" || reply != byeReplyKey(resp) {
		return fmt.Errorf("SIP BYE response does not match dialog")
	}
	if !byeConfirmsRemoteDialogGone(resp.StatusCode) {
		return fmt.Errorf("SIP BYE rejected: %d", resp.StatusCode)
	}
	stream.cleanupLog().Info("[GB28181][STOP]", "phase", "bye_confirmed", "attempt", attempt, "sip_status", resp.StatusCode)
	return nil
}

func (g *GB28181API) sipPlayInvite(ch *Channel, in *PlayInput, port int, ssrc, sessionID string, confirmed func(*InviteResult)) (*InviteResult, error) {
	ipStr := g.cfg.MediaIP

	body := buildPlaySDP(in.DeviceID, ch.ChannelID, ipStr, port, in.StreamMode, ssrc, false, time.Time{}, time.Time{}, in.StreamNumber)

	dev := ch.device
	recipient := sip.Uri{
		Scheme: "sip",
		User:   ch.ChannelID,
		Host:   getHost(dev.Address),
		Port:   getPort(dev.Address),
	}

	slog.Info("[SIP] INVITE preparing",
		"device_id", in.DeviceID,
		"channel_id", ch.ChannelID,
		"recipient", recipient.String(),
		"media_ip", ipStr,
		"media_port", port,
		"ssrc", ssrc,
		"stream_mode", in.StreamMode,
	)

	req := sip.NewRequest(sip.INVITE, recipient)
	req.SetBody(body)
	req.AppendHeader(sip.NewHeader("Content-Type", "application/sdp"))
	req.AppendHeader(sip.NewHeader("Subject",
		fmt.Sprintf("%s:%s,%s:%s", ch.ChannelID, ssrc, g.cfg.ID, "0")))

	return g.doInvite(req, ch, ssrc, sessionID, confirmed)
}

func (g *GB28181API) sipPlaybackInvite(ch *Channel, in *PlaybackInput, port int, ssrc, sessionID string, confirmed func(*InviteResult)) (*InviteResult, error) {
	ipStr := g.cfg.MediaIP

	// Playback doesn't support stream number, always use 0
	body := buildPlaySDP(in.DeviceID, ch.ChannelID, ipStr, port, in.StreamMode, ssrc, true, in.StartTime, in.EndTime, 0)

	dev := ch.device
	recipient := sip.Uri{
		Scheme: "sip",
		User:   ch.ChannelID,
		Host:   getHost(dev.Address),
		Port:   getPort(dev.Address),
	}

	slog.Info("[SIP] Playback INVITE preparing",
		"device_id", in.DeviceID,
		"channel_id", ch.ChannelID,
		"recipient", recipient.String(),
		"media_ip", ipStr,
		"media_port", port,
		"ssrc", ssrc,
		"start_time", in.StartTime,
		"start_time_unix", in.StartTime.Unix(),
		"end_time", in.EndTime,
		"end_time_unix", in.EndTime.Unix(),
	)
	slog.Info("[SIP] Playback SDP", "sdp", string(body))

	req := sip.NewRequest(sip.INVITE, recipient)
	req.SetBody(body)
	req.AppendHeader(sip.NewHeader("Content-Type", "application/sdp"))
	req.AppendHeader(sip.NewHeader("Subject",
		fmt.Sprintf("%s:%s,%s:%s", ch.ChannelID, ssrc, g.cfg.ID, "0")))

	return g.doInvite(req, ch, ssrc, sessionID, confirmed)
}

func (g *GB28181API) doInvite(req *sip.Request, ch *Channel, ssrc, sessionID string, confirmed func(*InviteResult)) (*InviteResult, error) {
	// Use the transport established during the device's REGISTER.
	transport := strings.ToUpper(ch.device.Transport)
	slog.Info("[SIP] INVITE transport diagnostic",
		"channel_id", ch.ChannelID,
		"device_id", ch.device.DeviceID,
		"device_transport", ch.device.Transport,
		"selected_transport", transport,
		"device_address", ch.device.Address,
		"request_transport", req.Transport(),
	)
	if transport == "TCP" || transport == "UDP" {
		req.SetTransport(transport)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	slog.Info("[SIP] INVITE sending", "recipient", req.Recipient.String(), "transport", req.Transport())

	tx, err := g.client.TransactionRequest(ctx, req)
	if err != nil {
		slog.Error("[SIP] INVITE send failed", "error", err)
		return nil, fmt.Errorf("INVITE send failed: %w", err)
	}
	defer tx.Terminate()

	for {
		select {
		case res := <-tx.Responses():
			slog.Info("[SIP] INVITE response received",
				"status_code", res.StatusCode,
				"reason", res.Reason,
			)
			if res.IsProvisional() {
				slog.Debug("[SIP] INVITE provisional response", "status", res.StatusCode)
				continue
			}
			if res.IsSuccess() {
				slog.Info("[SIP] INVITE success - preparing ACK")

				// Get Contact from 200 OK for ACK destination
				ackRecipient := req.Recipient
				remoteURI := req.Recipient.String()
				if contact := res.GetHeader("Contact"); contact != nil {
					var contactUri sip.Uri
					if err := sip.ParseUri(contact.Value(), &contactUri); err == nil {
						ackRecipient = contactUri
						remoteURI = contact.Value()
						slog.Info("[SIP] ACK using Contact from 200 OK", "contact", contact.Value())
					} else {
						slog.Warn("[SIP] Failed to parse Contact URI", "error", err)
					}
				}

				ack := sip.NewRequest(sip.ACK, ackRecipient)
				ack.SetTransport(req.Transport())
				ack.AppendHeader(sip.HeaderClone(req.From()))
				ack.AppendHeader(sip.HeaderClone(res.To()))
				ack.AppendHeader(sip.HeaderClone(req.CallID()))
				cseq := *req.CSeq()
				cseq.MethodName = sip.ACK
				ack.AppendHeader(&cseq)

				negotiated := responseSSRC(res.Body(), ssrc)
				var updateErr error
				offeredNum, _ := strconv.ParseUint(ssrc, 10, 32)
				negotiatedNum, _ := strconv.ParseUint(negotiated, 10, 32)
				if offeredNum != negotiatedNum {
					if updater, ok := g.mediaEngine.(interface {
						UpdateRTPReceiveSSRC(context.Context, string, uint32) error
					}); ok {
						updateErr = updater.UpdateRTPReceiveSSRC(ctx, sessionID, uint32(negotiatedNum))
					} else {
						updateErr = fmt.Errorf("media engine does not support negotiated SSRC updates")
					}
				}

				// Extract dialog info for later use (speed/seek)
				callID := ""
				if h := req.CallID(); h != nil {
					callID = h.Value()
				}
				fromTag, _ := req.From().Params.Get("tag")
				toTag, _ := res.To().Params.Get("tag")

				// Parse SDP from response to get media info
				if len(res.Body()) > 0 {
					slog.Info("[SIP] INVITE response SDP", "body", string(res.Body()))
				}

				slog.Info("[SIP] INVITE completed", "ssrc", ssrc)
				inviteSeq := uint32(0)
				if h := req.CSeq(); h != nil {
					inviteSeq = h.SeqNo
				}
				result := &InviteResult{
					SSRC:           negotiated,
					LocalIdentity:  req.From().Address,
					RemoteIdentity: res.To().Address,
					CallID:         callID,
					FromTag:        fromTag,
					ToTag:          toTag,
					RemoteURI:      remoteURI,
					InviteCSeq:     inviteSeq,
					Transport:      req.Transport(),
				}
				confirmed(result)
				slog.Info("[SIP] ACK sending", "to", ackRecipient.String())
				var ackErr error
				if err := g.client.WriteRequest(ack); err != nil {
					ackErr = fmt.Errorf("ACK send failed: %w", err)
					slog.Error("[SIP] ACK send failed", "error", err)
				} else {
					slog.Info("[SIP] ACK sent successfully")
				}
				if updateErr != nil {
					updateErr = fmt.Errorf("update RTP receiver SSRC (external lalmax must support /api/ctrl/update_rtp_pub_ssrc): %w", updateErr)
				}
				return result, errors.Join(updateErr, ackErr)
			}
			slog.Warn("[SIP] INVITE rejected", "status", res.StatusCode, "reason", res.Reason)
			return nil, fmt.Errorf("INVITE rejected: %d %s", res.StatusCode, res.Reason)
		case <-ctx.Done():
			slog.Error("[SIP] INVITE timeout")
			return nil, fmt.Errorf("INVITE timeout")
		}
	}
}

func responseSSRC(body []byte, offered string) string {
	for _, line := range strings.Split(string(body), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "y="); ok {
			if n, err := strconv.ParseUint(v, 10, 32); err == nil && n != 0 {
				return v
			}
		}
	}
	return offered
}

func buildPlaySDP(deviceID, channelID, ip string, port int, streamMode int8, ssrc string, playback bool, startTime, endTime time.Time, streamNumber int) []byte {
	protocol := "RTP/AVP"
	if streamMode == 1 || streamMode == 2 {
		protocol = "TCP/RTP/AVP"
	}

	name := "Play"
	if playback {
		name = "Playback"
	}

	// Build SDP following GB28181 standard format
	lines := []string{
		"v=0",
		fmt.Sprintf("o=%s 0 0 IN IP4 %s", deviceID, ip),
		fmt.Sprintf("s=%s", name),
		fmt.Sprintf("c=IN IP4 %s", ip),
	}

	// Timing line
	if playback {
		lines = append(lines, fmt.Sprintf("t=%d %d", startTime.Unix(), endTime.Unix()))
	} else {
		lines = append(lines, "t=0 0")
	}

	// Media line - only use payload type 96 (PS) for better compatibility
	lines = append(lines, fmt.Sprintf("m=video %d %s 96", port, protocol))
	lines = append(lines, "a=recvonly")
	lines = append(lines, "a=rtpmap:96 PS/90000")

	// TCP mode attributes
	if streamMode == 1 {
		lines = append(lines, "a=setup:passive")
		lines = append(lines, "a=connection:new")
	} else if streamMode == 2 {
		lines = append(lines, "a=setup:active")
		lines = append(lines, "a=connection:new")
	}

	// GB28181 specific: SSRC in y= line
	lines = append(lines, fmt.Sprintf("y=%s", ssrc))

	// f= line (media description with stream number for GB28181-2022)
	// Format: f= v/编码格式/分辨率/帧率/码率类型/码率大小 a/编码格式/码率大小/采样率
	// streamnumber: 0=主码流, 1=子码流
	if streamNumber > 0 {
		lines = append(lines, fmt.Sprintf("f= v/2/1///a/1///"))
	} else {
		lines = append(lines, "f=")
	}

	return []byte(strings.Join(lines, "\r\n") + "\r\n")
}

func getHost(addr string) string {
	if host, _, err := net.SplitHostPort(addr); err == nil {
		return host
	}
	return addr
}

func getPort(addr string) int {
	if _, portStr, err := net.SplitHostPort(addr); err == nil {
		var p int
		fmt.Sscanf(portStr, "%d", &p)
		if p > 0 {
			return p
		}
	}
	return 5060
}
