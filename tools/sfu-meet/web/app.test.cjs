const test = require('node:test');
const assert = require('node:assert/strict');
const vm = require('node:vm');
const fs = require('node:fs');
const path = require('node:path');
const meetScript = ['media.js','replay.js','center.js','diagnostics.js','app.js'].map(name =>
  fs.readFileSync(path.join(__dirname, '../../../internal/sfumeetui/web', name), 'utf8')
).join('\n');

// Exercise the actual page event handlers with a screen track that ends while
// the server is still acknowledging its publication.
test('screen stopped during publication is removed without leaving the room', async () => {
  const elements = new Map();
  function element(id) {
    if (!elements.has(id)) elements.set(id, {
      id, checked: false, disabled: false, hidden: true, value: '', textContent: '',
      listeners: {}, classList: { toggle() {} },
      addEventListener(type, fn) { this.listeners[type] = fn; },
      setAttribute() {}, querySelector() { return element('badge-label'); },
      replaceChildren() {}, append() {}, remove() {},
    });
    return elements.get(id);
  }
  const track = { kind: 'video', id: 'screen-track', readyState: 'live', stop() { this.readyState = 'ended'; } };
  const stream = { getTracks: () => [track], getVideoTracks: () => [track] };
  const commands = [];
  let socket;
  class Socket {
    static OPEN = 1;
    constructor() { this.readyState = 1; socket = this; setImmediate(() => this.onmessage({ data: JSON.stringify({ type: 'snapshot', snapshot: { Participants: [], Publications: [] } }) })); }
    send(data) {
      const msg = JSON.parse(data); commands.push(msg.type);
      if (msg.type === 'publish') {
        track.readyState = 'ended'; track.onended();
        setImmediate(() => this.onmessage({ data: JSON.stringify({ type: 'result', id: msg.id, publication: { ID: 'screen-publication' } }) }));
      } else setImmediate(() => this.onmessage({ data: JSON.stringify({ type: 'result', id: msg.id, sdp: 'answer' }) }));
    }
    close() { this.readyState = 3; }
  }
  class Peer {
    constructor() { this.iceGatheringState = 'complete'; this.connectionState = 'connected'; this.senders = []; }
    createDataChannel() {} async createOffer() { return { sdp: 'offer' }; }
    async setLocalDescription() { this.localDescription = { sdp: 'offer' }; }
    async setRemoteDescription() {} close() {}
    addTransceiver(track, init) { assert.equal(init.direction, 'sendonly'); const sender = {track}; this.senders.push(sender); return {sender}; }
    removeTrack(sender) { this.senders = this.senders.filter(s => s !== sender); }
  }
  const context = {
    document: { getElementById: element, createElement: () => element('created') },
    window: { addEventListener() {} }, location: { protocol: 'http:', host: '127.0.0.1' },
    navigator: { mediaDevices: { getDisplayMedia: async () => stream } },
    fetch: async () => ({ ok: true }), WebSocket: Socket, RTCPeerConnection: Peer,
    MediaStream: class { constructor(tracks) { this.tracks = tracks; } },
    setTimeout, clearTimeout, Map, Promise, Error,
  };
  vm.runInNewContext(meetScript, context);
  element('join-form').listeners.submit({ preventDefault() {} });
  const waitFor = async predicate => {
    for (let i = 0; i < 100; i++) { if (predicate()) return; await new Promise(resolve => setTimeout(resolve, 5)); }
    assert.fail('operation timed out');
  };
  await waitFor(() => !element('share').disabled && commands.includes('offer'));
  await element('share').listeners.click();
  assert.deepEqual(commands, ['offer', 'publish', 'unpublish', 'offer']);
  assert.equal(element('share-label').textContent, '共享屏幕');
  assert.equal(element('leave').disabled, false);
  assert.equal(socket.readyState, Socket.OPEN);
  element('leave').listeners.click();
});

async function remoteMeeting(options = {}) {
  class Element {
    constructor(id = '') { this.id=id; this.children=[]; this.listeners={}; this.attributes={}; this.disabled=false; this.hidden=true; this.checked=false; this.value=''; this.textContent=''; this.classList={ toggle() {} }; }
    addEventListener(type, fn) { this.listeners[type]=fn; }
    setAttribute(name, value) { this.attributes[name]=value; }
    querySelector() { return new Element(); }
    replaceChildren(...children) { this.children=children; }
    append(...children) {
      this.children.push(...children);
      for (const child of children) if (child instanceof Element) child.parent = this;
    }
    remove() {
      if (this.parent) this.parent.children = this.parent.children.filter(node => node !== this);
    }
    play() { this.playCalls=(this.playCalls||0)+1; return Promise.resolve(); }
  }
  const elements=new Map();
  const element=id=>{ if(!elements.has(id))elements.set(id,new Element(id)); return elements.get(id); };
  const commands=[]; let socket, peers=0, peer, remoteVideo;
  class Socket {
    static OPEN=1;
    constructor() { socket=this; this.readyState=1; setImmediate(()=>this.snapshot([])); }
    snapshot(publications) { this.onmessage({data:JSON.stringify({type:'snapshot',snapshot:{Participants:[{ID:'remote',Name:'远端'}],Publications:publications}})}); }
    send(data) {
      const msg=JSON.parse(data);
      commands.push(msg);
      const error=this.reject?.(msg);
      setImmediate(()=>this.onmessage({data:JSON.stringify({type:'result',id:msg.id,sdp:'answer',error})}));
    }
    close() { this.readyState=3; }
  }
  class Peer {
    constructor() { peers++;peer=this;this.iceGatheringState='complete';this.connectionState='connected'; }
    createDataChannel() {} async createOffer() { return {sdp:'offer'}; }
    async setLocalDescription() { this.localDescription={sdp:'offer'}; } async setRemoteDescription() {}
    addTransceiver() { return this.transceiver={stop() {}}; } close() {}
  }
  const context={...options,document:{...options.document,getElementById:element,createElement:tag=>{const value=new Element();if(tag==='video')remoteVideo=value;return value;}},window:{addEventListener(){}},location:{protocol:'http:',host:'127.0.0.1'},navigator:{},fetch:async()=>({ok:true}),WebSocket:Socket,RTCPeerConnection:Peer,MediaStream:class{},setTimeout,clearTimeout,Map,Set,Promise,Error};
  vm.runInNewContext(meetScript,context);
  element('join-form').listeners.submit({preventDefault(){}});
  const waitFor=async predicate=>{for(let i=0;i<100;i++){if(predicate())return;await new Promise(resolve=>setTimeout(resolve,5));}assert.fail('operation timed out');};
  await waitFor(()=>!element('share').disabled);
  const publication={ID:'remote-video-id',ParticipantID:'remote',Source:'camera',Kind:'video',Codec:'video/H264',RTPReady:true};
  return {socket,commands,element,peer,publication,waitFor,document:context.document,peers:()=>peers,remoteVideo:()=>remoteVideo};
}

test('remote tracks can be unsubscribed and resubscribed without reconnecting', async () => {
  const {socket,commands,element,peer,publication,waitFor,peers,remoteVideo}=await remoteMeeting();
  socket.snapshot([publication]);
  await waitFor(()=>commands.filter(c=>c.type==='subscribe').length===1 && commands.filter(c=>c.type==='offer').length===2);
  peer.ontrack({transceiver:peer.transceiver,track:{kind:'video'}});
  assert.equal(remoteVideo().muted,true,'video-only remote tracks must autoplay muted');
  assert.equal(remoteVideo().playCalls,1,'remote video must resume after being mounted');
  socket.snapshot([publication]);
  assert.equal(remoteVideo().playCalls,1,'an unchanged snapshot must not detach active video');
  let button=element('track-list').children[0].children[1];
  assert.equal(button.textContent,'取消订阅');
  button.listeners.click();
  await waitFor(()=>commands.filter(c=>c.type==='unsubscribe').length===1 && commands.filter(c=>c.type==='offer').length===3 && !element('track-list').children[0].children[1].disabled);
  button=element('track-list').children[0].children[1];
  assert.equal(button.textContent,'订阅');
  socket.snapshot([publication]);
  await new Promise(resolve=>setTimeout(resolve,10));
  assert.equal(commands.filter(c=>c.type==='subscribe').length,1,'snapshot must respect the user preference');
  button=element('track-list').children[0].children[1];button.listeners.click();
  await waitFor(()=>commands.filter(c=>c.type==='subscribe').length===2 && commands.filter(c=>c.type==='offer').length===4);
  assert.equal(peers(),1,'switching subscriptions must not reconnect');
  element('leave').listeners.click();
});

for (const action of ['subscribe','unsubscribe']) test(`a rejected ${action} stays in the call and retries only on request`, async () => {
  const {socket,commands,element,publication,waitFor,peers}=await remoteMeeting();
  const other={...publication,ID:'healthy-audio',Kind:'audio',Source:'microphone',Codec:'audio/opus'};
  const row=()=>element('track-list').children[0];
  const toggle=()=>row().children[1];
  const attempts=()=>commands.filter(c=>c.type===action && c.publication_id===publication.ID).length;
  const subscribing=action==='subscribe';
  const label=subscribing?'订阅':'取消订阅';
  socket.reject=msg=>msg.type===action && msg.publication_id===publication.ID
    ? (subscribing?'operation_failed':'forbidden') : undefined;
  socket.snapshot([publication,other]);
  if(!subscribing){
    await waitFor(()=>commands.filter(c=>c.type==='offer').length===2 && !toggle().disabled);
    toggle().listeners.click();
  }
  await waitFor(()=>element('leave').disabled || toggle().textContent.includes('重试'));
  assert.equal(element('leave').disabled,false,'rejecting a single subscription must not disconnect the call');
  assert.equal(toggle().textContent,'重试'+label);
  assert.equal(toggle().attributes['aria-pressed'],String(!subscribing));
  assert.ok(row().children[0].children[1].textContent.includes(label+'失败'));
  socket.snapshot([publication,other,{...other,ID:'another-audio'}]);
  await waitFor(()=>commands.some(c=>c.type==='subscribe' && c.publication_id==='another-audio'));
  assert.equal(attempts(),1,'snapshots must not trigger repeated failed requests');
  assert.equal(commands.filter(c=>c.publication_id===other.ID).length,1,'a healthy track remains subscribed');
  socket.reject=null;
  toggle().listeners.click();
  await waitFor(()=>attempts()===2 && toggle().textContent===(subscribing?'取消订阅':'订阅'));
  assert.equal(peers(),1);
  element('leave').listeners.click();
});

test('an offer rejection during subscription still terminates an invalid media connection',async()=>{
  const {socket,element,publication,waitFor}=await remoteMeeting();
  socket.reject=msg=>msg.type==='offer'?'operation_failed':undefined;
  socket.snapshot([publication]);
  await waitFor(()=>element('leave').disabled);
  assert.equal(element('join').disabled,false);
  assert.match(element('error').textContent,/重新加入/);
});

test('NVR uses one-time ticket and cleans bridge created after leaving', async () => {
  class Element {
    constructor(id=''){this.id=id;this.children=[];this.listeners={};this.attributes={};this.disabled=false;this.hidden=true;this.checked=false;this.value='';this.textContent='';this.classList={toggle(){}};}
    addEventListener(type,fn){this.listeners[type]=fn;} setAttribute(name,value){this.attributes[name]=value;}
    querySelector(){return new Element();} replaceChildren(...children){this.children=children;} append(...children){this.children.push(...children);} remove(){}
  }
  const elements=new Map();const element=id=>{if(!elements.has(id))elements.set(id,new Element(id));return elements.get(id);};
  const calls=[];let socket,releaseCreate,peerConfig,createAttempts=0;
  class Socket {
    static OPEN=1;
    constructor(url){socket=this;this.url=url;this.readyState=1;setImmediate(()=>this.snapshot([]));}
    snapshot(publications,participants=[{ID:'remote'}]){this.onmessage({data:JSON.stringify({type:'snapshot',snapshot:{Participants:participants,Publications:publications}})});}
    send(data){const msg=JSON.parse(data);setImmediate(()=>this.onmessage({data:JSON.stringify({type:'result',id:msg.id,sdp:'answer'})}));}
    close(){this.readyState=3;}
  }
  class Peer {
    constructor(config){peerConfig=config;this.iceGatheringState='complete';this.connectionState='connected';} createDataChannel(){} async createOffer(){return{sdp:'offer'};}
    async setLocalDescription(){this.localDescription={sdp:'offer'};} async setRemoteDescription(){} addTransceiver(){return{stop(){}};} close(){}
  }
  const fetch=async(url,options={})=>{
    calls.push({url,options});
    if(url==='/api/sfu/ticket')return{ok:true,status:201,json:async()=>({ticket:'short-ticket',ice_servers:[{urls:['stun:example.test:3478']}]})};
    if(url==='/api/sfu/bridges/'){
      if(++createAttempts===1)throw new TypeError('response lost');
      if(createAttempts===2)return{ok:true,status:202,json:async()=>{throw new TypeError('response body lost');}};
      return await new Promise(resolve=>{releaseCreate=()=>resolve({ok:true,status:202,json:async()=>({id:'bridge-1'})});});
    }
    if(url==='/api/sfu/bridges/bridge-1/stop')return{ok:true,status:204};
    if(url==='/api/sfu/bridges/bridge-1' && options.method==='DELETE')return{ok:true,status:204};
    if(url==='/api/sfu/bridges/bridge-1')return{ok:true,status:200,json:async()=>({state:'stopped'})};
    throw new Error(`unexpected fetch ${url}`);
  };
  const context={document:{documentElement:{dataset:{mode:'nvr'}},getElementById:element,createElement:()=>new Element()},window:{addEventListener(){}},location:{protocol:'https:',host:'nvr.test'},navigator:{},sessionStorage:{getItem:()=> 'encoded-credentials',setItem() {}},fetch,WebSocket:Socket,RTCPeerConnection:Peer,MediaStream:class{},AbortController,crypto:require('node:crypto').webcrypto,setTimeout,clearTimeout,Map,Set,Promise,Error,encodeURIComponent};
  vm.runInNewContext(meetScript,context);
  element('join-form').listeners.submit({preventDefault(){}});
  const waitFor=async predicate=>{for(let i=0;i<300;i++){if(predicate())return;await new Promise(resolve=>setTimeout(resolve,5));}assert.fail('operation timed out');};
  await waitFor(()=>!element('share').disabled);
  assert.equal(peerConfig.iceServers[0].urls[0],'stun:example.test:3478');
  assert.equal(socket.url,'wss://nvr.test/api/sfu/ws?ticket=short-ticket');
  assert.equal(calls[0].options.headers.Authorization,'Basic encoded-credentials');
  const existingTiles=element('tiles').children;
  socket.snapshot([],[{ID:'remote'},{ID:'bridge_internal'}]);
  assert.equal(element('tiles').children,existingTiles,'internal bridge join must not remount meeting media');
  assert.equal(element('member-count').textContent,'1 人在线');
  socket.snapshot([{ID:'video-publication',ParticipantID:'remote',Source:'camera',Kind:'video',Codec:'video/H264',RTPReady:true}]);
  await waitFor(()=>element('bridge-list').children.length>0);
  element('bridge-list').children[0].children[1].listeners.click();
  await waitFor(()=>typeof releaseCreate==='function');
  const creates=calls.filter(c=>c.url==='/api/sfu/bridges/');
  assert.equal(creates.length,3);
  assert.match(creates[0].options.headers['Idempotency-Key'],/^[0-9a-f]{32}$/);
  assert.equal(creates[0].options.headers['Idempotency-Key'],creates[1].options.headers['Idempotency-Key']);
  assert.equal(creates[0].options.headers['Idempotency-Key'],creates[2].options.headers['Idempotency-Key']);
  assert.equal(creates[0].options.body,creates[1].options.body);
  assert.equal(creates[0].options.body,creates[2].options.body);
  element('leave').listeners.click();
  assert.equal(element('bridge-list').children.length,0,'leaving must clear stale bridge tracks');
  releaseCreate();
  await waitFor(()=>calls.some(c=>c.url==='/api/sfu/bridges/bridge-1' && c.options.method==='DELETE'));
  assert.ok(!calls.some(c=>c.url.includes('/whep')),'closed room must not start a player');
});

async function deviceCall(kind, {alreadyGone = false} = {}) {
  class Element {
    constructor(){this.children=[];this.listeners={};this.disabled=false;this.hidden=true;this.checked=false;this.value='';this.textContent='';this.classList={toggle(){}};}
    addEventListener(type,fn){this.listeners[type]=fn;} setAttribute(){} querySelector(){return new Element();}
    replaceChildren(...children){this.children=children;} append(...children){this.children.push(...children);} remove(){} play(){return Promise.resolve();}
  }
  class Stream {
    constructor(tracks=[]){this.tracks=[...tracks];} getTracks(){return [...this.tracks];}
    getAudioTracks(){return this.tracks.filter(t=>t.kind==='audio');} getVideoTracks(){return this.tracks.filter(t=>t.kind==='video');}
    removeTrack(track){this.tracks=this.tracks.filter(t=>t!==track);} addTrack(track){this.tracks.push(track);}
  }
  const elements=new Map(), element=id=>{if(!elements.has(id))elements.set(id,new Element());return elements.get(id);};
  const track=id=>({id,kind,enabled:true,stopped:false,stop(){this.stopped=true;}});
  const original=track('old'), replacement=track('new'), rejected=track('rejected'), late=track('late');
  let capture=0, resolveLate, releaseSwap, sender;const calls=[];
  const inputKind=kind==='video'?'videoinput':'audioinput', selectID=kind==='video'?'camera-device':'microphone-device';
  const mediaDevices={addEventListener(){},async enumerateDevices(){return [{kind:inputKind,deviceId:'cam-0',label:'Device 0'},{kind:inputKind,deviceId:'cam-1',label:'Device 1'},{kind:inputKind,deviceId:'cam-2',label:'Device 2'}];},
    async getUserMedia(options){calls.push(options);capture++;if(capture===1)return new Stream([original]);if(capture===2)return new Stream([replacement]);if(capture===3)return new Stream([rejected]);if(capture===4)throw new Error('device unavailable');return await new Promise(resolve=>{resolveLate=()=>resolve(new Stream([late]));});}};
  const commands=[];
  class Socket {
    static OPEN=1;
    constructor(){this.readyState=1;setImmediate(()=>this.onmessage({data:JSON.stringify({type:'snapshot',snapshot:{Participants:[],Publications:[]}})}));}
    send(data){
      const msg=JSON.parse(data);
      commands.push(msg.type);
      let result={sdp:'answer'};
      if(msg.type==='publish')result={publication:{ID:'publication'}};
      if(msg.type==='unpublish' && alreadyGone)result={error:'operation_failed'};
      setImmediate(()=>this.onmessage({data:JSON.stringify({type:'result',id:msg.id,...result})}));
    }
    close(){this.readyState=3;}
  }
  class Peer {
    constructor(){this.iceGatheringState='complete';this.connectionState='connected';this.transceivers=[];}
    addTransceiver(track,init){sender={track,init,async replaceTrack(next){if(this.rejectNext){this.rejectNext=false;throw new Error('replace failed');}if(next===replacement)await new Promise(resolve=>{releaseSwap=resolve;});this.track=next;}};const transceiver={sender};this.transceivers.push(transceiver);return transceiver;}
    removeTrack(sender){this.transceivers=this.transceivers.filter(t=>t.sender!==sender);}
    getTransceivers(){return this.transceivers;} async createOffer(){return{sdp:'offer'};} async setLocalDescription(){this.localDescription={sdp:'offer'};}
    async setRemoteDescription(){} close(){}
  }
  const context={document:{getElementById:element,createElement:()=>new Element()},window:{addEventListener(){}},location:{protocol:'http:',host:'127.0.0.1'},navigator:{mediaDevices},fetch:async()=>({ok:true}),WebSocket:Socket,RTCPeerConnection:Peer,MediaStream:Stream,setTimeout,clearTimeout,Map,Set,Promise,Error};
  vm.runInNewContext(meetScript,context);
  const waitFor=async predicate=>{for(let i=0;i<100;i++){if(predicate())return;await new Promise(resolve=>setTimeout(resolve,5));}assert.fail('operation timed out');};
  await waitFor(()=>element(selectID).children.length===4);
  element(selectID).value='cam-0';
  const option=element(kind==='video'?'camera':'microphone');
  option.checked=true;
  await option.listeners.change();
  assert.equal(calls.length,1);
  if(kind==='video')assert.equal(element('preview').srcObject.getTracks()[0],original);
  element('join-form').listeners.submit({preventDefault(){}});
  await waitFor(()=>!element('share').disabled);
  return {element, selectID, waitFor, original, replacement, rejected, late, calls, commands,
    get sender(){return sender;},get releaseSwap(){return releaseSwap;},get resolveLate(){return resolveLate;}};
}

for (const kind of ['audio','video']) test(`switching ${kind} preserves publication and cleans up failed or late capture`, async () => {
  const device=await deviceCall(kind);
  const {element, selectID, waitFor, original, replacement, rejected, late, calls, commands, sender}=device;
  assert.equal(calls.length,1,'joining should reuse the preview without another capture');
  assert.equal(sender.track,original);
  assert.equal(sender.init.direction,'sendonly','a publication must never receive a remote subscription');
  assert.equal(original.stopped,false);
  assert.equal(element('preview').srcObject,null);
  assert.equal(element('leave').disabled,false);
  assert.equal(element(kind==='video'?'microphone-device':'camera-device').disabled,false,'an inactive input can be selected before enabling it');
  assert.equal(calls[0][kind].deviceId.exact,'cam-0');
  if(kind==='video')assert.equal(JSON.stringify(sender.init.sendEncodings.map(e=>[e.rid,e.maxBitrate,e.scaleResolutionDownBy])),JSON.stringify([['l',150000,4],['m',500000,2],['h',1500000,1]]));
  element(kind==='video'?'camera-toggle':'mute').listeners.click();
  element(selectID).value='cam-1';element(selectID).listeners.change();
  await waitFor(()=>typeof device.releaseSwap==='function');
  assert.equal(replacement.enabled,false,'replacement stays muted while switching');
  element(kind==='video'?'camera-toggle':'mute').listeners.click();device.releaseSwap();
  await waitFor(()=>sender.track===replacement);
  assert.equal(original.stopped,true);assert.equal(replacement.enabled,true,'latest mute state must survive switching');
  element(kind==='video'?'camera-toggle':'mute').listeners.click();assert.equal(replacement.enabled,false);
  assert.equal(commands.filter(x=>x==='publish').length,1);assert.equal(commands.filter(x=>x==='offer').length,1);
  sender.rejectNext=true;
  element(selectID).value='cam-2';element(selectID).listeners.change();
  await waitFor(()=>!element('error').hidden);
  assert.equal(element(selectID).value,'cam-1');assert.equal(sender.track,replacement);assert.equal(replacement.stopped,false);assert.equal(rejected.stopped,true);
  element('error').hidden=true;element(selectID).value='cam-2';element(selectID).listeners.change();
  await waitFor(()=>!element('error').hidden);
  assert.equal(element(selectID).value,'cam-1');assert.equal(sender.track,replacement);assert.equal(replacement.stopped,false);
  element(selectID).value='cam-2';element(selectID).listeners.change();
  await waitFor(()=>typeof device.resolveLate==='function');element('leave').listeners.click();device.resolveLate();
  await waitFor(()=>late.stopped);assert.equal(replacement.stopped,true,'leave must stop the active device');
});

for (const kind of ['audio','video']) test(`an ended ${kind} device is unpublished until explicitly reopened`, async () => {
  const device=await deviceCall(kind);
  const {element, selectID, original, replacement, calls, commands, waitFor}=device;
  const toggle=element(kind==='audio'?'mute':'camera-toggle');
  const label=element(kind==='audio'?'mute-label':'camera-toggle-label');
  const endOriginal=original.onended;
  original.readyState='ended';
  original.onended?.();
  assert.match(label.textContent,/开启/);
  assert.equal(element(selectID).disabled,false);
  element(selectID).value='cam-2';
  await element(selectID).listeners.change();
  assert.equal(calls.length,1,'selecting a new input must not automatically start capture');
  await toggle.listeners.click();
  assert.equal(calls.length,2);
  assert.equal(calls[1][kind].deviceId.exact,'cam-2');
  assert.equal(device.sender.track,replacement);
  assert.deepEqual(commands,['publish','offer','unpublish','offer','publish','offer']);
  endOriginal?.();
  assert.equal(element(selectID).disabled,false,'late callback must not invalidate a new track');
  replacement.readyState='ended';
  replacement.onended?.();
  await waitFor(()=>commands.filter(t=>t==='unpublish').length===2);
  assert.match(label.textContent,/开启/);
  assert.equal(element('leave').disabled,false);
  element('leave').listeners.click();
});

