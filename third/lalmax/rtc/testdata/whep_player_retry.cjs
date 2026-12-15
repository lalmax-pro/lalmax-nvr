// Exercise the actual embedded player with deterministic timers and WebRTC stubs.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
const script = fs.readFileSync(0, 'utf8');

const flush = () => new Promise(resolve => setImmediate(resolve));
const url = 'http://localhost/webrtc/whep?app_name=live&streamid=stream101&token=example';

function start(responses, debug = false) {
  const timers = new Map();
  const intervals = new Map();
  const events = new Map();
  const peers = [];
  const requests = [];
  const video = {srcObject: null, play: () => Promise.resolve()};
  const message = {hidden: true};
  const status = {style: {}};
  let timerId = 0;
  let answered;

  class Peer {
    constructor() {
      this.iceGatheringState = 'complete';
      peers.push(this);
    }
    addTransceiver() {}
    async createOffer() { return {sdp: 'offer-' + peers.length}; }
    async setLocalDescription(offer) { this.localDescription = offer; }
    async setRemoteDescription(answer) { answered = answer.sdp; }
    getReceivers() { return []; }
    close() { this.closed = true; }
  }
  const location = new URL(url + (debug ? '&debug=1' : ''));
  vm.runInNewContext(script, {
    document: {getElementById: id => ({video, 'playback-error': message, status}[id])},
    window: {addEventListener: (type, callback) => events.set(type, callback)},
    location, URLSearchParams, AbortController,
    RTCPeerConnection: Peer,
    MediaStream: class {
      getTracks() { return []; }
      getVideoTracks() { return []; }
    },
    fetch: async (target, options) => {
      assert.equal(target, location.href);
      assert.equal(options.method, 'POST');
      requests.push(options);
      const code = responses.shift();
      assert.notEqual(code, undefined, 'unexpected WHEP POST');
      if (typeof code === 'function') return code(options.signal);
      return {ok: code === 201, status: code, text: async () => code === 201 ? 'answer' : 'detail'};
    },
    setTimeout: (cb, delay) => {
      timers.set(++timerId, {cb, delay});
      return timerId;
    },
    clearTimeout: id => timers.delete(id),
    setInterval: (cb, delay) => {
      intervals.set(++timerId, {cb, delay});
      return timerId;
    },
    clearInterval: id => intervals.delete(id)
  });

  return {
    timers, intervals, events, peers, requests, message, status,
    get answer() { return answered; },
    async retry(expectedDelay) {
      assert.equal(timers.size, 1, 'expected a single queued retry');
      const [[id, timer]] = timers;
      assert.equal(timer.delay, expectedDelay);
      timers.delete(id);
      timer.cb();
      await flush();
    }
  };
}

async function main() {
  const recovery = start([404, 404, 404, 404, 404, 201]);
  await flush();
  assert.equal(recovery.message.hidden, false);
  assert.match(recovery.message.textContent, /正在自动重试/);
  assert.notEqual(recovery.status.style.display, 'block');
  for (const delay of [2000, 4000, 8000, 15000, 15000]) {
    assert.ok(recovery.peers.every(peer => peer.closed), 'close failed peer before retry');
    assert.equal(recovery.intervals.size, 0);
    await recovery.retry(delay);
  }
  assert.deepEqual(recovery.requests.map(request => request.body),
    ['offer-1', 'offer-2', 'offer-3', 'offer-4', 'offer-5', 'offer-6']);
  assert.equal(recovery.answer, 'answer');
  assert.equal(recovery.message.hidden, true);
  assert.equal(recovery.timers.size, 0);
  assert.equal(recovery.intervals.size, 1);
  recovery.events.get('pagehide')();
  assert.equal(recovery.intervals.size, 0);
  assert.ok(recovery.peers.every(peer => peer.closed));

  for (const code of [401, 403]) {
    const denied = start([404, code], true);
    await flush();
    assert.match(denied.status.textContent, /WHEP HTTP 404/);
    await denied.retry(2000);
    assert.equal(denied.message.hidden, false);
    assert.match(denied.message.textContent, /没有播放权限/);
    assert.match(denied.status.textContent, new RegExp('WHEP HTTP ' + code));
    assert.equal(denied.timers.size, 0, 'authorization errors must not retry');
  }

  const waiting = start([404, 201]);
  await flush();
  assert.equal(waiting.timers.size, 1);
  waiting.events.get('pagehide')();
  assert.equal(waiting.timers.size, 0, 'leaving the page must cancel the queued retry');
  waiting.events.get('pageshow')({persisted: true});
  await flush();
  assert.equal(waiting.answer, 'answer', 'restoring from browser history resumes playback');

  const inflight = start([signal => new Promise((_, reject) => {
    signal.addEventListener('abort', () => reject(signal.reason), {once: true});
  })]);
  await flush();
  assert.equal(inflight.requests.length, 1);
  inflight.events.get('pagehide')();
  await flush();
  assert.equal(inflight.requests[0].signal.aborted, true);
  assert.ok(inflight.peers[0].closed);
  assert.equal(inflight.message.hidden, true);
  assert.equal(inflight.timers.size, 0);
}

main().catch(error => {
  console.error(error);
  process.exitCode = 1;
});
