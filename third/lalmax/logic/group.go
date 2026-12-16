package logic

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/q191201771/lalmax/fmp4/hls"

	"github.com/q191201771/lal/pkg/base"
	"github.com/q191201771/lal/pkg/remux"
	"github.com/q191201771/naza/pkg/nazalog"
)

var _ base.ISession = (*subscriberState)(nil)

const (
	SubscriberProtocolLalmax    = "LALMAX"
	SubscriberProtocolWHEP      = "WHEP"
	SubscriberProtocolJessibuca = "JESSIBUCA"
	SubscriberProtocolHTTPFMP4  = "HTTP-FMP4"
	SubscriberProtocolSRT       = "SRT"
)

type Subscriber interface {
	OnMsg(msg base.RtmpMsg)
	OnStop()
}

// 可选接口：订阅者需要区分 GOP 回放和实时帧时实现。
type ReplaySubscriber interface {
	OnReplayStart()
	OnReplayStop()
}

type SubscriberInfo struct {
	SubscriberID string
	Protocol     string
	RemoteAddr   string
}

// Group 只维护 lalmax 侧订阅者和回放缓存，推流状态仍以 lal 为准。
type Group struct {
	uniqueKey      string
	key            StreamKey
	consumers      sync.Map
	hlssvr         *hls.HlsServer
	manager        *ComplexGroupManager
	hookMux        sync.RWMutex
	activeHookKey  StreamKey
	onActiveHook   func(StreamKey)
	stopHookKey    StreamKey
	onStopHook     func(StreamKey)
	gopCache       *GopCache
	gopCacheMux    sync.RWMutex
	lifecycleMux   sync.RWMutex
	stopOnce       sync.Once
	msgMux         sync.Mutex
	audioSource    remux.AudioSource
	activeHookSent bool
	hasVideo       bool
	closed         atomic.Bool
}

type subscriberState struct {
	key          StreamKey
	subscriber   Subscriber
	statProvider SubscriberStatProvider
	hasSendVideo bool
	replayCache  bool
	writeMux     sync.Mutex
	statMux      sync.Mutex
	stopped      atomic.Bool
	lastStatAt   time.Time

	prevReadBytesSum  uint64
	prevWroteBytesSum uint64

	base.StatSession
}

func (s *subscriberState) AppName() string {
	return s.key.AppName
}

func (s *subscriberState) GetStat() base.StatSession {
	if s == nil {
		return base.StatSession{}
	}
	return s.refreshStat(0)
}

func (s *subscriberState) IsAlive() (readAlive bool, writeAlive bool) {
	return true, true
}

func (s *subscriberState) RawQuery() string {
	return ""
}

func (s *subscriberState) StreamName() string {
	return s.key.StreamName
}

func (s *subscriberState) UniqueKey() string {
	return s.SessionId
}

func (s *subscriberState) UpdateStat(intervalSec uint32) {
	if s == nil {
		return
	}
	s.refreshStat(float64(intervalSec))
}

func (s *subscriberState) Url() string {
	return s.key.String()
}

func newGroup(manager *ComplexGroupManager, uniqueKey string, key StreamKey, hlssvr *hls.HlsServer, gopNum, singleGopMaxFrameNum int) *Group {
	group := &Group{
		uniqueKey: uniqueKey,
		key:       key,
		hlssvr:    hlssvr,
		manager:   manager,
		gopCache:  NewGopCache(gopNum, singleGopMaxFrameNum),
	}

	nazalog.Infof("create group, uniqueKey:%s, streamKey:%s", uniqueKey, key.String())

	return group
}

func (group *Group) initHlsSession() {
	if group != nil && group.hlssvr != nil {
		group.hlssvr.NewHlsSessionWithAppName(group.key.AppName, group.key.StreamName)
	}
}

func (group *Group) waitLifecycleIdle() {
	if group == nil {
		return
	}

	group.lifecycleMux.RLock()
	group.lifecycleMux.RUnlock()
}

func (group *Group) Key() StreamKey {
	return group.key
}

func (group *Group) UniqueKey() string {
	return group.uniqueKey
}