test('an already removed publication does not break the call when its device ends', async () => {
  const {element,original,commands,waitFor}=await deviceCall('video',{alreadyGone:true});
  original.readyState='ended';
  original.onended();
  await waitFor(()=>element('leave').disabled || commands.filter(t=>t==='offer').length===2);
  assert.equal(element('leave').disabled,false);
  assert.match(element('camera-toggle-label').textContent,/开启/);
  element('leave').listeners.click();
});

test('device changes transfer ended handling to the replacement track',async()=>{
  const device=await deviceCall('video');
  const {element, selectID, original, replacement, commands, waitFor}=device;
  const stale=original.onended;
  element(selectID).value='cam-1';
  const switching=element(selectID).listeners.change();
  await waitFor(()=>typeof device.releaseSwap==='function');
  device.releaseSwap();
  await switching;
  stale();
  assert.equal(element(selectID).disabled,false);
  replacement.readyState='ended';
  replacement.onended();
  assert.equal(element(selectID).disabled,false);
  await waitFor(()=>commands.includes('unpublish'));
  assert.equal(element('leave').disabled,false);
  element('leave').listeners.click();
});

test('switching a camera does not commit a replacement if the old track ended mid-swap',async()=>{
  const device=await deviceCall('video');
  const {element, selectID, original, replacement, commands, waitFor}=device;
  element(selectID).value='cam-1';
  const switching=element(selectID).listeners.change();
  await waitFor(()=>typeof device.releaseSwap==='function');
  original.readyState='ended';
  original.onended?.();
  device.releaseSwap();
  await switching;
  assert.equal(replacement.stopped,true);
  assert.equal(element(selectID).disabled,false);
  await waitFor(()=>commands.includes('unpublish'));
  assert.equal(element('leave').disabled,false);
  element('leave').listeners.click();
});

test('NVR room controls create, join and close the selected generation', async () => {
  class Element {
    constructor(id=''){this.id=id;this.children=[];this.listeners={};this.disabled=false;this.hidden=true;this.checked=false;this.value='';this.textContent='';this.classList={toggle(){}};}
    addEventListener(type,fn){this.listeners[type]=fn;} setAttribute(){} querySelector(){return new Element();}
    replaceChildren(...children){this.children=children;} append(...children){this.children.push(...children);} remove(){}
  }
  const elements=new Map(), element=id=>{if(!elements.has(id))elements.set(id,new Element(id));return elements.get(id);};
  let rooms=[{id:'default',generation:'default-gen',participants:0}],ticketBody,deleteURL;const calls=[];
  const fetch=async(url,options={})=>{
    calls.push({url,options});
    if(url==='/api/sfu/rooms/' && options.method==='POST'){const {id}=JSON.parse(options.body);rooms.push({id,generation:'generation-1',participants:0});return{ok:true,status:201,json:async()=>({id})};}
    if(url==='/api/sfu/rooms/')return{ok:true,status:200,json:async()=>rooms};
    if(url.startsWith('/api/sfu/rooms/') && options.method==='DELETE'){deleteURL=url;rooms=rooms.filter(r=>r.id!=='room-1');return{ok:true,status:204};}
    if(url==='/api/sfu/ticket'){ticketBody=JSON.parse(options.body);return{ok:true,status:201,json:async()=>({ticket:'ticket',ice_servers:[]})};}
    throw new Error(`unexpected request ${url}`);
  };
  class Socket {static OPEN=1;constructor(){this.readyState=1;setImmediate(()=>this.onmessage({data:JSON.stringify({type:'snapshot',snapshot:{Participants:[],Publications:[]}})}));}send(data){const msg=JSON.parse(data);setImmediate(()=>this.onmessage({data:JSON.stringify({type:'result',id:msg.id,sdp:'answer'})}));}close(){this.readyState=3;}}
  class Peer {constructor(){this.iceGatheringState='complete';this.connectionState='connected';}createDataChannel(){} async createOffer(){return{sdp:'offer'};}async setLocalDescription(){this.localDescription={sdp:'offer'};}async setRemoteDescription(){}close(){}}
  const context={document:{documentElement:{dataset:{mode:'nvr'}},getElementById:element,createElement:()=>new Element()},window:{addEventListener(){},confirm:()=>true},location:{protocol:'https:',host:'nvr.test'},navigator:{},sessionStorage:{getItem:()=> 'encoded',setItem(){}},fetch,WebSocket:Socket,RTCPeerConnection:Peer,MediaStream:class{},AbortController,crypto:require('node:crypto').webcrypto,setTimeout,clearTimeout,Map,Set,Promise,Error,encodeURIComponent};
  vm.runInNewContext(meetScript,context);
  const waitFor=async predicate=>{for(let i=0;i<100;i++){if(predicate())return;await new Promise(resolve=>setTimeout(resolve,5));}assert.fail('operation timed out');};
  element('nvr-room').value='default';element('nvr-room-new').value='room-1';element('nvr-room-create').listeners.click();
  await waitFor(()=>element('nvr-room').value==='room-1' && !element('join').disabled);
  element('join-form').listeners.submit({preventDefault(){}});await waitFor(()=>!element('share').disabled);
  assert.equal(ticketBody.room_id,'room-1');assert.equal(ticketBody.room_generation,'generation-1');assert.equal(element('nvr-room').disabled,true);
  element('leave').listeners.click();assert.equal(element('nvr-room').disabled,false);
  element('nvr-room-close').listeners.click();
  await waitFor(()=>!!deleteURL && !element('nvr-rooms-refresh').disabled);
  assert.equal(element('join').disabled,true);
  assert.equal(deleteURL,'/api/sfu/rooms/room-1?generation=generation-1');
  assert.equal(element('nvr-room').value,'');
  element('nvr-room').value='default';
  element('nvr-room').listeners.change();
  assert.equal(element('join').disabled,false);
  assert.equal(calls.filter(c=>c.url==='/api/sfu/rooms/' && c.options.method==='POST').length,1);
});

test('NVR bridge management lists, stops and removes only after terminal state', async () => {
  class Element {
    constructor(){this.children=[];this.listeners={};this.attributes={};this.disabled=false;this.hidden=true;this.checked=false;this.value='';this.textContent='';this.classList={toggle(){}};}
    addEventListener(type,fn){this.listeners[type]=fn;}setAttribute(name,value){this.attributes[name]=value;}
    querySelector(){return new Element();}querySelectorAll(tag){return tag==='button'?this.children.flatMap(row=>row.children.filter(child=>child.type==='button')):[];}
    replaceChildren(...children){this.children=children;}append(...children){this.children.push(...children);}remove(){}
  }
  const elements=new Map(), element=id=>{if(!elements.has(id))elements.set(id,new Element());return elements.get(id);};
  let state='pending', present=true, failList=false;const calls=[];
  const fetch=async(url,options={})=>{
    calls.push({url,method:options.method||'GET'});
    assert.equal(options.headers.Authorization,'Basic encoded');
    if(url==='/api/sfu/bridges/' && !options.method){if(failList)return{ok:false,status:503,json:async()=>({error:'暂不可用'})};return{ok:true,status:200,json:async()=>present?[{id:'bridge/1',publication_id:'pub-1',state}]:[]};}
    if(url==='/api/sfu/bridges/bridge%2F1/stop' && options.method==='POST'){state='stopping';return{ok:true,status:204};}
    if(url==='/api/sfu/bridges/bridge%2F1' && options.method==='DELETE'){assert.equal(state,'stopped');present=false;return{ok:true,status:204};}
    throw new Error(`unexpected request ${url}`);
  };
  const context={document:{documentElement:{dataset:{mode:'nvr'}},getElementById:element,createElement:()=>new Element()},window:{addEventListener(){}},location:{protocol:'https:',host:'nvr.test'},navigator:{},sessionStorage:{getItem:()=> 'encoded',setItem(){}},fetch,WebSocket:class{},RTCPeerConnection:class{},MediaStream:class{},AbortController,setTimeout,clearTimeout,Map,Set,Promise,Error,encodeURIComponent};
  vm.runInNewContext(meetScript,context);
  const waitFor=async predicate=>{for(let i=0;i<100;i++){if(predicate())return;await new Promise(resolve=>setTimeout(resolve,5));}assert.fail('operation timed out');};
  assert.equal(calls.length,0);
  element('drawer-close').focus=()=>{};
  element('open-bridges').listeners.click();
  assert.equal(element('panel-bridges').hidden,false);
  await waitFor(()=>element('bridge-management-list').children.length===1);
  let row=element('bridge-management-list').children[0],button=row.children[1];
  assert.match(row.children[0].children[0].textContent,/bridge\/1/);assert.equal(button.textContent,'停止桥接');
  button.listeners.click();await waitFor(()=>state==='stopping' && !element('bridge-management-refresh').disabled);
  assert.match(element('bridge-management-status').textContent,/稍后刷新/);
  assert.ok(!calls.some(call=>call.method==='DELETE'));
  state='stopped';element('bridge-management-refresh').listeners.click();
  await waitFor(()=>element('bridge-management-list').children[0].children[1].textContent==='删除记录');
  button=element('bridge-management-list').children[0].children[1];button.listeners.click();
  await waitFor(()=>!present && element('bridge-management-list').children.length===0);
  assert.equal(element('bridge-management-status').textContent,'没有可管理的桥接。');
  failList=true;element('bridge-management-refresh').listeners.click();
  await waitFor(()=>element('bridge-management-status').textContent==='暂不可用');
  assert.equal(element('bridge-management-refresh').disabled,false);
});

test('stopping a bridge in management also closes its local player', async () => {
  class Element {
    constructor(){this.children=[];this.listeners={};this.attributes={};this.disabled=false;this.hidden=true;this.checked=false;this.value='';this.textContent='';this.classList={toggle(){}};}
    addEventListener(type,fn){this.listeners[type]=fn;}setAttribute(name,value){this.attributes[name]=value;}querySelector(){return new Element();}
    querySelectorAll(tag){return tag==='button'?this.children.flatMap(row=>row.children.filter(child=>child.type==='button')):[];}
    replaceChildren(...children){this.children=children;}append(...children){this.children.push(...children);}remove(){}play(){return Promise.resolve();}
  }
  const elements=new Map(),element=id=>{if(!elements.has(id))elements.set(id,new Element());return elements.get(id);};
  const peers=[];let socket, bridgeState='pending', whepPending=false;
  class Socket {
    static OPEN=1;
    constructor(){socket=this;this.readyState=1;setImmediate(()=>this.snapshot([]));}
    snapshot(publications){this.onmessage({data:JSON.stringify({type:'snapshot',snapshot:{Participants:[{ID:'remote'}],Publications:publications}})});}
    send(data){const msg=JSON.parse(data);setImmediate(()=>this.onmessage({data:JSON.stringify({type:'result',id:msg.id,sdp:'answer'})}));}
    close(){this.readyState=3;}
  }
  class Peer {
    constructor(){this.iceGatheringState='complete';this.connectionState='connected';peers.push(this);}createDataChannel(){}
    addTransceiver(){return{stop(){}};}async createOffer(){return{sdp:'offer'};}async setLocalDescription(){this.localDescription={sdp:'offer'};}async setRemoteDescription(){}close(){this.closed=true;}
  }
  const fetch=async(url,options={})=>{
    if(url==='/api/sfu/ticket')return{ok:true,status:201,json:async()=>({ticket:'ticket',ice_servers:[]})};
    if(url==='/api/sfu/bridges/' && options.method==='POST')return{ok:true,status:202,json:async()=>({id:'bridge-1'})};
    if(url==='/api/sfu/bridges/' && !options.method)return{ok:true,status:200,json:async()=>[{id:'bridge-1',publication_id:'pub-1',state:bridgeState}]};
    if(url==='/api/sfu/bridges/bridge-1/stop'){bridgeState='stopping';return{ok:true,status:204};}
    if(url==='/api/sfu/bridges/bridge-1/whep'){whepPending=true;return await new Promise((_,reject)=>options.signal.addEventListener('abort',()=>reject(new Error('aborted'))));}
    throw new Error(`unexpected request ${url}`);
  };
  const context={document:{documentElement:{dataset:{mode:'nvr'}},getElementById:element,createElement:()=>new Element()},window:{addEventListener(){}},location:{protocol:'https:',host:'nvr.test'},navigator:{},sessionStorage:{getItem:()=> 'encoded',setItem(){}},fetch,WebSocket:Socket,RTCPeerConnection:Peer,MediaStream:class{},AbortController,crypto:require('node:crypto').webcrypto,setTimeout,clearTimeout,Map,Set,Promise,Error,encodeURIComponent};
  vm.runInNewContext(meetScript,context);
  const waitFor=async predicate=>{for(let i=0;i<100;i++){if(predicate())return;await new Promise(resolve=>setTimeout(resolve,5));}assert.fail('operation timed out');};
  element('join-form').listeners.submit({preventDefault(){}});await waitFor(()=>!element('share').disabled);
  socket.snapshot([{ID:'pub-1',ParticipantID:'remote',Source:'microphone',Kind:'audio',Codec:'audio/opus',RTPReady:true}]);
  element('bridge-list').children[0].children[1].listeners.click();await waitFor(()=>whepPending);
  const player=peers[1];element('bridge-management-refresh').listeners.click();await waitFor(()=>element('bridge-management-list').children.length===1);
  element('bridge-management-list').children[0].children[1].listeners.click();
  await waitFor(()=>bridgeState==='stopping' && player.closed && !element('bridge-management-refresh').disabled);
  assert.equal(element('bridge-video').hidden,true);
  assert.equal(element('bridge-list').children[0].children[1].textContent,'桥接并播放');
  element('leave').listeners.click();
});

test('NVR reconnects with a new ticket, preserves muted capture and cancels on leave', async () => {
  class Element {
    constructor(){this.children=[];this.listeners={};this.attributes={};this.disabled=false;this.hidden=true;this.checked=false;this.value='';this.textContent='';this.classList={toggle(){}};}
    addEventListener(type,fn){this.listeners[type]=fn;} setAttribute(name,value){this.attributes[name]=value;} querySelector(){return new Element();}
    replaceChildren(...children){this.children=children;} append(...children){this.children.push(...children);} remove(){} play(){return Promise.resolve();}
  }
  class Stream {
    constructor(tracks=[]){this.tracks=[...tracks];}getTracks(){return [...this.tracks];}getAudioTracks(){return this.tracks.filter(t=>t.kind==='audio');}
    getVideoTracks(){return this.tracks.filter(t=>t.kind==='video');}removeTrack(track){this.tracks=this.tracks.filter(t=>t!==track);}addTrack(track){this.tracks.push(track);}
  }
  const elements=new Map(), element=id=>{if(!elements.has(id))elements.set(id,new Element());return elements.get(id);};
  const microphone={kind:'audio',id:'mic',enabled:true,readyState:'live',stop(){this.readyState='ended';}};
  const screen={kind:'video',id:'screen',enabled:true,readyState:'live',stop(){this.readyState='ended';}};
  const generation='0123456789abcdef0123456789abcdef', sockets=[], peers=[], tickets=[], commands=[];
  let captures=0, ticketFailures=0, publishSequence=0, now=0;
  class Socket {
    static OPEN=1;
    constructor(url){this.url=url;this.readyState=1;sockets.push(this);setImmediate(()=>this.onmessage({data:JSON.stringify({type:'snapshot',snapshot:{Generation:generation,Participants:[],Publications:[]}})}));}
    send(data){const msg=JSON.parse(data);commands.push(msg);setImmediate(()=>this.onmessage({data:JSON.stringify(msg.type==='publish'?{type:'result',id:msg.id,publication:{ID:`pub-${++publishSequence}`}}:{type:'result',id:msg.id,sdp:'answer'})}));}
    close(){this.readyState=3;}
    disconnect(){this.readyState=3;this.onclose();}
  }
  class Peer {
    constructor(){this.iceGatheringState='complete';this.connectionState='connected';this.transceivers=[];peers.push(this);}
    addTransceiver(track,init){
      assert.equal(init.direction,'sendonly');
      const transceiver={sender:{track}};
      this.transceivers.push(transceiver);
      return transceiver;
    }
    async createOffer(){return{sdp:'offer'};}async setLocalDescription(){this.localDescription={sdp:'offer'};}async setRemoteDescription(){}close(){this.closed=true;}
  }
  const fetch=async(url,options)=>{
    if(url!=='/api/sfu/ticket')throw new Error(`unexpected request ${url}`);
    tickets.push(JSON.parse(options.body));
    if(ticketFailures){ticketFailures--;return{ok:false,status:503,json:async()=>({error:'unavailable'})};}
    return{ok:true,status:201,json:async()=>({ticket:`ticket-${tickets.length}`,ice_servers:[]})};
  };
  // Keep the retry timer controllable so leave can cancel it deterministically.
  let retryCallback;
  const schedule=(fn,ms)=>{if(ms===1000||ms===2000||ms===4000){retryCallback=fn;return 'retry';}return setTimeout(fn,ms);};
  const cancel=id=>{if(id==='retry')retryCallback=null;else clearTimeout(id);};
  const context={Date:{now:()=>now},document:{documentElement:{dataset:{mode:'nvr'}},getElementById:element,createElement:()=>new Element()},window:{addEventListener(){}},location:{protocol:'https:',host:'nvr.test'},navigator:{mediaDevices:{async getUserMedia(){captures++;return new Stream([microphone]);},async getDisplayMedia(){return new Stream([screen]);}}},sessionStorage:{getItem:()=> 'encoded',setItem(){}},fetch,WebSocket:Socket,RTCPeerConnection:Peer,MediaStream:Stream,AbortController,setTimeout:schedule,clearTimeout:cancel,Map,Set,Promise,Error,encodeURIComponent};
  vm.runInNewContext(meetScript,context);
  const waitFor=async predicate=>{for(let i=0;i<100;i++){if(predicate())return;await new Promise(resolve=>setTimeout(resolve,5));}assert.fail('operation timed out');};
  element('nvr-room').value='default';element('microphone').checked=true;
  element('join-form').listeners.submit({preventDefault(){}});await waitFor(()=>!element('share').disabled);
  assert.equal(element('leave').disabled,false);
  element('mute').listeners.click();assert.equal(microphone.enabled,false);
  await element('share').listeners.click();assert.equal(element('share-label').textContent,'停止共享');
  const previousEnded=microphone.onended;
  sockets[0].disconnect();assert.equal(peers[0].closed,true);assert.equal(microphone.readyState,'live');
  assert.equal(screen.readyState,'ended');
  assert.equal(element('join').disabled,true);assert.equal(element('leave').disabled,false);
  assert.equal(element('nvr-room').disabled,true);
  const retry=retryCallback;retryCallback=null;retry();
  await waitFor(()=>sockets.length===2 && !element('share').disabled);
  assert.equal(tickets.length,2);assert.equal(tickets[1].room_generation,generation);
  assert.equal(sockets[1].url,'wss://nvr.test/api/sfu/ws?ticket=ticket-2');
  assert.equal(captures,1);assert.equal(peers[1].transceivers[0].sender.track,microphone);
  assert.equal(typeof microphone.onended,'function');
  assert.notEqual(microphone.onended,previousEnded);
  previousEnded?.();
  assert.equal(element('microphone-device').disabled,false,'a callback from the closed peer must be ignored');
  assert.equal(microphone.enabled,false);assert.equal(element('mute').attributes['aria-pressed'],'true');
  assert.equal(commands.filter(c=>c.type==='publish').length,3);
  assert.match(element('error').textContent,/重新开启屏幕共享/);
  now+=6000;
  ticketFailures=1;sockets[1].disconnect();assert.equal(typeof retryCallback,'function');
  const failedRetry=retryCallback;retryCallback=null;failedRetry();
  await waitFor(()=>tickets.length===3 && typeof retryCallback==='function');
  assert.equal(microphone.readyState,'live','a failed ticket request must retain capture for the next retry');
  const nextRetry=retryCallback;retryCallback=null;nextRetry();
  await waitFor(()=>sockets.length===3 && !element('share').disabled);
  assert.equal(captures,1);assert.equal(microphone.enabled,false);
  sockets[2].disconnect();assert.equal(typeof retryCallback,'function');
  element('leave').listeners.click();assert.equal(retryCallback,null);assert.equal(microphone.readyState,'ended');
  assert.equal(element('nvr-room').disabled,false);
});

test('media disconnect recovers briefly and reconnects only after its grace period', async () => {
  class Element {
    constructor(){this.listeners={};this.disabled=false;this.hidden=true;this.checked=false;this.value='';this.textContent='';this.classList={toggle(){}};}
    addEventListener(type,fn){this.listeners[type]=fn;}setAttribute(){}querySelector(){return new Element();}replaceChildren(){}append(){}remove(){}
  }
  const elements=new Map(),element=id=>{if(!elements.has(id))elements.set(id,new Element());return elements.get(id);};
  const peers=[],deadlines=[];let retryCallback,socketCount=0;
  class Socket {
    static OPEN=1;
    constructor(){this.readyState=1;socketCount++;setImmediate(()=>this.onmessage({data:JSON.stringify({type:'snapshot',snapshot:{Generation:'original',Participants:[],Publications:[]}})}));}
    send(data){const msg=JSON.parse(data);setImmediate(()=>this.onmessage({data:JSON.stringify({type:'result',id:msg.id,sdp:'answer'})}));}
    close(){this.readyState=3;}
  }
  class Peer {
    constructor(){this.iceGatheringState='complete';this.connectionState='connected';this.closed=false;peers.push(this);}
    createDataChannel(){}async createOffer(){return{sdp:'offer'};}async setLocalDescription(){this.localDescription={sdp:'offer'};}async setRemoteDescription(){}close(){this.closed=true;}
    transition(state){this.connectionState=state;this.onconnectionstatechange();}
  }
  const schedule=(fn,ms)=>{
    const peer=peers[peers.length-1];
    if(ms===10000&&peer?.connectionState==='disconnected'&&!peer.closed){const timer={kind:'media',fn,active:true};deadlines.push(timer);return timer;}
    if(ms===1000||ms===2000){retryCallback=fn;return 'retry';}
    return setTimeout(fn,ms);
  };
  const cancel=id=>{if(id==='retry')retryCallback=null;else if(id?.kind==='media')id.active=false;else clearTimeout(id);};
  const context={document:{getElementById:element,createElement:()=>new Element()},window:{addEventListener(){}},location:{protocol:'http:',host:'localhost'},navigator:{},fetch:async()=>({ok:true}),WebSocket:Socket,RTCPeerConnection:Peer,MediaStream:class{},setTimeout:schedule,clearTimeout:cancel,Map,Set,Promise,Error};
  vm.runInNewContext(meetScript,context);
  const waitFor=async predicate=>{for(let i=0;i<200;i++){if(predicate())return;await new Promise(resolve=>setTimeout(resolve,5));}assert.fail('operation timed out');};
  element('join-form').listeners.submit({preventDefault(){}});await waitFor(()=>!element('share').disabled);
  peers[0].transition('disconnected');peers[0].transition('disconnected');assert.equal(deadlines.length,1);
  peers[0].transition('connecting');assert.equal(deadlines[0].active,true,'checking does not count as a recovered connection');
  peers[0].transition('connected');assert.equal(deadlines[0].active,false);
  peers[0].transition('disconnected');assert.equal(deadlines.length,2);
  deadlines[0].fn();assert.equal(peers[0].closed,false,'a stale timer must not end the newer connection');
  peers[0].transition('connecting');
  deadlines[1].fn();assert.equal(peers[0].closed,true);assert.equal(typeof retryCallback,'function');
  const retry=retryCallback;retryCallback=null;retry();await waitFor(()=>socketCount===2 && !element('share').disabled);
  assert.equal(peers.length,2);
  peers[1].transition('disconnected');assert.equal(deadlines.length,3);
  peers[1].transition('failed');assert.equal(deadlines[2].active,false);assert.equal(peers[1].closed,true);
  const retryFailed=retryCallback;retryCallback=null;retryFailed();await waitFor(()=>socketCount===3 && !element('share').disabled);
  peers[2].transition('disconnected');assert.equal(deadlines.length,4);
  element('leave').listeners.click();assert.equal(deadlines[3].active,false);
  deadlines[3].fn();assert.equal(retryCallback,null,'leaving cancels pending reconnect');
});

