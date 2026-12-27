// Shared by the standalone and embedded clients. No DOM or call lifecycle ownership.
const MeetMedia = (() => {
  'use strict';
  function h264Codecs(receiving) {
    const api = receiving ? window.RTCRtpReceiver || window.RTCRtpSender : window.RTCRtpSender;
    const codecs = api?.getCapabilities?.('video')?.codecs;
    return codecs?.filter(c=>c.mimeType.toLowerCase()==='video/h264' && /packetization-mode=1/i.test(c.sdpFmtpLine||'') && /profile-level-id=42e0/i.test(c.sdpFmtpLine||''));
  }
  const videoUnsupported = '浏览器不支持会议所需的 H.264 视频格式，仍可使用音频。';
  function preferH264(transceiver, receiving = false) {
    if (!transceiver.setCodecPreferences) return;
    const compatible = h264Codecs(receiving);
    if (!compatible) return;
    try {
      if (compatible.length) return transceiver.setCodecPreferences(compatible);
    } catch { /* Browser reports capabilities that cannot be selected. */ }
    throw Object.assign(new Error(videoUnsupported), {codecRejected:true});
  }

  function desiredSubscriptions(c, mode, hidden) {
    const {Publications,Participants,SubscriptionLimit} = c.snapshot;
    const ready = (Publications || []).filter(p => p.RTPReady && !c.own.has(p.ID) && !c.disabledTracks.has(p.ID));
    const desired = new Map(ready.filter(p => p.Kind === 'audio').map(p => [p.ID,p]));
    if (mode === 'audio') return desired;
    const maxVideo = mode === 'smooth' ? 2 : mode === 'hd' ? 1 : 8;
    const share = SubscriptionLimit ? Math.floor(SubscriptionLimit / Math.max(1,Participants?.length || 0)) : Infinity;
    const videoShare = c.snapshot.VideoSubscriptionLimit ?
      Math.floor(c.snapshot.VideoSubscriptionLimit / Math.max(1,Participants?.length || 0)) : Infinity;
    const budget = Math.max(0, Math.min(maxVideo, videoShare, share - desired.size));
    const visible = new Set();
    for (const view of c.tileViews.values()) {
      if (!c.visible || c.visible.has(view.tile)) visible.add(view.publication);
    }
    const rank = p => {
      if (c.manualTracks.has(p.ID)) return 0;
      if (hidden) return Infinity;
      if (p.ID === c.mainVideo) return 1;
      if (p.Source === 'screen') return 2;
      return visible.has(p.ID) ? 3 : Infinity;
    };
    const muted = new Set((Participants || []).filter(p => p.Camera === 'muted').map(p => p.ID));
    const videos = ready.filter(p => p.Kind === 'video' && rank(p) < Infinity &&
      (p.Source === 'screen' || c.manualTracks.has(p.ID) || !muted.has(p.ParticipantID)));
    videos.sort((a,b) => rank(a)-rank(b) || Number(c.subscribed.has(b.ID))-Number(c.subscribed.has(a.ID)) || a.ParticipantID.localeCompare(b.ParticipantID));
    let selected = 0;
    for (const p of videos) {
      if (selected >= budget && rank(p) > 1) break;
      desired.set(p.ID,p);
      selected++;
    }
    return desired;
  }


  function networkRate(kbps) { return kbps>=1000?`${(kbps/1000).toFixed(2)} Mbps`:`${kbps.toFixed(0)} kbps`; }
  function networkStats(report,previous) {
    const next=new Map(), all=new Map(), layers=new Map();let sent=0,received=0,sentKnown=false,receivedKnown=false,lost=0,packets=0,lossKnown=false,hasMedia=false,rtt;
    report.forEach(item=>all.set(item.id,item));
    for(const item of all.values()) {
      if(item.type==='transport' && item.selectedCandidatePairId) {
        const pair=all.get(item.selectedCandidatePairId);
        if(Number.isFinite(pair?.currentRoundTripTime) && pair.currentRoundTripTime>=0)rtt=pair.currentRoundTripTime;
      }
      if(item.type!=='inbound-rtp' && item.type!=='outbound-rtp')continue;
      if(item.isRemote || (item.kind && item.kind!=='audio' && item.kind!=='video'))continue;
      hasMedia=true;next.set(item.id,item);const old=previous.get(item.id);
      if(item.type==='outbound-rtp' && item.kind==='video' && typeof item.rid==='string' && item.rid){
        const layer=layers.get(item.rid)||{kbps:0,known:false,framesEncoded:0,hasFrames:false,active:undefined,width:undefined,height:undefined,quality:undefined};
        if(old && Number.isFinite(item.timestamp) && Number.isFinite(old.timestamp) && Number.isFinite(item.bytesSent) && Number.isFinite(old.bytesSent) && item.bytesSent>=old.bytesSent){
          const elapsed=item.timestamp-old.timestamp;if(elapsed>0){layer.kbps+=(item.bytesSent-old.bytesSent)*8/elapsed;layer.known=true;}
        }
        if(Number.isFinite(item.framesEncoded)){layer.framesEncoded+=item.framesEncoded;layer.hasFrames=true;}
        if(Number.isFinite(item.frameWidth)&&item.frameWidth>0)layer.width=item.frameWidth;
        if(Number.isFinite(item.frameHeight)&&item.frameHeight>0)layer.height=item.frameHeight;
        if(typeof item.active==='boolean')layer.active=layer.active===undefined?item.active:layer.active||item.active;
        if(typeof item.qualityLimitationReason==='string'&&item.qualityLimitationReason!=='none')layer.quality=item.qualityLimitationReason;
        layers.set(item.rid,layer);
      }
      if(!old || !Number.isFinite(item.timestamp) || !Number.isFinite(old.timestamp))continue;
      const elapsed=item.timestamp-old.timestamp;if(elapsed<=0)continue;
      const key=item.type==='outbound-rtp'?'bytesSent':'bytesReceived';
      if(Number.isFinite(item[key]) && Number.isFinite(old[key]) && item[key]>=old[key]) {
        const value=(item[key]-old[key])*8/elapsed;
        if(item.type==='outbound-rtp'){sent+=value;sentKnown=true;}else{received+=value;receivedKnown=true;}
      }
      if(item.type==='inbound-rtp' && Number.isFinite(item.packetsReceived) && Number.isFinite(old.packetsReceived) && Number.isFinite(item.packetsLost) && Number.isFinite(old.packetsLost) && item.packetsReceived>=old.packetsReceived) {
        const got=item.packetsReceived-old.packetsReceived, missing=Math.max(0,item.packetsLost-old.packetsLost);
        lost+=missing;packets+=got+missing;lossKnown=true;
      }
    }
    if(rtt===undefined)for(const item of all.values())if(item.type==='candidate-pair' && item.selected===true && Number.isFinite(item.currentRoundTripTime) && item.currentRoundTripTime>=0){rtt=item.currentRoundTripTime;break;}
    const values = {};
    values['network-send']=sentKnown?networkRate(sent):'—';values['network-receive']=receivedKnown?networkRate(received):'—';
    const layerOrder={l:0,m:1,h:2};
    const orderedLayers=[...layers.entries()].sort(([a],[b])=>(layerOrder[a]??3)-(layerOrder[b]??3)||a.localeCompare(b));
    values['network-layers']=orderedLayers.length?orderedLayers.map(([rid,layer])=>`${rid} ${layer.known?networkRate(layer.kbps):'等待采样'}`).join(' · '):'—';
    values['network-layer-state']=orderedLayers.length?orderedLayers.map(([rid,layer])=>`${rid} ${[layer.active===undefined?null:(layer.active?'已启用':'已暂停'),layer.hasFrames?`${layer.framesEncoded} 帧`:null,layer.width&&layer.height?`${layer.width}×${layer.height}`:null,layer.quality?`限制 ${layer.quality}`:null].filter(Boolean).join(' · ')||'无编码统计'}`).join(' / '):'—';
    values['network-loss']=lossKnown&&packets>0?`${(lost*100/packets).toFixed(1)}%`:'—';values['network-rtt']=rtt===undefined?'—':`${(rtt*1000).toFixed(0)} ms`;
    const loss = packets ? lost / packets : undefined;
    values['network-grade'] = loss === undefined && rtt === undefined ? '—'
      : loss >= .05 || rtt >= .4 ? '较差，建议切换流畅或仅接收音频'
      : loss >= .02 || rtt >= .2 ? '一般' : '良好';
    values['network-status']=hasMedia?'每 2 秒更新 · 丢包率为接收方向':'暂无媒体流';
    return {next,values,loss,rtt,sent:sentKnown?Math.round(sent):undefined,received:receivedKnown?Math.round(received):undefined};
  }

  // Sample in two-second windows. Unknown and borderline measurements
  // break the streak, so a single brief improvement cannot restore eight tiles.
  function adaptReceive(previous={}, {loss,rtt}={}) {
    const poor = loss >= .05 || rtt >= .4;
    const good = (loss != null || rtt != null) && !(loss >= .02 || rtt >= .2);
    const badSamples=poor ? (previous.badSamples || 0)+1 : 0;
    const goodSamples=good ? (previous.goodSamples || 0)+1 : 0;
    return {badSamples,goodSamples,low:previous.low ? goodSamples<6 : badSamples>=3};
  }

  return Object.freeze({adaptReceive, h264Codecs, preferH264, videoUnsupported, desiredSubscriptions, networkStats});
})();