func (group *Group) BindStopHook(key StreamKey, onStop func(StreamKey)) {
	if group == nil {
		return
	}

	group.hookMux.Lock()
	group.stopHookKey = key
	group.onStopHook = onStop
	group.hookMux.Unlock()
}

func (group *Group) BindActiveHook(key StreamKey, onActive func(StreamKey)) {
	if group == nil {
		return
	}

	group.hookMux.Lock()
	group.activeHookKey = key
	group.onActiveHook = onActive
	group.hookMux.Unlock()
}

func (group *Group) OnMsg(msg base.RtmpMsg) {
	group.lifecycleMux.RLock()
	if group.closed.Load() {
		group.lifecycleMux.RUnlock()
		return
	}
	defer group.lifecycleMux.RUnlock()

	group.msgMux.Lock()
	group.audioSource.Attach(&msg)
	if group.hlssvr != nil {
		group.hlssvr.OnMsgWithAppName(group.key.AppName, group.key.StreamName, msg)
	}
	hasVideo := group.hasVideo
	shouldNotifyActive := false
	consumers := make([]*subscriberState, 0)
	group.consumers.Range(func(key, value interface{}) bool {
		if c, ok := value.(*subscriberState); ok {
			consumers = append(consumers, c)
		}
		return true
	})

	if !group.hasVideo && msg.IsVideoKeyNalu() {
		group.hasVideo = true
	}
	if !group.activeHookSent && isActiveMediaMsg(msg) {
		group.activeHookSent = true
		shouldNotifyActive = true
	}

	group.gopCacheMux.Lock()
	group.gopCache.Feed(msg)
	group.gopCacheMux.Unlock()
	group.msgMux.Unlock()

	if shouldNotifyActive {
		group.hookMux.RLock()
		activeHookKey := group.activeHookKey
		onActiveHook := group.onActiveHook
		group.hookMux.RUnlock()
		if onActiveHook != nil {
			onActiveHook(activeHookKey)
		}
	}

	for _, c := range consumers {
		group.handleSubscriberMsg(c, msg, hasVideo)
	}
}

// ReplayCachedGopToHls seeds a newly created on-demand HLS session with the
// codec headers and cached GOP before it begins consuming live frames.
func (group *Group) ReplayCachedGopToHls() {
	if group == nil || group.hlssvr == nil {
		return
	}
	group.lifecycleMux.RLock()
	defer group.lifecycleMux.RUnlock()
	if group.closed.Load() {
		return
	}

	group.msgMux.Lock()
	defer group.msgMux.Unlock()
	for _, msg := range group.getGopReplayMessages() {
		group.hlssvr.OnMsgWithAppName(group.key.AppName, group.key.StreamName, msg)
	}
}

func isActiveMediaMsg(msg base.RtmpMsg) bool {
	switch msg.Header.MsgTypeId {
	case base.RtmpTypeIdAudio:
		return !msg.IsAacSeqHeader()
	case base.RtmpTypeIdVideo:
		return !msg.IsVideoKeySeqHeader()
	default:
		return false
	}
}

func (group *Group) OnStop() {
	group.stopOnce.Do(func() {
		group.lifecycleMux.Lock()
		group.closed.Store(true)
		group.audioSource.End()

		if group.hlssvr != nil {
			group.hlssvr.OnStopWithAppName(group.key.AppName, group.key.StreamName)
		}

		consumers := make([]*subscriberState, 0)
		group.consumers.Range(func(key, value interface{}) bool {
			c, ok := value.(*subscriberState)
			if ok {
				consumers = append(consumers, c)
			}
			group.consumers.Delete(key)
			return true
		})
		group.lifecycleMux.Unlock()

		nazalog.Debugf("OnStop, uniqueKey:%s, streamKey:%s", group.uniqueKey, group.key.String())
		for _, c := range consumers {
			c.stopWithNotify()
		}

		if group.manager != nil {
			group.manager.RemoveGroupIfMatch(group.key, group)
		}

		group.hookMux.RLock()
		stopHookKey := group.stopHookKey
		onStopHook := group.onStopHook
		group.hookMux.RUnlock()
		if onStopHook != nil {
			onStopHook(stopHookKey)
		}
	})
}