test('reconnect refuses a replacement room generation before publishing', async () => {
  class Element {
    constructor(){this.listeners={};this.disabled=false;this.hidden=true;this.checked=false;this.value='';this.textContent='';this.classList={toggle(){}};}
    addEventListener(type,fn){this.listeners[type]=fn;}setAttribute(){}querySelector(){return new Element();}replaceChildren(){}append(){}remove(){}
  }
  const elements=new Map(),element=id=>{if(!elements.has(id))elements.set(id,new Element());return elements.get(id);};
  const sockets=[],commands=[];let retryCallback,peerCount=0;
  class Socket {
    static OPEN=1;
    constructor(){this.readyState=1;sockets.push(this);const generation=sockets.length===1?'original':'replacement';setImmediate(()=>this.onmessage({data:JSON.stringify({type:'snapshot',snapshot:{Generation:generation,Participants:[],Publications:[]}})}));}
    send(data){const msg=JSON.parse(data);commands.push(msg.type);setImmediate(()=>this.onmessage({data:JSON.stringify({type:'result',id:msg.id,sdp:'answer'})}));}
    close(){this.readyState=3;}disconnect(){this.readyState=3;this.onclose();}
  }
  class Peer {constructor(){peerCount++;this.iceGatheringState='complete';this.connectionState='connected';}createDataChannel(){}async createOffer(){return{sdp:'offer'};}async setLocalDescription(){this.localDescription={sdp:'offer'};}async setRemoteDescription(){}close(){}}
  const schedule=(fn,ms)=>{if(ms===1000){retryCallback=fn;return 'retry';}return setTimeout(fn,ms);};
  const cancel=id=>{if(id==='retry')retryCallback=null;else clearTimeout(id);};
  const context={document:{getElementById:element,createElement:()=>new Element()},window:{addEventListener(){}},location:{protocol:'http:',host:'localhost'},navigator:{},fetch:async()=>({ok:true}),WebSocket:Socket,RTCPeerConnection:Peer,MediaStream:class{},setTimeout:schedule,clearTimeout:cancel,Map,Set,Promise,Error};
  vm.runInNewContext(meetScript,context);
  const waitFor=async predicate=>{for(let i=0;i<100;i++){if(predicate())return;await new Promise(resolve=>setTimeout(resolve,5));}assert.fail('operation timed out');};
  element('join-form').listeners.submit({preventDefault(){}});await waitFor(()=>!element('share').disabled);
  sockets[0].disconnect();const retry=retryCallback;retryCallback=null;retry();
  await waitFor(()=>!element('error').hidden && element('error').textContent.includes('房间已关闭或重新创建'));
  assert.equal(peerCount,1,'replacement generation must not create a peer connection');
  assert.deepEqual(commands,['offer']);assert.equal(sockets[1].readyState,3);
  assert.equal(element('join').disabled,false);
});

test('failed reconnect stops after three attempts and enables manual join', async () => {
  class Element {
    constructor(){this.listeners={};this.disabled=false;this.hidden=true;this.checked=false;this.value='';this.textContent='';this.classList={toggle(){}};}
    addEventListener(type,fn){this.listeners[type]=fn;}setAttribute(){}querySelector(){return new Element();}replaceChildren(){}append(){}remove(){}
  }
  const elements=new Map(),element=id=>{if(!elements.has(id))elements.set(id,new Element());return elements.get(id);};
  let firstSocket, attempts=0, retryCallback;const delays=[];
  class Socket {
    static OPEN=1;
    constructor(){this.readyState=1;attempts++;if(attempts===1){firstSocket=this;setImmediate(()=>this.onmessage({data:JSON.stringify({type:'snapshot',snapshot:{Generation:'original',Participants:[],Publications:[]}})}));}else setImmediate(()=>{this.onerror();this.onclose();});}
    send(data){const msg=JSON.parse(data);setImmediate(()=>this.onmessage({data:JSON.stringify({type:'result',id:msg.id,sdp:'answer'})}));}
    close(){this.readyState=3;}disconnect(){this.readyState=3;this.onclose();}
  }
  class Peer {constructor(){this.iceGatheringState='complete';this.connectionState='connected';}createDataChannel(){}async createOffer(){return{sdp:'offer'};}async setLocalDescription(){this.localDescription={sdp:'offer'};}async setRemoteDescription(){}close(){}}
  const schedule=(fn,ms)=>{if([1000,2000,4000].includes(ms)){delays.push(ms);retryCallback=fn;return 'retry';}return setTimeout(fn,ms);};
  const cancel=id=>{if(id==='retry')retryCallback=null;else clearTimeout(id);};
  const context={document:{getElementById:element,createElement:()=>new Element()},window:{addEventListener(){}},location:{protocol:'http:',host:'localhost'},navigator:{},fetch:async()=>({ok:true}),WebSocket:Socket,RTCPeerConnection:Peer,MediaStream:class{},setTimeout:schedule,clearTimeout:cancel,Map,Set,Promise,Error};
  vm.runInNewContext(meetScript,context);
  const waitFor=async predicate=>{for(let i=0;i<100;i++){if(predicate())return;await new Promise(resolve=>setTimeout(resolve,5));}assert.fail('operation timed out');};
  element('join-form').listeners.submit({preventDefault(){}});await waitFor(()=>!element('share').disabled);firstSocket.disconnect();
  for(let attempt=1;attempt<=3;attempt++){
    await waitFor(()=>typeof retryCallback==='function');const retry=retryCallback;retryCallback=null;retry();
    await waitFor(()=>attempts===attempt+1);
  }
  await waitFor(()=>!element('error').hidden && element('error').textContent.includes('请重新加入'));
  assert.deepEqual(delays,[1000,2000,4000]);assert.equal(attempts,4);assert.equal(retryCallback,null);
  assert.equal(element('join').disabled,false);assert.equal(element('leave').disabled,true);
});

for (const failure of ['offline','timeout']) test(`NVR reconnect retries cleanup after ${failure} only for its interrupted bridge`, async () => {
  class Element {
    constructor(){this.children=[];this.listeners={};this.attributes={};this.disabled=false;this.hidden=true;this.checked=false;this.value='';this.textContent='';this.classList={toggle(){}};}
    addEventListener(type,fn){this.listeners[type]=fn;}setAttribute(name,value){this.attributes[name]=value;}querySelector(){return new Element();}
    replaceChildren(...children){this.children=children;}append(...children){this.children.push(...children);}remove(){}play(){return Promise.resolve();}
  }
  const elements=new Map(), element=id=>{if(!elements.has(id))elements.set(id,new Element());return elements.get(id);};
  const sockets=[],calls=[];let offline=false,retryCallback,whepPending=false,timeoutCallback,blockedSignal;
  const generation='0123456789abcdef0123456789abcdef';
  class Socket {
    static OPEN=1;
    constructor(){this.readyState=1;sockets.push(this);setImmediate(()=>this.snapshot([]));}
    snapshot(publications){this.onmessage({data:JSON.stringify({type:'snapshot',snapshot:{Generation:generation,Participants:[{ID:'remote'}],Publications:publications}})});}
    send(data){const msg=JSON.parse(data);setImmediate(()=>this.onmessage({data:JSON.stringify({type:'result',id:msg.id,sdp:'answer'})}));}
    close(){this.readyState=3;}
    disconnect(){this.readyState=3;this.onclose();}
  }
  class Peer {
    constructor(){this.iceGatheringState='complete';this.connectionState='connected';}
    createDataChannel(){} addTransceiver(){return{stop(){}};}async createOffer(){return{sdp:'offer'};}
    async setLocalDescription(){this.localDescription={sdp:'offer'};}async setRemoteDescription(){}close(){}
  }
  const fetch=async(url,options={})=>{
    calls.push({url,method:options.method});
    if(url==='/api/sfu/ticket')return{ok:true,status:201,json:async()=>({ticket:'ticket',ice_servers:[]})};
    if(url==='/api/sfu/bridges/'&&options.method==='POST')return{ok:true,status:202,json:async()=>({id:'own-bridge'})};
    if(url==='/api/sfu/bridges/own-bridge/whep'){whepPending=true;return await new Promise((_,reject)=>options.signal.addEventListener('abort',()=>reject(new Error('aborted'))));}
    if(url==='/api/sfu/bridges/own-bridge/stop'){
      if(offline && failure==='timeout')return await new Promise((_,reject)=>{blockedSignal=options.signal;options.signal.addEventListener('abort',()=>reject(new Error('aborted')));});
      if(offline)throw new TypeError('offline');return{ok:true,status:204};
    }
    if(url==='/api/sfu/bridges/own-bridge'&&options.method==='DELETE')return{ok:true,status:204};
    if(url==='/api/sfu/bridges/own-bridge')return{ok:true,status:200,json:async()=>({state:'stopped'})};
    throw new Error(`unexpected request ${url}`);
  };
  const schedule=(fn,ms)=>{if(ms===1000){retryCallback=fn;return 'retry';}if(ms===5000){timeoutCallback=fn;return 'bridge-timeout';}return setTimeout(fn,ms);};
  const cancel=id=>{if(id==='retry')retryCallback=null;else if(id==='bridge-timeout')timeoutCallback=null;else clearTimeout(id);};
  const context={document:{documentElement:{dataset:{mode:'nvr'}},getElementById:element,createElement:()=>new Element()},window:{addEventListener(){}},location:{protocol:'https:',host:'nvr.test'},navigator:{},sessionStorage:{getItem:()=> 'encoded',setItem(){}},fetch,WebSocket:Socket,RTCPeerConnection:Peer,MediaStream:class{},AbortController,crypto:require('node:crypto').webcrypto,setTimeout:schedule,clearTimeout:cancel,Map,Set,Promise,Error,encodeURIComponent};
  vm.runInNewContext(meetScript,context);
  const waitFor=async predicate=>{for(let i=0;i<200;i++){if(predicate())return;await new Promise(resolve=>setTimeout(resolve,5));}assert.fail('operation timed out');};
  element('join-form').listeners.submit({preventDefault(){}});await waitFor(()=>!element('share').disabled);
  sockets[0].snapshot([{ID:'pub-1',ParticipantID:'remote',Source:'microphone',Kind:'audio',Codec:'audio/opus',RTPReady:true}]);
  element('bridge-list').children[0].children[1].listeners.click();await waitFor(()=>whepPending);
  offline=true;sockets[0].disconnect();await waitFor(()=>calls.some(c=>c.url.endsWith('/own-bridge/stop')));
  offline=false;const retry=retryCallback;retryCallback=null;retry();
  if(failure==='timeout'){
    await waitFor(()=>sockets.length===2 && !!blockedSignal && typeof timeoutCallback==='function');
    assert.equal(calls.filter(c=>c.url.endsWith('/own-bridge/stop')).length,1,'retry must await the interrupted cleanup');
    timeoutCallback();assert.equal(blockedSignal.aborted,true);
  }
  await waitFor(()=>calls.some(c=>c.url==='/api/sfu/bridges/own-bridge'&&c.method==='DELETE'));
  assert.equal(calls.filter(c=>c.url.endsWith('/own-bridge/stop')).length,2);
  assert.ok(!calls.some(c=>c.url.includes('other-bridge')));
  element('leave').listeners.click();
});

for (const outcome of ['pending-then-found','missing','mismatched','manual-stop','hung-create']) test(`NVR resolves a lost bridge creation: ${outcome}`, async () => {
  class Element {
    constructor(){this.children=[];this.listeners={};this.attributes={};this.disabled=false;this.hidden=true;this.checked=false;this.value='';this.textContent='';this.classList={toggle(){}};}
    addEventListener(type,fn){this.listeners[type]=fn;}setAttribute(name,value){this.attributes[name]=value;}querySelector(){return new Element();}
    replaceChildren(...children){this.children=children;}append(...children){this.children.push(...children);}remove(){}play(){return Promise.resolve();}
  }
  const elements=new Map(),element=id=>{if(!elements.has(id))elements.set(id,new Element());return elements.get(id);};
  const sockets=[],calls=[];let retryCallback,lookups=0,offline=false;
  const generation='0123456789abcdef0123456789abcdef';
  class Socket {
    static OPEN=1;
    constructor(){this.readyState=1;sockets.push(this);setImmediate(()=>this.snapshot([]));}
    snapshot(publications){this.onmessage({data:JSON.stringify({type:'snapshot',snapshot:{Generation:generation,Participants:[{ID:'remote'}],Publications:publications}})});}
    send(data){const msg=JSON.parse(data);setImmediate(()=>this.onmessage({data:JSON.stringify({type:'result',id:msg.id,sdp:'answer'})}));}
    close(){this.readyState=3;}
    disconnect(){this.readyState=3;this.onclose();}
  }
  class Peer {
    constructor(){this.iceGatheringState='complete';this.connectionState='connected';}
    createDataChannel(){}addTransceiver(){return{stop(){}};}async createOffer(){return{sdp:'offer'};}
    async setLocalDescription(){this.localDescription={sdp:'offer'};}async setRemoteDescription(){}close(){}
  }
  const fetch=async(url,options={})=>{
    calls.push({url,options});
    if(url==='/api/sfu/ticket')return{ok:true,status:201,json:async()=>({ticket:'ticket',ice_servers:[]})};
    if(url==='/api/sfu/bridges/'&&options.method==='POST'){
      if(outcome==='hung-create')return await new Promise((_,reject)=>options.signal.addEventListener('abort',()=>reject(new Error('aborted'))));
      throw new TypeError('response lost');
    }
    if(url==='/api/sfu/bridge-requests'){
      if(offline)throw new TypeError('offline');
      lookups++;
      if(outcome==='missing')return{ok:false,status:404,json:async()=>({error:'not found'})};
      if((outcome==='pending-then-found'||outcome==='hung-create')&&lookups===1)return{ok:true,status:202,json:async()=>({state:'pending'})};
      return{ok:true,status:200,json:async()=>({id:'own-bridge',publication_id:outcome==='mismatched'?'another-publication':'pub-1',state:'pending'})};
    }
    if(url==='/api/sfu/bridges/own-bridge/stop')return{ok:true,status:204};
    if(url==='/api/sfu/bridges/own-bridge'&&options.method==='DELETE')return{ok:true,status:204};
    if(url==='/api/sfu/bridges/own-bridge')return{ok:true,status:200,json:async()=>({state:'stopped'})};
    throw new Error(`unexpected request ${url}`);
  };
  const schedule=(fn,ms)=>{if(ms===1000&&sockets.length===1){retryCallback=fn;return 'retry';}return setTimeout(fn,[100,500,1000].includes(ms)?0:ms);};
  const cancel=id=>{if(id==='retry')retryCallback=null;else clearTimeout(id);};
  const context={document:{documentElement:{dataset:{mode:'nvr'}},getElementById:element,createElement:()=>new Element()},window:{addEventListener(){}},location:{protocol:'https:',host:'nvr.test'},navigator:{},sessionStorage:{getItem:()=> 'encoded',setItem(){}},fetch,WebSocket:Socket,RTCPeerConnection:Peer,MediaStream:class{},AbortController,crypto:require('node:crypto').webcrypto,setTimeout:schedule,clearTimeout:cancel,Map,Set,Promise,Error,encodeURIComponent};
  vm.runInNewContext(meetScript,context);
  const waitFor=async predicate=>{for(let i=0;i<300;i++){if(predicate())return;await new Promise(resolve=>setTimeout(resolve,5));}assert.fail('operation timed out');};
  element('join-form').listeners.submit({preventDefault(){}});await waitFor(()=>!element('share').disabled);
  sockets[0].snapshot([{ID:'pub-1',ParticipantID:'remote',Source:'microphone',Kind:'audio',Codec:'audio/opus',RTPReady:true}]);
  element('bridge-list').children[0].children[1].listeners.click();
  if(outcome==='hung-create')await waitFor(()=>calls.filter(c=>c.url==='/api/sfu/bridges/').length===1);
  else await waitFor(()=>calls.filter(c=>c.url==='/api/sfu/bridges/').length===3 && element('bridge-status').textContent.includes('网络连接失败'));
  if(outcome==='manual-stop')element('bridge-list').children[0].children[1].listeners.click();
  else {
    offline=true;sockets[0].disconnect();await waitFor(()=>typeof retryCallback==='function');
    const retry=retryCallback;retryCallback=null;offline=false;retry();
  }
  if(outcome==='pending-then-found'||outcome==='manual-stop'||outcome==='hung-create')await waitFor(()=>calls.some(c=>c.url==='/api/sfu/bridges/own-bridge'&&c.options.method==='DELETE'));
  else await waitFor(()=>element('error').textContent.includes('部分桥接未能自动清理'));
  const creates=calls.filter(c=>c.url==='/api/sfu/bridges/');
  assert.equal(creates.length,outcome==='hung-create'?1:3,'recovery must not create another bridge');
  const key=creates[0].options.headers['Idempotency-Key'];
  assert.ok(calls.filter(c=>c.url==='/api/sfu/bridge-requests').every(c=>c.options.headers['Idempotency-Key']===key));
  assert.ok(!calls.some(c=>c.url.includes('other-bridge')));
  if(outcome==='missing'||outcome==='mismatched')assert.ok(!calls.some(c=>c.url.endsWith('/stop')),'unknown or mismatched request must not stop a bridge');
  element('leave').listeners.click();
});

test('network diagnostics sample deltas only while open and ignore results after leaving', async () => {
  class Element {
    constructor() { this.listeners={};this.children=[];this.disabled=false;this.hidden=true;this.open=false;this.value='';this.checked=false;this.textContent='';this.classList={toggle(){}}; }
    addEventListener(type,fn){this.listeners[type]=fn;} setAttribute(){} querySelector(){return new Element();}
    replaceChildren(...children){this.children=children;} append(...children){this.children.push(...children);} remove(){}
  }
  const elements=new Map(), element=id=>{if(!elements.has(id))elements.set(id,new Element());return elements.get(id);};
  let socket, peer, pendingTimer, releaseStats;
  class Socket {
    static OPEN=1;
    constructor(){socket=this;this.readyState=1;setImmediate(()=>this.onmessage({data:JSON.stringify({type:'snapshot',snapshot:{Participants:[],Publications:[]}})}));}
    send(data){const msg=JSON.parse(data);setImmediate(()=>this.onmessage({data:JSON.stringify({type:'result',id:msg.id,sdp:'answer'})}));}
    close(){this.readyState=3;}
  }
  const report=(timestamp, sent, audioBytes, videoBytes, received, lost)=>new Map([
    ['out-l',{id:'out-l',type:'outbound-rtp',kind:'video',rid:'l',timestamp,bytesSent:100,framesEncoded:Math.floor(timestamp/50),frameWidth:320,frameHeight:180,active:true,qualityLimitationReason:'none'}],
    ['out-m',{id:'out-m',type:'outbound-rtp',kind:'video',rid:'m',timestamp,bytesSent:sent,framesEncoded:Math.floor(timestamp/80),frameWidth:640,frameHeight:360,active:true,qualityLimitationReason:'none'}],
    ['out-h',{id:'out-h',type:'outbound-rtp',kind:'video',rid:'h',timestamp,bytesSent:200,framesEncoded:0,frameWidth:1280,frameHeight:720,active:true,qualityLimitationReason:'bandwidth'}],
    ['in-a',{id:'in-a',type:'inbound-rtp',kind:'audio',timestamp,bytesReceived:audioBytes,packetsReceived:received,packetsLost:lost}],
    ['in-v',{id:'in-v',type:'inbound-rtp',kind:'video',timestamp,bytesReceived:videoBytes,packetsReceived:50,packetsLost:1}],
    ['transport',{id:'transport',type:'transport',selectedCandidatePairId:'pair'}],
    ['pair',{id:'pair',type:'candidate-pair',currentRoundTripTime:0.042}],
  ]);
  class Peer {
    constructor(){peer=this;this.iceGatheringState='complete';this.connectionState='connected';this.calls=0;}
    createDataChannel(){} async createOffer(){return{sdp:'offer'};} async setLocalDescription(){this.localDescription={sdp:'offer'};} async setRemoteDescription(){} close(){}
    getStats(){this.calls++;if(this.calls===1)return Promise.resolve(report(1000,5000,1000,4000,100,5));if(this.calls===2)return Promise.resolve(report(3000,9000,3000,7000,198,7));if(this.calls===3)return Promise.reject(new Error('stats unavailable'));return new Promise(resolve=>{releaseStats=resolve;});}
  }
  const timer=(fn,delay)=>{if(delay===2000){pendingTimer={fn};return pendingTimer;}return setTimeout(fn,delay);};
  const clear=id=>{if(id===pendingTimer){pendingTimer=null;return;}clearTimeout(id);};
  const context={document:{getElementById:element,createElement:()=>new Element()},window:{addEventListener(){}},location:{protocol:'http:',host:'127.0.0.1'},navigator:{},fetch:async()=>({ok:true}),WebSocket:Socket,RTCPeerConnection:Peer,MediaStream:class{},setTimeout:timer,clearTimeout:clear,Map,Set,Promise,Error};
  vm.runInNewContext(meetScript,context);
  const waitFor=async predicate=>{for(let i=0;i<200;i++){if(predicate())return;await new Promise(resolve=>setTimeout(resolve,5));}assert.fail('operation timed out');};
  element('join-form').listeners.submit({preventDefault(){}});
  await waitFor(()=>!element('share').disabled);
  assert.equal(peer.calls,0,'closed diagnostics must not poll');
  const panel=element('network-stats');panel.open=true;panel.listeners.toggle();
  await waitFor(()=>peer.calls===1 && pendingTimer);
  assert.equal(element('network-send').textContent,'—','first sample has no interval');
  assert.equal(element('network-rtt').textContent,'42 ms');
  let next=pendingTimer;pendingTimer=null;next.fn();
  await waitFor(()=>peer.calls===2 && pendingTimer);
  assert.equal(element('network-send').textContent,'16 kbps');
  assert.equal(element('network-layers').textContent,'l 0 kbps · m 16 kbps · h 0 kbps');
  assert.equal(element('network-layer-state').textContent,'l 已启用 · 60 帧 · 320×180 / m 已启用 · 37 帧 · 640×360 / h 已启用 · 0 帧 · 1280×720 · 限制 bandwidth');
  assert.equal(element('network-receive').textContent,'20 kbps');
  assert.equal(element('network-loss').textContent,'2.0%');
  assert.equal(element('network-grade').textContent,'一般');
  next=pendingTimer;pendingTimer=null;next.fn();
  await waitFor(()=>peer.calls===3 && pendingTimer);
  assert.equal(element('network-send').textContent,'—','an error must not leave stale values');
  assert.equal(element('network-layers').textContent,'—','an error must not leave stale RID rates');
  assert.equal(element('network-layer-state').textContent,'—','an error must not leave stale RID encoder state');
  assert.equal(element('network-status').textContent,'暂时无法获取统计。');
  next=pendingTimer;pendingTimer=null;next.fn();
  await waitFor(()=>typeof releaseStats==='function');
  panel.open=false;panel.listeners.toggle();
  releaseStats(report(5000,20000,9000,9000,200,7));
  await new Promise(resolve=>setImmediate(resolve));
  assert.equal(element('network-send').textContent,'—','closed panel must ignore late results');
  assert.equal(element('network-layers').textContent,'—','closed panel must ignore late RID rates');
  assert.equal(element('network-layer-state').textContent,'—','closed panel must ignore late RID encoder state');
  assert.equal(pendingTimer,null,'closed panel must stop polling');
  releaseStats=undefined;panel.open=true;panel.listeners.toggle();
  await waitFor(()=>typeof releaseStats==='function');
  element('leave').listeners.click();
  releaseStats(report(7000,30000,11000,11000,300,9));
  await new Promise(resolve=>setImmediate(resolve));
  assert.equal(element('network-send').textContent,'—','late results must not overwrite cleared state');
  assert.equal(element('network-layers').textContent,'—','late results must not overwrite cleared RID rates');
  assert.equal(element('network-layer-state').textContent,'—','late results must not overwrite cleared RID encoder state');
  assert.equal(element('network-status').textContent,'加入会议后可查看。');
  assert.equal(pendingTimer,null,'leaving must stop polling');
  assert.equal(socket.readyState,3);
});

