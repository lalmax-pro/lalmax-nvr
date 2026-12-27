// Only counters, relative durations and fixed enums may leave the page.
// Never serialize a peer, RTCStatsReport, snapshot, URL or arbitrary error.
const MeetDiagnostics = (() => {
  'use strict';
  function start() {
    return {start:Date.now(),attempts:0,recovered:0,interruptions:0,recordingPaused:false};
  }
  function recording(call, interrupted) {
    if (interrupted && !call.recordingPaused) call.interruptions++;
    call.recordingPaused=!!interrupted;
  }
  function count(value,scale=1) {
    return Number.isFinite(value) ? Math.max(0,Math.round(value*scale)) : null;
  }
  function report(c,mode) {
    const d=c.diagnostics, net=c.networkSample || {};
    return {
      version:1,
      elapsed_ms:count(Date.now()-d.start),
      first_connection_ms:count(d.connected),
      first_remote_video_ms:count(d.video),
      reconnect_attempts:count(d.attempts),
      reconnect_successes:count(d.recovered),
      last_disconnect:['signaling','media','timeout','other'].includes(d.reason)?d.reason:null,
      recording_interruptions:count(d.interruptions),
      subscriptions:count(c.subscribed.size),
      unavailable:count(c.failedSubscriptions.size),
      receiving:['auto','smooth','audio','hd'].includes(mode)?mode:null,
      connected:c.pc?.connectionState==='connected',
      sample_age_ms:count(Date.now()-c.sampleTime),
      receive_kbps:count(net.received),send_kbps:count(net.sent),
      inbound_loss_percent:count(net.loss,1000)===null ? null : count(net.loss,1000)/10,
      rtt_ms:count(net.rtt,1000)
    };
  }
  function download(c,mode) {
    const blob=new Blob([JSON.stringify(report(c,mode),null,2)],{type:'application/json'});
    const link=document.createElement('a');
    link.download='meet-diagnostics.json';
    link.href=URL.createObjectURL(blob);
    document.body.append(link);
    try { link.click(); }
    finally {
      link.remove();
      setTimeout(()=>URL.revokeObjectURL(link.href),10000);
    }
  }
  return Object.freeze({start,recording,report,download});
})();