// AddSubscriberWithSnapshot atomically captures a cached GOP and registers a
// live subscriber without delivering the replay while a per-subscriber lock is
// held. WHEP can play this snapshot on its own goroutine while its OnMsg
// remains nonblocking on the publisher dispatch path. Existing synchronous
// AddSubscriberWithReplay semantics are unchanged for other consumers.
func (group *Group) AddSubscriberWithSnapshot(info SubscriberInfo, subscriber Subscriber) ([]base.RtmpMsg, bool) {
	if info.SubscriberID == "" || subscriber == nil { return nil, false }
	if info.Protocol == "" { info.Protocol = SubscriberProtocolLalmax }
	group.lifecycleMux.RLock()
	defer group.lifecycleMux.RUnlock()
	if group.closed.Load() { return nil, false }

	state := &subscriberState{
		key: group.key, subscriber: subscriber, replayCache: false,
		lastStatAt: time.Now(),
		StatSession: base.StatSession{
			SessionId: info.SubscriberID, Protocol: info.Protocol,
			BaseType: base.SessionBaseTypeSubStr, RemoteAddr: info.RemoteAddr,
			StartTime: time.Now().Format(time.DateTime),
		},
	}
	if provider, ok := subscriber.(SubscriberStatProvider); ok {
		state.statProvider = provider
	}
	// OnMsg feeds GOP cache under msgMux, then dispatches to registered
	// subscribers. The snapshot and subscription therefore share one
	// boundary: all earlier frames are in the snapshot, later frames are live.
	group.msgMux.Lock()
	if _, loaded := group.consumers.Load(info.SubscriberID); loaded {
		group.msgMux.Unlock()
		return nil, false
	}
	snapshot := group.getGopReplayMessages()
	for _, msg := range snapshot {
		if msg.IsVideoKeyNalu() {
			state.hasSendVideo = true
			break
		}
	}
	group.consumers.Store(info.SubscriberID, state)
	group.msgMux.Unlock()
	nazalog.Infof("AddSubscriberWithSnapshot, streamKey:%s, subscriberId:%s, replayMsgs:%d",
		group.key.String(), info.SubscriberID, len(snapshot))
	return snapshot, true
}

func (group *Group) AddSubscriber(info SubscriberInfo, subscriber Subscriber) {
	group.AddSubscriberWithReplay(info, subscriber, true)
}

func (group *Group) AddSubscriberWithReplay(info SubscriberInfo, subscriber Subscriber, replayCache bool) {
	if info.SubscriberID == "" {
		nazalog.Warn("AddSubscriber skipped, subscriber id is empty")
		return
	}
	if info.Protocol == "" {
		info.Protocol = SubscriberProtocolLalmax
	}

	group.lifecycleMux.RLock()
	if group.closed.Load() {
		group.lifecycleMux.RUnlock()
		nazalog.Warnf("AddSubscriber skipped, group is closed, streamKey:%s, subscriberId:%s", group.key.String(), info.SubscriberID)
		return
	}
	defer group.lifecycleMux.RUnlock()

	state := &subscriberState{
		key:          group.key,
		subscriber:   subscriber,
		replayCache:  replayCache,
		lastStatAt:   time.Now(),
		statProvider: nil,
		StatSession: base.StatSession{
			SessionId:  info.SubscriberID,
			Protocol:   info.Protocol,
			BaseType:   base.SessionBaseTypeSubStr,
			RemoteAddr: info.RemoteAddr,
			StartTime:  time.Now().Format(time.DateTime),
		},
	}
	if provider, ok := subscriber.(SubscriberStatProvider); ok {
		state.statProvider = provider
	}

	nazalog.Infof("AddSubscriber, streamKey:%s, subscriberId:%s, protocol:%s", group.key.String(), info.SubscriberID, info.Protocol)
	if replayCache {
		// 保证该订阅者先收到缓存 GOP，再收到实时帧。
		state.writeMux.Lock()
	}
	var replayMsgs []base.RtmpMsg

	group.msgMux.Lock()
	if _, loaded := group.consumers.Load(info.SubscriberID); loaded {
		group.msgMux.Unlock()
		if replayCache {
			state.writeMux.Unlock()
		}
		nazalog.Warnf("AddSubscriber skipped, subscriber already exists, streamKey:%s, subscriberId:%s", group.key.String(), info.SubscriberID)
		return
	}
	group.consumers.Store(info.SubscriberID, state)
	if replayCache {
		replayMsgs = group.getGopReplayMessages()
	}
	group.msgMux.Unlock()

	if replayCache {
		group.replayGopMessagesLocked(state, replayMsgs)
		state.writeMux.Unlock()
	}
}