for (const action of ['meeting', 'management']) for (const failure of ['network error', 'timeout']) test(`${action} bridge stop continues after WHEP cleanup ${failure}`, async () => {
  class Element {
    constructor(){this.children=[];this.listeners={};this.attributes={};this.disabled=false;this.hidden=true;this.checked=false;this.value='';this.textContent='';this.classList={toggle(){}};}
    addEventListener(type,fn){this.listeners[type]=fn;}setAttribute(name,value){this.attributes[name]=value;}querySelector(){return new Element();}
    querySelectorAll(tag){return tag==='button'?this.children.flatMap(row=>row.children.filter(child=>child.type==='button')):[];}
    replaceChildren(...children){this.children=children;}append(...children){this.children.push(...children);}remove(){}play(){return Promise.resolve();}
  }
  const elements=new Map(),element=id=>{if(!elements.has(id))elements.set(id,new Element());return elements.get(id);};
  const calls=[],peers=[];let socket,deadline,bridgeState='pending',playerDeleteSignal;
  class Socket {
    static OPEN=1;
    constructor(){socket=this;this.readyState=1;setImmediate(()=>this.snapshot([]));}
    snapshot(publications){this.onmessage({data:JSON.stringify({type:'snapshot',snapshot:{Participants:[{ID:'remote'}],Publications:publications}})});}
    send(data){const msg=JSON.parse(data);setImmediate(()=>this.onmessage({data:JSON.stringify({type:'result',id:msg.id,sdp:'answer'})}));}
    close(){this.readyState=3;}
  }
  class Peer {
    constructor(){this.iceGatheringState='complete';this.connectionState='connected';peers.push(this);}createDataChannel(){}
    addTransceiver(){return{stop(){}};}async createOffer(){return{sdp:'offer'};}async setLocalDescription(){this.localDescription={sdp:'offer'};}async setRemoteDescription(){}close(){this.closed=true;}
  }
  const location='/api/sfu/bridges/bridge-1/whep/session';
  const fetch=async(url,options={})=>{
    calls.push({url,method:options.method||'GET'});
    if(url==='/api/sfu/ticket')return{ok:true,status:201,json:async()=>({ticket:'ticket',ice_servers:[]})};
    if(url==='/api/sfu/bridges/' && options.method==='POST')return{ok:true,status:202,json:async()=>({id:'bridge-1'})};
    if(url==='/api/sfu/bridges/' && !options.method)return{ok:true,status:200,json:async()=>[{id:'bridge-1',publication_id:'pub-1',state:bridgeState}]};
    if(url==='/api/sfu/bridges/bridge-1/whep')return{ok:true,status:201,headers:{get:()=>location},text:async()=> 'answer'};
    if(url===location){
      playerDeleteSignal=options.signal;
      if(failure==='network error')throw new TypeError('network unavailable');
      return await new Promise((_,reject)=>options.signal.addEventListener('abort',()=>reject(new Error('aborted'))));
    }
    if(url==='/api/sfu/bridges/bridge-1/stop'){bridgeState='stopped';return{ok:true,status:204};}
    if(url==='/api/sfu/bridges/bridge-1' && options.method==='DELETE')return{ok:true,status:204};
    if(url==='/api/sfu/bridges/bridge-1')return{ok:true,status:200,json:async()=>({state:bridgeState})};
    throw new Error(`unexpected request ${url}`);
  };
  const schedule=(fn,ms)=>{if(ms===5000){deadline=fn;return 'player-timeout';}return setTimeout(fn,ms);};
  const cancel=id=>{if(id==='player-timeout')deadline=null;else clearTimeout(id);};
  const context={document:{documentElement:{dataset:{mode:'nvr'}},getElementById:element,createElement:()=>new Element()},window:{addEventListener(){}},location:{protocol:'https:',host:'nvr.test'},navigator:{},sessionStorage:{getItem:()=> 'encoded',setItem(){}},fetch,WebSocket:Socket,RTCPeerConnection:Peer,MediaStream:class{},AbortController,crypto:require('node:crypto').webcrypto,setTimeout:schedule,clearTimeout:cancel,Map,Set,Promise,Error,encodeURIComponent};
  vm.runInNewContext(meetScript,context);
  const waitFor=async predicate=>{for(let i=0;i<100;i++){if(predicate())return;await new Promise(resolve=>setTimeout(resolve,5));}assert.fail('operation timed out');};
  element('join-form').listeners.submit({preventDefault(){}});await waitFor(()=>!element('share').disabled);
  socket.snapshot([{ID:'pub-1',ParticipantID:'remote',Source:'microphone',Kind:'audio',Codec:'audio/opus',RTPReady:true}]);
  element('bridge-list').children[0].children[1].listeners.click();
  await waitFor(()=>element('bridge-list').children[0].children[0].children[1].textContent==='正在连接播放器');
  if(action==='management'){
    element('bridge-management-refresh').listeners.click();await waitFor(()=>element('bridge-management-list').children.length===1);
    element('bridge-management-list').children[0].children[1].listeners.click();
  } else element('bridge-list').children[0].children[1].listeners.click();
  await waitFor(()=>!!playerDeleteSignal);
  if(failure==='timeout'){
    assert.equal(bridgeState,'pending','bridge stop waits briefly for player cleanup');
    assert.equal(typeof deadline,'function');deadline();
    assert.equal(playerDeleteSignal.aborted,true);
  }
  await waitFor(()=>bridgeState==='stopped');
  assert.ok(calls.findIndex(c=>c.url===location)<calls.findIndex(c=>c.url==='/api/sfu/bridges/bridge-1/stop'));
  if(action==='management')await waitFor(()=>!element('bridge-management-refresh').disabled);
  else await waitFor(()=>calls.some(c=>c.url==='/api/sfu/bridges/bridge-1'&&c.method==='DELETE'));
  assert.equal(peers[1].closed,true);
  element('leave').listeners.click();
});

for (const point of ['meeting-stop','meeting-status-body','meeting-delete','management-list','management-stop','management-delete']) test(`bridge control timeout at ${point} permits recovery`, async () => {
  class Element {
    constructor(){this.children=[];this.listeners={};this.attributes={};this.disabled=false;this.hidden=true;this.checked=false;this.value='';this.textContent='';this.classList={toggle(){}};}
    addEventListener(type,fn){this.listeners[type]=fn;}setAttribute(name,value){this.attributes[name]=value;}querySelector(){return new Element();}
    querySelectorAll(tag){return tag==='button'?this.children.flatMap(row=>row.children.filter(child=>child.type==='button')):[];}
    replaceChildren(...children){this.children=children;}append(...children){this.children.push(...children);}remove(){}play(){return Promise.resolve();}
  }
  const elements=new Map(),element=id=>{if(!elements.has(id))elements.set(id,new Element());return elements.get(id);};
  let socket,bridgeState='pending',present=true,block=false,blockedSignal,deadline;
  const calls=[];
  class Socket {
    static OPEN=1;
    constructor(){socket=this;this.readyState=1;setImmediate(()=>this.snapshot([]));}
    snapshot(publications){this.onmessage({data:JSON.stringify({type:'snapshot',snapshot:{Participants:[{ID:'remote'}],Publications:publications}})});}
    send(data){const msg=JSON.parse(data);setImmediate(()=>this.onmessage({data:JSON.stringify({type:'result',id:msg.id,sdp:'answer'})}));}
    close(){this.readyState=3;}
  }
  class Peer {
    constructor(){this.iceGatheringState='complete';this.connectionState='connected';}createDataChannel(){}
    addTransceiver(){return{stop(){}};}async createOffer(){return{sdp:'offer'};}async setLocalDescription(){this.localDescription={sdp:'offer'};}async setRemoteDescription(){}close(){}
  }
  const waitForAbort=signal=>new Promise((_,reject)=>{blockedSignal=signal;signal.addEventListener('abort',()=>reject(new Error('aborted')));});
  const fetch=async(url,options={})=>{
    const method=options.method||'GET';calls.push({url,method});
    if(url==='/api/sfu/ticket')return{ok:true,status:201,json:async()=>({ticket:'ticket',ice_servers:[]})};
    if(url==='/api/sfu/bridges/' && method==='POST')return{ok:true,status:202,json:async()=>({id:'bridge-1'})};
    if(url==='/api/sfu/bridges/bridge-1/whep')return{ok:true,status:201,headers:{get:()=>'/api/sfu/bridges/bridge-1/whep/session'},text:async()=> 'answer'};
    if(url==='/api/sfu/bridges/bridge-1/whep/session')return{ok:true,status:204};
    if(url==='/api/sfu/bridges/' && method==='GET'){
      if(block && point==='management-list')return await waitForAbort(options.signal);
      return{ok:true,status:200,json:async()=>present?[{id:'bridge-1',publication_id:'pub-1',state:bridgeState}]:[]};
    }
    if(url==='/api/sfu/bridges/bridge-1/stop'){
      if(!present)return{ok:false,status:404,json:async()=>({error:'not found'})};
      bridgeState='stopped'; // The server can commit even when its response is lost.
      if(block && (point==='meeting-stop'||point==='management-stop'))return await waitForAbort(options.signal);
      return{ok:true,status:204};
    }
    if(url==='/api/sfu/bridges/bridge-1' && method==='DELETE'){
      if(!present)return{ok:false,status:404,json:async()=>({error:'not found'})};
      present=false;
      if(block && (point==='meeting-delete'||point==='management-delete'))return await waitForAbort(options.signal);
      return{ok:true,status:204};
    }
    if(url==='/api/sfu/bridges/bridge-1'){
      if(!present)return{ok:false,status:404,json:async()=>({error:'not found'})};
      if(block && point==='meeting-status-body')return{ok:true,status:200,json:async()=>await waitForAbort(options.signal)};
      return{ok:true,status:200,json:async()=>({state:bridgeState})};
    }
    throw new Error(`unexpected request ${url}`);
  };
  const schedule=(fn,ms)=>{if(ms===5000){const id={fn};deadline=id;return id;}return setTimeout(fn,ms);};
  const cancel=id=>{if(id&&typeof id==='object'&&'fn' in id){if(deadline===id)deadline=null;}else clearTimeout(id);};
  const context={document:{documentElement:{dataset:{mode:'nvr'}},getElementById:element,createElement:()=>new Element()},window:{addEventListener(){}},location:{protocol:'https:',host:'nvr.test'},navigator:{},sessionStorage:{getItem:()=> 'encoded',setItem(){}},fetch,WebSocket:Socket,RTCPeerConnection:Peer,MediaStream:class{},AbortController,crypto:require('node:crypto').webcrypto,setTimeout:schedule,clearTimeout:cancel,Map,Set,Promise,Error,encodeURIComponent};
  vm.runInNewContext(meetScript,context);
  const waitFor=async predicate=>{for(let i=0;i<100;i++){if(predicate())return;await new Promise(resolve=>setTimeout(resolve,5));}assert.fail('operation timed out');};
  element('join-form').listeners.submit({preventDefault(){}});await waitFor(()=>!element('share').disabled);
  socket.snapshot([{ID:'pub-1',ParticipantID:'remote',Source:'microphone',Kind:'audio',Codec:'audio/opus',RTPReady:true}]);
  element('bridge-list').children[0].children[1].listeners.click();
  await waitFor(()=>element('bridge-list').children[0].children[0].children[1].textContent==='正在连接播放器');
  if(point.startsWith('management-') && point!=='management-list'){
    if(point==='management-delete')bridgeState='stopped';
    element('bridge-management-refresh').listeners.click();await waitFor(()=>element('bridge-management-list').children.length===1&&!element('bridge-management-refresh').disabled);
  }
  block=true;
  if(point==='management-list')element('bridge-management-refresh').listeners.click();
  else if(point.startsWith('management-'))element('bridge-management-list').children[0].children[1].listeners.click();
  else element('bridge-list').children[0].children[1].listeners.click();
  await waitFor(()=>!!blockedSignal);
  assert.equal(typeof deadline?.fn,'function');deadline.fn();assert.equal(blockedSignal.aborted,true);block=false;
  if(point.startsWith('management-')){
    await waitFor(()=>!element('bridge-management-refresh').disabled && element('bridge-management-status').textContent.includes('超时'));
    element('bridge-management-refresh').listeners.click();
    await waitFor(()=>!element('bridge-management-refresh').disabled && (present?element('bridge-management-list').children.length===1:element('bridge-management-status').textContent==='没有可管理的桥接。'));
    if(point==='management-stop'){
      assert.equal(element('bridge-management-list').children[0].children[1].textContent,'删除记录');
      assert.equal(element('bridge-video').hidden,true);
      assert.equal(element('bridge-list').children[0].children[1].textContent,'桥接并播放','terminal server status must release the local player');
    }
  } else {
    await waitFor(()=>element('bridge-status').textContent.includes('超时'));
    assert.equal(element('bridge-list').children[0].children[1].disabled,false);
    element('bridge-list').children[0].children[1].listeners.click();
    await waitFor(()=>element('bridge-status').textContent===(point==='meeting-delete'?'桥接已不存在':'桥接已停止'));
    assert.equal(present,false);
  }
  assert.ok(calls.some(c=>c.url.startsWith('/api/sfu/bridges/')));
  element('leave').listeners.click();
});

for (const scenario of ['request-timeout','body-timeout','error-body-timeout','all-timeout','leave-during-request','leave-during-backoff','server-error']) test(`bridge creation ${scenario} is bounded and preserves its request identity`, async () => {
  class Element {
    constructor(){this.children=[];this.listeners={};this.attributes={};this.disabled=false;this.hidden=true;this.checked=false;this.value='';this.textContent='';this.classList={toggle(){}};}
    addEventListener(type,fn){this.listeners[type]=fn;}setAttribute(name,value){this.attributes[name]=value;}querySelector(){return new Element();}
    replaceChildren(...children){this.children=children;}append(...children){this.children.push(...children);}remove(){}play(){return Promise.resolve();}
  }
  const elements=new Map(),element=id=>{if(!elements.has(id))elements.set(id,new Element());return elements.get(id);};
  let socket,createAttempts=0,serverCreates=0,backoff,createSignal;const calls=[],timers=new Set(),requestKeys=new Set();
  class Socket {
    static OPEN=1;
    constructor(){socket=this;this.readyState=1;setImmediate(()=>this.snapshot([]));}
    snapshot(publications){this.onmessage({data:JSON.stringify({type:'snapshot',snapshot:{Participants:[{ID:'remote'}],Publications:publications}})});}
    send(data){const msg=JSON.parse(data);setImmediate(()=>this.onmessage({data:JSON.stringify({type:'result',id:msg.id,sdp:'answer'})}));}
    close(){this.readyState=3;}
  }
  class Peer {
    constructor(){this.iceGatheringState='complete';this.connectionState='connected';}createDataChannel(){}
    addTransceiver(){return{stop(){}};}async createOffer(){return{sdp:'offer'};}async setLocalDescription(){this.localDescription={sdp:'offer'};}async setRemoteDescription(){}close(){}
  }
  const waitForAbort=signal=>new Promise((_,reject)=>{createSignal=signal;signal.addEventListener('abort',()=>reject(new Error('aborted')));});
  const fetch=async(url,options={})=>{
    calls.push({url,options});
    if(url==='/api/sfu/ticket')return{ok:true,status:201,json:async()=>({ticket:'ticket',ice_servers:[]})};
    if(url==='/api/sfu/bridges/' && options.method==='POST'){
      createAttempts++;
      const key=options.headers['Idempotency-Key'];
      if(!requestKeys.has(key)){requestKeys.add(key);serverCreates++;}
      if(scenario==='server-error')return{ok:false,status:403,json:async()=>({error:'denied'})};
      if(scenario==='leave-during-backoff'&&createAttempts===1)throw new TypeError('offline');
      if(scenario==='all-timeout'||scenario==='leave-during-request'||(scenario==='request-timeout'&&createAttempts===1))return await waitForAbort(options.signal);
      if(scenario==='body-timeout'&&createAttempts===1)return{ok:true,status:202,json:async()=>await waitForAbort(options.signal)};
      if(scenario==='error-body-timeout'&&createAttempts===1)return{ok:false,status:503,json:async()=>await waitForAbort(options.signal)};
      return{ok:true,status:202,json:async()=>({id:'own-bridge'})};
    }
    if(url==='/api/sfu/bridge-requests')return{ok:true,status:200,json:async()=>({id:'own-bridge',publication_id:'pub-1',state:'pending'})};
    if(url==='/api/sfu/bridges/own-bridge/stop')return{ok:true,status:204};
    if(url==='/api/sfu/bridges/own-bridge'&&options.method==='DELETE')return{ok:true,status:204};
    if(url==='/api/sfu/bridges/own-bridge')return{ok:true,status:200,json:async()=>({state:'stopped'})};
    if(url==='/api/sfu/bridges/own-bridge/whep')return{ok:true,status:201,headers:{get:()=>'/api/sfu/bridges/own-bridge/whep/session'},text:async()=> 'answer'};
    if(url==='/api/sfu/bridges/own-bridge/whep/session')return{ok:true,status:204};
    throw new Error(`unexpected request ${url}`);
  };
  const schedule=(fn,ms)=>{
    if(ms===12000){const timer={fn};timers.add(timer);return timer;}
    if(ms===100&&scenario==='leave-during-backoff'){backoff=fn;return 'backoff';}
    return setTimeout(fn,[100,500].includes(ms)?0:ms);
  };
  const cancel=id=>{if(timers.has(id))timers.delete(id);else if(id!=='backoff')clearTimeout(id);};
  const context={document:{documentElement:{dataset:{mode:'nvr'}},getElementById:element,createElement:()=>new Element()},window:{addEventListener(){}},location:{protocol:'https:',host:'nvr.test'},navigator:{},sessionStorage:{getItem:()=> 'encoded',setItem(){}},fetch,WebSocket:Socket,RTCPeerConnection:Peer,MediaStream:class{},AbortController,crypto:require('node:crypto').webcrypto,setTimeout:schedule,clearTimeout:cancel,Map,Set,Promise,Error,encodeURIComponent};
  vm.runInNewContext(meetScript,context);
  const waitFor=async predicate=>{for(let i=0;i<200;i++){if(predicate())return;await new Promise(resolve=>setTimeout(resolve,5));}assert.fail('operation timed out');};
  element('join-form').listeners.submit({preventDefault(){}});await waitFor(()=>!element('share').disabled);
  socket.snapshot([{ID:'pub-1',ParticipantID:'remote',Source:'microphone',Kind:'audio',Codec:'audio/opus',RTPReady:true}]);
  element('bridge-list').children[0].children[1].listeners.click();
  if(['request-timeout','body-timeout','error-body-timeout','all-timeout'].includes(scenario)){
    const count=scenario==='all-timeout'?3:1;
    for(let i=1;i<=count;i++){
      await waitFor(()=>createAttempts===i && createSignal && timers.size===1);
      const oldSignal=createSignal;createSignal=null;[...timers][0].fn();assert.equal(oldSignal.aborted,true);
    }
    if(scenario==='all-timeout'){
      await waitFor(()=>element('bridge-status').textContent.includes('网络连接失败'));
      assert.equal(element('bridge-list').children[0].children[1].disabled,false);
      element('bridge-list').children[0].children[1].listeners.click();
      await waitFor(()=>calls.some(c=>c.url==='/api/sfu/bridges/own-bridge'&&c.options.method==='DELETE'));
    } else await waitFor(()=>element('bridge-list').children[0].children[0].children[1].textContent==='正在连接播放器');
  } else if(scenario==='leave-during-request'){
    await waitFor(()=>!!createSignal);const original=createSignal;element('leave').listeners.click();assert.equal(original.aborted,true);
    await waitFor(()=>calls.some(c=>c.url==='/api/sfu/bridges/own-bridge'&&c.options.method==='DELETE'));
  } else if(scenario==='leave-during-backoff'){
    await waitFor(()=>typeof backoff==='function');element('leave').listeners.click();backoff();
    await waitFor(()=>calls.some(c=>c.url==='/api/sfu/bridges/own-bridge'&&c.options.method==='DELETE'));
  } else await waitFor(()=>element('bridge-status').textContent==='denied');
  assert.equal(serverCreates,1,'retries must refer to one server operation');
  assert.equal(requestKeys.size,1);
  const creates=calls.filter(c=>c.url==='/api/sfu/bridges/'&&c.options.method==='POST');
  assert.equal(creates.length,scenario==='all-timeout'?3:['request-timeout','body-timeout','error-body-timeout'].includes(scenario)?2:1);
  assert.ok(creates.every(c=>c.options.body===creates[0].options.body));
  const key=creates[0].options.headers['Idempotency-Key'];
  assert.ok(calls.filter(c=>c.url==='/api/sfu/bridge-requests').every(c=>c.options.headers['Idempotency-Key']===key));
  assert.ok(!calls.some(c=>c.url.includes('other-bridge')));
  await waitFor(()=>timers.size===0); // Allow any concurrent subscription negotiation to settle too.
  if(!['leave-during-request','leave-during-backoff'].includes(scenario))element('leave').listeners.click();
});

for (const scenario of ['request-timeout','answer-timeout','leave-during-answer','status-timeout','not-ready-then-success','terminal-status','invalid-location','late-response']) test(`WHEP ${scenario} remains recoverable`, async () => {
  class Element {
    constructor(){this.children=[];this.listeners={};this.attributes={};this.disabled=false;this.hidden=true;this.checked=false;this.value='';this.textContent='';this.classList={toggle(){}};}
    addEventListener(type,fn){this.listeners[type]=fn;}setAttribute(name,value){this.attributes[name]=value;}querySelector(){return new Element();}
    replaceChildren(...children){this.children=children;}append(...children){this.children.push(...children);}remove(){}play(){return Promise.resolve();}
  }
  const elements=new Map(),element=id=>{if(!elements.has(id))elements.set(id,new Element());return elements.get(id);};
  const calls=[],timers=new Set(),peers=[];let socket,whepAttempts=0,waitingSignal,releaseLate,stopRequested=false;
  const location='/api/sfu/bridges/bridge-1/whep/session';
  class Socket {
    static OPEN=1;
    constructor(){socket=this;this.readyState=1;setImmediate(()=>this.snapshot([]));}
    snapshot(publications){this.onmessage({data:JSON.stringify({type:'snapshot',snapshot:{Participants:[{ID:'remote'}],Publications:publications}})});}
    send(data){const msg=JSON.parse(data);setImmediate(()=>this.onmessage({data:JSON.stringify({type:'result',id:msg.id,sdp:'answer'})}));}
    close(){this.readyState=3;}
  }
  class Peer {
    constructor(){this.iceGatheringState='complete';this.connectionState='connected';peers.push(this);}createDataChannel(){}
    addTransceiver(){return{stop(){}};}async createOffer(){return{sdp:'offer'};}async setLocalDescription(){this.localDescription={sdp:'offer'};}async setRemoteDescription(){}close(){this.closed=true;}
  }
  const waitForAbort=signal=>new Promise((_,reject)=>{waitingSignal=signal;signal.addEventListener('abort',()=>reject(new Error('aborted')));});
  const answer=()=>({ok:true,status:201,headers:{get:()=>location},text:async()=> 'answer'});
  const fetch=async(url,options={})=>{
    const method=options.method||'GET';calls.push({url,method});
    if(url==='/api/sfu/ticket')return{ok:true,status:201,json:async()=>({ticket:'ticket',ice_servers:[]})};
    if(url==='/api/sfu/bridges/'&&method==='POST')return{ok:true,status:202,json:async()=>({id:'bridge-1'})};
    if(url==='/api/sfu/bridges/bridge-1/whep'){
      whepAttempts++;
      if(scenario==='request-timeout')return await waitForAbort(options.signal);
      if(scenario==='answer-timeout'||scenario==='leave-during-answer')return{ok:true,status:201,headers:{get:()=>location},text:async()=>await waitForAbort(options.signal)};
      if(scenario==='late-response')return await new Promise(resolve=>{waitingSignal=options.signal;releaseLate=()=>resolve(answer());});
      if(scenario==='invalid-location')return{ok:true,status:201,headers:{get:()=>'/another/session'},text:async()=> 'answer'};
      if(scenario==='status-timeout'||scenario==='terminal-status'||(scenario==='not-ready-then-success'&&whepAttempts===1))return{ok:false,status:503};
      return answer();
    }
    if(url===location&&method==='DELETE')return{ok:true,status:204};
    if(url==='/api/sfu/bridges/bridge-1/stop'){stopRequested=true;return{ok:true,status:204};}
    if(url==='/api/sfu/bridges/bridge-1'&&method==='DELETE')return{ok:true,status:204};
    if(url==='/api/sfu/bridges/bridge-1'){
      if(!stopRequested&&scenario==='status-timeout')return await waitForAbort(options.signal);
      return{ok:true,status:200,json:async()=>({state:stopRequested||scenario==='terminal-status'?'stopped':'pending'})};
    }
    throw new Error(`unexpected request ${url}`);
  };
  const schedule=(fn,ms)=>{if(ms===12000||ms===5000){const timer={fn,ms};timers.add(timer);return timer;}return setTimeout(fn,ms===500?0:ms);};
  const cancel=id=>{if(timers.has(id))timers.delete(id);else clearTimeout(id);};
  const context={document:{documentElement:{dataset:{mode:'nvr'}},getElementById:element,createElement:()=>new Element()},window:{addEventListener(){}},location:{protocol:'https:',host:'nvr.test'},navigator:{},sessionStorage:{getItem:()=> 'encoded',setItem(){}},fetch,WebSocket:Socket,RTCPeerConnection:Peer,MediaStream:class{},AbortController,crypto:require('node:crypto').webcrypto,setTimeout:schedule,clearTimeout:cancel,Map,Set,Promise,Error,encodeURIComponent};
  vm.runInNewContext(meetScript,context);
  const waitFor=async predicate=>{for(let i=0;i<200;i++){if(predicate())return;await new Promise(resolve=>setTimeout(resolve,5));}assert.fail('operation timed out');};
  element('join-form').listeners.submit({preventDefault(){}});await waitFor(()=>!element('share').disabled);
  socket.snapshot([{ID:'pub-1',ParticipantID:'remote',Source:'microphone',Kind:'audio',Codec:'audio/opus',RTPReady:true}]);
  element('bridge-list').children[0].children[1].listeners.click();
  if(['request-timeout','answer-timeout','status-timeout'].includes(scenario)){
    const ms=scenario==='status-timeout'?5000:12000;
    await waitFor(()=>waitingSignal&&[...timers].filter(timer=>timer.ms===ms).length===1);
    const signal=waitingSignal;[...timers].find(timer=>timer.ms===ms).fn();assert.equal(signal.aborted,true);
    await waitFor(()=>element('bridge-status').textContent.includes('网络连接失败'));
    assert.equal(whepAttempts,1,'an ambiguous WHEP result must not create another session');
    element('bridge-list').children[0].children[1].listeners.click();
    await waitFor(()=>calls.some(c=>c.url==='/api/sfu/bridges/bridge-1'&&c.method==='DELETE'));
  } else if(scenario==='leave-during-answer'||scenario==='late-response'){
    await waitFor(()=>!!waitingSignal);const signal=waitingSignal;element('leave').listeners.click();assert.equal(signal.aborted,true);
    await waitFor(()=>stopRequested);
    if(scenario==='late-response')releaseLate();
    await waitFor(()=>calls.some(c=>c.url===location&&c.method==='DELETE'));
  } else if(scenario==='not-ready-then-success'){
    await waitFor(()=>element('bridge-list').children[0].children[0].children[1].textContent==='正在连接播放器');
    assert.equal(whepAttempts,2);element('bridge-list').children[0].children[1].listeners.click();await waitFor(()=>stopRequested);
  } else {
    await waitFor(()=>element('bridge-status').textContent.includes(scenario==='terminal-status'?'桥接已停止':'无效的播放会话'));
    assert.equal(whepAttempts,1);element('bridge-list').children[0].children[1].listeners.click();await waitFor(()=>stopRequested);
  }
  if(['answer-timeout','leave-during-answer','not-ready-then-success'].includes(scenario)){
    const playerDelete=calls.findIndex(c=>c.url===location&&c.method==='DELETE'),bridgeStop=calls.findIndex(c=>c.url==='/api/sfu/bridges/bridge-1/stop');
    assert.ok(playerDelete>=0&&playerDelete<bridgeStop,'known WHEP session must be deleted before bridge stop');
  }
  if(['request-timeout','status-timeout','terminal-status','invalid-location'].includes(scenario))assert.ok(!calls.some(c=>c.url===location));
  await waitFor(()=>timers.size===0);
  assert.equal(peers[1].closed,true);
  if(!['leave-during-answer','late-response'].includes(scenario))element('leave').listeners.click();
});

for (const scenario of ['default-video-only','screen-av','missing-audio','audio-ends','video-ends-during-audio-publish','audio-ends-during-publish','leave-before-capture','permission-retry','video-rejected','audio-rejected','camera-rejected']) test(`screen share ${scenario} manages its own tracks`, async () => {
  class Element {
    constructor(){this.children=[];this.listeners={};this.attributes={};this.disabled=false;this.hidden=true;this.checked=false;this.value='';this.textContent='';this.classList={toggle(){}};}
    addEventListener(type,fn){this.listeners[type]=fn;}setAttribute(name,value){this.attributes[name]=value;}querySelector(){return new Element();}
    replaceChildren(...children){this.children=children;}append(...children){this.children.push(...children);}remove(){}play(){return Promise.resolve();}
  }
  class Stream {
    constructor(tracks=[]){this.tracks=tracks;}addTrack(t){this.tracks.push(t);}removeTrack(t){this.tracks=this.tracks.filter(x=>x!==t);}getTracks(){return [...this.tracks];}getVideoTracks(){return this.tracks.filter(t=>t.kind==='video');}getAudioTracks(){return this.tracks.filter(t=>t.kind==='audio');}
  }
  const makeTrack=(kind,id)=>({kind,id,enabled:true,readyState:'live',stops:0,stop(){this.readyState='ended';this.stops++;},end(){this.readyState='ended';this.onended?.();}});
  const microphone=makeTrack('audio','mic'),video=makeTrack('video','screen-video'),audio=makeTrack('audio','screen-audio');
  const camera=makeTrack('video','camera');
  const display=new Stream(scenario==='missing-audio'?[video]:[video,audio]);
  const elements=new Map(),element=id=>{if(!elements.has(id))elements.set(id,new Element());return elements.get(id);};
  const commands=[],peers=[];let requested,releaseCapture;
  class Socket {
    static OPEN=1;
    constructor(){this.readyState=1;setImmediate(()=>this.onmessage({data:JSON.stringify({type:'snapshot',snapshot:{Participants:[],Publications:[]}})}));}
    send(data){
      const msg=JSON.parse(data);commands.push(msg);
      if(msg.type==='publish'){
        if ((msg.source==='screen' && scenario===msg.kind+'-rejected') ||
            (msg.source==='camera' && scenario==='camera-rejected')) {
          setImmediate(()=>this.onmessage({data:JSON.stringify({type:'result',id:msg.id,error:'forbidden'})}));
          return;
        }
        if(msg.source==='screen'&&msg.kind==='audio'){
          if(scenario==='video-ends-during-audio-publish')video.end();
          if(scenario==='audio-ends-during-publish')audio.end();
        }
        setImmediate(()=>this.onmessage({data:JSON.stringify({type:'result',id:msg.id,publication:{ID:`${msg.source}-${msg.kind}`}})}));
      } else setImmediate(()=>this.onmessage({data:JSON.stringify({type:'result',id:msg.id,sdp:'answer'})}));
    }
    close(){this.readyState=3;}
  }
  class Peer {
    constructor(){this.iceGatheringState='complete';this.connectionState='connected';this.transceivers=[];peers.push(this);}
    addTransceiver(track,init){
      assert.equal(init.direction,'sendonly');
      const transceiver={sender:{track}};
      this.transceivers.push(transceiver);
      return transceiver;
    }
    removeTrack(sender){this.transceivers=this.transceivers.filter(t=>t.sender!==sender);}
    async createOffer(){return{sdp:'offer'};}async setLocalDescription(){this.localDescription={sdp:'offer'};}async setRemoteDescription(){}close(){this.closed=true;}
  }
  const navigator={mediaDevices:{async getUserMedia(options){return new Stream([options.video?camera:microphone]);},async getDisplayMedia(options){
    if (scenario==='permission-retry' && !requested) {
      requested=options;
      throw Object.assign(new Error('Permission denied by user'),{name:'NotAllowedError'});
    }
    requested=options;if(scenario==='leave-before-capture')return await new Promise(resolve=>{releaseCapture=()=>resolve(display);});return display;}}};
  const context={document:{getElementById:element,createElement:()=>new Element()},window:{addEventListener(){}},location:{protocol:'http:',host:'localhost'},navigator,fetch:async()=>({ok:true}),WebSocket:Socket,RTCPeerConnection:Peer,MediaStream:Stream,AbortController,setTimeout,clearTimeout,Map,Set,Promise,Error};
  vm.runInNewContext(meetScript,context);
  const waitFor=async predicate=>{for(let i=0;i<200;i++){if(predicate())return;await new Promise(resolve=>setTimeout(resolve,5));}assert.fail('operation timed out');};
  element('microphone').checked=true;element('share-audio').checked=scenario!=='default-video-only';
  element('join-form').listeners.submit({preventDefault(){}});await waitFor(()=>!element('share').disabled);
  if (scenario==='camera-rejected') {
    await element('camera-toggle').listeners.click();
    assert.equal(microphone.readyState,'live');
    assert.equal(camera.readyState,'ended');
    assert.equal(element('camera-toggle').attributes['aria-pressed'],'true');
    assert.equal(element('camera-toggle').disabled,false);
    assert.match(element('error').textContent,/摄像头.*发布/);
    assert.equal(peers[0].closed,undefined);
    element('leave').listeners.click();
    return;
  }
  if (scenario==='permission-retry') {
    await element('share').listeners.click();
    assert.match(element('error').textContent,/未开始共享/);
    assert.equal(element('share').disabled,false);
  }
  const sharePromise=element('share').listeners.click();
  if(scenario==='leave-before-capture'){
    await waitFor(()=>typeof releaseCapture==='function');element('leave').listeners.click();releaseCapture();await sharePromise;
    assert.equal(video.readyState,'ended');assert.equal(audio.readyState,'ended');
    assert.equal(commands.filter(c=>c.type==='publish'&&c.source==='screen').length,0);return;
  }
  await sharePromise;
  assert.equal(requested.video,true);assert.equal(requested.audio,scenario!=='default-video-only');
  const published=commands.filter(c=>c.type==='publish'&&c.source==='screen');
  if (scenario==='video-rejected' || scenario==='audio-rejected') {
    assert.equal(microphone.readyState,'live');
    assert.equal(audio.readyState,'ended');
    assert.equal(peers[0].closed,undefined);
    if (scenario==='video-rejected') {
      assert.equal(video.readyState,'ended');
      assert.equal(element('share-label').textContent,'共享屏幕');
      assert.match(element('error').textContent,/屏幕.*发布/);
    } else {
      assert.equal(video.readyState,'live');
      assert.equal(element('share-label').textContent,'停止共享');
      assert.match(element('error').textContent,/仅共享画面/);
      await element('share').listeners.click();
      assert.equal(video.readyState,'ended');
    }
    element('leave').listeners.click();
    return;
  }
  if (scenario==='permission-retry') assert.equal(element('error').hidden,true);
  assert.deepEqual(published.map(c=>c.kind),['screen-av','permission-retry','audio-ends','video-ends-during-audio-publish','audio-ends-during-publish'].includes(scenario)?['video','audio']:['video']);
  assert.equal(microphone.readyState,'live','screen changes must not stop the microphone');
  if(scenario==='video-ends-during-audio-publish'){
    await waitFor(()=>element('share-label').textContent==='共享屏幕');
    assert.equal(video.readyState,'ended');assert.equal(audio.readyState,'ended');
  } else {
    assert.equal(element('share-label').textContent,'停止共享');assert.equal(element('share-audio').disabled,true);
    if(scenario==='missing-audio')assert.match(element('error').textContent,/仅共享画面/);
    if(scenario==='default-video-only')assert.equal(audio.readyState,'ended','unrequested audio is discarded');
    if(scenario==='audio-ends'){
      audio.end();await waitFor(()=>commands.some(c=>c.type==='unpublish'&&c.publication_id==='screen-audio'));
      await waitFor(()=>element('error').textContent.includes('屏幕音频已停止'));
      assert.equal(video.readyState,'live');assert.equal(element('share-label').textContent,'停止共享');
    }
    if(scenario==='audio-ends-during-publish')assert.ok(commands.some(c=>c.type==='unpublish'&&c.publication_id==='screen-audio'));
    await element('share').listeners.click();
    assert.equal(video.readyState,'ended');if(scenario!=='missing-audio')assert.equal(audio.readyState,'ended');
    assert.equal(element('share-label').textContent,'共享屏幕');
  }
  assert.ok(commands.some(c=>c.type==='unpublish'&&c.publication_id==='screen-video'));
  if(published.length===2)assert.ok(commands.some(c=>c.type==='unpublish'&&c.publication_id==='screen-audio'));
  assert.equal(element('share-audio').disabled,false);
  assert.equal(microphone.readyState,'live');
  assert.deepEqual(peers[0].transceivers.map(t=>t.sender.track.id),['mic']);
  element('leave').listeners.click();
});

for (const scenario of ['screen-pair','camera-pair','no-screen-audio']) test(`bridge UI chooses matching source for ${scenario}`, async () => {
  class Element {
    constructor(){this.children=[];this.listeners={};this.attributes={};this.disabled=false;this.hidden=true;this.checked=false;this.value='';this.textContent='';this.classList={toggle(){}};}
    addEventListener(type,fn){this.listeners[type]=fn;}setAttribute(name,value){this.attributes[name]=value;}querySelector(){return new Element();}
    replaceChildren(...children){this.children=children;}append(...children){this.children.push(...children);}remove(){}play(){return Promise.resolve();}
  }
  const elements=new Map(),element=id=>{if(!elements.has(id))elements.set(id,new Element());return elements.get(id);};
  let socket,body;
  class Socket {
    static OPEN=1;
    constructor(){socket=this;this.readyState=1;setImmediate(()=>this.snapshot([]));}
    snapshot(publications){this.onmessage({data:JSON.stringify({type:'snapshot',snapshot:{Participants:[{ID:'owner'},{ID:'other'}],Publications:publications}})});}
    send(data){const msg=JSON.parse(data);setImmediate(()=>this.onmessage({data:JSON.stringify({type:'result',id:msg.id,sdp:'answer'})}));}
    close(){this.readyState=3;}
  }
  class Peer {
    constructor(){this.iceGatheringState='complete';this.connectionState='connected';}createDataChannel(){}
    addTransceiver(){return{stop(){}};}async createOffer(){return{sdp:'offer'};}async setLocalDescription(){this.localDescription={sdp:'offer'};}async setRemoteDescription(){}close(){}
  }
  const fetch=async(url,options={})=>{
    if(url==='/api/sfu/ticket')return{ok:true,status:201,json:async()=>({ticket:'ticket',ice_servers:[]})};
    if(url==='/api/sfu/bridges/'&&options.method==='POST'){body=JSON.parse(options.body);return{ok:true,status:202,json:async()=>({id:'bridge-1'})};}
    if(url==='/api/sfu/bridges/bridge-1/whep')return await new Promise((_,reject)=>options.signal.addEventListener('abort',()=>reject(new Error('aborted'))));
    if(url==='/api/sfu/bridges/bridge-1/stop'||(url==='/api/sfu/bridges/bridge-1'&&options.method==='DELETE'))return{ok:true,status:204};
    if(url==='/api/sfu/bridges/bridge-1')return{ok:true,status:200,json:async()=>({state:'stopped'})};
    throw new Error(`unexpected request ${url}`);
  };
  const context={document:{documentElement:{dataset:{mode:'nvr'}},getElementById:element,createElement:()=>new Element()},window:{addEventListener(){}},location:{protocol:'https:',host:'nvr.test'},navigator:{},sessionStorage:{getItem:()=> 'encoded',setItem(){}},fetch,WebSocket:Socket,RTCPeerConnection:Peer,MediaStream:class{},AbortController,crypto:require('node:crypto').webcrypto,setTimeout,clearTimeout,Map,Set,Promise,Error,encodeURIComponent};
  vm.runInNewContext(meetScript,context);
  const waitFor=async predicate=>{for(let i=0;i<200;i++){if(predicate())return;await new Promise(resolve=>setTimeout(resolve,5));}assert.fail('operation timed out');};
  element('join-form').listeners.submit({preventDefault(){}});await waitFor(()=>!element('share').disabled);
  const pub=(id,kind,source,owner='owner')=>({ID:id,ParticipantID:owner,Kind:kind,Source:source,Codec:kind==='audio'?'audio/opus':'video/H264',RTPReady:true});
  const tracks=[pub('mic','audio','microphone'),pub('other-screen','audio','screen','other'),pub('camera','video','camera'),pub('screen-video','video','screen')];
  if(scenario!=='no-screen-audio')tracks.push(pub('screen-audio','audio','screen'));
  socket.snapshot(tracks);
  const target=scenario==='camera-pair'?'摄像头 · camera':'屏幕 · screen-v';
  const row=element('bridge-list').children.find(r=>r.children[0].children[0].textContent===target);
  assert.ok(row,'target video row exists');
  if(scenario==='no-screen-audio')assert.equal(row.children.length,2,'microphone or another member must not be paired with screen video');
  else {
    assert.equal(row.children[2].textContent,'音视频桥接');row.children[2].listeners.click();await waitFor(()=>!!body);
    assert.equal(body.publication_id,scenario==='camera-pair'?'camera':'screen-video');
    assert.equal(body.audio_publication_id,scenario==='camera-pair'?'mic':'screen-audio');
  }
  element('leave').listeners.click();
});

for (const scenario of ['video-ended','audio-ended','during-create','temporarily-not-ready']) test(`bridge reflects ${scenario} without stale playback`, async () => {
  class Element {
    constructor(){this.children=[];this.listeners={};this.attributes={};this.disabled=false;this.hidden=true;this.checked=false;this.value='';this.textContent='';this.classList={toggle(){}};}
    addEventListener(type,fn){this.listeners[type]=fn;}setAttribute(name,value){this.attributes[name]=value;}querySelector(){return new Element();}
    replaceChildren(...children){this.children=children;}append(...children){this.children.push(...children);}remove(){}play(){return Promise.resolve();}
  }
  class Stream {constructor(){this.tracks=[];}addTrack(track){this.tracks.push(track);}}
  const elements=new Map(),element=id=>{if(!elements.has(id))elements.set(id,new Element());return elements.get(id);};
  const calls=[],peers=[];let socket,releaseCreate;
  class Socket {
    static OPEN=1;
    constructor(){socket=this;this.readyState=1;setImmediate(()=>this.snapshot([]));}
    snapshot(publications){this.onmessage({data:JSON.stringify({type:'snapshot',snapshot:{Participants:[{ID:'owner'}],Publications:publications}})});}
    send(data){const msg=JSON.parse(data);setImmediate(()=>this.onmessage({data:JSON.stringify({type:'result',id:msg.id,sdp:'answer'})}));}
    close(){this.readyState=3;}
  }
  class Peer {
    constructor(){this.iceGatheringState='complete';this.connectionState='connected';peers.push(this);}createDataChannel(){}
    addTransceiver(){return{stop(){}};}async createOffer(){return{sdp:'offer'};}async setLocalDescription(){this.localDescription={sdp:'offer'};}async setRemoteDescription(){}close(){this.closed=true;}
  }
  const location='/api/sfu/bridges/bridge-1/whep/session';
  const fetch=async(url,options={})=>{
    calls.push({url,method:options.method||'GET'});
    if(url==='/api/sfu/ticket')return{ok:true,status:201,json:async()=>({ticket:'ticket',ice_servers:[]})};
    if(url==='/api/sfu/bridges/'&&options.method==='POST'){
      if(scenario==='during-create')return await new Promise(resolve=>{releaseCreate=()=>resolve({ok:true,status:202,json:async()=>({id:'bridge-1'})});});
      return{ok:true,status:202,json:async()=>({id:'bridge-1'})};
    }
    if(url==='/api/sfu/bridges/bridge-1/whep')return{ok:true,status:201,headers:{get:()=>location},text:async()=> 'answer'};
    if(url===location||url==='/api/sfu/bridges/bridge-1/stop'||(url==='/api/sfu/bridges/bridge-1'&&options.method==='DELETE'))return{ok:true,status:204};
    if(url==='/api/sfu/bridges/bridge-1')return{ok:true,status:200,json:async()=>({state:'stopped'})};
    throw new Error(`unexpected request ${url}`);
  };
  const context={document:{documentElement:{dataset:{mode:'nvr'}},getElementById:element,createElement:()=>new Element()},window:{addEventListener(){}},location:{protocol:'https:',host:'nvr.test'},navigator:{},sessionStorage:{getItem:()=> 'encoded',setItem(){}},fetch,WebSocket:Socket,RTCPeerConnection:Peer,MediaStream:Stream,AbortController,crypto:require('node:crypto').webcrypto,setTimeout,clearTimeout,Map,Set,Promise,Error,encodeURIComponent};
  vm.runInNewContext(meetScript,context);
  const waitFor=async predicate=>{for(let i=0;i<200;i++){if(predicate())return;await new Promise(resolve=>setTimeout(resolve,5));}assert.fail('operation timed out');};
  element('join-form').listeners.submit({preventDefault(){}});await waitFor(()=>!element('share').disabled);
  const video={ID:'screen-video',ParticipantID:'owner',Kind:'video',Source:'screen',Codec:'video/H264',RTPReady:true};
  const audio={ID:'screen-audio',ParticipantID:'owner',Kind:'audio',Source:'screen',Codec:'audio/opus',RTPReady:true};
  socket.snapshot([video,audio]);element('bridge-list').children[0].children[2].listeners.click();
  if(scenario==='during-create'){
    await waitFor(()=>typeof releaseCreate==='function');socket.snapshot([video]);releaseCreate();
    await waitFor(()=>element('bridge-status').textContent.includes('源已结束'));
    assert.ok(!calls.some(c=>c.url.endsWith('/whep')),'ended source must not start a player');
  } else {
    await waitFor(()=>element('bridge-list').children[0].children[0].children[1].textContent==='正在连接播放器');
    const player=peers[1],onplaying=element('bridge-video').onplaying;onplaying();
    assert.equal(element('bridge-status').textContent,'WHEP 播放中');
    if(scenario==='temporarily-not-ready'){
      socket.snapshot([video,{...audio,RTPReady:false}]);
      assert.equal(player.closed,undefined,'an existing publication that is not ready is not ended');
      assert.equal(element('bridge-status').textContent,'WHEP 播放中');
    }
    socket.snapshot(scenario==='video-ended'?[audio]:[video]);
    assert.equal(player.closed,true);assert.equal(element('bridge-video').hidden,true);
    assert.match(element('bridge-status').textContent,/源已结束/);
    onplaying();assert.match(element('bridge-status').textContent,/源已结束/,'late playback events must not restore stale state');
    player.ontrack?.({track:{kind:'video'}});assert.equal(element('bridge-video').srcObject,null);
    await waitFor(()=>calls.some(c=>c.url===location&&c.method==='DELETE'));
  }
  const row=element('bridge-list').children.find(r=>r.children[0].children[0].textContent.startsWith('屏幕 · screen-v'));
  assert.ok(row);assert.equal(row.children[0].children[1].textContent,'源已结束');assert.equal(row.children[1].disabled,false);
  row.children[1].listeners.click();await waitFor(()=>calls.some(c=>c.url==='/api/sfu/bridges/bridge-1'&&c.method==='DELETE'));
  element('leave').listeners.click();
});