func (group *Group) AddConsumer(consumerID string, subscriber Subscriber) {
	group.AddSubscriber(SubscriberInfo{SubscriberID: consumerID}, subscriber)
}

func (group *Group) AddConsumerWithReplay(consumerID string, subscriber Subscriber, replayCache bool) {
	group.AddSubscriberWithReplay(SubscriberInfo{SubscriberID: consumerID}, subscriber, replayCache)
}

func (group *Group) StatSubscribers() []base.StatSub {
	out := make([]base.StatSub, 0, 10)
	group.consumers.Range(func(key, value any) bool {
		v, ok := value.(*subscriberState)
		if ok {
			out = append(out, base.Session2StatSub(v))
		}
		return true
	})
	return out
}

func (group *Group) GetAllConsumer() []base.StatSub {
	return group.StatSubscribers()
}

func (group *Group) RemoveSubscriber(subscriberID string) {
	value, ok := group.consumers.LoadAndDelete(subscriberID)
	if ok {
		nazalog.Infof("RemoveSubscriber, streamKey:%s, subscriberId:%s", group.key.String(), subscriberID)
		if c, ok := value.(*subscriberState); ok {
			c.stopWithoutNotify()
		}
	}
}

func (group *Group) RemoveConsumer(consumerID string) {
	group.RemoveSubscriber(consumerID)
}

func (group *Group) GetVideoSeqHeaderMsg() *base.RtmpMsg {
	group.gopCacheMux.RLock()
	defer group.gopCacheMux.RUnlock()
	if group.gopCache.videoheader == nil {
		return nil
	}
	m := group.gopCache.videoheader.Clone()
	return &m
}

func (group *Group) GetAudioSeqHeaderMsg() *base.RtmpMsg {
	group.gopCacheMux.RLock()
	defer group.gopCacheMux.RUnlock()
	if group.gopCache.audioheader == nil {
		return nil
	}
	m := group.gopCache.audioheader.Clone()
	return &m
}

func (group *Group) handleSubscriberMsg(c *subscriberState, msg base.RtmpMsg, hasVideo bool) {
	if c == nil {
		return
	}

	c.writeMux.Lock()
	defer c.writeMux.Unlock()

	if c.stopped.Load() || c.subscriber == nil {
		return
	}

	if msg.Header.MsgTypeId == base.RtmpTypeIdVideo {
		if !c.hasSendVideo {
			if !msg.IsVideoKeyNalu() {
				return
			}
			if v := group.GetVideoSeqHeaderMsg(); v != nil {
				if !c.deliverMsg(*v) {
					return
				}
			}
			if v := group.GetAudioSeqHeaderMsg(); v != nil && v.IsAacSeqHeader() {
				if !c.deliverMsg(*v) {
					return
				}
			}
			c.hasSendVideo = true
		}

		c.deliverMsg(msg)
	} else if msg.Header.MsgTypeId == base.RtmpTypeIdAudio {
		if !hasVideo || c.hasSendVideo {
			c.deliverMsg(msg)
		}
	}
}

func (group *Group) replayGopMessagesLocked(c *subscriberState, msgs []base.RtmpMsg) {
	if c == nil || c.subscriber == nil || c.stopped.Load() || c.hasSendVideo || !c.replayCache {
		return
	}

	if len(msgs) == 0 {
		return
	}

	if replaySubscriber, ok := c.subscriber.(ReplaySubscriber); ok {
		replaySubscriber.OnReplayStart()
		defer replaySubscriber.OnReplayStop()
	}

	for _, msg := range msgs {
		if !c.deliverMsg(msg) {
			return
		}
	}
	c.hasSendVideo = true
}