function meetLobby({ auth, codecs, fetch, mediaDevices, schedule = setTimeout, socket, peer, hash = '', storage = new Map() } = {}) {
  const elements = new Map(), events = {};
  const element = id => {
    if (!elements.has(id)) elements.set(id, {
      id, value: '', checked: false, hidden: false, textContent: '', dataset: {}, listeners: {},
      classList: { toggle() {} }, setAttribute(name, value) {
        if (name.startsWith('data-')) this.dataset[name.slice(5)] = value;
      }, removeAttribute() {}, children: [], append(...nodes) { this.children.push(...nodes); }, focus() {}, remove() {},
      addEventListener(type, fn) { this.listeners[type] = fn; },
      querySelector() { return element(id + '-span'); },
      replaceChildren(...nodes) { this.children = nodes; },
      showModal() { this.open=true; }, close() { this.open=false; }
    });
    return elements.get(id);
  };
  const root = { dataset: { mode: 'nvr' } };
  const location = {protocol:'https:',host:'nvr.test',origin:'https://nvr.test',pathname:'/sfu-meet/',hash};
  const context = {
    history: {replaceState(_state, _title, url) { assert.equal(url, location.pathname); location.hash=''; }},
    crypto:require('node:crypto').webcrypto, URL,
    document: { documentElement:root, getElementById:element, createElement:()=>element(Symbol()) },
    window: { RTCRtpSender:codecs && {getCapabilities:()=>({codecs})}, performance:{getEntriesByType:()=>[{type:'reload'}]}, addEventListener(type, fn) { events[type] = fn; } },
    sessionStorage: {
      getItem(key) { return key==='nvr_auth' ? auth : storage.get(key); },
      removeItem(key) { if (key==='nvr_auth') auth = null; else storage.delete(key); },
      setItem(key, value) { assert.ok(['sfu_pending_invite','sfu_meet_resume'].includes(key)); storage.set(key,value); }
    },
    navigator:{ mediaDevices }, fetch, atob, AbortController, setTimeout:schedule, clearTimeout,
    location, WebSocket:socket, RTCPeerConnection:peer,
    MediaStream:class {
      constructor(tracks) { this.tracks=tracks; }
      addTrack(track){this.tracks.push(track);}
      removeTrack(track){this.tracks=this.tracks.filter(t=>t!==track);}
      getTracks(){return [...this.tracks];}
    }
  };
  vm.runInNewContext(meetScript,context);
  return { element, events, root, document:context.document, location, credentials:()=>auth };
}

test('Meet uses the NVR session to load rooms and never requests media on load', async () => {
  const auth = btoa('operator:test');
  const calls = [];
  const { element, events } = meetLobby({auth, fetch:async (path, options)=>{
    calls.push([path,options.headers.Authorization]);
    return {ok:true,json:async()=>[{id:'default',generation:'one',participants:2}]};
  },mediaDevices:{getUserMedia(){assert.fail('capture must be opt-in');}}});
  await events.pageshow();
  assert.deepEqual(calls,[['/api/sfu/rooms/', 'Basic '+auth]]);
  assert.equal(element('nvr-user').textContent,'operator');
  assert.equal(element('nvr-room').value,'default');
});

test('Meet sends an expired session back to login and retains valid non-admin credentials', async () => {
  for (const code of [0,401,403]) {
    const auth=code?btoa('operator:test'):null;
    let count=0;
    const {root,events,credentials}=meetLobby({auth,fetch:async()=>{
      count++;
      return {ok:false,status:code,json:async()=>({})};
    }});
    await events.pageshow();
    assert.equal(count,code?1:0);
    assert.equal(root.dataset.auth,'required');
    assert.equal(credentials(),code===403?auth:null);
  }
});

test('disabling a pending camera preview or leaving the page releases late tracks', async () => {
  let resolve,stops=0;
  const camera={kind:'video',stop(){stops++;}};
  const {element,events}=meetLobby({auth:btoa('operator:test'),mediaDevices:{
    getUserMedia(){return new Promise(done=>{resolve=done;});}
  }});
  const option=element('camera');
  for(const action of ['off','leave']){
    option.checked=true;
    option.listeners.change();
    if(action==='off'){option.checked=false;option.listeners.change();}
    else events.pagehide();
    resolve({getTracks:()=>[camera]});
    await new Promise(r=>setImmediate(r));
  }
  assert.equal(stops,2);
  assert.equal(element('preview').srcObject,null);
});

test('denied device access resets the toggle and still allows joining without capture', async () => {
  const {element}=meetLobby({auth:btoa('operator:test'),mediaDevices:{
    async getUserMedia(){throw new Error('NotAllowedError');}
  }});
  for (const id of ['microphone','camera']) {
    const option=element(id);
    option.checked=true;
    await option.listeners.change();
    assert.equal(option.checked,false);
    assert.equal(element('join').disabled,false);
    assert.match(element('error').textContent,/权限/);
  }
});

test('an unavailable SFU keeps room refresh accessible and blocks joining until recovery', async () => {
  let available=false;
  const {events,element}=meetLobby({auth:btoa('operator:test'),fetch:async()=>available
    ? {ok:true,json:async()=>[{id:'default',generation:'one',participants:0}]}
    : {ok:false,status:503,json:async()=>({error:'SFU rooms unavailable'})}
  });
  await events.pageshow();
  assert.equal(element('join').disabled,true);
  assert.match(element('nvr-room-status').textContent,/sfu.enabled/);
  assert.equal(element('nvr-rooms-refresh').disabled,false);
  available=true;
  await element('nvr-rooms-refresh').listeners.click();
  assert.equal(element('join').disabled,false);
});

test('preview explains device failures and keeps other input warnings on retry', async () => {
  let name;
  const {element}=meetLobby({mediaDevices:{
    async getUserMedia(){throw Object.assign(new Error('raw browser error'),{name});}
  }});
  for (const [reason,hint] of [
    ['NotAllowedError',/权限/], ['NotFoundError',/未找到/],
    ['NotReadableError',/占用/], ['OverconstrainedError',/重新选择/]
  ]) {
    name=reason;
    element('camera').checked=true;
    await element('camera').listeners.change();
    assert.match(element('error').textContent,hint);
    assert.equal(element('join').disabled,false);
  }
  element('microphone').checked=true;
  await element('microphone').listeners.change();
  await element('camera').listeners.change();
  assert.equal(element('error').hidden,false);
  assert.match(element('error').textContent,/麦克风/);
  assert.doesNotMatch(element('error').textContent,/摄像头/);
});

test('sound recovery remains available until all remote audio plays', async () => {
  const {element}=meetLobby();
  const button=element('enable-audio');
  const audio={play:async()=>{throw new Error('Playback blocked');}};
  element('audio-container').querySelectorAll=()=>[audio];
  await button.listeners.click();
  assert.equal(button.hidden,false);
  assert.match(element('error').textContent,/声音/);
  audio.play=async()=>{};
  await button.listeners.click();
  assert.equal(button.hidden,true);
  assert.equal(element('error').hidden,true);
});

for (const change of ['closed','recreated']) test(`a ${change} room requires explicit selection after refresh`, async () => {
  const main = {id:'default',generation:'main',participants:0};
  const office = {id:'office',generation:'one',participants:1};
  let rooms = [main,office], tickets = 0;
  const {events,element} = meetLobby({auth:btoa('operator:test'),fetch:async path=>{
    if (path==='/api/sfu/ticket') tickets++;
    return {ok:true,json:async()=>rooms};
  }});
  await events.pageshow();
  const select = element('nvr-room');
  select.value = 'office';
  select.listeners.change();
  rooms = change==='closed' ? [main] : [main,{...office,generation:'two'}];
  for (let i=0;i<2;i++) {
    await element('nvr-rooms-refresh').listeners.click();
    assert.equal(select.value,'');
    assert.equal(element('join').disabled,true);
    assert.equal(element('nvr-room-close').disabled,true);
    assert.match(element('nvr-room-status').textContent,/重新选择/);
    element('join-form').listeners.submit({preventDefault(){}});
    assert.equal(tickets,0);
  }
  select.value = change==='closed' ? 'default' : 'office';
  select.listeners.change();
  assert.equal(element('join').disabled,false);
  assert.doesNotMatch(element('nvr-room-status').textContent,/重新选择/);
});

test('a failed initial room list disables join and preserves refresh', async () => {
  let failed=true;
  const {events,element}=meetLobby({auth:btoa('operator:test'),fetch:async()=>failed
    ? {ok:false,status:500,json:async()=>({error:'room operation failed'})}
    : {ok:true,json:async()=>[{id:'default',generation:'one',participants:0}]}
  });
  await events.pageshow();
  assert.equal(element('join').disabled,true);
  assert.equal(element('nvr-rooms-refresh').disabled,false);
  assert.match(element('nvr-room-status').textContent,/刷新/);
  failed=false;
  await element('nvr-rooms-refresh').listeners.click();
  assert.equal(element('join').disabled,false);
});

for (const stage of ['rooms','ticket']) test(`${stage} request timeout includes response body`, async () => {
  let timeout;
  const {events,element}=meetLobby({auth:btoa('operator:test'),schedule:fn=>{timeout=fn;},fetch:async(path,{signal})=>{
    if (!path.includes(stage)) return {ok:true,json:async()=>[{id:'default',generation:'one',participants:0}]};
    return {ok:true,json:()=>new Promise((_,reject)=>signal.addEventListener('abort',()=>reject(new Error('aborted'))))};
  }});
  const loading=events.pageshow();
  if (stage==='ticket') {
    await loading;
    timeout=null;
    element('join-form').listeners.submit({preventDefault(){}});
  }
  await new Promise(resolve=>setImmediate(resolve));
  assert.equal(typeof timeout,'function');
  timeout();
  await new Promise(resolve=>setImmediate(resolve));
  assert.equal(element('nvr-rooms-refresh').disabled,false);
  assert.equal(element('join').disabled,stage==='rooms');
  assert.match(element(stage==='rooms'?'nvr-room-status':'error').textContent,/超时/);
});

function meetingTransport(onSocket = () => {}, commands=[]) {
  class Socket {
    static OPEN=1;
    constructor(){
      onSocket(this);
      this.readyState=1;
      setImmediate(()=>this.onmessage({data:JSON.stringify({type:'snapshot',snapshot:{Generation:'gen',Participants:this.participants||[],Publications:[]}})}));
    }
    send(data){
      const command=JSON.parse(data);
      commands.push(command);
      const {id}=command;
      setImmediate(()=>this.onmessage({data:JSON.stringify({type:'result',id,sdp:'answer',publication:{ID:'p'+id}})}));
    }
    close(){this.readyState=3;}
  }
  class Peer {
    iceGatheringState='complete'; connectionState='connected';
    createDataChannel(){} close(){}
    addTransceiver(){return {sender:{}};}
    removeTrack(){}
    async createOffer(){return {sdp:'offer'};}
    async setLocalDescription(desc){this.localDescription=desc;}
    async setRemoteDescription(){}
  }
  return {Socket,Peer};
}

for (const code of [401,403,404]) test(`ticket ${code} ends recovery without repeated attempts`, async () => {
  let socket,retry,tickets=0;
  const {Socket,Peer} = meetingTransport(value => { socket = value; });
  const {events,root,element,credentials}=meetLobby({
    auth:btoa('operator:test'),socket:Socket,peer:Peer,
    schedule(fn,ms){if([1000,2000,4000].includes(ms)){retry=fn;return;}return setTimeout(fn,ms);},
    fetch:async path=>{
      if (path==='/api/sfu/rooms/') return {ok:true,json:async()=>[{id:'default',generation:'gen',participants:0}]};
      if (++tickets===1) return {ok:true,json:async()=>({ticket:'first'})};
      return {ok:false,status:code,json:async()=>({error:'denied'})};
    }
  });
  await events.pageshow();
  element('join-form').listeners.submit({preventDefault(){}});
  for(let i=0;i<10 && element('share').disabled;i++) await new Promise(resolve=>setImmediate(resolve));
  assert.equal(element('share').disabled,false);
  socket.close();
  socket.onclose();
  const resume=retry;
  retry=null;
  resume();
  await new Promise(resolve=>setImmediate(resolve));
  assert.equal(tickets,2);
  assert.equal(retry,null);
  assert.equal(root.dataset.phase,'lobby');
  if (code===404) {
    assert.equal(element('join').disabled,true);
    assert.match(element('nvr-room-status').textContent,/刷新/);
    await element('nvr-rooms-refresh').listeners.click();
    assert.equal(element('nvr-room').value,'');
    assert.equal(element('join').disabled,true);
  } else {
    assert.equal(root.dataset.auth,'required');
    assert.equal(!!credentials(),code===403);
  }
});

const inviteToken = 'a'.repeat(64);
const inviteHash = '#invite=' + inviteToken;
const inviteRoom = {room_id:'huddle',generation:'gen',title:'例会 <b>',host_name:'林青'};
const inviteAuth = btoa('operator:test');
const jsonResponse = data => ({ok:true,json:async()=>data});
const tick = () => new Promise(resolve=>setImmediate(resolve));

test('invitation clears the fragment, survives same-tab login once and never fetches the room list', async () => {
  const storage = new Map();
  const loggedOut = meetLobby({storage,hash:inviteHash});
  assert.equal(loggedOut.location.hash,'');
  await loggedOut.events.pageshow();
  assert.equal(loggedOut.root.dataset.auth,'required');
  assert.equal(storage.size,0);
  loggedOut.element('nvr-login-link').listeners.click();
  assert.deepEqual([...storage.values()],[inviteToken]);
  const calls = [];
  const {events,element,root} = meetLobby({auth:inviteAuth,storage,fetch:async(path,options)=>{
    calls.push([path,options.headers.Authorization,JSON.parse(options.body)]);
    return jsonResponse(inviteRoom);
  }});
  assert.equal(storage.size,0);
  await events.pageshow();
  assert.deepEqual(calls,[['/api/sfu/admission/preview','Basic '+inviteAuth,{token:inviteToken}]]);
  assert.equal(element('admission-title').textContent,inviteRoom.title);
  assert.match(element('admission-host').textContent,/林青/);
  assert.equal(root.dataset.admission,'ready');
  assert.equal(element('join').disabled,true);
  assert.equal(element('nvr-room-create').listeners.click,undefined);
});

test('expired invite cannot join the default room or capture', async () => {
  let requests=0,captures=0;
  const {events,element,root}=meetLobby({auth:inviteAuth,hash:inviteHash,
    mediaDevices:{getUserMedia(){captures++;}},
    fetch:async()=>{requests++;return {ok:false,status:410,json:async()=>({})};}});
  await events.pageshow();
  element('join-form').listeners.submit({preventDefault(){}});
  element('camera').checked=true;
  await element('camera').listeners.change();
  assert.equal(root.dataset.admission,'expired');
  assert.equal(requests,1);
  assert.equal(captures,0);
  assert.equal(element('join').disabled,true);
  assert.match(element('admission-status').textContent,/失效/);
});

test('a revoked invitation retires the pending request and offers no retry', async () => {
  let poll;
  const {events,element,root}=meetLobby({auth:inviteAuth,hash:inviteHash,
    schedule(fn,ms){if(ms===3000)poll=fn;},
    fetch:async path=>{
      if (path.endsWith('/preview')) return jsonResponse(inviteRoom);
      if (path.endsWith('/apply')) return jsonResponse({id:'123456abcdef',status:'pending'});
      if (path.endsWith('/status')) return jsonResponse({id:'123456abcdef',status:'cancelled'});
      throw new Error('unexpected '+path);
    }});
  await events.pageshow();
  await element('admission-apply').listeners.click();
  assert.match(element('admission-status').textContent,/123456/);
  await poll();
  assert.equal(root.dataset.admission,'expired');
  assert.equal(element('admission-apply').hidden,true);
  assert.equal(element('join').disabled,true);
});

test('a cancelled request ignores an approval that arrives after cancellation', async () => {
  let poll,resolveStatus;
  const {events,element,root}=meetLobby({auth:inviteAuth,hash:inviteHash,
    schedule(fn,ms){if(ms===3000)poll=fn;},
    fetch:async path=>{
      if (path.endsWith('/preview')) return jsonResponse(inviteRoom);
      if (path.endsWith('/apply')) return jsonResponse({id:'app',status:'pending'});
      if (path.endsWith('/status')) return new Promise(resolve=>{resolveStatus=resolve;});
      if (path.endsWith('/cancel')) return {ok:true,status:204};
      throw new Error('unexpected '+path);
    }});
  await events.pageshow();
  await element('admission-apply').listeners.click();
  const pending=poll();
  await element('admission-cancel').listeners.click();
  resolveStatus(jsonResponse({id:'app',status:'approved',role:'member'}));
  await pending;
  assert.equal(root.dataset.admission,'ready');
  assert.equal(element('join').disabled,true);
  assert.equal(element('admission-apply').hidden,false);
});

for (const role of ['member','viewer']) test('invited '+role+' confirms joining, reconnects with its grant and cancels on leave', async () => {
  let poll, socket, reconnect, captures=0;
  const calls=[];
  const {Socket,Peer}=meetingTransport(value=>{socket=value;});
  const {events,element,root}=meetLobby({auth:inviteAuth,hash:inviteHash,socket:Socket,peer:Peer,
    mediaDevices:{getUserMedia(){captures++;},getDisplayMedia(){captures++;}},
    schedule(fn,ms){if(ms===3000)poll=fn; if(ms===1000)reconnect=fn;},
    fetch:async (path,options)=>{
      const action=path.split('/').pop();
      calls.push([path,JSON.parse(options.body)]);
      if(action==='preview')return jsonResponse(inviteRoom);
      if(action==='apply')return jsonResponse({id:'app',status:'pending'});
      if(action==='status')return jsonResponse({id:'app',status:'approved',role});
      if(action==='ticket')return jsonResponse({ticket:'access'});
      if(action==='cancel')return {ok:true,status:204};
      throw new Error('unexpected '+path);
    }});
  await events.pageshow();
  await element('admission-apply').listeners.click();
  const client=calls[1][1].client;
  assert.match(client,/^[a-f0-9]{64}$/);
  assert.equal(root.dataset.admission,'pending');
  assert.equal(element('join').disabled,true);
  element('microphone').checked=true;
  await element('microphone').listeners.change();
  await poll();
  assert.equal(root.dataset.admission,'approved');
  assert.equal(root.dataset.role,role);
  assert.equal(element('join').disabled,false);
  assert.equal(element('microphone').checked,false);
  assert.equal(calls.length,3);
  element('join-form').listeners.submit({preventDefault(){}});
  for(let i=0;i<6;i++) await tick();
  assert.equal(root.dataset.phase,'call');
  assert.equal(element('mute').disabled,role==='viewer');
  assert.equal(element('share').disabled,true);
  if(role==='viewer') await element('mute').listeners.click();
  await element('share').listeners.click();
  element('open-bridges').listeners.click();
  assert.equal(captures,0);
  socket.close();
  socket.onclose();
  reconnect();
  for(let i=0;i<6;i++) await tick();
  assert.equal(root.dataset.phase,'call');
  element('leave').listeners.click();
  await tick();
  assert.deepEqual(calls.slice(2),['status','ticket','status','ticket','cancel'].map(action=>['/api/sfu/admission/'+action,{id:'app',client}]));
  assert.equal(element('join').disabled,true);
  assert.equal(root.dataset.admission,'ready');
});

test('temporary room creator issues an invite, handles applications and clears the link on revoke', async () => {
  const requests=[];
  const rooms=[{id:'default',generation:'main',participants:0}];
  const room={id:'huddle',title:'夜班例会',generation:'gen',participants:0,host:true};
  let expires_at, pending=[], socket, reconnect;
  const {Socket,Peer}=meetingTransport(value=>{socket=value;});
  const {events,element}=meetLobby({auth:inviteAuth,socket:Socket,peer:Peer,
    schedule(fn,ms){if(ms===1000)reconnect=fn;},
    fetch:async(path,options)=>{
      const body=options.body && JSON.parse(options.body);
      if(path==='/api/sfu/rooms/' && !body) return jsonResponse(rooms);
      requests.push([path,body]);
      if(path==='/api/sfu/rooms/'){rooms.push(room);return jsonResponse(room);}
      if(path==='/api/sfu/ticket')return jsonResponse({ticket:'access'});
      if(path.endsWith('/queue'))return jsonResponse({expires_at,pending});
      if(path.endsWith('/issue')){
        expires_at='2030-01-01T10:30:00Z';
        pending=[{id:'app',name:'<b>陈昕</b>'}];
        return jsonResponse({expires_at,token:inviteToken});
      }
      if(path.endsWith('/qr'))return {ok:true,blob:async()=>new Blob()};
      if(path.endsWith('/decide'))pending=[];
      if(path.endsWith('/revoke'))expires_at=undefined;
      return {ok:true,status:204};
    }});
  await events.pageshow();
  element('nvr-room-title').value=room.title;
  element('nvr-room-create').listeners.click();
  await tick();
  assert.equal(element('nvr-room').value,room.id);
  assert.deepEqual(requests[0],['/api/sfu/rooms/',{title:room.title}]);
  element('join-form').listeners.submit({preventDefault(){}});
  for(let i=0;i<6;i++)await tick();
  assert.equal(element('room-description').textContent,'主持人');
  assert.equal(element('open-invites').hidden,false);
  element('open-invites').listeners.click();
  element('invite-minutes').value='15';
  await element('invite-issue').listeners.click();
  await tick();
  const key={room_id:room.id,generation:room.generation};
  assert.equal(element('invite-qr').hidden,false);
  assert.equal(element('invite-link').value,'https://nvr.test/sfu-meet/'+inviteHash);
  assert.equal(element('invite-count').textContent,'1');
  const [name,actions]=element('invite-pending').children[0].children;
  assert.match(name.textContent,/<b>陈昕<\/b>/);
  assert.deepEqual(Array.from(actions.children,b=>b.dataset.decision),['member','viewer','deny']);
  await actions.children[1].listeners.click();
  await tick();
  assert.equal(element('invite-count').hidden,true);
  socket.close();
  socket.onclose();
  assert.equal(element('invite-link').value,'');
  reconnect();
  for(let i=0;i<6;i++)await tick();
  assert.equal(element('invite-link').value,'https://nvr.test/sfu-meet/'+inviteHash);
  await element('invite-revoke').listeners.click();
  await tick();
  assert.equal(element('invite-link').value,'');
  assert.equal(element('invite-qr').hidden,true);
  assert.deepEqual(requests.filter(([url])=>url.includes('/invites/')&&!url.endsWith('/queue')),[
    ['/api/sfu/invites/issue',{...key,minutes:15}],
    ['/api/sfu/invites/qr',{...key,origin:'https://nvr.test',token:inviteToken}],
    ['/api/sfu/invites/decide',{...key,id:'app',decision:'viewer'}],
    ['/api/sfu/invites/revoke',key]
  ]);
  element('leave').listeners.click();
  assert.equal(element('moderation-dialog').open,true);
  element('leave-self').listeners.click();
  assert.equal(element('open-invites').hidden,true);
});

const hostMember={ID:'host123',Name:'林青',Role:'host',CanShare:true};
const invitedMember={ID:'guest123',Name:'陈昕',Role:'member',Microphone:'muted',Camera:'disconnected'};

async function liveMembers({host=false,mediaDevices,endRoom}={}){
  const requests=[],commands=[];
  let socket,poll,removed=false,retry,revision;
  const {Socket,Peer}=meetingTransport(value=>{
    socket=value;
    if(revision!==undefined)socket.participants=[{...invitedMember,Self:true,CaptureRevision:revision}];
  },commands);
  const room={id:'room1',generation:'gen',title:'例会',host:true};
  const {events,root,element,document}=meetLobby({auth:inviteAuth,hash:host?'':inviteHash,socket:Socket,peer:Peer,mediaDevices,
    schedule(fn,ms){if(ms===3000)poll=fn;if(ms===1000)retry=fn;},
    fetch:async (path,options)=>{
      requests.push({path,method:options.method,body:options.body&&JSON.parse(options.body)});
      if (options.method === 'DELETE' && endRoom) return endRoom(socket);
      if(path==='/api/sfu/rooms/')return jsonResponse([{id:'default',generation:'main'},room]);
      if(path.endsWith('/preview'))return jsonResponse(inviteRoom);
      if(path.endsWith('/apply'))return jsonResponse({id:'guest123',status:'pending'});
      if(path.endsWith('/status'))return jsonResponse({id:'guest123',status:removed?'removed':'approved',role:'member'});
      if(path.endsWith('/ticket'))return jsonResponse({ticket:'ticket'});
      if(path.endsWith('/queue'))return jsonResponse({pending:[]});
      return {ok:true,status:204};
    }});
  await events.pageshow();
  if(host)element('nvr-room').value=room.id;
  else {await element('admission-apply').listeners.click();await poll();}
  element('join-form').listeners.submit({preventDefault(){}});
  for(let i=0;i<6;i++)await tick();
  function snapshot(changes={},Publications=[]){
    const Participants=[{...hostMember,Self:host},{...invitedMember,Self:!host,...changes}];
    socket.onmessage({data:JSON.stringify({type:'snapshot',snapshot:{Generation:'gen',Participants,Publications}})});
  }
  snapshot({},host ? [{ID:'mic',Kind:'audio',ParticipantID:invitedMember.ID,Source:'microphone',Codec:'audio/opus'}] : []);
  return {element,root,events,document,requests,commands,snapshot,
    remove(){removed=true;socket.close();socket.onclose();},
    async reconnect(nextRevision){
      revision=nextRevision;
      socket.close();socket.onclose();
      await retry();
      for(let i=0;i<8;i++)await tick();
    }
  };
}

test('host targets one participant, confirms account removal and ends only the current room generation',async()=>{
  const {element,root,requests,snapshot}=await liveMembers({host:true});
  element('open-tracks').listeners.click();
  const cards=element('member-list').children;
  assert.equal(cards.length,2);
  const guest=cards.find(node=>node.dataset.id===invitedMember.ID);
  const nodes=node=>[node,...node.children.flatMap(nodes)];
  const labels=nodes(guest).map(node=>node.textContent).join(' ');
  assert.match(labels,/陈昕.*guest1/);
  assert.match(labels,/已静音/);
  assert.match(labels,/已断开/);
  const click=action=>nodes(element('member-list')).find(node=>node.dataset.action===action).listeners.click();
  await click('viewer');
  snapshot({Role:'viewer'});
  await click('member');
  snapshot();
  await click('allow_share');
  snapshot({CanShare:true});
  await click('revoke_share');
  await click('remove');
  assert.equal(element('moderation-dialog').open,true);
  element('moderation-cancel').listeners.click();
  assert.equal(requests.some(r=>r.body?.action==='remove'),false);
  await click('remove');
  await element('moderation-confirm').listeners.click();
  assert.deepEqual(requests.filter(r=>r.path.endsWith('/moderate')).map(r=>r.body),
    ['viewer','member','allow_share','revoke_share','remove'].map(action=>({room_id:'room1',generation:'gen',id:'guest123',action})));
  element('leave').listeners.click();
  element('end-meeting').listeners.click();
  element('moderation-cancel').listeners.click();
  assert.equal(root.dataset.phase,'call');
  assert.equal(requests.some(r=>r.method==='DELETE'),false);
  element('leave').listeners.click();
  element('end-meeting').listeners.click();
  await element('moderation-confirm').listeners.click();
  assert.equal(requests.find(r=>r.method==='DELETE').path,'/api/sfu/rooms/room1?generation=gen');
  assert.equal(root.dataset.phase,'lobby');
  assert.equal(element('nvr-room').value,'');
});

test('live downgrade stops camera and screen, ignores late permission and never restores capture automatically',async()=>{
  let complete;
  const captures=[];
  const capture=kind=>{
    const track={kind,id:String(captures.length),readyState:'live',enabled:true,stop(){this.readyState='ended';}};
    captures.push(track);
    return {getTracks:()=>[track],getVideoTracks:()=>[track]};
  };
  const {root,element,commands,snapshot,remove,requests}=await liveMembers({mediaDevices:{
    getUserMedia:({video})=>video?capture('video'):new Promise(resolve=>{complete=()=>resolve(capture('audio'));}),
    getDisplayMedia:()=>capture('video')
  }});
  await element('camera-toggle').listeners.click();
  await element('camera-toggle').listeners.click();
  assert.equal(commands.filter(cmd=>cmd.type==='devices').at(-1).camera,'muted');
  snapshot({CanShare:true},[{ID:'p',ParticipantID:hostMember.ID,Source:'screen',Kind:'video'}]);
  assert.equal(element('share').disabled,true);
  snapshot({CanShare:true});
  assert.equal(element('share').disabled,false);
  await element('share').listeners.click();
  snapshot({CanShare:false});
  assert.equal(captures[1].readyState,'ended');
  assert.equal(captures[0].readyState,'live');
  const pending=element('mute').listeners.click();
  snapshot({Role:'viewer'});
  assert.equal(captures[0].readyState,'ended');
  assert.equal(root.dataset.role,'viewer');
  snapshot({Role:'member'});
  complete();
  await pending;
  assert.equal(captures.length,3);
  assert.equal(captures[2].readyState,'ended');
  assert.equal(commands.filter(cmd=>cmd.type==='publish').length,2);
  assert.equal(element('camera-toggle').disabled,false);
  assert.equal(element('share').disabled,true);
  await element('camera-toggle').listeners.click();
  remove();
  await tick();
  assert.equal(captures.at(-1).readyState,'ended');
  assert.equal(root.dataset.phase,'lobby');
  assert.match(element('admission-status').textContent,/移出/);
  assert.equal(requests.filter(r=>r.path.endsWith('/ticket')).length,1);
});

test('revoking and restoring sharing ignores a pending screen picker',async()=>{
  let complete;
  const video={kind:'video',id:'screen',readyState:'live',stop(){this.readyState='ended';}};
  const stream={getTracks:()=>[video],getVideoTracks:()=>[video]};
  const {element,snapshot,commands}=await liveMembers({mediaDevices:{
    getDisplayMedia:()=>new Promise(resolve=>{complete=()=>resolve(stream);})
  }});
  snapshot({CanShare:true});
  const pending=element('share').listeners.click();
  snapshot({CanShare:false});
  snapshot({CanShare:true});
  complete();
  await pending;
  assert.equal(video.readyState,'ended');
  assert.equal(commands.some(cmd=>cmd.type==='publish'),false);
  assert.equal(element('share').disabled,false);
  element('leave').listeners.click();
});

test('pending approval reflects host departure and return without another application',async()=>{
  let poll,online=false;
  const {events,element}=meetLobby({auth:inviteAuth,hash:inviteHash,
    schedule(fn,ms){if(ms===3000)poll=fn;},
    fetch:async path=>{
      if(path.endsWith('/preview')) return jsonResponse(inviteRoom);
      return jsonResponse({id:'app',status:'pending',host_online:online});
    }});
  await events.pageshow();
  await element('admission-apply').listeners.click();
  assert.match(element('admission-status').textContent,/等待主持人批准/);
  await poll();
  assert.match(element('admission-status').textContent,/暂离/);
  online=true;
  await poll();
  assert.match(element('admission-status').textContent,/等待主持人批准/);
});

for (const disconnected of [true,false]) test('failed meeting close '+(disconnected?'releases capture after socket close':'keeps healthy call available for retry'),async()=>{
  const video={kind:'video',id:'camera',readyState:'live',enabled:true,stop(){this.readyState='ended';}};
  const {element,root}=await liveMembers({host:true,mediaDevices:{getUserMedia:()=>({getTracks:()=>[video]})},
    endRoom(socket){
      if(disconnected){socket.close();socket.onclose();}
      return {ok:false,status:503,json:async()=>({})};
    }});
  await element('camera-toggle').listeners.click();
  element('leave').listeners.click();
  element('end-meeting').listeners.click();
  await element('moderation-confirm').listeners.click();
  assert.equal(root.dataset.phase,disconnected?'lobby':'call');
  assert.equal(video.readyState,disconnected?'ended':'live');
  assert.match(element('error').textContent,/未能确认会议/);
  if(!disconnected){
    assert.equal(element('leave').disabled,false);
    element('leave').listeners.click();
    element('leave-self').listeners.click();
  }
});

test('device disconnected during publication releases its server track before the next capture',async()=>{
  const track={kind:'video',id:'camera',readyState:'live',enabled:true,stop(){this.readyState='ended';}};
  const {element,commands}=await liveMembers({mediaDevices:{getUserMedia:()=>{
    setImmediate(()=>track.stop());
    return {getTracks:()=>[track]};
  }}});
  await element('camera-toggle').listeners.click();
  const publish=commands.find(cmd=>cmd.type==='publish');
  assert.equal(commands.find(cmd=>cmd.type==='unpublish')?.publication_id,'p'+publish.id);
  assert.equal(element('camera-toggle').disabled,false);
  element('leave').listeners.click();
});

for(const changed of [true,false]) test('guest reconnect '+(changed?'discards capture after missed restriction and regrant':'keeps capture when permissions were unchanged'),async()=>{
  const video={kind:'video',id:'camera',readyState:'live',enabled:true,stop(){this.readyState='ended';}};
  const {element,root,commands,reconnect}=await liveMembers({mediaDevices:{getUserMedia:()=>({getTracks:()=>[video]})}});
  await element('camera-toggle').listeners.click();
  await reconnect(changed?1:0);
  assert.equal(root.dataset.phase,'call');
  assert.equal(video.readyState,changed?'ended':'live');
  assert.equal(commands.filter(c=>c.type==='publish').length,changed?1:2);
  if(changed)assert.match(element('error').textContent,/权限.*重新开启/);
  element('leave').listeners.click();
});

function sendShortcut(events, key, options={}) {
  let handled = false;
  events.keydown({key,preventDefault(){handled=true;},...options});
  return handled;
}

test('Meet shortcuts respect editing, composition, modifiers, dialogs and live permissions', async()=>{
  const captures=[];
  const {events,element,snapshot}=await liveMembers({mediaDevices:{
    async getUserMedia(opts) {
      const kind = Object.keys(opts)[0];
      captures.push(kind);
      return {getTracks:()=>[{kind,id:kind,enabled:true,stop(){}}]};
    }
  }});
  const key=(k,opts)=>sendShortcut(events,k,opts);
  for(const opts of [{target:{tagName:'INPUT'}},{target:{tagName:'SELECT'}},{target:{tagName:'TEXTAREA'}},
    {target:{isContentEditable:true}},{isComposing:true},{keyCode:229},{repeat:true},{ctrlKey:true},
    {metaKey:true},{altKey:true},{shiftKey:true},{defaultPrevented:true}]) assert.equal(key('m',opts),false);
  element('moderation-dialog').open=true;
  assert.equal(key('v'),false);
  element('moderation-dialog').open=false;
  assert.deepEqual(captures,[]);
  assert.equal(key('m'),true);
  assert.equal(key('m'),false);
  for(let i=0;i<5;i++)await tick();
  assert.equal(key('v'),true);
  for(let i=0;i<5;i++)await tick();
  assert.deepEqual(captures,['audio','video']);
  snapshot({Role:'viewer'});
  assert.equal(key('v'),false);
  assert.equal(key('m'),false);
  assert.equal(key('p'),true);
  assert.equal(element('drawer').hidden,false);
  assert.equal(key('Escape'),true);
  assert.equal(element('drawer').hidden,true);
  assert.equal(key('l'),false);
  element('leave').listeners.click();
  assert.equal(key('f'),false);
});

for(const native of [false,true]) test('view mode exits on Escape and leave, native fullscreen '+native,async()=>{
  const {events,root,element,document}=await liveMembers();
  root.requestFullscreen=async()=>{
    if(!native)throw new Error('unavailable');
    document.fullscreenElement=root;
    events.fullscreenchange();
  };
  document.exitFullscreen=async()=>{document.fullscreenElement=null;events.fullscreenchange();};
  assert.equal(sendShortcut(events,'f'),true);
  await tick();
  assert.equal(root.dataset.view,native?'fullscreen':'focus');
  sendShortcut(events,'p');
  sendShortcut(events,'Escape');
  assert.equal(element('drawer').hidden,true);
  assert.ok(root.dataset.view);
  sendShortcut(events,'Escape');
  await tick();
  assert.ok(!root.dataset.view);
  await element('view-fullscreen').listeners.click();
  assert.ok(root.dataset.view);
  element('leave').listeners.click();
  await tick();
  assert.ok(!root.dataset.view);
  assert.ok(!document.fullscreenElement);
});

test('a late fullscreen request cannot strand the lobby in immersive mode',async()=>{
  const {events,root,element,document}=await liveMembers();
  let enter;
  root.requestFullscreen=()=>new Promise(resolve=>{enter=()=>{document.fullscreenElement=root;events.fullscreenchange();resolve();};});
  document.exitFullscreen=async()=>{document.fullscreenElement=null;events.fullscreenchange();};
  sendShortcut(events,'f');
  element('leave').listeners.click();
  enter();
  await tick();
  assert.ok(!document.fullscreenElement);
  assert.ok(!root.dataset.view);
});

async function viewingCall(t) {
  const call = await remoteMeeting();
  const {element, socket, publication} = call;
  t.after(() => element('leave').listeners.click());
  const stage = element('tiles');
  const members = [{ID:'local',Name:'林青',Self:true},{ID:'remote',Name:'陈昕'}];
  const camera = {...publication, RTPReady:true};
  const screen = {...camera, ID:'share', ParticipantID:'local', Source:'screen'};
  const snapshot = (Publications, Participants = members) => socket.onmessage({
    data:JSON.stringify({type:'snapshot', snapshot:{Publications, Participants}})
  });
  const tile = (id, source = 'camera') => stage.children.find(node =>
    node.attributes['data-member'] === id && node.attributes['data-source'] === source);
  const pin = (id, source) => tile(id, source).children.find(node => node.className === 'tile-pin');
  const main = () => stage.children.find(node => node.attributes['data-main'] === 'true');
  return {...call, stage, members, camera, screen, snapshot, tile, pin, main};
}

test('viewing keeps a participant pinned across camera changes and restores automatic sharing on unpin', async t => {
  const {stage, camera, screen, snapshot, tile, pin, main, element} = await viewingCall(t);
  snapshot([camera]);
  assert.equal(stage.attributes['data-layout'], 'grid');
  const button = pin('remote');
  button.listeners.click();
  assert.equal(main(), tile('remote'));
  assert.equal(button.attributes['aria-pressed'], 'true');
  snapshot([screen]);
  assert.equal(main(), tile('remote'));
  snapshot([screen, {...camera, ID:'new-device'}]);
  assert.equal(main(), tile('remote'));
  assert.equal(pin('remote'), button);
  button.listeners.click();
  assert.equal(main(), tile('local','screen'));
  assert.match(element('view-hint').textContent, /共享/);
  snapshot([camera]);
  assert.equal(stage.attributes['data-layout'], 'grid');
  assert.equal(element('view-hint').textContent, '');
});

test('viewing returns to the previous layout and respects a manual grid for the current share', async t => {
  const {stage, members, camera, screen, snapshot, tile, pin, main, element} = await viewingCall(t);
  snapshot([camera]);
  element('layout-focus').listeners.click();
  assert.equal(main(), tile('remote'));
  snapshot([camera, screen]);
  assert.equal(main(), tile('local','screen'));
  snapshot([camera]);
  assert.equal(stage.attributes['data-layout'], 'focus');
  assert.equal(main(), tile('remote'));
  snapshot([screen]);
  element('layout-grid').listeners.click();
  snapshot([screen, camera]);
  assert.equal(stage.attributes['data-layout'], 'grid');
  snapshot([{...screen, ID:'next-share'}, camera]);
  assert.equal(stage.attributes['data-layout'], 'focus');
  pin('remote').listeners.click();
  snapshot([{...screen, ID:'next-share'}], [members[0]]);
  assert.match(element('view-hint').textContent, /共享/);
  snapshot([], [members[0]]);
  assert.equal(stage.attributes['data-layout'], 'grid');
});

test('ending a pinned screen restores the layout selected before sharing', async t => {
  const {camera, screen, snapshot, tile, pin, main, element} = await viewingCall(t);
  snapshot([camera]);
  element('layout-focus').listeners.click();
  snapshot([camera, screen]);
  pin('local','screen').listeners.click();
  snapshot([camera]);
  assert.equal(main(), tile('remote'));
  assert.equal(element('view-hint').textContent, '');
});

test('a rejected fullscreen exit is not retried indefinitely after leave', async () => {
  const {events, root, element, document} = await liveMembers();
  let attempts = 0;
  document.fullscreenElement = root;
  document.exitFullscreen = async () => {
    if (++attempts <= 3) throw new Error('not active');
    document.fullscreenElement = null;
  };
  events.fullscreenchange();
  element('leave').listeners.click();
  await tick();
  assert.equal(attempts, 1);
  assert.ok(!root.dataset.view);
});

test('viewing changes preserve active video and issue no negotiation or subscription commands', async t => {
  const {commands, element, peer, publication, remoteVideo, waitFor, snapshot, pin, tile} = await viewingCall(t);
  snapshot([publication]);
  await waitFor(() => commands.filter(c => c.type === 'offer').length === 2);
  peer.ontrack({transceiver:peer.transceiver,track:{kind:'video'}});
  const video = remoteVideo();
  const before = commands.length;
  pin('remote').listeners.click();
  snapshot([publication], [{ID:'remote',Name:'陈昕',Microphone:'muted'},{ID:'third'}]);
  element('layout-grid').listeners.click();
  assert.ok(tile('remote').children.includes(video));
  assert.equal(video.playCalls, 1);
  assert.equal(commands.length, before);
});

test('microphone activity follows live tracks without moving tiles or sampling screen audio', async () => {
  let socket, sample, report, polls = 0;
  const commands = [];
  const {Socket, Peer} = meetingTransport(value => { socket = value; }, commands);
  const microphone = {kind:'audio', id:'local', enabled:true, readyState:'live', stop() { this.readyState='ended'; }};
  class AudioPeer extends Peer {
    addTransceiver(track) {
      if (track !== 'audio') return super.addTransceiver(track);
      return {receiver:{track:{kind:'audio',id:'remote',readyState:'live',enabled:true}},stop() {}};
    }
    async getStats() { polls++; return report; }
  }
  const {element, events} = meetLobby({
    auth:inviteAuth, socket:Socket, peer:AudioPeer,
    mediaDevices:{getUserMedia:async()=>({getTracks:()=>[microphone]})},
    schedule(fn, ms) { if (ms === 250) sample = fn; },
    fetch:async path=>path.endsWith('/rooms/')
      ? jsonResponse([{id:'default', generation:'gen'}])
      : jsonResponse({ticket:'ticket'})
  });
  await events.pageshow();
  element('join-form').listeners.submit({preventDefault() {}});
  for(let i=0;i<6;i++) await tick();
  assert.equal(polls, 0);
  await element('mute').listeners.click();
  const micID = 'p' + commands.find(cmd => cmd.type === 'publish').id;
  const Participants = [{ID:'me',Role:'member',Self:true},{ID:'them',Role:'member'}];
  const Publications = [
    {ID:micID,Kind:'audio',Source:'microphone',ParticipantID:'me'},
    {ID:'receive',Kind:'audio',Source:'microphone',ParticipantID:'them',RTPReady:true},
    {ID:'screen',Kind:'audio',Source:'screen',ParticipantID:'me'}
  ];
  const snapshot = () => socket.onmessage({data:JSON.stringify({type:'snapshot',snapshot:{Generation:'gen',Participants,Publications}})});
  snapshot();
  for(let i=0;i<6;i++) await tick();
  const cards = () => element('member-list').children;
  const member = id => cards().find(node=>node.dataset.id === id);
  const tiles = element('tiles');
  const local = {dataset:{member:'me',source:'camera'}};
  const remote = {dataset:{member:'them',source:'camera'}};
  const screen = {dataset:{member:'them',source:'screen'}};
  tiles.replaceChildren(local, remote, screen);
  const levels = [
    {type:'media-source',kind:'audio',trackIdentifier:'local',audioLevel:0},
    {type:'inbound-rtp',kind:'audio',trackIdentifier:'remote',audioLevel:0.6},
    {type:'media-source',kind:'audio',trackIdentifier:'system',audioLevel:1}
  ];
  report = levels;
  assert.equal(typeof sample, 'function');
  await sample();
  assert.equal(polls, 1);
  assert.equal(remote.dataset.speaking, 'true');
  assert.equal(member('them').dataset.speaking, 'true');
  assert.notEqual(local.dataset.speaking, 'true');
  assert.notEqual(screen.dataset.speaking, 'true');
  assert.deepEqual(tiles.children, [local,remote,screen]);
  levels[1].audioLevel = 0;
  await sample();
  assert.equal(remote.dataset.speaking, 'true');
  await sample();
  await sample();
  assert.notEqual(remote.dataset.speaking, 'true');
  levels[0].audioLevel = 0.7;
  levels[1].audioLevel = 0.5;
  await sample();
  assert.equal(local.dataset.speaking, 'true');
  await element('mute').listeners.click();
  levels[1].audioLevel = 0;
  report = Promise.reject(new Error('statistics unavailable'));
  await sample();
  assert.notEqual(remote.dataset.speaking, 'true');
  assert.equal(element('error').textContent, '');
  levels[1].audioLevel = 0.5;
  report = levels;
  Participants[1].Microphone = 'muted';
  snapshot();
  await sample();
  assert.notEqual(member('me').dataset.speaking, 'true');
  assert.notEqual(member('them').dataset.speaking, 'true');
  Participants[1].Microphone = 'on';
  snapshot();
  let finish;
  report = new Promise(resolve=>{ finish=resolve; });
  const pending = sample();
  sample = null;
  element('leave').listeners.click();
  finish(levels);
  await pending;
  assert.equal(sample, null);
  assert.notEqual(remote.dataset.speaking, 'true');
});

async function demandCall(t, count, limit=256) {
  let observer;
  class IntersectionObserver {
    constructor(callback) { observer=this; this.report=callback; this.tiles=new Set(); }
    observe(tile) { this.tiles.add(tile); }
    unobserve(tile) { this.tiles.delete(tile); }
    disconnect() { this.tiles.clear(); }
  }
  const call=await remoteMeeting({IntersectionObserver,document:{
    addEventListener(type,handler) { if(type==='visibilitychange') this.changeVisibility=handler; }
  }});
  const {socket,commands,element,publication,waitFor}=call;
  t.after(()=>element('leave').listeners.click());
  const participants=Array.from({length:count},(_,i)=>({ID:String(i),Name:'成员'+i,Self:i===0}));
  const cameras=participants.slice(1).map(p=>({...publication,ParticipantID:p.ID,ID:'v'+p.ID}));
  const audio=cameras.map(p=>({...p,ID:'a'+p.ParticipantID,Kind:'audio',Source:'microphone',Codec:'audio/opus'}));
  function snapshot(publications=[...cameras,...audio]) {
    socket.onmessage({data:JSON.stringify({type:'snapshot',snapshot:{Participants:participants,Publications:publications,SubscriptionLimit:limit}})});
  }
  const remoteTiles=()=>element('tiles').children.filter(tile=>tile.attributes['data-member']!=='0');
  function visible(...ids) {
    observer.report(remoteTiles().map(target=>{
      const shown=ids.includes(target.attributes['data-member']);
      return {target,isIntersecting:shown,intersectionRatio:shown?1:0};
    }));
  }
  const button=i=>element('track-list').children[i-1].children[1];
  const pin=i=>remoteTiles().find(tile=>tile.attributes['data-member']===String(i)).children.find(child=>child.className==='tile-pin').listeners.click();
  const requests=type=>commands.filter(c=>c.type===type).map(c=>c.publication_id);
  const active=()=>cameras.filter((p,i)=>button(i+1).attributes['aria-pressed']==='true').map(p=>p.ID);
  snapshot();
  await waitFor(()=>requests('subscribe').length>=audio.length);
  return {...call,observer,button,visible,pin,snapshot,requests,active,cameras,audio};
}

test('viewport changes coalesce, offscreen pins win and manual choices survive snapshots',async t=>{
  const {observer,button,visible,pin,snapshot,requests,active,waitFor,element}=await demandCall(t,4);
  assert.deepEqual(requests('subscribe'),['a1','a2','a3']);
  visible('1','2');
  await waitFor(()=>active().length===2);
  assert.deepEqual(active(),['v1','v2']);
  visible('3');
  visible('1','2');
  await new Promise(resolve=>setTimeout(resolve,320));
  assert.deepEqual(requests('unsubscribe'),[]);
  pin(3);
  await waitFor(()=>requests('video_focus').includes('v3'));
  assert.deepEqual(active(),['v1','v2','v3']);
  element('layout-grid').listeners.click();
  await waitFor(()=>requests('video_focus').at(-1)==='' && active().length===2);
  assert.deepEqual(requests('unsubscribe'),['v3']);
  assert.equal(button(3).textContent,'订阅');
  button(3).listeners.click();
  await waitFor(()=>active().length===3);
  button(1).listeners.click();
  await waitFor(()=>active().length===2);
  visible('1');
  snapshot();
  await waitFor(()=>active().length===1);
  assert.deepEqual(active(),['v3']);
  assert.ok(requests('unsubscribe').every(id=>id.startsWith('v')));
  element('leave').listeners.click();
  assert.equal(observer.tiles.size,0);
});

for(const size of [11,12,15]) test('audio first with a fair automatic video budget for '+size+' peers',async t=>{
  const {active,cameras,visible,waitFor,requests,pin}=await demandCall(t,size);
  visible(...cameras.map(p=>p.ParticipantID));
  const max=Math.min(8,Math.floor(256/size)-(size-1));
  await waitFor(()=>active().length===max);
  const paused=cameras.find(p=>!active().includes(p.ID));
  pin(paused.ParticipantID);
  await waitFor(()=>active().includes(paused.ID));
  assert.equal(active().length,max);
  assert.ok(size*(size-1+max)<=256);
  assert.equal(requests('subscribe').filter(id=>id.startsWith('a')).length,size-1);
  assert.equal(requests('unsubscribe').length,1);
});