func (s *subscriberState) deliverMsg(msg base.RtmpMsg) bool {
	if s == nil || s.stopped.Load() || s.subscriber == nil {
		return false
	}

	s.subscriber.OnMsg(msg)
	return !s.stopped.Load() && s.subscriber != nil
}

func (s *subscriberState) refreshStat(intervalSec float64) base.StatSession {
	s.statMux.Lock()
	defer s.statMux.Unlock()

	s.refreshStatSnapshotLocked()

	if intervalSec <= 0 {
		if s.lastStatAt.IsZero() {
			s.lastStatAt = time.Now()
			return s.StatSession
		}
		intervalSec = time.Since(s.lastStatAt).Seconds()
		if intervalSec < 1 {
			return s.StatSession
		}
	}

	s.updateBitrateLocked(intervalSec)
	s.lastStatAt = time.Now()
	return s.StatSession
}

func (s *subscriberState) refreshStatSnapshotLocked() {
	if s.statProvider == nil {
		return
	}

	stat := s.statProvider.GetSubscriberStat()
	if stat.RemoteAddr != "" {
		s.StatSession.RemoteAddr = stat.RemoteAddr
	}
	s.StatSession.ReadBytesSum = stat.ReadBytesSum
	s.StatSession.WroteBytesSum = stat.WroteBytesSum
}

func (s *subscriberState) updateBitrateLocked(intervalSec float64) {
	if intervalSec <= 0 {
		return
	}

	readDiff := diffUint64(s.StatSession.ReadBytesSum, s.prevReadBytesSum)
	writeDiff := diffUint64(s.StatSession.WroteBytesSum, s.prevWroteBytesSum)

	s.StatSession.ReadBitrateKbits = bitrateFromBytes(readDiff, intervalSec)
	s.StatSession.WriteBitrateKbits = bitrateFromBytes(writeDiff, intervalSec)
	s.StatSession.BitrateKbits = s.StatSession.WriteBitrateKbits

	s.prevReadBytesSum = s.StatSession.ReadBytesSum
	s.prevWroteBytesSum = s.StatSession.WroteBytesSum
}

func bitrateFromBytes(bytes uint64, intervalSec float64) int {
	return int(float64(bytes) * 8 / 1024 / intervalSec)
}

func diffUint64(curr, prev uint64) uint64 {
	if curr < prev {
		return curr
	}
	return curr - prev
}

func (s *subscriberState) stopWithNotify() {
	if s == nil {
		return
	}

	s.writeMux.Lock()
	defer s.writeMux.Unlock()

	if s.stopped.Swap(true) {
		return
	}
	if s.subscriber != nil {
		s.subscriber.OnStop()
		s.subscriber = nil
	}
}

func (s *subscriberState) stopWithoutNotify() {
	if s == nil {
		return
	}

	// 不能在这里获取 writeMux：部分订阅者会在 OnMsg 调用栈内主动移除自己。
	// 只标记停止，避免后续投递；订阅者对象随 state 一起释放。
	s.stopped.Store(true)
}

func (group *Group) getGopReplayMessages() []base.RtmpMsg {
	group.gopCacheMux.RLock()
	defer group.gopCacheMux.RUnlock()

	gopCount := group.gopCache.GetGopCount()
	start := group.gopCache.replayStart()
	if start == gopCount {
		return nil
	}

	msgs := make([]base.RtmpMsg, 0, gopCount)
	if v := group.gopCache.videoheader; v != nil {
		msgs = append(msgs, v.Clone())
	}
	if v := group.gopCache.audioheader; v != nil && v.IsAacSeqHeader() {
		msgs = append(msgs, v.Clone())
	}
	announced := false
	for i := start; i < gopCount; i++ {
		for _, item := range group.gopCache.GetGopDataAt(i) {
			if !announced && item.Audio != nil {
				item.Audio.MarkReplay()
				announced = true
			}
			msgs = append(msgs, item.Clone())
		}
	}

	return msgs
}