test('a full room reports a retryable subscription limit and keeps the call open',async t=>{
  const {socket,element,button,requests,visible,waitFor,snapshot}=await demandCall(t,2);
  socket.reject=msg=>msg.type==='subscribe'?'subscription_limit':undefined;
  visible('1');
  await waitFor(()=>button(1).textContent==='重试订阅');
  assert.match(element('error').textContent,/订阅.*上限/);
  snapshot();
  await new Promise(resolve=>setTimeout(resolve,40));
  assert.equal(requests('subscribe').length,2);
  socket.reject=null;
  button(1).listeners.click();
  await waitFor(()=>button(1).textContent==='取消订阅');
  assert.doesNotMatch(element('error').textContent,/上限/);
  assert.equal(element('leave').disabled,false);
});

test('hidden tabs release automatic video but preserve manual video, microphone and screen audio',async t=>{
  const {document,active,cameras,audio,visible,button,snapshot,requests,waitFor}=await demandCall(t,3);
  visible('1');
  await waitFor(()=>active().length===1);
  button(2).listeners.click();
  await waitFor(()=>active().length===2);
  snapshot([...cameras,...audio,{...cameras[0],Source:'screen',ID:'screen'},{...audio[0],Source:'screen',ID:'sound'}]);
  await waitFor(()=>requests('video_focus').includes('screen'));
  document.hidden=true;
  document.changeVisibility();
  await waitFor(()=>requests('unsubscribe').includes('screen') && active().length===1);
  assert.deepEqual(active(),['v2']);
  assert.deepEqual(requests('unsubscribe').sort(),['screen','v1']);
  document.hidden=false;
  document.changeVisibility();
  await waitFor(()=>requests('subscribe').filter(id=>id==='screen').length===2);
  assert.equal(requests('subscribe').filter(id=>id==='sound').length,1);
});

test('a removed publication is already unsubscribed and late events cannot remove a replacement video',async t=>{
  const {peer,commands,publication,remoteVideo,snapshot,tile,waitFor,element}=await viewingCall(t);
  snapshot([publication]);
  await waitFor(()=>commands.filter(c=>c.type==='offer').length===2);
  const old={kind:'video'};
  peer.ontrack({transceiver:peer.transceiver,track:old});
  const toggle=()=>element('track-list').children[0].children[1];
  await waitFor(()=>toggle().textContent==='取消订阅');
  toggle().listeners.click();
  await waitFor(()=>toggle().textContent==='订阅');
  toggle().listeners.click();
  await waitFor(()=>toggle().textContent==='取消订阅');
  peer.ontrack({transceiver:peer.transceiver,track:{kind:'video'}});
  const replacement=remoteVideo();
  old.onended();
  assert.ok(tile('remote').children.includes(replacement));
  snapshot([]);
  await waitFor(()=>commands.filter(c=>c.type==='offer').length===5);
  assert.equal(commands.filter(c=>c.type==='unsubscribe').length,1);
});

test('recovery times out without media and permits muting before republication', async () => {
  const delays = [], peers = [], commands = [];
  const track = {kind:'audio',id:'mic',enabled:true,readyState:'live',stop(){this.readyState='ended';}};
  const {Socket,Peer} = meetingTransport(undefined, commands);
  let retry, timeout;
  class ConnectingPeer extends Peer {
    constructor() {
      super();
      this.connectionState = peers.length ? 'connecting' : 'connected';
      peers.push(this);
    }
  }
  const {events,element,root} = meetLobby({
    auth:inviteAuth,socket:Socket,peer:ConnectingPeer,
    mediaDevices:{getUserMedia:async()=>({getTracks:()=>[track]})},
    schedule(fn,ms) {
      if ([1000,2000,4000].includes(ms)) { delays.push(ms); retry=fn; }
      if (ms===15000) timeout=fn;
    },
    fetch:async path=>jsonResponse(path.endsWith('/rooms/')?[{id:'default',generation:'gen'}]:{ticket:'ok'})
  });
  await events.pageshow();
  element('microphone').checked=true;
  element('join-form').listeners.submit({preventDefault(){}});
  for (let i=0;i<8;i++) await tick();
  peers[0].connectionState='failed';
  peers[0].onconnectionstatechange();
  assert.equal(element('mute').disabled,false);
  await element('mute').listeners.click();
  assert.equal(track.enabled,false);
  for (let i=0;i<3;i++) {
    const resume=retry;
    retry=timeout=null;
    await resume();
    for (let j=0;j<8;j++) await tick();
    assert.equal(track.enabled,false);
    timeout();
  }
  assert.deepEqual(delays,[1000,2000,4000]);
  assert.equal(retry,null);
  assert.equal(track.readyState,'ended');
  assert.equal(root.dataset.phase,'lobby');
});

test('missing H264 keeps audio subscriptions and does not publish a camera', async () => {
  const commands=[];
  let socket;
  const {Socket,Peer}=meetingTransport(s=>{socket=s;},commands);
  const camera={kind:'video',id:'cam',stop(){this.stopped=true;}};
  const {events,element,root}=meetLobby({
    auth:inviteAuth,socket:Socket,peer:Peer,codecs:[],
    mediaDevices:{getUserMedia:async()=>({tracks:[camera],getTracks(){return [...this.tracks];},removeTrack(){this.tracks=[];}})},
    fetch:async path=>jsonResponse(path.endsWith('/rooms/')?[{id:'default',generation:'gen'}]:{ticket:'ok'})
  });
  await events.pageshow();
  element('camera').checked=true;
  element('join-form').listeners.submit({preventDefault(){}});
  for(let i=0;i<8;i++) await tick();
  const Publications=['audio','video'].map(Kind=>({ID:Kind,ParticipantID:'remote',Kind,RTPReady:true,Source:Kind==='audio'?'microphone':'camera'}));
  socket.onmessage({data:JSON.stringify({type:'snapshot',snapshot:{Generation:'gen',Participants:[{ID:'remote'}],Publications}})});
  for(let i=0;i<8;i++) await tick();
  assert.equal(camera.stopped,true);
  assert.equal(root.dataset.phase,'call');
  assert.match(element('error').textContent,/H\.264/);
  assert.deepEqual(commands.filter(c=>c.type==='subscribe').map(c=>c.publication_id),['audio']);
  assert.ok(!commands.some(c=>c.type==='publish'));
  element('leave').listeners.click();
});

test('automatic focus skips muted cameras and screens without RTP',async t=>{
  const {snapshot,screen,camera,members,element,tile,main,pin}=await viewingCall(t);
  const people=[members[0],{...members[1],Camera:'muted'},{ID:'third',Camera:'on'}];
  const active={...camera,ID:'active',ParticipantID:'third'};
  snapshot([camera,active,{...screen,RTPReady:false}],people);
  element('layout-focus').listeners.click();
  assert.equal(main(),tile('third'));
  snapshot([camera,active,screen],people);
  assert.equal(main(),tile('local','screen'));
  pin('remote').listeners.click();
  assert.equal(main(),tile('remote'));
});

for (const state of ['ready','pending','approved']) test('reload revalidates '+state+' invitations without auto-joining',async()=>{
  const storage=new Map(),actions=[];
  const opts={storage,auth:inviteAuth,schedule(){},fetch:async path=>{
    const action=path.split('/').pop();
    actions.push(action);
    if(action==='preview')return jsonResponse(inviteRoom);
    if(action==='apply')return jsonResponse({id:'app',status:state,role:'member'});
    return jsonResponse({id:'app',status:'approved',role:'viewer'});
  }};
  const a=meetLobby({...opts,hash:inviteHash});
  await a.events.pageshow();
  if(state!=='ready')await a.element('admission-apply').listeners.click();
  a.events.pagehide();
  const b=meetLobby(opts);
  await b.events.pageshow();
  assert.equal(actions.at(-1),state==='ready'?'preview':'status');
  assert.equal(b.root.dataset.role,state==='ready'?'':'viewer');
  assert.notEqual(b.root.dataset.phase,'call');
  assert.equal(storage.size,0);
});

test('meeting recording binds the selected source and its audio without starting a player',async()=>{
  const commands=[],requests=[];
  let socket;
  const {Socket,Peer}=meetingTransport(s=>{socket=s;},commands);
  const {element,events}=meetLobby({
    auth:inviteAuth,socket:Socket,peer:Peer,schedule(){},
    fetch:async(path,options)=>{
      if(path.endsWith('/rooms/'))return jsonResponse([{id:'default',generation:'gen'}]);
      if(path.endsWith('/ticket'))return jsonResponse({ticket:'ok'});
      requests.push([path,options]);
      if(path.endsWith('/bridges/'))return jsonResponse({id:'output',stream_id:'output'});
      if(path.endsWith('/stop')||options.method==='DELETE')return {ok:true,status:204};
      return jsonResponse({state:'stopped'});
    }
  });
  await events.pageshow();
  element('join-form').listeners.submit({preventDefault(){}});
  for(let i=0;i<8;i++)await tick();
  const Participants=[{ID:'peer',Name:'成员'}];
  const Publications=[{ID:'screen',Source:'screen',Kind:'video'},{ID:'audio',Source:'screen',Kind:'audio'},{ID:'mic',Source:'microphone',Kind:'audio'}]
    .map(p=>({...p,RTPReady:true,ParticipantID:'peer'}));
  const snapshot=Recording=>socket.onmessage({data:JSON.stringify({type:'snapshot',snapshot:{Generation:'gen',Participants,Publications,Recording}})});
  snapshot();
  element('open-recording').listeners.click();
  await element('record-toggle').listeners.click();
  assert.deepEqual(JSON.parse(requests[0][1].body),{publication_id:'screen',audio_publication_id:'audio',record:true});
  assert.ok(requests[0][1].headers['Idempotency-Key']);
  snapshot({PublicationID:'screen',StartedAt:0});
  assert.match(element('record-state').textContent,/准备/);
  snapshot({PublicationID:'screen',StartedAt:Date.now()});
  assert.equal(element('record-state').textContent,'正在录制');
  assert.equal(element('record-files').hidden,false);
  Publications.splice(1,1);
  snapshot({PublicationID:'screen',StartedAt:Date.now(),Interrupted:true});
  assert.match(element('record-state').textContent,/中断/);
  assert.ok(!requests.some(([path])=>path.endsWith('/stop')));
  snapshot();
  assert.equal(element('record-toggle').textContent,'开始录制');
  await element('record-toggle').listeners.click();
  await element('record-toggle').listeners.click();
  assert.ok(requests.some(([path])=>path.endsWith('/output/stop')));
  assert.ok(!requests.some(([path])=>path.includes('whep')));
  snapshot();
  assert.equal(element('record-notice').hidden,true);
  element('leave').listeners.click();
});

test('meeting center selects a live room without capture and loads only the chosen replay',async()=>{
  const calls=[];
  const {element,events}=meetLobby({auth:inviteAuth,fetch:async path=>{
    calls.push(path);
    if(path.endsWith('/rooms/'))return jsonResponse([{id:'default',generation:'gen'},{id:'team',generation:'a',participants:2}]);
    if(path.endsWith('/history'))return jsonResponse([{title:'周会',started_at:100,ended_at:1000,peak:3,recordings:[{source:'screen',stream_id:'test'}]}]);
    return jsonResponse({recordings:[]});
  }});
  await events.pageshow();
  element('open-center').listeners.click();
  for(let i=0;i<4;i++)await tick();
  const row=element('center-history').children[0];
  assert.equal(row.children[0].textContent,'周会');
  assert.ok(!calls.some(path=>path.includes('/recordings/')));
  row.children[2].listeners.click();
  await tick();
  assert.match(calls.at(-1),/stream_id=test&/);
  element('center-live').children[0].listeners.click();
  assert.equal(element('nvr-room').value,'team');
  assert.ok(!calls.some(path=>path.includes('/ticket')));
});

test('host microphone restriction preserves camera and release requires manual capture',async()=>{
  const tracks=[];
  const {element,snapshot,requests}=await liveMembers({mediaDevices:{getUserMedia:async constraint=>{
    const track={kind:constraint.audio?'audio':'video',enabled:true,id:'t'+tracks.length,readyState:'live',stop(){this.readyState='ended';}};
    tracks.push(track);
    return {getTracks:()=>[track]};
  }}});
  await element('camera-toggle').listeners.click();
  await element('mute').listeners.click();
  snapshot({MicBlocked:true,MicRevision:1});
  assert.equal(tracks[0].readyState,'live');
  assert.equal(tracks[1].readyState,'ended');
  assert.equal(element('mute').disabled,true);
  await element('raise-hand').listeners.click();
  assert.equal(requests.at(-1).path,'/api/sfu/admission/hand');
  snapshot({MicRevision:1,HandRaised:true});
  assert.equal(element('raise-hand').textContent,'放下手');
  snapshot({CameraBlocked:true,CameraRevision:1,MicRevision:1,CoHost:true});
  assert.equal(element('camera-toggle').disabled,true);
  assert.equal(tracks[0].readyState,'ended');
  assert.equal(element('host-actions').hidden,false);
  assert.equal(requests.at(-1).path,'/api/sfu/admission/assist');
  snapshot({CameraRevision:1,MicRevision:1});
  assert.equal(element('camera-toggle').disabled,false);
  assert.equal(element('host-actions').hidden,true);
  assert.equal(element('mute').disabled,false);
  assert.equal(tracks.length,2);
  element('leave').listeners.click();
});

test('receive quality changes keep audio, restore pinned choices and signal low data per viewer', async t=>{
  const {element,active,visible,commands,requests,waitFor,button}=await demandCall(t,5);
  const quality=element('receive-quality');
  const choose=value=>{quality.value=value;quality.listeners.change();};
  visible('1','2','3');
  await waitFor(()=>active().length===3);
  choose('hd');
  await waitFor(()=>active().length===1);
  choose('smooth');
  await waitFor(()=>active().length===2);
  button(4).listeners.click();
  await waitFor(()=>active().includes('v4'));
  choose('audio');
  await waitFor(()=>active().length===0);
  assert.match(element('subscription-status').textContent,/仅接收音频/);
  choose('auto');
  await waitFor(()=>active().length===4);
  assert.deepEqual(commands.filter(c=>c.type==='video_data').map(c=>c.low_data),[true,false]);
  assert.equal(requests('unsubscribe').some(id=>id.startsWith('a')),false);
});

test('flipping a mobile camera replaces the track on the same sender',async()=>{
  const d=await deviceCall('video');
  d.original.getSettings=()=>({facingMode:'user'});
  d.replacement.getSettings=()=>({facingMode:'environment',deviceId:'cam-1'});
  const pending=d.element('flip-camera').listeners.click();
  await d.waitFor(()=>d.releaseSwap);
  assert.equal(d.calls.at(-1).video.facingMode.exact,'environment');
  d.releaseSwap();
  await pending;
  assert.equal(d.sender.track,d.replacement);
  assert.equal(d.element(d.selectID).value,'cam-1');
  assert.equal(d.element(d.selectID).disabled,false);
  assert.equal(d.commands.filter(c=>c==='publish').length,1);
});

test('server diagnostics load only on demand and report unavailable recording separately',async()=>{
  const calls=[];
  const {element,events}=meetLobby({auth:inviteAuth,fetch:async path=>{
    calls.push(path);
    if(path.endsWith('/rooms/'))return jsonResponse([{id:'default',generation:'gen'}]);
    return jsonResponse({media_ready:false,rooms:2,participants:3,publications:4,subscriptions:8,subscription_limit:512,bridges:0,recordings:0});
  }});
  await events.pageshow();
  assert.equal(element('server-diagnostics').hidden,false);
  assert.ok(!calls.includes('/api/sfu/diagnostics'));
  await element('check-server').listeners.click();
  assert.equal(calls.at(-1),'/api/sfu/diagnostics');
  assert.match(element('server-summary').textContent,/桥接和录制暂不可用.*3 台设备.*8\/512/);
  assert.equal(element('check-server').disabled,false);
});

test('replay pages the index, ignores stale failures, seeks and advances across clips',async()=>{
  let finish;
  const calls=[];
  const rows=Array.from({length:101},(_,i)=>({stream_id:'demo',id:String(i+1),duration:10,started_at:i*10000}));
  const {element,events}=meetLobby({auth:inviteAuth,fetch:async path=>{
    calls.push(path);
    if(path.endsWith('/rooms/'))return jsonResponse([{id:'default',generation:'gen'}]);
    if(path.endsWith('/history'))return jsonResponse([{title:'例会',started_at:100,ended_at:1000,peak:3,recordings:[{source:'screen',stream_id:'demo'}]}]);
    if(path.endsWith('/1/download'))return new Promise(resolve=>finish=()=>resolve({ok:false}));
    if(path.endsWith('/download'))return {ok:true,blob:async()=>new Blob(['sample'])};
    const offset=Number(new URL(path,'https://example.test').searchParams.get('offset'));
    return jsonResponse({total:rows.length,recordings:rows.slice(offset,offset+100)});
  }});
  await events.pageshow();
  element('open-center').listeners.click();
  for(let i=0;i<5;i++)await tick();
  element('center-history').children[0].children[2].listeners.click();
  for(let i=0;i<5;i++)await tick();
  const [player,slider,,status,picker,controls,play]=element('record-list').children;
  assert.equal(picker.children.length,101);
  assert.equal(slider.max,'1010');
  assert.equal(calls.filter(p=>p.endsWith('/download')).length,0);
  player.play=async()=>{};
  const first=play.listeners.click();
  await controls.children[1].listeners.click();
  player.onloadedmetadata();
  finish();await first;
  assert.match(status.textContent,/第 2 /);
  slider.value='995';
  await slider.listeners.change();
  player.onloadedmetadata();
  assert.equal(player.currentTime,5);
  player.onended();
  await tick();
  assert.match(calls.at(-1),/101\/download/);
  element('drawer-close').listeners.click();
  assert.equal(element('record-list').children.length,0);
});

test('subscriptions negotiate once per audio or visible video batch',async t=>{
  const {requests,waitFor,visible,active}=await demandCall(t,4);
  visible('1','2','3');
  await waitFor(()=>active().length===3);
  assert.equal(requests('subscribe').length,6);
  assert.equal(requests('offer').length,3);
});

test('a capacity denial retries automatically with a bounded delay',async t=>{
  const {socket,button,visible,waitFor,requests}=await demandCall(t,2);
  socket.reject=msg=>msg.type==='subscribe'?'subscription_limit':undefined;
  visible('1');
  await waitFor(()=>button(1).textContent==='重试订阅');
  socket.reject=null;
  await new Promise(resolve=>setTimeout(resolve,2040));
  await waitFor(()=>button(1).textContent==='取消订阅');
  assert.equal(requests('subscribe').length,3);
});

test('home filters and pages summaries without requesting media or intercepting invites',async()=>{
  for(const hash of ['',inviteHash]){
    const calls=[];
    const {element,events,root}=meetLobby({auth:inviteAuth,hash,fetch:async url=>{
      calls.push(url);
      if(url.endsWith('/preview'))return jsonResponse(inviteRoom);
      if(url.endsWith('/rooms/'))return jsonResponse([{id:'default',generation:'daily'}]);
      if(url.endsWith('offset=50'))return jsonResponse([{id:'before',title:'Older',interrupted:true}]);
      return jsonResponse(Array.from({length:50},(_,i)=>({title:'Weekly '+i,id:String(i)})));
    }});
    element('panel-center').dataset.entry='home';
    await events.pageshow();
    await tick();
    if(hash){
      assert.equal(calls.length,1);
      assert.match(calls[0],/preview$/);
      assert.equal(root.dataset.admission,'ready');
      continue;
    }
    assert.deepEqual(calls,['/api/sfu/rooms/','/api/sfu/history']);
    assert.equal(root.dataset.home,'true');
    element('history-filter').value='weekly 41';
    element('history-filter').listeners.input();
    assert.equal(element('center-history').children.length,1);
    element('history-filter').value='';
    element('history-next').listeners.click();
    await tick();
    assert.match(element('center-history').children[0].children[1].textContent,/中断/);
    assert.equal(element('history-next').disabled,true);
    element('center-prepare').listeners.click();
    assert.equal(root.dataset.home,'false');
    assert.equal(calls.length,3);
  }
});

test('automatic receive changes only on sustained poor and good reports',async()=>{
  let sample, latency=.5;
  const commands=[];
  const {Socket,Peer}=meetingTransport(()=>{},commands);
  class NetworkPeer extends Peer {
    async getStats(){return [{id:'p',type:'candidate-pair',selected:true,currentRoundTripTime:latency}];}
  }
  const {element,events}=meetLobby({auth:inviteAuth,socket:Socket,peer:NetworkPeer,
    schedule(fn,ms){if(ms===250)sample=fn;},
    fetch:async url=>url.endsWith('/rooms/')?jsonResponse([{id:'default',generation:'gen'}]):jsonResponse({ticket:'t'})});
  element('receive-quality').value='auto';
  await events.pageshow();
  element('join-form').listeners.submit({preventDefault(){}});
  for(let i=0;i<8;i++)await tick();
  const windows=async n=>{for(let i=0;i<8*n;i++)await sample();for(let i=0;i<5;i++)await tick();};
  const changes=()=>commands.filter(cmd=>cmd.type==='video_data').map(cmd=>cmd.low_data);
  await windows(2);
  assert.deepEqual(changes(),[]);
  await windows(1);
  assert.deepEqual(changes(),[true]);
  assert.equal(element('adaptive-notice').hidden,false);
  latency=.05;
  await windows(5);
  assert.deepEqual(changes(),[true]);
  latency=.25;
  await windows(1);
  latency=.05;
  await windows(6);
  assert.deepEqual(changes(),[true,false]);
  element('receive-quality').value='hd';
  element('receive-quality').listeners.change();
  latency=.5;
  await windows(5);
  assert.deepEqual(changes(),[true,false]);
  element('leave').listeners.click();
});

for(const kind of ['audio','video']) test('explicit default device recovery for '+kind,async()=>{
  const {element,original,calls}=await deviceCall(kind);
  original.readyState='ended';
  original.onended();
  const button=element('restore-'+kind);
  assert.equal(button.hidden,false);
  assert.equal(calls.length,1);
  await button.listeners.click();
  assert.equal(calls[1][kind],true);
  assert.equal(button.hidden,true);
  element('leave').listeners.click();
});

test('foreground probe coalesces and times out into reconnect when signaling stalls',async()=>{
  let probe,requests=0;
  const {Socket,Peer}=meetingTransport();
  class Silent extends Socket {
    send(data){
      if(JSON.parse(data).type==='ping'){requests++;return;}
      super.send(data);
    }
  }
  const {element,events}=meetLobby({auth:inviteAuth,socket:Silent,peer:Peer,
    schedule(fn,ms){if(ms===12000)probe=fn;},
    fetch:async url=>url.endsWith('/rooms/')?jsonResponse([{id:'default',generation:'gen'}]):jsonResponse({ticket:'t'})});
  await events.pageshow();
  element('join-form').listeners.submit({preventDefault(){}});
  for(let i=0;i<8;i++)await tick();
  events.online();
  events.online();
  assert.equal(requests,1);
  probe();
  await tick();
  assert.match(element('status-text').textContent,/重连/);
  element('leave').listeners.click();
});

test('diagnostic reports whitelist numeric samples and fixed enums only',()=>{
  const script=fs.readFileSync(path.join(__dirname,'../../../internal/sfumeetui/web/diagnostics.js'),'utf8');
  const api=vm.runInNewContext(script+'\nMeetDiagnostics');
  const d=api.start();
  api.recording(d,true);
  api.recording(d,true);
  api.recording(d,false);
  api.recording(d,true);
  d.reason='secret host address';
  const report=api.report({diagnostics:d,subscribed:new Map([['secret',{}]]),failedSubscriptions:new Map(),
    roomID:'secret',networkSample:{loss:.073,rtt:.13,values:{layer:'secret'},sent:'secret'},
    pc:{connectionState:'connected',localDescription:'secret'}},'secret');
  assert.equal(report.recording_interruptions,2);
  assert.equal(report.subscriptions,1);
  assert.equal(report.inbound_loss_percent,7.3);
  assert.equal(report.rtt_ms,130);
  assert.equal(report.first_remote_video_ms,null);
  assert.doesNotMatch(JSON.stringify(report),/secret/);
});
