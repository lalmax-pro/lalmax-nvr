(() => {
  'use strict';
  const {h264Codecs, preferH264, videoUnsupported, desiredSubscriptions, networkStats} = MeetMedia;
  const $ = id => document.getElementById(id);
  const form = $('join-form'), token = $('token'), micOption = $('microphone'), cameraOption = $('camera');
  const micDevice=$('microphone-device'), cameraDevice=$('camera-device');
  const status = $('status-text'), badge = $('connection-badge'), dot = $('status-dot');
  const join = $('join'), leave = $('leave'), mute = $('mute'), cameraToggle = $('camera-toggle'), share = $('share'), shareAudio=$('share-audio'), error = $('error');
  const tiles = $('tiles'), audioContainer = $('audio-container'), trackList = $('track-list');
  const networkPanel=$('network-stats'), networkStatus=$('network-status');
  const nvrMode = document.documentElement?.dataset?.mode === 'nvr';
  let current = null;
  let recovery = null;
  let deviceRefresh = 0;
  let roomBusy = false;
  let roomsUnavailable = false;
  let roomInfo = new Map();

  function deviceConstraint(id) { return id ? {deviceId:{exact:id}} : true; }
  async function refreshDevices() {
    if (!canCapture() || !navigator.mediaDevices?.enumerateDevices) return;
    const request=++deviceRefresh;
    try {
      const devices=await navigator.mediaDevices.enumerateDevices();
      if(request!==deviceRefresh)return;
      for(const [select,kind,fallback] of [[micDevice,'audioinput','麦克风'],[cameraDevice,'videoinput','摄像头']]) {
        const previous=select.value, options=[];let count=0;
        const system=document.createElement('option');system.value='';system.textContent='系统默认';options.push(system);
        for(const device of devices)if(device.kind===kind&&device.deviceId){const option=document.createElement('option');option.value=device.deviceId;option.textContent=device.label||`${fallback} ${++count}`;options.push(option);}
        select.replaceChildren(...options);select.value=options.some(o=>o.value===previous)?previous:'';
      }
    } catch(_) { /* Device enumeration is optional until permission is granted. */ }
  }

  async function switchDevice(kind,select,facing) {
    if (!canCapture()) return;
    const c=current;
    if(!c?.negotiated)return;
    const source=kind==='audio'?'microphone':'camera';
    const entry=[...c.own.values()].find(item=>item.source===source);
    if (!entry || entry.track.readyState === 'ended') {
      c.deviceSelection[kind] = select.value;
      return;
    }
    const old=entry.track, previous=c.deviceSelection[kind], selected=select.value;
    const stillActive = () => current === c && c.stream.getTracks().includes(old) && old.readyState !== 'ended';
    let replacement;
    select.disabled=true;
    try {
      const stream=await navigator.mediaDevices.getUserMedia({[kind]:facing ? {facingMode:{exact:facing}} : deviceConstraint(selected)});
      const tracks=stream.getTracks();replacement=tracks.find(t=>t.kind===kind);
      for(const track of tracks)if(track!==replacement)track.stop();
      if(!replacement)throw new Error('未找到所选设备');
      if(!stillActive()){replacement.stop();return;}
      // Keep the replacement silent until the swap completes, then read the
      // current mute state in case it changed while replaceTrack was pending.
      replacement.enabled=false;
      await entry.sender.replaceTrack(replacement);
      if(!stillActive()){replacement.stop();return;}
      old.onended = null;
      replacement.enabled=old.enabled;
      c.stream.removeTrack(old);c.stream.addTrack(replacement);entry.track=replacement;
      c.deviceSelection[kind]=facing ? replacement.getSettings?.().deviceId || '' : selected;
      select.value=c.deviceSelection[kind];
      old.stop();
      if(c.snapshot)render(c.snapshot,c);
      clearError(kind);
      watchDevice(c, kind);
      void refreshDevices();
    } catch(err) {
      replacement?.stop();
      if (stillActive()) {
        select.value = previous;
        showError('设备切换失败。' + mediaError(kind, err), kind);
      }
    } finally { if (current===c && c.negotiated) select.disabled = false; }
  }
  $('flip-camera').addEventListener('click', () => {
    const camera = current?.stream?.getVideoTracks()[0];
    if (!camera?.enabled || cameraDevice.disabled) return;
    const facing = camera.getSettings?.().facingMode === 'environment' ? 'user' : 'environment';
    return switchDevice('video',cameraDevice,facing);
  });
  const root = document.documentElement;
  const inviteStorage = 'sfu_pending_invite';
  const resumeKey = 'sfu_meet_resume';
  function readInvitation() {
    if (!nvrMode || typeof location === 'undefined' || typeof location.hash !== 'string') return null;
    const pending = sessionStorage.getItem(inviteStorage);
    if (pending) sessionStorage.removeItem(inviteStorage);
    const fragment = location.hash.startsWith('#invite=');
    const saved = sessionStorage.getItem(resumeKey);
    if (saved) sessionStorage.removeItem?.(resumeKey);
    if (!fragment && !pending) {
      if (!saved || window.performance?.getEntriesByType?.('navigation')[0]?.type !== 'reload') return null;
      try {
        const {token, id, client, room, until, account} = JSON.parse(saved);
        if (until > Date.now() && account === atob(sessionStorage.getItem('nvr_auth')).split(':',1)[0] &&
            /^[a-f0-9]{64}$/.test(token)) {
          root.dataset.admission = 'loading';
          return {token, id, client, room, version:0, status:'loading'};
        }
      } catch { /* Ignore incomplete local state. */ }
      return null;
    }
    const token = fragment ? location.hash.slice(8) : pending;
    if (fragment) history.replaceState(null, '', location.pathname);
    root.dataset.admission = 'loading';
    return {token, version:0, status:'loading'};
  }
  const admission = readInvitation();

  function canCapture() {
    return !admission || admission.role === 'member';
  }
  function showAdmission(status, message, role = '') {
    admission.status = root.dataset.admission = status;
    admission.role = root.dataset.role = role;
    $('admission-status').textContent = message;
    $('admission-apply').hidden = !['ready','retry'].includes(status);
    $('admission-apply').textContent = status === 'retry' ? '重新检查邀请' : '申请加入';
    $('admission-cancel').hidden = !['pending','approved'].includes(status);
    $('admission-cancel').textContent = status === 'approved' ? '放弃入会' : '取消申请';
    $('room-description').textContent = role === 'member' ? '成员' : '仅观看';
    updateJoin();
  }
  function admissionError(code) {
    return ({
      400:'邀请格式无效，请联系主持人获取新链接。',
      403:'当前账号无法使用此邀请，请联系主持人。',
      404:'会议已关闭，请联系主持人获取新邀请。',
      409:'主持人暂离，请稍后再申请。',
      410:'邀请已失效或会议已结束，请联系主持人获取新邀请。',
      423:'会议已锁定，请联系主持人。',
      429:'申请过于频繁，请稍后重试。',
      503:'会议服务暂不可用，请稍后重试。'
    })[code] || '无法连接会议服务，请稍后重试。';
  }
  function admissionKey() {
    return {id:admission.id, client:admission.client};
  }
  function admissionPost(action, data, keepalive = false) {
    return roomRequest('/api/sfu/admission/' + action, {method:'POST', body:JSON.stringify(data), keepalive});
  }
  function stopAdmissionPoll() {
    clearTimeout(admission.timer);
    admission.version++;
  }
  async function checkInvitation() {
    stopAdmissionPoll();
    const version = admission.version;
    if (!/^[a-f0-9]{64}$/.test(admission.token)) return showAdmission('expired', admissionError(400));
    showAdmission('loading', '正在检查邀请…');
    try {
      const room = await admissionPost('preview', {token:admission.token});
      if (version !== admission.version) return;
      admission.room = room;
      $('admission-title').textContent = $('room-title').textContent = room.title || room.room_id;
      $('admission-host').textContent = '邀请人 · ' + room.host_name;
      showAdmission('ready', '申请通过后，由你确认加入会议。');
    } catch (err) {
      if (version !== admission.version) return;
      showAdmission([400,403,404,410].includes(err.status) ? 'expired' : 'retry', admissionError(err.status));
    }
  }
  async function requestAdmission(action) {
    stopAdmissionPoll();
    const version = admission.version;
    let data;
    if (action === 'apply') {
      admission.left = false;
      if (!admission.client) {
        const bytes = crypto.getRandomValues(new Uint8Array(32));
        admission.client = Array.from(bytes, byte => byte.toString(16).padStart(2,'0')).join('');
      }
      data = {token:admission.token, client:admission.client};
      showAdmission('loading', '正在提交申请…');
    } else {
      data = admissionKey();
    }
    try {
      const result = await admissionPost(action, data);
      if (version !== admission.version) return;
      admission.id = result.id;
      if (result.status === 'approved' && ['member','viewer'].includes(result.role)) {
        stopPreview();
        admission.captureRevision = 0;
        const role = result.role === 'viewer' ? '仅观看' : '成员，可使用麦克风和摄像头';
        showAdmission('approved', '申请已通过 · ' + role, result.role);
        if (canCapture()) void refreshDevices();
        return;
      }
      if (result.status === 'removed') return showAdmission('removed', '你已被主持人移出本场会议。');
      if (result.status === 'denied') return showAdmission('denied','主持人已拒绝本次申请。');
      if (result.status !== 'pending') return showAdmission('expired', admissionError(410));
      const waiting = action === 'status' && result.host_online === false ? '主持人暂离，等待主持人返回…' : '等待主持人批准…';
      showAdmission('pending','申请编号 ' + result.id.slice(0,6) + '，' + waiting);
    } catch (err) {
      if (version !== admission.version) return;
      if ([400,403,404,410].includes(err.status)) return showAdmission('expired', admissionError(err.status));
      if (action === 'apply') return showAdmission('ready', admissionError(err.status));
      showAdmission('pending','暂时无法获取审批状态，正在重试…');
    }
    admission.timer = setTimeout(() => requestAdmission('status'), 3000);
  }
  async function cancelAdmission(leaving) {
    stopAdmissionPoll();
    admission.left = true;
    sessionStorage.removeItem(resumeKey);
    if (!admission.id || !['pending','approved'].includes(admission.status)) return;
    const version = admission.version;
    stopPreview();
    showAdmission('loading','正在取消…');
    try {
      await admissionPost('cancel', admissionKey(), leaving);
    } catch (err) {
      if (version !== admission.version) return;
      if (!leaving) return requestAdmission('status');
      admission.id = admission.client = null;
      return showAdmission('retry','已离开会议，未能确认授权是否已取消。');
    }
    if (version !== admission.version) return;
    admission.id = admission.client = null;
    showAdmission('ready', leaving ? '已离开会议，重新入会需再次申请。' : '已取消申请。');
  }
  if (admission) {
    $('stage-title').textContent = '会议邀请';
    $('nvr-login-link').addEventListener('click', () => {
      if (/^[a-f0-9]{64}$/.test(admission.token)) sessionStorage.setItem(inviteStorage, admission.token);
    });
    $('admission-apply').addEventListener('click', () => {
      if (admission.status === 'retry') return checkInvitation();
      if (admission.status === 'ready') return requestAdmission('apply');
    });
    $('admission-cancel').addEventListener('click', () => cancelAdmission(false));
  }

  const drawer = $('drawer');
  const panels = {tracks:'成员与轨道', devices:'设备设置', network:'网络诊断', bridges:'我的桥接'};
  if (nvrMode && !admission) {
      panels.invites = '邀请与审批';
      panels.recording = '会议录制';
      panels.center = '会议中心';
    }
  let opened = '';
  function setDrawer(name, initial = false) {
    if (name === 'invites' && !current?.host) return;
    if ((name === 'bridges' && admission) || (name === 'devices' && !canCapture())) return;
    if ((current?.host || current?.self?.CoHost) && (name === 'tracks' || name === 'invites')) {
      $(name === 'tracks' ? 'member-queue' : 'invitation-queue').append($('approval-queue'));
    }
    const previous = opened;
    if (['center','recording'].includes(previous) && name !== previous) {
      clearRecordingFiles();
      if (previous === 'center') {
        centerVersion++;
        $('panel-recording').append($('record-list'));
        historyRows=[];
        $('center-history').replaceChildren();
      }
    }
    opened = name;
    if (root) root.dataset.home = String(name === 'center');
    if (name === 'center') {
      stopPreview();
      updateJoin();
    }
    for (const id of Object.keys(panels)) {
      $('panel-' + id).hidden = name !== id;
      $('open-' + id).setAttribute('aria-expanded', String(name === id));
    }
    drawer.hidden = !name;
    networkPanel.open = name === 'network';
    if (name) {
      $('drawer-title').textContent = panels[name];
      $('drawer-close').focus();
      if (name === 'center') void loadCenter(initial);
      if (name === 'recording' && current) {
        if (!current.snapshot?.Recording) $('record-source').value = '';
        updateRecording(current);
      }
      if (name === 'bridges') void manageBridges();
      if (name === 'invites' && current.link && !current.qr) void showInviteQR(current);
    } else if (previous) {
      $('open-' + previous).focus();
    }
  }
  for (const id of Object.keys(panels)) {
    $('open-' + id).addEventListener('click', () => setDrawer(opened === id ? '' : id));
  }
  $('drawer-close').addEventListener('click', () => setDrawer(''));
  const fullscreen = $('view-fullscreen');
  let toolsTimer;
  function revealTools() {
    if (root?.dataset.view !== 'focus') return;
    root.dataset.tools = 'visible';
    clearTimeout(toolsTimer);
    toolsTimer = setTimeout(() => { delete root.dataset.tools; }, 3200);
  }
  function setView(mode) {
    if (!root) return;
    clearTimeout(toolsTimer);
    delete root.dataset.tools;
    if (mode) root.dataset.view = mode;
    else delete root.dataset.view;
    const label = mode === 'focus' ? '退出专注模式' : mode ? '退出全屏' : '全屏';
    fullscreen.title = label + ' (F)';
    fullscreen.setAttribute('aria-label', label);
    fullscreen.setAttribute('aria-pressed', String(!!mode));
    revealTools();
  }
  function exitView() {
    setView('');
    if (root && document.fullscreenElement === root) {
      void document.exitFullscreen().catch(() => {
        if (root.dataset.phase === 'call' && document.fullscreenElement === root) setView('fullscreen');
      });
    }
  }
  function syncFullscreen() {
    if (root && document.fullscreenElement === root) {
      if (root.dataset.phase !== 'call') return exitView();
      setView('fullscreen');
    } else if (root?.dataset.view === 'fullscreen') setView('');
  }
  async function toggleFullscreen() {
    if (root?.dataset.phase !== 'call' || fullscreen.disabled) return;
    if (root.dataset.view) return exitView();
    if (!root.requestFullscreen || document.fullscreenEnabled === false) return setView('focus');
    const view = viewState;
    fullscreen.disabled = true;
    try {
      await root.requestFullscreen();
      if (view !== viewState) exitView();
      else syncFullscreen();
    } catch {
      if (view === viewState) setView('focus');
    } finally {
      fullscreen.disabled = false;
    }
  }
  fullscreen.addEventListener('click', toggleFullscreen);
  window.addEventListener('fullscreenchange', syncFullscreen);
  window.addEventListener('pointerdown', revealTools);
  window.addEventListener('pointermove', revealTools);
  window.addEventListener('focusin', revealTools);
  window.addEventListener('keydown', event => {
    if (event.defaultPrevented || event.repeat || event.isComposing || event.keyCode === 229 ||
        event.altKey || event.ctrlKey || event.metaKey || event.shiftKey || $('moderation-dialog').open) return;
    const target = event.target;
    if (target?.isContentEditable || ['INPUT','TEXTAREA','SELECT'].includes(target?.tagName)) return;
    revealTools();
    if (event.key === 'Escape') {
      if (opened) setDrawer('');
      else if ($('room-actions').open) $('room-actions').open = false;
      else if (root?.dataset.view) exitView();
      else return;
    } else {
      if ((!current?.negotiated && !recovery) || current?.ending) return;
      switch (event.key.toLowerCase()) {
        case 'p': setDrawer(opened === 'tracks' ? '' : 'tracks'); break;
        case 'f': void toggleFullscreen(); break;
        case 'm':
        case 'v': {
          const audio = event.key.toLowerCase() === 'm';
          if (!canCapture() || (audio ? mute : cameraToggle).disabled) return;
          void toggleDevice(audio ? 'audio' : 'video');
          break;
        }
        default: return;
      }
    }
    event.preventDefault();
  });

  window.addEventListener('click', event => {
    const menu = $('room-actions');
    if (menu.open && !menu.contains(event.target)) menu.open = false;
  });

  function showCall(inCall) {
    const phase = inCall ? 'call' : 'lobby';
    if (root?.dataset.phase === phase) return;
    if (root) root.dataset.phase = phase;
    setDrawer('');
    $(inCall ? 'call-devices' : 'device-home').append($('device-fields'));
    if (!inCall) {
      viewState = {layout:'grid', pin:null};
      exitView();
      $('view-hint').textContent = '';
      tiles.replaceChildren();
    }
  }

  const themeKey = 'nvr_prefs_theme';
  const systemTheme = window.matchMedia?.('(prefers-color-scheme: light)');
  const themeButton = $('theme-toggle');
  function applyTheme() {
    let value;
    try { value = JSON.parse(localStorage.getItem(themeKey)); } catch {}
    const theme = value === 'light' || value === 'dark' ? value : 'system';
    if (root) root.dataset.theme = theme === 'system' ? (systemTheme?.matches ? 'light' : 'dark') : theme;
    themeButton.setAttribute('data-theme', theme);
    themeButton.setAttribute('aria-label', '切换主题，当前' + {system:'跟随系统',light:'浅色',dark:'深色'}[theme]);
  }
  themeButton.addEventListener('click', () => {
    const next = {system:'light', light:'dark', dark:null}[themeButton.dataset.theme];
    try { localStorage.setItem(themeKey, JSON.stringify(next)); } catch { return; }
    applyTheme();
  });
  systemTheme?.addEventListener('change', applyTheme);
  window.addEventListener('storage', event => { if (event.key === themeKey) applyTheme(); });
  applyTheme();

  function requireLogin(forbidden = false) {
    if (admission) {
      stopAdmissionPoll();
      admission.role = root.dataset.role = '';
      admission.id = admission.client = null;
    }
    root.dataset.auth = 'required';
    $('nvr-login-message').textContent = forbidden
      ? '当前账号没有会议权限，请返回 NVR 并切换到超级管理员账号。'
      : '使用 NVR 账号登录后会自动返回会议。';
    $('nvr-login-link').hidden = forbidden;
    $('guest-code').hidden = !forbidden;
    if (current || recovery) leaveMeeting();
    else stopPreview();
  }

  if (nvrMode) {
    token.required = false;
    token.disabled = true;
    window.addEventListener('hashchange', () => {
      if (location.hash.startsWith('#invite=')) location.reload();
    });
    window.addEventListener('pageshow', async () => {
      const encoded = sessionStorage.getItem('nvr_auth');
      if (!encoded) return requireLogin();
      try {
        $('nvr-user').textContent = atob(encoded).split(':', 1)[0];
      } catch {
        sessionStorage.removeItem('nvr_auth');
        return requireLogin();
      }
      sessionStorage.removeItem?.(resumeKey);
      applyTheme();
      root.dataset.auth = 'ready';
      if (admission) {
        if (admission.id && admission.client && admission.room) {
          $('admission-title').textContent = $('room-title').textContent = admission.room.title || admission.room.room_id;
          $('admission-host').textContent = '邀请人 · ' + admission.room.host_name;
          showAdmission('loading','正在核对入会申请…');
          return requestAdmission('status');
        }
        return checkInvitation();
      }
      await roomAction('initial');
      if (root.dataset.auth==='ready' && !roomsUnavailable && !current && !recovery && $('panel-center').dataset?.entry==='home') setDrawer('center',true);
    });
  }

  // Each device has one owner. Discard a late permission result if its
  // toggle, selected input or page changed while the prompt was open.
  const preview = $('preview');
  const micLevel = $('mic-level');
  const inputs = {
    audio: {option:micOption, select:micDevice},
    video: {option:cameraOption, select:cameraDevice}
  };
  let meterFrame, audioContext;
  function showPreview(kind, stream) {
    if (kind === 'video') {
      preview.srcObject = stream;
      preview.hidden = !stream;
      $('preview-empty').hidden = !!stream;
      $('preview-message').textContent = '摄像头已关闭';
      return;
    }
    if (audioContext) {
      cancelAnimationFrame(meterFrame);
      void audioContext.close();
      audioContext = null;
    }
    micLevel.hidden = true;
    if (!stream || !window.AudioContext) return;
    try {
      audioContext = new AudioContext();
      const analyser = audioContext.createAnalyser();
      analyser.fftSize = 512;
      audioContext.createMediaStreamSource(stream).connect(analyser);
      const samples = new Uint8Array(analyser.fftSize);
      micLevel.hidden = false;
      const sample = () => {
        analyser.getByteTimeDomainData(samples);
        let peak = 0;
        for (const value of samples) peak = Math.max(peak, Math.abs(value - 128));
        micLevel.value = Math.min(1, peak / 64);
        meterFrame = requestAnimationFrame(sample);
      };
      sample();
    } catch { micLevel.hidden = true; }
  }
  function resetPreview(kind, keep = false) {
    const input = inputs[kind];
    input.request = null;
    if (!keep) input.track?.stop();
    input.track = null;
    showPreview(kind, null);
  }
  function stopPreview() {
    for (const kind of Object.keys(inputs)) {
      resetPreview(kind);
      inputs[kind].option.checked = false;
    }
  }
  function updateJoin() {
    const requesting = !!inputs.audio.request || !!inputs.video.request;
    join.disabled = !!current || !!recovery || roomBlocked() || requesting;
    $('join-label').textContent = requesting ? '等待设备授权…' : '加入会议';
  }
  function mediaError(kind, err) {
    const screen = kind === 'screen';
    const label = screen ? '屏幕共享' : kind === 'audio' ? '麦克风' : '摄像头';
    if (window.isSecureContext === false) return '请使用 HTTPS 或 localhost 访问以启用' + label + '。';
    if (screen && !navigator.mediaDevices?.getDisplayMedia) return '当前浏览器不支持屏幕共享。';
    if (!screen && !navigator.mediaDevices?.getUserMedia) return '当前浏览器不支持采集' + label + '。';
    switch (err?.name) {
      case 'NotAllowedError':
        return screen ? '未开始共享。请重新选择窗口或屏幕，或检查浏览器和系统的屏幕录制权限。'
          : '未获得' + label + '权限，请在浏览器和系统设置中允许访问。';
      case 'NotFoundError':
        return screen ? '未找到可共享的窗口或屏幕。' : '未找到' + label + '，请检查设备连接。';
      case 'NotReadableError':
        return screen ? '无法读取屏幕，请检查系统的屏幕录制权限。' : '无法读取' + label + '，请检查设备是否被占用。';
      case 'OverconstrainedError':
        return '所选' + label + '不可用，请重新选择。';
      case 'AbortError':
        return screen ? '未开始共享，可重新选择窗口或屏幕。' : label + '采集已中断，请重试。';
      default:
        return screen ? '屏幕共享失败，请重试。' : label + '不可用，请检查设备和浏览器权限。';
    }
  }
  async function changePreview(kind) {
    if (!canCapture()) return;
    const input = inputs[kind];
    if (current || recovery) return;
    resetPreview(kind);
    clearError(kind);
    if (!input.option.checked) return updateJoin();
    const request = input.request = {};
    updateJoin();
    if (kind === 'video') $('preview-message').textContent = '正在打开摄像头…';
    try {
      const stream = await navigator.mediaDevices.getUserMedia({[kind]:deviceConstraint(input.select.value)});
      if (input.request !== request) {
        stream.getTracks().forEach(track => track.stop());
        return;
      }
      input.track = stream.getTracks()[0];
      input.track.onended = () => {
        if (input.track !== stream.getTracks()[0]) return;
        resetPreview(kind);
        input.option.checked = false;
        showError((kind === 'audio' ? '麦克风' : '摄像头') + '已断开，请重新选择设备。', kind);
      };
      showPreview(kind, stream);
      void refreshDevices();
    } catch (err) {
      if (input.request !== request) return;
      resetPreview(kind);
      input.option.checked = false;
      showError(mediaError(kind, err), kind);
    } finally {
      if (input.request === request) input.request = null;
      updateJoin();
    }
  }
  for (const [kind, input] of Object.entries(inputs)) {
    input.option.addEventListener('change', () => changePreview(kind));
    input.select.addEventListener('change', () => current ? switchDevice(kind, input.select) : changePreview(kind));
  }
  function takePreview() {
    const tracks = [];
    for (const [kind,input] of Object.entries(inputs)) {
      if (input.track) {
        input.track.onended = null;
        tracks.push(input.track);
      }
      resetPreview(kind, true);
      input.option.checked = false;
    }
    return tracks.length ? new MediaStream(tracks) : null;
  }
  function checkDevices() {
    if (!canCapture()) return;
    // Some mobile browsers expose an ended track on resume before firing ended.
    for (const track of current?.stream?.getTracks() || []) {
      if (track.readyState==='ended') track.onended?.();
    }
    void refreshDevices();
  }
  navigator.mediaDevices?.addEventListener?.('devicechange',checkDevices);
  void refreshDevices();

  function state(text, connected = false) {
    status.textContent = text; badge.querySelector('span').textContent = connected ? '已连接' : text;
    badge.classList.toggle('connected', connected); dot.classList.toggle('on', connected);
  }
  const warnings = new Map();
  function renderNotices() {
    error.textContent = [...warnings.values()].join(' ');
    error.hidden = warnings.size === 0;
  }
  function showError(message, source = 'general') {
    warnings.set(source, message);
    renderNotices();
  }
  function clearError(source) {
    if (source) warnings.delete(source);
    else warnings.clear();
    renderNotices();
  }
  function cancelRecovery() {
    const r=recovery;recovery=null;
    if(!r)return;
    clearTimeout(r.timer);
    if(current?.stream!==r.stream)r.stream?.getTracks().forEach(t=>t.stop());
    if(nvrMode)updateRoomControls();
  }
  let networkTimer=null, networkGeneration=0, networkPrevious=new Map();
  function activeMicrophones(c) {
    const tracks = new Map();
    const states = new Map(c.snapshot.Participants?.map(p => [p.ID, p.Microphone]));
    for (const p of c.snapshot.Publications || []) {
      if (p.Source !== 'microphone' || p.Kind !== 'audio') continue;
      const own = c.own.get(p.ID);
      const state = states.get(p.ParticipantID);
      if (!own && ((state && state !== 'on') || c.disabledTracks.has(p.ID))) continue;
      const track = own?.track || c.subscribed.get(p.ID)?.transceiver.receiver?.track;
      if (!track?.id || !track.enabled || track.muted || track.readyState === 'ended') continue;
      const key = (own ? 'media-source:' : 'inbound-rtp:') + track.id;
      tracks.set(key, p.ParticipantID);
    }
    return tracks;
  }

  function paintActivity(c) {
    if (!c.activity) return;
    const speaking = new Set();
    for (const [key, member] of activeMicrophones(c)) {
      if (c.activity.speaking.has(key)) speaking.add(member);
    }
    function mark(node, active) {
      if ((node.dataset?.speaking === 'true') === active) return;
      if (active) node.dataset.speaking = 'true';
      else delete node.dataset.speaking;
    }
    for (const tile of tiles.children) {
      mark(tile, tile.dataset?.source !== 'screen' && speaking.has(tile.dataset?.member));
    }
    for (const card of $('member-list').children) mark(card, speaking.has(card.dataset?.id));
  }

  function receiveMode(c) {
    return quality.value==='auto' && c.adaptive?.low ? 'smooth' : quality.value;
  }
  function sampleNetwork(c, stats) {
    const report=networkStats(stats,c.networkBaseline || new Map());
    c.networkBaseline=report.next;
    c.networkSample=report;
    if (quality.value!=='auto') return;
    const previous=receiveMode(c);
    c.adaptive=MeetMedia.adaptReceive(c.adaptive,report);
    if (previous!==receiveMode(c)) refreshDemand(c);
  }
  function startActivity(c) {
    if (typeof c.pc.getStats !== 'function') return;
    const interval = 250, threshold = 0.02, holdSamples = 3;
    const activity = c.activity = {speaking:new Map(), ticks:0};
    async function sample() {
      if (current !== c || c.activity !== activity) return;
      const tracks = activeMicrophones(c);
      const next = new Map();
      const measure=++activity.ticks%8===0;
      if ((tracks.size || measure) && !document.hidden) {
        try {
          const stats = await c.pc.getStats();
          if (current !== c || c.activity !== activity) return;
          if (measure && !document.hidden) sampleNetwork(c,stats);
          stats.forEach(item => {
            const key = item.type + ':' + item.trackIdentifier;
            if (!tracks.has(key) || !Number.isFinite(item.audioLevel)) return;
            const remaining = item.audioLevel >= threshold ? holdSamples : (activity.speaking.get(key) || 0) - 1;
            if (remaining > 0) next.set(key, remaining);
          });
        } catch {
          if (measure) c.adaptive=MeetMedia.adaptReceive(c.adaptive);
          next.clear();
        }
      }
      if (current !== c || c.activity !== activity) return;
      activity.speaking = next;
      paintActivity(c);
      const speaker = [...next.keys()].map(key => tracks.get(key)).find(id => id && c.tileViews?.get('member:'+id)?.available);
      if (speaker && speaker !== c.lastSpeaker) {
        c.lastSpeaker = speaker;
        if (viewState.layout === 'focus' && !viewState.pin) refreshDemand(c);
      }
      activity.timer = setTimeout(sample, interval);
    }
    activity.timer = setTimeout(sample, interval);
  }

  function stopActivity(c) {
    if (!c.activity) return;
    clearTimeout(c.activity.timer);
    c.activity.speaking.clear();
    paintActivity(c);
    c.activity = null;
  }

  function clearNetworkStats(message='加入会议后可查看。') {
    networkGeneration++;clearTimeout(networkTimer);networkTimer=null;networkPrevious=new Map();
    for(const id of ['network-grade','network-send','network-receive','network-loss','network-rtt','network-layers','network-layer-state'])$(id).textContent='—';
    networkStatus.textContent=message;
  }
  function updateNetworkStats(report) {
    const {next, values} = networkStats(report,networkPrevious);
    networkPrevious = next;
    for (const [id,value] of Object.entries(values)) $(id).textContent = value;
  }
  function startNetworkStats(c) {
    clearNetworkStats(c?'正在获取统计…':'加入会议后可查看。');
    if(!networkPanel.open || !c?.pc)return;
    if(typeof c.pc.getStats!=='function'){networkStatus.textContent='当前浏览器不支持网络统计。';return;}
    const generation=networkGeneration;
    const collect=async()=>{
      if(generation!==networkGeneration || current!==c || !networkPanel.open)return;
      try {const report=await c.pc.getStats();if(generation!==networkGeneration || current!==c || !networkPanel.open)return;updateNetworkStats(report);}
      catch(_){if(generation!==networkGeneration || current!==c || !networkPanel.open)return;networkPrevious=new Map();for(const id of ['network-grade','network-send','network-receive','network-loss','network-rtt','network-layers','network-layer-state'])$(id).textContent='—';networkStatus.textContent='暂时无法获取统计。';}
      networkTimer=setTimeout(collect,2000);
    };
    void collect();
  }
  networkPanel.addEventListener('toggle',()=>{if(networkPanel.open)startNetworkStats(current);else clearNetworkStats();});

  function closeCurrent() {
    const c = current; current = null;clearNetworkStats();
    if (c) {
      clearTimeout(c.noteTimer);
      $('attendance-note').textContent='';
      clearTimeout(c.recordTimer);
      $('record-notice').hidden = true;
      clearRecordingFiles();
      stopActivity(c);
      $('adaptive-notice').hidden=true;
      for (const kind of ['audio','video']) $('restore-'+kind).hidden=true;
      c.observer?.disconnect();
      clearTimeout(c.subscriptionRetry);
      clearTimeout(c.visibilityTimer);
      clearError('capacity');
    }
    if (c && !c.recovery) showCall(false);
    if (c) {
      if (c.host || c.self?.CoHost) {
        $('invitation-queue').append($('approval-queue'));
        stopInvites(c);
      }
      if ($('moderation-dialog').open) $('moderation-dialog').close();
      $('member-search').value='';
      $('member-list').replaceChildren();
      $('member-status').textContent = '';
      c.ticketRequest?.abort();
      clearTimeout(c.connectTimer);
      clearTimeout(c.disconnectTimer?.id);c.disconnectTimer=null;
      for (const pending of c.pending.values()) { clearTimeout(pending.timer); pending.reject(new Error('连接已关闭')); }
      if(nvrMode) for(const bridge of c.bridges.values()) { bridge.closeRequested=true; void stopBridge(c,bridge,true); }
      c.pending.clear(); c.ws?.close(); c.pc?.close(); c.stream?.getTracks().forEach(t => t.stop()); c.screen?.getTracks().forEach(t => t.stop());
    }
    audioContainer.replaceChildren(); trackList.replaceChildren(); const empty=document.createElement('p');empty.className='track-empty';empty.textContent='加入会议后显示远端轨道。';trackList.append(empty); $('enable-audio').hidden = true; $('refresh-notice').hidden = true;
    if(nvrMode){$('bridge-list').replaceChildren();$('bridge-status').textContent='';$('bridge-video').srcObject=null;$('bridge-video').hidden=true;}
    leave.disabled = true; mute.disabled = true; cameraToggle.disabled = true; share.disabled = true;shareAudio.disabled=false;micDevice.disabled=false;cameraDevice.disabled=false;
    $('share-label').textContent = '共享屏幕';
    share.setAttribute('aria-pressed','false');
    join.disabled = false;
    if(nvrMode)updateRoomControls();
  }
  function renderTracks(snapshot, c, participants) {
    const members = new Map(participants.map((p, index) => [p.ID, p.Name || `成员 ${index + 1}`]));
    const tracks = (snapshot.Publications || []).filter(p => !c.own.has(p.ID));
    trackList.replaceChildren();
    const roster = nvrMode && participants.some(member => member.Role);
    $('roster').hidden = !roster;
    $('tracks-title').hidden = trackList.hidden = roster;
    const destinations = roster ? renderMembers(c, participants, tracks) : new Map();
    if (!tracks.length) { const empty=document.createElement('p');empty.className='track-empty';empty.textContent='暂无远端轨道。';trackList.append(empty);return; }
    for (const p of tracks) {
      const row=document.createElement('div');row.className='track-row';
      const info=document.createElement('div');info.className='track-info';
      const title=document.createElement('strong');const source=p.Source==='screen'?(p.Kind==='audio'?'屏幕音频':'屏幕共享'):p.Source==='camera'?'摄像头':'麦克风';
      title.textContent=`${members.get(p.ParticipantID)||'远端成员'} · ${source}`;
      const detail=document.createElement('small');detail.textContent=`${p.Codec} · ${p.ID.slice(0,8)}`;info.append(title,detail);
      const button=document.createElement('button');button.type='button';button.className='track-toggle';
      const subscribed = c.subscribed.has(p.ID);
      const failed = c.failedSubscriptions.has(p.ID);
      const action = subscribed ? '取消订阅' : '订阅';
      const requested = c.desired.has(p.ID);
      const paused = p.RTPReady && !requested && !c.disabledTracks.has(p.ID);
      if (paused && !failed) detail.textContent += ' · 按需暂停';
      if (c.manualTracks.has(p.ID) && subscribed) detail.textContent += ' · 手动订阅';
      if (c.failedSubscriptions.get(p.ID) === 'subscription_limit') detail.textContent += ' · 订阅已达上限';
      const pending = !failed && subscribed !== requested;
      if (failed) {
        detail.textContent += ' · ' + action + '失败';
        button.textContent = '重试' + action;
      } else if (!p.RTPReady) {
        button.textContent = '等待媒体';
      } else {
        button.textContent = pending ? '正在' + action : action;
      }
      const audioOnly = p.Kind === 'video' && quality.value === 'audio' && !subscribed;
      if (audioOnly) button.textContent = '仅音频';
      button.disabled = audioOnly || !c.negotiated || !p.RTPReady || pending;
      button.setAttribute('aria-pressed', String(subscribed));
      button.setAttribute('aria-label', `${button.textContent} ${title.textContent} ${p.ID.slice(0,8)}`);
      button.addEventListener('click', () => {
        if (current !== c || button.disabled) return;
        c.failedSubscriptions.delete(p.ID);
        if (subscribed) {
          c.disabledTracks.add(p.ID);
          c.manualTracks.delete(p.ID);
        } else {
          c.disabledTracks.delete(p.ID);
          if (p.Kind === 'video') c.manualTracks.add(p.ID);
        }
        refreshDemand(c);
      });
      row.append(info,button);
      (destinations.get(p.ParticipantID) || trackList).append(row);
    }
  }
  const roleNames = {host:'主持人', admin:'管理员', member:'成员', viewer:'仅观看'};
  function deviceLabel(member, kind, publications) {
    const audio = kind === 'microphone';
    const published = publications.some(p => p.ParticipantID === member.ID && p.Source === kind);
    const reported = member[audio ? 'Microphone' : 'Camera'];
    const state = published ? (reported === 'muted' ? 'muted' : 'on') : (reported === 'disconnected' ? 'disconnected' : 'off');
    const labels = {on:'开启', muted:audio ? '已静音' : '已关闭', off:'未发布', disconnected:'已断开'};
    return (audio ? '麦克风' : '摄像头') + (labels[state] || labels.off);
  }
  function renderMembers(c, participants, tracks) {
    const publications = c.snapshot.Publications || [];
    const destinations = new Map();
    const cards = participants.map(member => {
      const card = document.createElement('div');
      card.className = 'member-card';
      card.dataset.id = member.ID;
      const needle = ($('member-search').value || '').trim().toLowerCase();
      card.hidden = !((member.Name || '')+' '+member.ID.slice(0,6)).toLowerCase().includes(needle);
      const identity = document.createElement('div');
      identity.className = 'member-identity';
      const avatar = document.createElement('span');
      avatar.className = 'member-avatar';
      const name = member.Name || '成员';
      avatar.textContent = Array.from(name)[0];
      const heading = document.createElement('div');
      const label = document.createElement('strong');
      label.textContent = name + (member.Self ? '（我）' : '');
      const badge = document.createElement('small');
      badge.textContent = (roleNames[member.Role] || '成员') + ' · ' + member.ID.slice(0,6);
      if (member.CanShare && member.Role === 'member') badge.textContent += ' · 可共享';
      if (member.HandRaised) badge.textContent += ' · 已举手';
      if (member.CoHost) badge.textContent += ' · 联席主持人';
      if (member.CameraBlocked) badge.textContent += ' · 摄像头已限制';
      if (member.MicBlocked) badge.textContent += ' · 麦克风已限制';
      heading.append(label, badge);
      identity.append(avatar, heading);
      card.append(identity);
      const state = document.createElement('p');
      state.textContent = ['microphone','camera'].map(kind => deviceLabel(member, kind, publications)).join(' · ');
      if (publications.some(p => p.ParticipantID === member.ID && p.Source === 'screen')) state.textContent += ' · 共享中';
      card.append(state);
      if (c.host && !member.Self && member.Role === 'admin') {
        const transfer=document.createElement('button');
        transfer.type='button';
        transfer.textContent='转移主持人';
        transfer.disabled=!!c.moderating;
        transfer.addEventListener('click',()=>{
          if(window.confirm('将主持权限转给 '+member.Name+'（'+member.ID.slice(0,6)+'）？'))void moderate(c,member,'transfer');
        });
        card.append(transfer);
      }
      if ((c.host || (c.self?.CoHost && !member.CoHost)) && !member.Self && ['member','viewer'].includes(member.Role)) {
        const actions = document.createElement('div');
        actions.className = 'member-actions';
        const add = (action, title) => {
          const button = document.createElement('button');
          button.type = 'button';
          button.dataset.action = action;
          button.textContent = title;
          button.disabled = !!c.moderating;
          button.addEventListener('click', () => action === 'remove' ? askModeration(c, member) : moderate(c, member, action));
          actions.append(button);
        };
        if (member.Role === 'viewer') {
          if(c.host) add('member','设为参会成员');
        } else {
          if (!member.MicBlocked) add('mute','静音并限制麦克风');
          else if (c.host) add('allow_mic','允许开启麦克风');
          if (!member.CameraBlocked) add('block_camera','关闭并限制摄像头');
          else if (c.host) add('allow_camera','允许开启摄像头');
          if (c.host) {
            add('viewer','设为仅观看');
            add(member.CoHost?'revoke_cohost':'cohost',member.CoHost?'撤销联席主持':'设为联席主持');
          }
          if (member.CanShare) add('revoke_share', '撤销共享');
          else add('allow_share', '允许共享');
        }
        if (member.HandRaised) add('lower_hand','放下手');
        if(c.host) add('remove', '移出该账号所有设备');
        card.append(actions);
      }
      const count = tracks.filter(p=>p.ParticipantID === member.ID).length;
      if (count && !member.Self) {
        const details = document.createElement('details');
        const summary = document.createElement('summary');
        summary.textContent = '轨道与订阅 · ' + count;
        details.open = c.openTracks?.has(member.ID) || false;
        details.addEventListener('toggle', () => {
          if (!details.isConnected) return;
          c.openTracks ??= new Set();
          if (details.open) c.openTracks.add(member.ID);
          else c.openTracks.delete(member.ID);
        });
        details.append(summary);
        destinations.set(member.ID, details);
        card.append(details);
      }
      return card;
    });
    $('host-actions').hidden=!c.host && !c.self?.CoHost;
    $('raise-hand').hidden=!admission;
    $('raise-hand').textContent=c.self?.HandRaised?'放下手':'举手申请发言';
    $('member-list').replaceChildren(...cards);
    return destinations;
  }

  $('member-search').addEventListener('input',()=>{
    if(current?.snapshot) render(current.snapshot,current);
  });
  $('raise-hand').addEventListener('click',async()=>{
    const c=current;
    if(!admission || !c?.negotiated) return;
    try { await admissionPost('hand',{...admissionKey(),raised:!c.self?.HandRaised}); }
    catch { if(c===current) $('member-status').textContent='举手状态未更新，请重试。'; }
  });
  $('mute-all').addEventListener('click',()=>moderate(current,{ID:''},current?.mutedAll?'release_all':'mute_all'));
  $('lock-room').addEventListener('click',()=>moderate(current,{ID:''},current?.locked?'unlock':'lock'));

  async function moderate(c, member, action) {
    if (!(c?.host || c?.self?.CoHost) || current !== c || c.moderating) return;
    c.moderating = member.ID || action;
    $('member-status').textContent = '正在处理…';
    render(c.snapshot,c);
    try {
      await invitePost(c, 'moderate', {id:member.ID, action});
      if (current===c && (c.host || c.self?.CoHost) && !member.ID) await refreshInvites(c);
      if (current === c) $('member-status').textContent = action === 'remove' ? '已移出该账号的所有设备。' : '已更新参会权限。';
    } catch (err) {
      if (current === c) $('member-status').textContent = [409,410].includes(err.status) ? '成员或会议状态已变化，请重新选择。' : '操作失败，请稍后重试。';
    } finally {
      c.moderating = null;
      if (current === c) render(c.snapshot,c);
    }
  }

  const dialog = $('moderation-dialog');
  function askModeration(c, member = null, ending = false) {
    if (!c?.host || current !== c) return;
    const choosing = !member && !ending;
    $('moderation-title').textContent = member ? '移出成员？' : ending ? '确认结束会议？' : '离开会议？';
    $('moderation-message').textContent = member
      ? '将移出 ' + member.Name + ' 的所有设备，该账号无法使用原邀请再次加入。'
      : ending ? '所有成员将断开连接，邀请和入会授权将失效，会议桥接将停止。'
        : '其他成员可以继续通话。没有在线主持人或联席主持人时，入会审批将暂停。';
    $('leave-self').hidden = $('end-meeting').hidden = !choosing;
    const confirm = $('moderation-confirm');
    confirm.hidden = choosing;
    confirm.textContent = member ? '确认移出' : '确认结束会议';
    dialog.targetMember = member;
    if (!dialog.open) dialog.showModal();
    $('moderation-cancel').focus();
  }
  $('end-meeting').addEventListener('click', () => askModeration(current, null, true));
  $('moderation-confirm').addEventListener('click', () => {
    const member = dialog.targetMember;
    dialog.close();
    return member ? moderate(current, member, 'remove') : endMeeting(current);
  });
  $('moderation-cancel').addEventListener('click', () => dialog.close());
  $('leave-self').addEventListener('click', () => {
    dialog.close();
    exitMeeting();
  });

  async function endMeeting(c) {
    if (!c?.host || current !== c || c.ending) return;
    c.ending = true;
    leave.disabled = true;
    try {
      await closeRoom(c.roomID, c.snapshot.Generation);
    } catch (err) {
      if (current !== c) return;
      if (![404,410].includes(err.status)) {
        c.ending = false;
        leave.disabled = false;
        if (c.ws.readyState !== WebSocket.OPEN) {
          leaveMeeting();
          await roomAction('refresh');
        }
        showError('未能确认会议是否结束，请检查房间列表后重试。');
        return;
      }
    }
    if (current !== c) return;
    leaveMeeting();
    $('nvr-room').value = '';
    await roomAction('ended');
  }
  function closeRoom(id, generation) {
    return roomRequest('/api/sfu/rooms/' + encodeURIComponent(id) + '?generation=' + encodeURIComponent(generation), {method:'DELETE'});
  }
  function nvrAuth() {
    const value = sessionStorage.getItem('nvr_auth');
    if (!value) {
      requireLogin();
      throw new Error('请先登录 NVR');
    }
    return `Basic ${value}`;
  }
  async function nvrRequest(path,options={},retryBody=false) {
    let response;const authorization=nvrAuth();
    try { response=await fetch(path,{...options,headers:{'Authorization':authorization,'Content-Type':'application/json',...(options.headers||{})},cache:'no-store'}); }
    catch (_) { const err=new Error('网络连接失败');err.network=true;throw err; }
    if (response.status === 401 && authorization === 'Basic ' + sessionStorage.getItem('nvr_auth')) {
      sessionStorage.removeItem('nvr_auth');
      requireLogin();
    } else if (response.status === 403 && (path === '/api/sfu/ticket' || (path === '/api/sfu/rooms/' && !options.method))) {
      requireLogin(true);
    }
    if(!response.ok){const body=await response.json().catch(()=>({}));const err=new Error(body.error||`请求失败 (${response.status})`);err.status=response.status;throw err;}
    if(response.status===204)return null;
    if(path==='/api/sfu/invites/qr')return response.blob();
    try { return await response.json(); }
    catch (err) { if(!retryBody)throw err;const failure=new Error('网络连接失败');failure.network=true;throw failure; }
  }
  async function bridgeControlRequest(path,options={}) {
    const timeout=new AbortController(),timer=setTimeout(()=>timeout.abort(),5000);
    try { return await nvrRequest(path,{...options,signal:timeout.signal}); }
    catch (err) {
      if(timeout.signal.aborted){const failure=new Error('桥接管理请求超时，请重试');failure.network=true;throw failure;}
      throw err;
    } finally { clearTimeout(timer); }
  }
  async function closeBridgePlayer(bridge,quiet=false) {
    if(!bridge?.location)return;
    // Player cleanup is best effort: a stalled WHEP request must not prevent
    // the authoritative bridge stop from revoking playback and ending media.
    const timeout=new AbortController(),timer=setTimeout(()=>timeout.abort(),5000);
    try { await fetch(bridge.location,{method:'DELETE',headers:{'Authorization':nvrAuth()},keepalive:quiet,cache:'no-store',signal:timeout.signal}); }
    catch (_) {} finally { clearTimeout(timer); }
  }
  function forgetLocalBridge(c,bridge) {
    if(c.bridges.get(bridge.publication)!==bridge)return;
    bridge.closeRequested=true;bridge.abort.abort();bridge.pc?.close();c.bridges.delete(bridge.publication);
    if(current===c){$('bridge-video').srcObject=null;$('bridge-video').hidden=true;$('bridge-status').textContent='桥接已停止';if(c.snapshot)renderBridgeTracks(c.snapshot,c);}
  }
  let bridgeManagementBusy=false;
  async function manageBridges(action, id) {
    if(bridgeManagementBusy)return;
    bridgeManagementBusy=true;const refresh=$('bridge-management-refresh'), list=$('bridge-management-list'), message=$('bridge-management-status');
    refresh.disabled=true;for(const button of list.querySelectorAll('button'))button.disabled=true;
    message.textContent=action==='stop'?'正在停止桥接…':action==='remove'?'正在删除记录…':'正在加载桥接…';
    try {
      if(action==='stop'){
        const c=current, local=c&&[...c.bridges.values()].find(bridge=>bridge.id===id);
        // If this tab owns the player, close its WHEP session before the
        // bridge stops and revokes the playback credential.
        await closeBridgePlayer(local);
        await bridgeControlRequest(`/api/sfu/bridges/${encodeURIComponent(id)}/stop`,{method:'POST',body:'{}'});
        if(local)forgetLocalBridge(c,local);
      }
      if(action==='remove')await bridgeControlRequest(`/api/sfu/bridges/${encodeURIComponent(id)}`,{method:'DELETE'});
      const bridges=await bridgeControlRequest('/api/sfu/bridges/');
      if(!Array.isArray(bridges)||bridges.some(b=>typeof b.id!=='string'||typeof b.publication_id!=='string'||!['pending','stopping','stopped','failed'].includes(b.state)))throw new Error('桥接列表无效');
      // A timed-out stop may already have completed on the server. Only an
      // explicit terminal status is sufficient to discard the local player.
      const c=current;if(c)for(const local of c.bridges.values())if(local.id&&bridges.some(b=>b.id===local.id&&(b.state==='stopped'||b.state==='failed')))forgetLocalBridge(c,local);
      list.replaceChildren();
      if(!bridges.length){message.textContent='没有可管理的桥接。';return;}
      const labels={pending:'运行中或等待媒体',stopping:'正在停止',stopped:'已停止',failed:'已失败'};
      for(const bridge of bridges){
        const row=document.createElement('div');row.className='track-row';
        const info=document.createElement('div');info.className='track-info';
        const title=document.createElement('strong');title.textContent=`桥接 ${bridge.id}`;
        const detail=document.createElement('small');detail.textContent=`${labels[bridge.state]} · 轨道 ${bridge.publication_id}`;info.append(title,detail);
        const button=document.createElement('button');button.type='button';button.className='track-toggle';
        const terminal=bridge.state==='stopped'||bridge.state==='failed';button.textContent=terminal?'删除记录':'停止桥接';
        button.setAttribute('aria-label',`${button.textContent} ${bridge.id}`);
        button.addEventListener('click',()=>void manageBridges(terminal?'remove':'stop',bridge.id));
        row.append(info,button);list.append(row);
      }
      message.textContent=action==='stop'?'已请求停止；如仍在停止中，请稍后刷新。':action==='remove'?'记录已删除。':`找到 ${bridges.length} 条桥接。`;
    } catch(err) { message.textContent=err.message||'桥接管理失败，请重试。'; }
    finally { bridgeManagementBusy=false;refresh.disabled=false;for(const button of list.querySelectorAll('button'))button.disabled=false; }
  }
  if(nvrMode && !admission)$('bridge-management-refresh').addEventListener('click',()=>void manageBridges());
  async function roomRequest(path, options = {}, controller = new AbortController()) {
    const timer = setTimeout(() => controller.abort(), 10000);
    try {
      return await nvrRequest(path, {...options, signal:controller.signal});
    } catch (err) {
      if (controller.signal.aborted) {
        const timeout = new Error('会议请求超时');
        timeout.name = 'TimeoutError';
        throw timeout;
      }
      throw err;
    } finally {
      clearTimeout(timer);
    }
  }
  function invitePost(c, action, fields = {}) {
    if (admission) return admissionPost('assist',{...admissionKey(),operation:action,target:fields.id||'',action:fields.action||fields.decision||''});
    const body = {room_id:c.roomID, generation:c.snapshot.Generation, ...fields};
    return roomRequest('/api/sfu/invites/' + action, {method:'POST', body:JSON.stringify(body)});
  }
  function clearInviteLink(c) {
    c.link = null;
    $('invite-result').hidden = $('invite-qr').hidden = true;
    $('invite-link').value = '';
    if (c.qr) {
      URL.revokeObjectURL(c.qr);
      c.qr = null;
      $('invite-qr').removeAttribute('src');
    }
  }
  function stopInvites(c) {
    clearTimeout(c.inviteTimer);
    c.inviteVersion++;
    clearInviteLink(c);
    $('open-invites').hidden = $('invite-count').hidden = $('invite-active').hidden = true;
    $('invite-issue').disabled = true;
    $('review-pending').hidden = true;
    $('decision-status').textContent = '';
    $('invite-pending').replaceChildren();
    $('invite-queue-status').textContent = $('invite-status').textContent = '';
    if (opened === 'invites') setDrawer('');
  }
  function showInviteLink(c, link) {
    clearInviteLink(c);
    c.link = link;
    $('invite-link').value = location.origin + '/sfu-meet/#invite=' + link.token;
    $('invite-result').hidden = false;
    if (opened === 'invites') void showInviteQR(c);
  }
  function showInviteExpiry(c, expires) {
    // A reconnect can restore an in-memory link only if the queue still confirms it.
    if (c.recoveredLink) {
      if (c.recoveredLink.expires_at === expires) showInviteLink(c, c.recoveredLink);
      c.recoveredLink = null;
    }
    if (c.link && c.link.expires_at !== expires) {
      clearInviteLink(c);
      $('invite-status').textContent = '原邀请已失效。';
    }
    $('invite-active').hidden = !expires;
    $('invite-issue').disabled = $('invite-minutes').disabled = !!expires;
    if (expires) {
      const until = new Date(expires).toLocaleTimeString('zh-CN');
      $('invite-expiry').textContent = '邀请有效至 ' + until + (c.link ? '' : '，可撤销后重新生成链接。');
    }
  }
  $('review-pending').addEventListener('click',()=>{
    if (!current?.host && !current?.self?.CoHost) return;
    setDrawer('tracks');
    $('approval-queue').scrollIntoView?.({block:'nearest'});
  });
  function renderPending(c, pending) {
    $('review-pending').hidden = !pending.length;
    $('review-pending').textContent = pending.length + ' 人等待审批 · 查看申请';
    $('invite-count').hidden = !pending.length;
    $('invite-count').textContent = String(pending.length);
    const ids = pending.map(item => item.id).join(',');
    if (ids === c.pendingIDs) return;
    c.pendingIDs = ids;
    $('invite-pending').replaceChildren(...pending.map(item => {
      const row = document.createElement('div');
      const name = document.createElement('p');
      name.textContent = item.name + ' · ' + item.id.slice(0,6);
      const actions = document.createElement('div');
      actions.className = 'field-row';
      for (const [decision, label] of [['member','允许加入'],['viewer','仅观看'],['deny','拒绝']]) {
        const button = document.createElement('button');
        button.type = 'button';
        button.dataset.decision = decision;
        button.textContent = label;
        button.addEventListener('click', () => editInvite(c, 'decide', {id:item.id, decision}));
        actions.append(button);
      }
      row.append(name, actions);
      return row;
    }));
  }
  async function refreshInvites(c) {
    if (current!==c || !(c.host || c.self?.CoHost)) return;
    clearTimeout(c.inviteTimer);
    const version = ++c.inviteVersion;
    try {
      const queue = await invitePost(c, 'queue');
      if (c !== current || version !== c.inviteVersion) return;
      c.locked=!!queue.locked;
      c.mutedAll=!!queue.muted;
      $('lock-room').textContent=c.locked?'解锁会议':'锁定会议';
      $('mute-all').textContent=c.mutedAll?'解除全体静音':'全体静音';
      if (c.host) showInviteExpiry(c, queue.expires_at);
      const pending = queue.pending || [];
      renderPending(c, pending);
      $('invite-queue-status').textContent = pending.length ? pending.length + ' 人等待审批' : '暂无申请';
    } catch (err) {
      if (c !== current || version !== c.inviteVersion) return;
      $('invite-queue-status').textContent = '暂时无法刷新申请，正在重试…';
    }
    c.inviteTimer = setTimeout(() => refreshInvites(c), 3000);
  }
  async function showInviteQR(c) {
    const link = c.link;
    if (c.loadingQR === link) return;
    c.loadingQR = link;
    try {
      const blob = await invitePost(c, 'qr', {token:link.token, origin:location.origin});
      if (c !== current || link !== c.link) return;
      c.qr = URL.createObjectURL(blob);
      $('invite-qr').src = c.qr;
      $('invite-qr').hidden = false;
    } catch (err) {
      if (current === c && link === c.link) $('invite-status').textContent = '无法生成二维码，请复制链接。';
    } finally {
      if (c.loadingQR === link) c.loadingQR = null;
    }
  }
  async function editInvite(c, action, fields) {
    if (!(c?.host || (c?.self?.CoHost && action==='decide')) || c !== current || c.editingInvite) return;
    clearTimeout(c.inviteTimer);
    c.inviteVersion++;
    c.editingInvite = true;
    const status = $(action==='decide' ? 'decision-status' : 'invite-status');
    status.textContent='正在处理…';
    try {
      const result = await invitePost(c, action, fields);
      if (action==='decide' && c===current && (c.host || c.self?.CoHost)) {
        status.textContent='已处理申请。';
        return;
      }
      if (c !== current || !c.host) return;
      if (action === 'issue') {
        showInviteLink(c, result);
        showInviteExpiry(c, result.expires_at);
        $('invite-status').textContent = '离开会议后无法再次查看链接，请及时复制。';
      } else if (action === 'revoke') {
        clearInviteLink(c);
        showInviteExpiry(c, null);
        $('invite-status').textContent = '已撤销邀请。';
      } else {
        $('invite-status').textContent = '已处理申请。';
      }
    } catch (err) {
      if (c === current && (c.host || c.self?.CoHost)) status.textContent = [409,410].includes(err.status) ? '邀请或申请已失效。' : '操作失败，请稍后重试。';
    } finally {
      c.editingInvite = false;
      if (c === current) void refreshInvites(c);
    }
  }
  if (nvrMode && !admission) {
    $('invite-issue').addEventListener('click', () => editInvite(current, 'issue', {minutes:Number($('invite-minutes').value)}));
    $('invite-revoke').addEventListener('click', () => editInvite(current, 'revoke'));
    $('invite-copy').addEventListener('click', async () => {
      const c = current, link = c?.link;
      if (!link) return;
      try {
        await navigator.clipboard.writeText($('invite-link').value);
        if (c === current && link === c.link) $('invite-status').textContent = '已复制邀请链接。';
      } catch {
        if (c !== current || link !== c.link) return;
        $('invite-link').select();
        $('invite-status').textContent = '已选中链接，请手动复制。';
      }
    });
  }

  let centerVersion = 0, historyOffset = 0;
  let historyRows = [];
  if (nvrMode && !admission) {
    for (const id of ['center-code','guest-code']) {
      $(id).addEventListener('submit',event=>{
        event.preventDefault();
        const input=$(id).querySelector('input');
        const token=input.value.trim().split('#invite=').pop();
        if (!/^[a-f0-9]{64}$/.test(token)) {
          input.setCustomValidity('请检查邀请链接或邀请码');
          input.reportValidity();
          return;
        }
        // Never follow the host embedded in pasted text.
        location.hash='invite='+token;
      });
      $(id).querySelector('input')?.addEventListener?.('input',event=>event.target.setCustomValidity(''));
    }
    $('center-prepare').addEventListener('click',()=>{setDrawer(''); $('nvr-room').focus();});
    $('center-refresh').addEventListener('click',()=>void loadCenter());
    $('history-filter').addEventListener('input',renderHistory);
    $('history-recorded').addEventListener('change',renderHistory);
    $('history-next').addEventListener('click',()=>void historyPage(historyOffset+50));
    $('history-prev').addEventListener('click',()=>void historyPage(Math.max(0,historyOffset-50)));
    $('center-create').addEventListener('click',()=>{
      setDrawer('');
      $('room-actions').open=true;
      $('nvr-room-title').focus();
    });
  }

  function clearHistory() {
    clearRecordingFiles();
    $('panel-recording').append($('record-list'));
    $('center-history').replaceChildren();
  }
  async function loadCenter(initial=false) {
    const version=++centerVersion;
    const live=$('center-live'), history=$('center-history');
    clearHistory();
    historyRows=[];
    $('history-prev').disabled=$('history-next').disabled=true;
    $('center-refresh').disabled=true;
    live.textContent=history.textContent='正在加载…';
    if (!initial) await roomAction('refresh');
    $('center-refresh').disabled=false;
    if (version!==centerVersion) return;
    live.replaceChildren();
    for (const room of roomInfo.values()) {
      if (!room.participants || roomsUnavailable) continue;
      const button=document.createElement('button');
      button.type='button';
      button.textContent=(room.title || room.id)+' · '+room.participants+' 人'+(room.host?' · 我主持':'');
      button.addEventListener('click',()=>{
        if (roomInfo.get(room.id)?.generation!==room.generation) return;
        $('nvr-room').value=room.id;
        $('nvr-room-status').textContent='';
        updateRoomControls();
        setDrawer('');
        join.focus();
      });
      live.append(button);
    }
    if (!live.children.length) live.textContent=roomsUnavailable?'暂时无法获取房间。':'暂无进行中的会议。';
    await historyPage(0);
  }

  async function historyPage(offset) {
    const version=++centerVersion;
    clearHistory();
    historyRows=[];
    $('history-prev').disabled=$('history-next').disabled=true;
    $('history-page').textContent='正在加载…';
    try {
      const rows=await roomRequest('/api/sfu/history'+(offset?'?offset='+offset:''));
      if(version!==centerVersion) return;

      historyRows=rows;
      historyOffset=offset;
      $('history-prev').disabled=offset===0;
      $('history-next').disabled=rows.length<50;
      renderHistory();
    } catch {
      if(version===centerVersion) $('history-page').textContent='会议历史暂不可用，请刷新重试。';
    }
  }
  function renderHistory() {
    clearHistory();
    const history=$('center-history');
    const query=($('history-filter').value||'').trim().toLowerCase();
    const rows=historyRows.filter(row=>(!$('history-recorded').checked || row.recordings?.length) &&
      [row.title,row.room_id,new Date(row.started_at).toLocaleDateString()].join(' ').toLowerCase().includes(query));
    $('history-page').textContent='第 '+(historyOffset/50+1)+' 页 · '+rows.length+' 场';
    if(!rows.length)history.textContent=historyRows.length?'本页没有匹配的会议。':historyOffset?'没有更早的会议。':'还没有结束的会议。';
    for(const row of rows) {
        const card=document.createElement('article');
        const title=document.createElement('strong'),meta=document.createElement('p');
        title.textContent=row.title || row.room_id;
        const duration=Math.max(1,Math.ceil((row.ended_at-row.started_at)/60000));
        meta.textContent=new Date(row.started_at).toLocaleString()+' · '+(row.interrupted?'服务中断，时长未知':duration+' 分钟')+' · 峰值 '+row.peak+' 台设备';
        card.append(title,meta);
        for(const [i,record] of (row.recordings || []).entries()) {
          const play=document.createElement('button');
          play.type='button';
          play.textContent=(record.source==='screen'?'屏幕共享':'摄像头')+' · 查看录像 '+(i+1);
          play.addEventListener('click',()=>{
            card.append($('record-list'));
            void showFiles(record.stream_id);
          });
          card.append(play);
        }
        if (row.id) {
          const remove=document.createElement('button');
          remove.type='button';
          remove.className='ghost';
          remove.textContent='删除摘要';
          remove.addEventListener('click',async()=>{
            if (!window.confirm('删除「'+title.textContent+'」的会议摘要？录像文件仍会保留。')) return;
            const version=centerVersion;
            remove.disabled=true;
            try {
              await roomRequest('/api/sfu/history/'+encodeURIComponent(row.id),{method:'DELETE'});
              if (version===centerVersion) await historyPage(historyOffset);
            } catch {
              remove.disabled=false;
              if (version===centerVersion) $('history-page').textContent='删除失败，请重试。';
            }
          });
          card.append(remove);
        }
        history.append(card);
    }
  }

  function roomBlocked() {
    if (admission) return admission.status !== 'approved';
    return roomBusy || roomsUnavailable || (roomInfo.size > 0 && !roomInfo.has($('nvr-room').value));
  }
  function updateRoomControls() {
    if(!nvrMode)return;
    if (admission) return updateJoin();
    const disabled=roomBusy||!!current||!!recovery;
    if (!current) {
      const room = roomInfo.get($('nvr-room').value);
      $('room-title').textContent = room?.title || $('nvr-room').value || 'default';
      $('room-description').textContent = room?.host ? '主持人' : 'NVR 房间';
    }
    $('nvr-rooms-refresh').disabled = disabled;
    for(const id of ['nvr-room','nvr-room-title','nvr-room-new','nvr-room-create'])$(id).disabled=disabled || roomsUnavailable;
    $('nvr-room-close').disabled=disabled||roomsUnavailable||$('nvr-room').value==='default'||!roomInfo.has($('nvr-room').value);
    updateJoin();
  }
  if (nvrMode && !admission) $('check-server').addEventListener('click',async () => {
    const button = $('check-server'), summary = $('server-summary');
    button.disabled = true;
    summary.textContent = '正在检查服务…';
    try {
      const stats = await roomRequest('/api/sfu/diagnostics');
      const health = stats.media_ready ? '媒体服务正常' : '媒体服务未就绪，桥接和录制暂不可用';
      summary.textContent = [
        health, `${stats.rooms} 个房间`, `${stats.participants} 台设备`,
        `${stats.publications} 路发布`, `订阅 ${stats.subscriptions}/${stats.subscription_limit}`,
        `${stats.bridges} 路桥接`, `${stats.recordings} 场录制`
      ].join(' · ');
    } catch (err) {
      summary.textContent = err.message || '无法检查会议服务';
    } finally {
      button.disabled = false;
    }
  });
  async function loadRooms(selected, generation) {
    const rooms = await roomRequest('/api/sfu/rooms/');
    if (!Array.isArray(rooms)) throw new Error('房间列表无效');
    const byID = new Map();
    const options = rooms.map(room => {
      if (typeof room.id !== 'string' || !room.id || typeof room.generation !== 'string' || !room.generation) {
        throw new Error('房间列表无效');
      }
      byID.set(room.id,room);
      const option = document.createElement('option');
      option.value = room.id;
      option.textContent = `${room.title && room.title !== room.id ? room.title + ' (' + room.id + ')' : room.id} · ${room.participants} 人`;
      return option;
    });
    if (!byID.has('default')) throw new Error('默认房间不可用');
    if (!byID.has(selected) || (generation && byID.get(selected)?.generation !== generation)) {
      const placeholder = document.createElement('option');
      selected = '';
      placeholder.value = '';
      placeholder.disabled = true;
      placeholder.textContent = '请选择会议房间';
      options.unshift(placeholder);
    }
    $('server-diagnostics').hidden = false;
    roomInfo = byID;
    $('nvr-room').replaceChildren(...options);
    $('nvr-room').value = selected;
  }
  async function roomAction(action) {
    if (current || roomBusy) return;
    roomBusy = true;
    updateRoomControls();
    clearError('general');
    const status = $('nvr-room-status');
    let loading = false;
    try {
      let selected = $('nvr-room').value || (roomInfo.size ? '' : 'default');
      let generation = roomInfo.get(selected)?.generation;
      let message = action === 'initial' ? '' : '房间列表已更新';
      if (action === 'create') {
        const id = $('nvr-room-new').value.trim();
        const title = $('nvr-room-title').value.trim();
        if (!id && !title) throw new Error('请填写会议标题或房间 ID');
        if (id && !/^[A-Za-z0-9_-]{1,64}$/.test(id)) throw new Error('房间 ID 只能包含 1–64 个字母、数字、下划线或连字符');
        const created = await roomRequest('/api/sfu/rooms/',{method:'POST',body:JSON.stringify({id:id || undefined, title:title || undefined})});
        $('nvr-room-new').value = $('nvr-room-title').value = '';
        selected = created.id || id;
        generation = created.generation;
        message = `已创建房间 ${title || id}`;
      } else if (action === 'close') {
        if (selected === 'default' || !generation) throw new Error('请先刷新房间列表');
        await closeRoom(selected,generation);
        message = `已关闭房间 ${selected}`;
        selected = '';
      }
      loading = true;
      await loadRooms(selected,generation);
      if (action === 'ended') status.textContent = '会议已结束，请重新选择房间。';
      else if (action === 'close') status.textContent = message + '，请重新选择房间。';
      else status.textContent = $('nvr-room').value ? message : '原房间已关闭或重新创建，请重新选择房间。';
      roomsUnavailable = false;
      $('room-actions').open = false;
    } catch (err) {
      if (loading || err.status === 503 || err.status === 404) {
        roomsUnavailable = true;
        if (err.status === 503) status.textContent = '会议服务暂不可用，请检查 sfu.enabled 配置，服务恢复后刷新房间。';
        else if (err.status === 404) status.textContent = '房间不存在，请刷新列表。';
        else status.textContent = err.name === 'TimeoutError' ? '加载房间超时，请刷新重试。' : '无法加载房间列表，请刷新重试。';
      } else {
        const messages = {409:'房间已存在，请换一个房间名。',429:'房间数量已达上限。'};
        showError(messages[err.status] || err.message || '房间操作失败');
      }
    } finally {
      roomBusy = false;
      updateRoomControls();
    }
  }
  if(nvrMode && !admission){
    $('nvr-rooms-refresh').addEventListener('click',()=>roomAction('refresh'));
    $('nvr-room-create').addEventListener('click',()=>void roomAction('create'));
    $('nvr-room-close').addEventListener('click',()=>{ if(window.confirm('关闭当前房间并断开所有参会者？'))void roomAction('close'); });
    $('nvr-room').addEventListener('change', () => {
      $('nvr-room-status').textContent = '';
      updateRoomControls();
    });
    updateRoomControls();
  }
  function updateRecording(c) {
    const snapshot = c.snapshot;
    if (!nvrMode || !snapshot) return;
    const rec = snapshot.Recording;
    $('record-notice').hidden = !rec;
    $('record-state').textContent = !rec ? '' : rec.Interrupted ? '录像写入中断，等待恢复' : rec.StartedAt ? '正在录制' : '正在准备录制';
    clearTimeout(c.recordTimer);
    function elapsed() {
      if (current !== c) return;
      const seconds = Math.max(0, Math.floor((Date.now()-rec.StartedAt)/1000));
      $('record-elapsed').textContent = Math.floor(seconds/60)+':'+String(seconds%60).padStart(2,'0');
      c.recordTimer = setTimeout(elapsed,1000);
    }
    $('record-elapsed').textContent = '';
    if (rec?.StartedAt && !rec.Interrupted) elapsed();
    if (admission) return;

    const select = $('record-source'), button = $('record-toggle');
    const selected = select.value;
    const options = [];
    for (const p of snapshot.Publications || []) {
      if (p.Kind !== 'video' || !p.RTPReady) continue;
      const member = snapshot.Participants?.find(m=>m.ID===p.ParticipantID);
      if (p.Source === 'camera' && member?.Camera === 'muted') continue;
      const opt = document.createElement('option');
      opt.value = p.ID;
      const source = p.Source === 'screen' ? '共享屏幕' : '摄像头';
      opt.textContent = (member?.Name || '成员') + ' · ' + source + (p.ID===c.mainVideo?'（主画面）':'') + (recordAudio(c,p)?' · 含音频':' · 仅画面');
      options.push(opt);
    }
    select.replaceChildren(...options);
    select.value = [rec?.PublicationID,selected,c.mainVideo,options[0]?.value].find(id=>options.some(o=>o.value===id)) || '';
    let local = [...c.bridges.values()].find(b=>b.record);
    if (local && rec?.PublicationID === local.publication) local.observed = true;
    if (local?.id && !local.busy && local.observed && rec?.PublicationID !== local.publication) {
      forgetLocalBridge(c,local);
      showError('录制已中断，请检查已保存片段或重新录制。','record');
      local=null;
    }
    select.disabled = !!rec || !!local || !options.length;
    button.disabled = !c.negotiated || !!local?.busy || (!local && (!!rec || !options.length || c.bridges.size>0));
    button.textContent = local ? '停止录制' : '开始录制';
    $('open-recording').setAttribute('data-running',String(!!rec));
    button.setAttribute('data-running',String(!!local));
    $('record-files').hidden = !c.recordStream;
    $('record-status').textContent = local?.stopping ? '正在停止并封存录像…' : rec?.Interrupted ? '写入暂停，持续 30 秒无写入将停止录制。' : local?.busy ? '正在处理…' : rec
      ? (local ? '录制来源固定，切换布局不影响录制。' : '本会议已有录制，请联系发起人。')
      : local ? '录制已中断或正在准备，请检查来源。' : c.bridges.size ? '请先停止本页的预览桥接。'
      : !options.length ? '等待可录制的摄像头或共享屏幕。' : c.recordStream ? '录制已结束。录像封存后即可查看。' : '';
  }

  function recordAudio(c,p) {
    const source = p.Source === 'screen' ? 'screen' : 'microphone';
    return c.snapshot.Publications.find(a=>a.ParticipantID===p.ParticipantID && a.Kind==='audio' && a.Source===source && a.RTPReady);
  }

  $('record-toggle').addEventListener('click',async()=>{
    const c=current;
    if (!c?.negotiated || admission || !nvrMode || $('record-toggle').disabled) return;
    const b=[...c.bridges.values()].find(item=>item.record);
    clearError('record');
    if (b) {
      await stopBridge(c,b,false);
      if(current===c) updateRecording(c);
      return;
    }
    const p=c.snapshot.Publications?.find(p=>p.ID===$('record-source').value && p.RTPReady);
    if (!p || c.bridges.size || c.snapshot.Recording) return;
    await startBridge(c,p,recordAudio(c,p),true);
    if(current===c) updateRecording(c);
  });

  function clearRecordingFiles() { MeetReplay.clear(); }
  function showFiles(stream) { return MeetReplay.show($('record-list'),stream,roomRequest,nvrAuth); }
  $('record-files').addEventListener('click',()=>{if(current?.recordStream) void showFiles(current.recordStream);});

  function renderBridgeTracks(snapshot,c) {
    const list=$('bridge-list');list.replaceChildren();
    const publications=snapshot.Publications||[],ids=new Set(publications.map(p=>p.ID));
    for(const bridge of c.bridges.values()){
      if(!ids.has(bridge.publication)||(!bridge.record&&bridge.audioPublication&&!ids.has(bridge.audioPublication)))bridge.sourceEnded=true;
      if(bridge.sourceEnded){
        bridge.label='源已结束';
        if(bridge.id&&!bridge.sourceEndedHandled){
          bridge.sourceEndedHandled=true;bridge.abort.abort();bridge.pc?.close();
          if(current===c){$('bridge-video').srcObject=null;$('bridge-video').hidden=true;$('bridge-status').textContent='源已结束，请停止桥接并清理记录。';}
          if (bridge.record) {
            showError('录制源已结束，正在封存录像。','record');
            void stopBridge(c,bridge,true);
          } else void closeBridgePlayer(bridge,true);
        }
      }
    }
    const tracks=publications.filter(p=>(p.Kind==='video'||p.Kind==='audio')&&p.RTPReady);
    for(const [id,b] of c.bridges)if(!tracks.some(p=>p.ID===id))tracks.push({ID:id,Kind:b.kind,Source:b.source,RTPReady:false});
    if(!tracks.length){const empty=document.createElement('p');empty.className='track-empty';empty.textContent='没有可桥接的音视频轨道。';list.append(empty);return;}
    for(const p of tracks){
      const row=document.createElement('div');row.className='track-row';
      const info=document.createElement('div');info.className='track-info';
      const title=document.createElement('strong');title.textContent=`${p.Source==='screen'?(p.Kind==='audio'?'屏幕音频':'屏幕'):p.Source==='microphone'?'麦克风':'摄像头'} · ${p.ID.slice(0,8)}`;
      const detail=document.createElement('small');const b=c.bridges.get(p.ID);detail.textContent=b?b.label:(p.RTPReady?'已就绪':'源已结束');info.append(title,detail);
      const button=document.createElement('button');button.type='button';button.className='track-toggle';button.disabled=!!b?.busy||(!b&&(!p.RTPReady||c.bridges.size>0));button.textContent=b?'停止桥接':'桥接并播放';
      button.addEventListener('click',()=>{if(current!==c)return;if(b)void stopBridge(c,b,false);else void startBridge(c,p);});row.append(info,button);
      const audioSource=p.Source==='screen'?'screen':'microphone';
      const audio=(snapshot.Publications||[]).find(track=>track.Kind==='audio'&&track.Source===audioSource&&track.ParticipantID===p.ParticipantID&&track.RTPReady);
      if(p.Kind==='video'&&audio&&!b){const av=document.createElement('button');av.type='button';av.className='track-toggle';av.textContent='音视频桥接';av.disabled=!p.RTPReady||c.bridges.size>0;av.addEventListener('click',()=>{if(current===c)void startBridge(c,p,audio);});row.append(av);}
      list.append(row);
    }
  }
  async function wait(ms){return new Promise(resolve=>setTimeout(resolve,ms));}
  function bridgeRequestKey() {
    const bytes=new Uint8Array(16);crypto.getRandomValues(bytes);
    return Array.from(bytes,b=>b.toString(16).padStart(2,'0')).join('');
  }
  async function createBridge(p,audio,key,signal,record=false) {
    const body=JSON.stringify({publication_id:p.ID,...(record?{record:true}:{}),...(audio?{audio_publication_id:audio.ID}:{})});
    for(let attempt=0;attempt<3;attempt++){
      if(signal.aborted)throw new Error('桥接创建已取消');
      const controller=new AbortController(),abort=()=>controller.abort();
      signal.addEventListener('abort',abort,{once:true});
      const timer=setTimeout(abort,12000);
      let failure;
      try { return await nvrRequest('/api/sfu/bridges/',{method:'POST',headers:{'Idempotency-Key':key},body,signal:controller.signal},true); }
      catch(err) { if(controller.signal.aborted&&!signal.aborted){failure=new Error('桥接创建请求超时');failure.network=true;}else failure=err; }
      finally { clearTimeout(timer);signal.removeEventListener('abort',abort); }
      if(signal.aborted||!failure.network||attempt===2)throw failure;
      await wait(attempt===0?100:500);
    }
  }
  async function createBridgePlayerSession(bridge,pc) {
    const signal=bridge.abort.signal,controller=new AbortController(),abort=()=>controller.abort();
    if(signal.aborted)return null;
    signal.addEventListener('abort',abort,{once:true});
    const timer=setTimeout(abort,12000);
    try {
      const response=await fetch(`/api/sfu/bridges/${encodeURIComponent(bridge.id)}/whep`,{method:'POST',headers:{'Authorization':nvrAuth(),'Content-Type':'application/sdp'},body:pc.localDescription.sdp,cache:'no-store',signal:controller.signal});
      if(response.status===503||response.status===404)return {status:response.status};
      if(!response.ok)throw new Error(`桥接播放暂不可用 (${response.status||'超时'})`);
      const location=response.headers.get('Location');
      if(!location||!location.startsWith(`/api/sfu/bridges/${encodeURIComponent(bridge.id)}/whep/`))throw new Error('无效的播放会话');
      // Save the session before reading the answer: stopping while its body is
      // stalled must still be able to delete the already-created session.
      bridge.location=location;
      if(signal.aborted){await closeBridgePlayer(bridge,true);return null;}
      return {status:response.status,answer:await response.text()};
    } catch(err) {
      if(controller.signal.aborted&&!signal.aborted){const failure=new Error('播放器协商超时');failure.network=true;throw failure;}
      throw err;
    } finally {clearTimeout(timer);signal.removeEventListener('abort',abort);}
  }
  async function startBridge(c,p,audio,record=false) {
    const bridge={record,publication:p.ID,audioPublication:audio?.ID||'',requestKey:'',kind:p.Kind,source:p.Source,label:'正在创建',busy:true,pc:null,location:'',abort:new AbortController()};
    c.bridges.set(p.ID,bridge);renderBridgeTracks(c.snapshot,c);
    try {
      if(record) updateRecording(c);
      bridge.requestKey=bridgeRequestKey();
      const result=await createBridge(p,audio,bridge.requestKey,bridge.abort.signal,record);
      if(typeof result?.id!=='string'||!result.id)throw new Error('桥接创建响应无效');
      bridge.id=result.id;
      if(current!==c||bridge.closeRequested||bridge.abort.signal.aborted){await stopBridge(c,bridge,true);return;}
      bridge.label='等待媒体';bridge.busy=false;renderBridgeTracks(c.snapshot,c);
      if (record) {
        c.recordStream=result.stream_id || result.id;
        bridge.label='录制桥接';
        clearRecordingFiles();
        return;
      }
      if(bridge.sourceEnded)return;
      const pc=new RTCPeerConnection({iceServers:c.iceServers||[]});bridge.pc=pc;const transceiver=pc.addTransceiver(p.Kind,{direction:'recvonly'});if(p.Kind==='video')preferH264(transceiver,true);if(audio)pc.addTransceiver('audio',{direction:'recvonly'});
      const video=$('bridge-video');video.muted=p.Kind!=='audio'&&!audio;video.controls=p.Kind==='audio'||!!audio;video.hidden=false;video.onplaying=()=>{if(current===c&&!bridge.sourceEnded&&!bridge.closeRequested){clearError('bridge');bridge.label='播放中';$('bridge-status').textContent='WHEP 播放中';renderBridgeTracks(c.snapshot,c);}};
      const media=new MediaStream();pc.ontrack=event=>{if(current!==c||bridge.sourceEnded||bridge.closeRequested)return;media.addTrack(event.track);video.srcObject=media;void video.play().catch(err=>{if(current===c&&!bridge.sourceEnded&&err.name!=='AbortError'&&video.paused)showError('浏览器阻止了播放，请使用播放器控件重试。','bridge');});};
      const offer=await pc.createOffer();await pc.setLocalDescription(offer);await gather(pc);
      let response;
      for(let attempt=0;attempt<10;attempt++){
        if(bridge.abort.signal.aborted||current!==c)return;
        response=await createBridgePlayerSession(bridge,pc);
        if(!response||bridge.abort.signal.aborted||current!==c)return;
        if(response.status!==503&&response.status!==404)break;
        const status=await bridgeControlRequest(`/api/sfu/bridges/${encodeURIComponent(bridge.id)}`);
        if(bridge.abort.signal.aborted||current!==c)return;
        if(status.state==='failed'||status.state==='stopped')throw new Error('桥接已停止，未能发布媒体');
        if(response.status===404)break;
        await wait(500);
      }
      if(!response?.answer)throw new Error(`桥接播放暂不可用 (${response?.status||'超时'})`);
      if(current!==c||bridge.closeRequested||bridge.abort.signal.aborted){await stopBridge(c,bridge,true);return;}
      await pc.setRemoteDescription({type:'answer',sdp:response.answer});
      bridge.label='正在连接播放器';renderBridgeTracks(c.snapshot,c);
    } catch(err) {
      if(bridge.abort.signal.aborted)return;
      if (record) {
        if (!err.network && !bridge.id) c.bridges.delete(p.ID);
        bridge.busy=false;
        showError('未能确认录制，请检查来源和「我的桥接」。','record');
        return;
      }
      bridge.label='播放失败';bridge.busy=false;if(current===c){$('bridge-status').textContent=err.network?'网络连接失败，请在“我的桥接”中检查并停止可能遗留的桥接。':err.message||'桥接失败';renderBridgeTracks(c.snapshot,c);}
    }
  }
  async function stopBridge(c,bridge,quiet) {
    if(bridge.stopping){await bridge.stopPromise;return;}
    let finishStop;bridge.stopPromise=new Promise(resolve=>{finishStop=resolve;});bridge.stopping=true;bridge.busy=true;bridge.label='正在停止';bridge.abort.abort();bridge.pc?.close();
    if(current===c){$('bridge-video').srcObject=null;$('bridge-video').hidden=true;renderBridgeTracks(c.snapshot,c);}
    if(current===c && bridge.record) updateRecording(c);
    try {
      if(!bridge.id && bridge.requestKey)await resolveBridgeRequest(bridge);
      await closeBridgePlayer(bridge,quiet);
      if(bridge.id){await bridgeControlRequest(`/api/sfu/bridges/${encodeURIComponent(bridge.id)}/stop`,{method:'POST',body:'{}',keepalive:quiet});
        for(let i=0;i<30;i++){const status=await bridgeControlRequest(`/api/sfu/bridges/${encodeURIComponent(bridge.id)}`);if(status.state==='stopped'||status.state==='failed')break;await wait(200);}
        await bridgeControlRequest(`/api/sfu/bridges/${encodeURIComponent(bridge.id)}`,{method:'DELETE',keepalive:quiet});}
      c.bridges.delete(bridge.publication);if(current===c){$('bridge-status').textContent='桥接已停止';renderBridgeTracks(c.snapshot,c);}
    } catch(err){if(err.status===404&&!err.unresolved){c.bridges.delete(bridge.publication);if(current===c){$('bridge-status').textContent='桥接已不存在';renderBridgeTracks(c.snapshot,c);}}else{bridge.busy=false;bridge.label='停止失败，可重试';if(current===c&&!quiet){$('bridge-status').textContent=err.message||'停止失败';renderBridgeTracks(c.snapshot,c);}}}
    finally {bridge.stopping=false;finishStop();if(current===c && bridge.record) updateRecording(c);}
  }
  async function resolveBridgeRequest(bridge) {
    let missing=0;
    for(let attempt=0;attempt<32&&!bridge.id;attempt++){
      let result;const timeout=new AbortController(),timer=setTimeout(()=>timeout.abort(),5000);
      try { result=await nvrRequest('/api/sfu/bridge-requests',{headers:{'Idempotency-Key':bridge.requestKey},signal:timeout.signal}); }
      catch(err) {
        if(bridge.id)return;
        if(err.status===404&&++missing<3){await wait(500);continue;}
        if(err.status===404){const unresolved=new Error('无法确认桥接是否创建，请在“我的桥接”中检查。');unresolved.unresolved=true;throw unresolved;}
        err.unresolved=true;throw err;
      } finally { clearTimeout(timer); }
      if(bridge.id)return;
      if(typeof result?.id==='string'&&result.id){
        if(result.publication_id!==bridge.publication || (result.audio_publication_id||'')!==bridge.audioPublication)throw new Error('桥接请求不匹配');
        bridge.id=result.id;return;
      }
      if(result?.state!=='pending')throw new Error('桥接请求状态无效');
      await wait(1000);
    }
    if(!bridge.id)throw new Error('桥接创建仍在处理中，请稍后重试');
  }
  async function cleanupRecoveredBridges(r,c) {
    for(const item of r.bridgeCleanup||[]){
      if(item.bridge.stopPromise)await item.bridge.stopPromise;
      const bridge=item.bridge;
      if(item.context.bridges.get(bridge.publication)===bridge)await stopBridge(item.context,bridge,true);
    }
    if(current===c && (r.bridgeCleanup||[]).some(item=>item.context.bridges.get(item.bridge.publication)===item.bridge))showError('部分桥接未能自动清理，请在“我的桥接”中检查并停止。');
  }
  let viewState = {layout:'grid', pin:null};

  function updateView(c) {
    const views = [...c.tileViews.values()];
    const pinned = c.tileViews.get(viewState.pin);
    if (viewState.pin && !pinned) {
      if (viewState.pin.startsWith('member:')) viewState.layout = 'grid';
      viewState.pin = null;
      viewState.ignoredScreen = null;
    }
    const screen = views.find(v => v.screen && v.available && v.key !== viewState.ignoredScreen);
    let main = pinned || screen;
    if (!main && viewState.layout === 'focus') {
      const speaker = c.tileViews.get('member:' + c.lastSpeaker);
      main = speaker?.available ? speaker : views.find(v => v.available && !v.self) || views.find(v => v.available) || views.find(v => !v.screen && !v.publication);
    }
    c.mainVideo = main?.publication;
    const layout = main ? 'focus' : 'grid';
    tiles.setAttribute('data-layout', layout);
    $('layout-grid').setAttribute('aria-pressed', String(layout === 'grid'));
    $('layout-focus').setAttribute('aria-pressed', String(layout === 'focus'));
    const hint = pinned ? '已固定 · ' + pinned.label : screen ? '正在共享 · ' + screen.name : '';
    if ($('view-hint').textContent !== hint) $('view-hint').textContent = hint;
    for (const view of views) {
      view.tile.setAttribute('data-main', String(view === main));
      view.pin.setAttribute('aria-pressed', String(view === pinned));
      view.pin.title = (view === pinned ? '取消固定 ' : '固定 ') + view.label;
      view.pin.setAttribute('aria-label', view.pin.title);
    }
  }

  for (const layout of ['grid','focus']) {
    $('layout-' + layout).addEventListener('click', () => {
      if (!current?.tileViews) return;
      viewState.layout = layout;
      viewState.pin = null;
      viewState.ignoredScreen = layout === 'grid' ? [...current.tileViews.values()].find(v => v.screen)?.key : null;
      refreshDemand(current);
    });
  }

  function createTile(c, key, memberID, screen) {
    const tile = document.createElement('div');
    tile.setAttribute('data-member', memberID);
    tile.setAttribute('data-source', screen ? 'screen' : 'camera');
    const pin = document.createElement('button');
    pin.type = 'button';
    pin.className = 'tile-pin';
    pin.innerHTML = '<svg viewBox="0 0 24 24" aria-hidden="true"><use href="#pin-icon"/></svg>';
    pin.addEventListener('click', () => {
      if (current !== c || !c.tileViews.has(key)) return;
      viewState.pin = viewState.pin === key ? null : key;
      refreshDemand(c);
    });
    tiles.append(tile);
    c.observer?.observe(tile);
    return {tile, pin, key, screen};
  }

  function renderTile(c, view, member, index, publication, hasAudio) {
    const own = publication && c.own.get(publication.ID);
    const media = publication && c.media.get(publication.ID);
    view.self = member.Self || !!own;
    view.available = !!publication?.RTPReady && (view.screen || (member.Camera !== 'muted' && own?.track.enabled !== false)) && !c.disabledTracks.has(publication.ID) && !c.failedSubscriptions.has(publication.ID);
    view.name = view.self ? '我' : member.Name || '成员 ' + (index + 1);
    view.label = view.name + (view.screen ? ' · 屏幕共享' : '');
    const muted = !view.screen && (member.Camera === 'muted' || own?.track.enabled === false);
    const content = muted ? null : media || own?.track;
    if (!view.caption || view.content !== content || view.publication !== publication?.ID) {
      view.content = content;
      view.publication = publication?.ID;
      mountTile(view, publication, muted ? null : media, muted ? null : own, member, index);
    }
    view.caption.textContent = publication && !view.screen ? view.name + ' · 摄像头' : view.label;
    if (muted) view.caption.textContent = view.name + ' · 摄像头已关闭';
    if (view.detail) view.detail.textContent = hasAudio ? '音频已发布' : '已加入房间';
  }

  function mountTile(view, publication, media, own, member, index) {
    const tile = view.tile;
    tile.className = publication ? 'tile video-tile' : 'tile';
    tile.replaceChildren();
    if (media) {
      tile.append(media);
      void media.play().catch(() => {});
    } else if (own) {
      const video = document.createElement('video');
      video.autoplay = video.muted = video.playsInline = true;
      video.srcObject = new MediaStream([own.track]);
      tile.append(video);
    } else {
      const avatar = document.createElement('div');
      avatar.className = 'avatar';
      avatar.textContent = nvrMode && member.Name ? Array.from(member.Name)[0] : String(index + 1).padStart(2, '0');
      tile.append(avatar);
    }
    view.caption = document.createElement(publication ? 'span' : 'strong');
    if (publication) view.caption.className = 'video-label';
    tile.append(view.caption);
    view.detail = publication ? null : document.createElement('small');
    if (view.detail) tile.append(view.detail);
    tile.append(view.pin);
  }

  function renderTiles(c, members, publications) {
    if (!c.tileViews || !members.length || !c.tileViews.size) tiles.replaceChildren();
    if (!members.length) {
      const empty = document.createElement('div');
      empty.className = 'empty-state';
      empty.textContent = '当前没有成员';
      tiles.append(empty);
    }
    const next = new Map();
    members.forEach((member, index) => {
      const tracks = publications.filter(p => p.ParticipantID === member.ID);
      const hasAudio = tracks.some(p => p.Kind === 'audio');
      const videos = tracks.filter(p => p.Kind === 'video');
      const camera = videos.find(p => p.Source !== 'screen');
      for (const p of [camera, ...videos.filter(video => video !== camera)]) {
        const key = p === camera ? 'member:' + member.ID : 'publication:' + p.ID;
        const view = c.tileViews?.get(key) || createTile(c, key, member.ID, p?.Source === 'screen');
        renderTile(c, view, member, index, p, hasAudio);
        next.set(key, view);
      }
    });
    c.tileViews?.forEach((view,key) => {
      if (next.has(key)) return;
      c.observer?.unobserve(view.tile);
      view.tile.remove();
    });
    c.tileViews = next;
    updateView(c);
  }

  function render(snapshot, c) {
    // NVR bridge workers use reserved IDs and are not meeting participants.
    const members = [...(snapshot.Participants || [])].filter(p=>!nvrMode||!p.ID.startsWith('bridge_')).sort((a,b)=>a.ID.localeCompare(b.ID));
    if (nvrMode && c.negotiated) {
      const next=new Map(members.map(m=>[m.ID,m.Name || m.ID.slice(0,6)]));
      if(c.present) {
        const joined=[...next].filter(([id])=>!c.present.has(id)).map(([,name])=>name);
        const gone=[...c.present].filter(([id])=>!next.has(id)).map(([,name])=>name);
        const note=joined.length?joined.join('、')+' 已加入':gone.length?gone.join('、')+' 已离开':'';
        if(note) {
          $('attendance-note').textContent=note;
          clearTimeout(c.noteTimer);
          c.noteTimer=setTimeout(()=>{if(current===c)$('attendance-note').textContent='';},3500);
        }
      }
      c.present=next;
    }
    const publications = [...(snapshot.Publications || [])].sort((a,b)=>a.ID.localeCompare(b.ID));
    renderTiles(c, members, publications);
    const localVideo = c.stream?.getTracks().find(t=>t.kind==='video' && t.readyState!=='ended');
    $('flip-camera').hidden = !localVideo?.enabled || !localVideo.getSettings?.().facingMode;
    if (![...c.failedSubscriptions.values()].includes('codec')) clearError('codec');
    c.desired = desiredSubscriptions(c,receiveMode(c),document.hidden);
    renderTracks(snapshot,c,members);
    renderDemand(c);
    if(nvrMode && !admission) renderBridgeTracks(snapshot,c);
    updateRecording(c);
    $('member-count').textContent = `${members.length} 人在线`;
    paintActivity(c);
  }
  function canShare(c) {
    if (admission && (!canCapture() || !c.self?.CanShare)) return false;
    return !nvrMode || !c.self || !c.snapshot.Publications?.some(p => p.Source === 'screen' && p.ParticipantID !== c.self.ID);
  }
  function updateShare(c) {
    const allowed = canShare(c);
    if (admission) root.dataset.share = c.self?.CanShare && canCapture() ? 'allowed' : '';
    share.disabled = !c.negotiated || c.sharing || (!c.screenSession && !allowed);
    share.title = allowed ? '' : '已有成员正在共享屏幕';
  }
  function reportDevices(c, disconnected) {
    if (current !== c || !c.negotiated || !c.self) return;
    const status = kind => {
      const track = c.stream?.getTracks().find(t => t.kind === kind);
      if (track) return track.enabled ? 'on' : 'muted';
      const previous = kind === 'audio' ? c.devices?.microphone : c.devices?.camera;
      return canCapture() && (disconnected === kind || previous === 'disconnected') ? 'disconnected' : 'off';
    };
    const microphone = status('audio'), camera = status('video');
    if (c.devices?.microphone === microphone && c.devices?.camera === camera) return;
    const devices = c.devices = {microphone, camera};
    request(c, 'devices', devices).catch(() => {
      if (c.devices === devices) c.devices = null;
    });
  }

  function retireRevokedSenders(c, lostCapture) {
    for (const [id, entry] of c.own) {
      if (!lostCapture && entry.source !== 'screen') continue;
      c.pc.removeTrack(entry.sender);
      c.own.delete(id);
    }
  }

  function updateHost(c,host) {
    if (admission || c.roomID==='default' || !!c.host===host) return;
    c.host=host;
    const room=roomInfo.get(c.roomID);
    if(room)room.host=host;
    if(host){
      c.inviteVersion ??= 0;
      $('open-invites').hidden=false;
      void refreshInvites(c);
    } else {
      $('invitation-queue').append($('approval-queue'));
      stopInvites(c);
      if ($('moderation-dialog').open) $('moderation-dialog').close();
    }
  }

  function applyMemberState(c, member) {
    if (!nvrMode || !member) return;
    const previous = c.self;
    c.self = member;
    if (member.CameraBlocked || member.Role==='viewer') $('restore-video').hidden=true;
    if (member.MicBlocked || member.Role==='viewer') $('restore-audio').hidden=true;
    if (!admission && c.negotiated && member.Role) updateHost(c,member.Role==='host');
    if (admission) {
      if (!!member.CoHost !== !!previous?.CoHost) {
        c.inviteVersion ??= 0;
        c.pendingIDs=null;
        if(member.CoHost) {
          $('member-queue').append($('approval-queue'));
          void refreshInvites(c);
        } else {
          $('invitation-queue').append($('approval-queue'));
          stopInvites(c);
        }
        $('member-status').textContent=member.CoHost?'已获得本场联席主持权限。':'联席主持权限已收回。';
      }
      const cameraRevision=member.CameraRevision || 0;
      if (member.CameraBlocked || cameraRevision!==(admission.cameraRevision||0)) {
        for(const track of c.stream?.getTracks() || []) {
          if (track.kind!=='video') continue;
          track.onended=null;
          track.stop();
          c.stream.removeTrack(track);
          for (const [id,entry] of c.own) if (entry.track===track) {
            c.pc?.removeTrack(entry.sender);
            c.own.delete(id);
          }
        }
        reflectDevice('video',null);
        cameraDevice.disabled=false;
        showError('主持人已限制摄像头，麦克风和共享不受影响。','cameraPolicy');
      }
      if(!member.CameraBlocked && (previous?.CameraBlocked || cameraRevision!==(admission.cameraRevision||0))) {
        showError('可以自行开启摄像头。','cameraPolicy');
      }
      admission.cameraRevision=cameraRevision;
      const micRevision=member.MicRevision || 0;
      if (member.MicBlocked || micRevision!==(admission.micRevision || 0)) {
        for (const track of c.stream?.getTracks() || []) {
          if(track.kind!=='audio')continue;
          track.onended=null;
          track.stop();
          c.stream.removeTrack(track);
          for(const [id,entry] of c.own) if(entry.track===track) {
            c.pc?.removeTrack(entry.sender);
            c.own.delete(id);
          }
        }
        reflectDevice('audio',null);
        micDevice.disabled=false;
        showError('主持人已限制麦克风，摄像头和屏幕共享不受影响。','micPolicy');
      }
      if (!member.MicBlocked && (previous?.MicBlocked || micRevision!==(admission.micRevision || 0))) {
        showError('可以自行开启麦克风。','micPolicy');
      }
      admission.micRevision=micRevision;
      const revision = member.CaptureRevision || 0;
      const restricted = revision !== admission.captureRevision;
      admission.captureRevision = revision;
      const lostCapture = restricted || (canCapture() && member.Role === 'viewer');
      const lostShare = previous?.CanShare && !member.CanShare;
      if (member.Role !== admission.role) {
        const message = member.Role === 'viewer' ? '主持人已将你设为仅观看，麦克风和摄像头已关闭。' : '主持人已允许发言，请自行开启麦克风或摄像头。';
        showAdmission('approved', message, member.Role);
        showError(message, 'role');
      } else if (restricted && canCapture()) {
        showError('发言权限曾被限制，请重新开启麦克风或摄像头。', 'role');
      } else if (previous && !!previous.CanShare !== !!member.CanShare) {
        showError(member.CanShare ? '主持人已允许你共享屏幕。' : '主持人已撤销共享权限。', 'role');
      }
      if (lostCapture) {
        c.captureEpoch = (c.captureEpoch || 0) + 1;
        if (opened === 'devices') setDrawer('');
        stopPreview();
        for (const track of c.stream?.getTracks() || []) {
          track.onended = null;
          track.stop();
          c.stream.removeTrack(track);
        }
        reflectDevice('audio', null);
        reflectDevice('video', null);
        micDevice.disabled = cameraDevice.disabled = false;
      }
      if (lostShare || lostCapture) {
        c.shareEpoch = (c.shareEpoch || 0) + 1;
        if (c.screenSession) {
          c.screenSession.ended = true;
          c.screen.getTracks().forEach(track => track.stop());
          c.screenSession = c.screen = null;
          shareAudio.disabled = false;
          $('share-label').textContent = '共享屏幕';
          share.setAttribute('aria-pressed','false');
        }
        retireRevokedSenders(c, lostCapture);
      }
      if (previous?.Role !== member.Role || previous?.CameraBlocked!==member.CameraBlocked) cameraToggle.disabled = !c.negotiated || !canCapture() || !!member.CameraBlocked;
      if (previous?.Role!==member.Role || previous?.MicBlocked!==member.MicBlocked) mute.disabled=!c.negotiated||!canCapture()||!!member.MicBlocked;
    }
    updateShare(c);
    reportDevices(c);
  }

  async function checkGrant(session) {
    let result;
    try {
      result = await admissionPost('status', admissionKey());
    } catch (err) {
      if (![400,403,404,410].includes(err.status)) return true;
    }
    if (current !== session && recovery !== session) return false;
    if (result?.status === 'approved') return true;
    leaveMeeting();
    if (result?.status === 'removed') showAdmission('removed','你已被主持人移出本场会议。');
    else showAdmission('expired', admissionError(410));
    return false;
  }
  function openSocket(c) {
    return new Promise((resolve,reject)=>{
      const ws=new WebSocket(`${location.protocol==='https:'?'wss':'ws'}://${location.host}${nvrMode?`/api/sfu/ws?ticket=${encodeURIComponent(c.ticket)}`:'/ws'}`);c.ws=ws;let initialized=false;
      const timeout=setTimeout(()=>{if(!initialized){ws.close();reject(new Error('连接超时'));}},10000);
      ws.onmessage=event=>{let msg;try{msg=JSON.parse(event.data);}catch{return;}if(current!==c)return;
        if (msg.type === 'snapshot' && msg.snapshot) {
          c.snapshot = msg.snapshot;
          applyMemberState(c, msg.snapshot.Participants?.find(p=>p.Self));
          const ids = new Set((msg.snapshot.Publications || []).map(p => p.ID));
          for (const tracks of [c.disabledTracks, c.manualTracks, c.failedSubscriptions]) {
            for (const id of tracks.keys()) if (!ids.has(id)) tracks.delete(id);
          }
          render(msg.snapshot,c);
          if (!initialized) {
            initialized = true;
            clearTimeout(timeout);
            resolve(msg.snapshot);
          } else scheduleSync(c);
        } else if (msg.type === 'result') {
          const pending = c.pending.get(msg.id);
          if (!pending) return;
          clearTimeout(pending.timer);
          c.pending.delete(msg.id);
          if (msg.error) {
            const err = new Error(msg.error === 'forbidden' ? '操作未获授权' : '会议服务未能完成操作');
            err.commandRejected = true;
            err.code = msg.error;
            pending.reject(err);
          } else pending.resolve(msg);
        }
      };
      ws.onerror=()=>{if(!initialized){clearTimeout(timeout);reject(new Error('无法连接信令服务'));}};
      ws.onclose=()=>{clearTimeout(timeout);if(!initialized){reject(new Error('信令连接已关闭'));return;}if(current===c)fail(c,new Error('信令连接已断开'),true);};
    });
  }
  function request(c,type,fields={}) {
    return new Promise((resolve,reject)=>{if(current!==c||c.ws.readyState!==WebSocket.OPEN)return reject(new Error('连接已关闭'));const id=String(++c.requestID);const timer=setTimeout(()=>{c.pending.delete(id);reject(new Error('请求超时'));},12000);c.pending.set(id,{resolve,reject,timer});c.ws.send(JSON.stringify({id,type,...fields}));});
  }
  function gather(pc) {
    if(pc.iceGatheringState==='complete')return Promise.resolve();
    return new Promise((resolve,reject)=>{const timer=setTimeout(()=>{pc.removeEventListener('icegatheringstatechange',check);reject(new Error('ICE 收集超时'));},10000);function check(){if(pc.iceGatheringState==='complete'){clearTimeout(timer);pc.removeEventListener('icegatheringstatechange',check);resolve();}}pc.addEventListener('icegatheringstatechange',check);check();});
  }
  async function negotiate(c) {
    if(current!==c)throw new Error('连接已关闭');
    const offer=await c.pc.createOffer();await c.pc.setLocalDescription(offer);await gather(c.pc);
    const answer=await request(c,'offer',{sdp:c.pc.localDescription.sdp});await c.pc.setRemoteDescription({type:'answer',sdp:answer.sdp});
  }
  function fail(c,err,connectionLost=false) {
    if(current!==c || c.ending)return;
    if((c.recovery||(c.negotiated&&c.snapshot?.Generation&&(connectionLost||c.ws?.readyState!==WebSocket.OPEN))) && !err.terminal) {
      const r=c.recovery||{stream:c.stream,roomID:c.roomID,generation:c.snapshot.Generation,disabledTracks:new Set(c.disabledTracks),manualTracks:new Set(c.manualTracks),attempt:c.connectedAt != null && Date.now()-c.connectedAt >= 5000 ? 0 : (c.attempt || 0),screenStopped:!!c.screen,hadBridge:nvrMode&&c.bridges.size>0,bridgeCleanup:nvrMode?[...c.bridges.values()].map(bridge=>({context:c,bridge})):[]};
      if (c.host) r.invite = c.link;
      c.stream=null;c.recovery=r;closeCurrent();recovery=r;
      if(r.attempt<3){
        const delay=1000*2**r.attempt++;
        state(`正在重连 (${r.attempt}/3)`);showError(`连接已断开，正在重连。${r.screenStopped?'屏幕共享已停止，请重连后重新共享。':''}`);
        join.disabled=true;leave.disabled=false;if(nvrMode)updateRoomControls();
        recoveryControls(r);
        const authorized = admission && checkGrant(r);
        r.timer = setTimeout(async () => {
          r.timer = null;
          if (authorized && !await authorized) return;
          if (recovery === r) void connect(r);
        }, delay);
        return;
      }
      cancelRecovery();
    } else { closeCurrent();cancelRecovery(); }
    showCall(false);state('未连接');clearError();
    if (admission?.status === 'expired') return;
    showError(`${err.message||'连接失败'}，请重新加入。`);
  }
  function enqueue(c,work) {
    const next=c.queue.then(async()=>{if(current!==c)throw new Error('连接已关闭');return work();});
    c.queue=next.catch(err=>fail(c,err));return next;
  }
  function refreshDemand(c) {
    if (current !== c || !c.snapshot) return;
    render(c.snapshot,c);
    scheduleSync(c);
  }

  function watchVisibility(c) {
    if (typeof IntersectionObserver !== 'function') return;
    c.visible = new WeakSet();
    const pending = new Map();
    c.observer = new IntersectionObserver(entries => {
      if (current !== c) return;
      for (const entry of entries) {
        pending.set(entry.target, entry.isIntersecting && entry.intersectionRatio >= 0.1);
      }
      clearTimeout(c.visibilityTimer);
      c.visibilityTimer = setTimeout(() => {
        let changed = false;
        for (const [tile, visible] of pending) {
          if (c.visible.has(tile) === visible) continue;
          if (visible) c.visible.add(tile);
          else c.visible.delete(tile);
          changed = true;
        }
        pending.clear();
        if (changed) refreshDemand(c);
      }, 240);
    }, {threshold:0.1});
  }

  function resumeMedia() {
    const c = current;
    if (!c?.negotiated || document.hidden) return;
    if (c.ws.readyState === 3 || ['failed','closed'].includes(c.pc.connectionState)) {
      fail(c,new Error('恢复会议时连接已断开'),true);
      return;
    }
    if (c.pc.connectionState === 'disconnected') c.pc.onconnectionstatechange();
    if (current!==c) return;
    checkDevices();
    if (!c.probing) {
      c.probing=true;
      request(c,'ping').catch(err=>{
        // A rejection from older servers still proves the socket is responsive.
        if (current===c && !err.commandRejected && !document.hidden) fail(c,err,true);
      }).finally(()=>{c.probing=false;});
    }
    for (const player of c.media.values()) {
      if (player.paused && !player.muted) player.play().catch(() => {
        if (current === c && player.isConnected !== false) $('enable-audio').hidden=false;
      });
    }
  }
  window.addEventListener('online',resumeMedia);
  document.addEventListener?.('visibilitychange', () => {
    if (document.hidden && current) {
      current.networkBaseline=null;
      current.adaptive=MeetMedia.adaptReceive(current.adaptive);
    }
    resumeMedia();
    if (current) refreshDemand(current);
  });
  const quality = $('receive-quality');
  quality.addEventListener('change', () => {
    if (!current) return;
    current.adaptive=undefined;
    refreshDemand(current);
  });

  function renderDemand(c) {
    $('adaptive-notice').hidden=!(quality.value==='auto' && c.adaptive?.low);
    const paused = new Set();
    for (const p of c.snapshot.Publications || []) {
      if (p.Kind === 'video' && p.RTPReady && !c.own.has(p.ID) && !c.disabledTracks.has(p.ID) &&
          !c.desired.has(p.ID) && !c.failedSubscriptions.has(p.ID)) paused.add(p.ID);
    }
    for (const view of c.tileViews.values()) {
      if (view.available && view.publication && paused.has(view.publication)) view.caption.textContent = view.label + ' · 按需暂停';
    }
    const status = $('subscription-status');
    status.hidden = !paused.size;
    status.textContent = paused.size && quality.value === 'audio' ? '仅接收音频。可在网络诊断中恢复视频。' : paused.size ? `${paused.size} 路视频按需暂停。固定画面可优先观看，也可在轨道列表手动订阅。` : '';
    if ([...c.failedSubscriptions.values()].includes('subscription_limit')) showError('房间订阅已达上限，部分媒体未接收。请在成员面板重试。','capacity');
    else clearError('capacity');
  }

  function scheduleSync(c) {
    if(!c.negotiated||current!==c)return;c.syncPending=true;if(c.syncRunning)return;c.syncRunning=true;
    void enqueue(c,async()=>{while(c.syncPending&&current===c){c.syncPending=false;await syncSubscriptions(c);}}).finally(()=>{c.syncRunning=false;if(c.syncPending&&current===c)scheduleSync(c);}).catch(()=>{});
  }
  function isMediaRejection(err) {
    return err?.commandRejected === true && (err.code === 'operation_failed' || err.code === 'forbidden');
  }
  async function requestSubscription(c, action, id) {
    if (c.failedSubscriptions.has(id)) return false;
    try {
      await request(c, action, {publication_id:id});
      return true;
    } catch (err) {
      if (!isMediaRejection(err) && err.code !== 'subscription_limit') throw err;
      if (!c.snapshot.Publications?.some(p => p.ID === id)) return action === 'unsubscribe';
      c.failedSubscriptions.set(id, err.code);
      if (err.code==='subscription_limit' && !c.subscriptionRetry && (c.capacityRetries||0)<2) {
        c.capacityRetries=(c.capacityRetries||0)+1;
        c.subscriptionRetry=setTimeout(()=>{
          c.subscriptionRetry=null;
          if (current!==c) return;
          for (const [key,code] of c.failedSubscriptions) {
            if (code==='subscription_limit') c.failedSubscriptions.delete(key);
          }
          refreshDemand(c);
        },c.capacityRetries===1?2000:6000);
      }
      return false;
    }
  }
  async function syncSubscriptions(c) {
    const low = receiveMode(c) === 'smooth';
    if (low !== !!c.lowData && !c.noLayerControl) {
      try {
        await request(c,'video_data',{low_data:low});
        c.lowData = low;
      } catch (err) {
        if (!err.commandRejected) throw err;
        c.noLayerControl = true;
        showError('当前服务不支持切换视频分层，仍会限制接收路数。','quality');
      }
    }
    let changed = false;
    for (const [id,entry] of c.subscribed) {
      if (c.desired.has(id)) continue;
      const published = c.snapshot.Publications?.some(p => p.ID === id);
      if (published && !await requestSubscription(c, 'unsubscribe', id)) continue;
      entry.transceiver.stop();
      c.subscribed.delete(id);
      c.media.get(id)?.remove();
      c.media.delete(id);
      changed = true;
    }
    if (changed) await negotiate(c);
    const pending=[...c.desired].filter(([id])=>!c.subscribed.has(id));
    const granted=[];
    // Keep audio priority and independent error responses. Bound the number
    // of commands in flight, then bind the batch with one SDP exchange.
    for (let i=0;i<pending.length;i+=6) {
      if (current!==c) return;
      await Promise.all(pending.slice(i,i+6).map(async ([id,p])=>{
        if (!c.desired.has(id)) return;
        if (p.Kind==='video' && h264Codecs(true)?.length===0) {
          c.failedSubscriptions.set(id,'codec');
          showError(videoUnsupported,'codec');
          return;
        }
        if (await requestSubscription(c,'subscribe',id)) granted.push([id,p]);
      }));
    }
    if (current!==c) return;
    // Order matches Session.SubscribedPublications, regardless of response order.
    let added=false;
    for (const [id,p] of granted.sort(([a],[b])=>a<b?-1:a>b?1:0)) {
      if (!c.snapshot.Publications?.some(pub=>pub.ID===id)) continue;
      if (!c.desired.has(id)) {
        if (await requestSubscription(c,'unsubscribe',id)) continue;
      }
      const transceiver = c.pc.addTransceiver(p.Kind,{direction:'recvonly'});
      if (p.Kind === 'video') {
        try { preferH264(transceiver, true); }
        catch (err) {
          transceiver.stop();
          await requestSubscription(c,'unsubscribe',id);
          c.failedSubscriptions.set(id,'codec');
          showError(err.message,'codec');
          continue;
        }
      }
      c.subscribed.set(id,{transceiver});
      added=true;
    }
    if (added) await negotiate(c);
    if (current !== c) return;
    if (![...c.failedSubscriptions.values()].includes('subscription_limit') && !c.subscriptionRetry) c.capacityRetries=0;
    const focus = c.subscribed.has(c.mainVideo) ? c.mainVideo : '';
    if (focus !== (c.sentFocus || '')) {
      try {
        await request(c,'video_focus',{publication_id:focus});
        c.sentFocus = focus;
      } catch (err) {
        if (!err.commandRejected) throw err;
      }
    }
    if (current === c && c.snapshot) render(c.snapshot,c);
  }
  async function publishTrack(c,track,source) {
    const video=track.kind==='video';
    if (video && h264Codecs(false)?.length === 0) {
      throw Object.assign(new Error(videoUnsupported), {codecRejected:true});
    }
    const p=await request(c,'publish',{kind:track.kind,source,codec:video?'video/H264':'audio/opus',track_id:track.id});
    if (current !== c) return null;
    if (source === 'screen' ? !c.screenSession : !canCapture()) return null;
    if ((source==='microphone' || source==='camera') && ((video?c.self?.CameraBlocked:c.self?.MicBlocked) || !c.stream?.getTracks().includes(track))) {
      try { await request(c,'unpublish',{publication_id:p.publication.ID}); } catch (err) { if (!isMediaRejection(err)) throw err; }
      return null;
    }
    if (source !== 'screen' && track.readyState === 'ended') {
      c.stream.removeTrack(track);
      reportDevices(c, track.kind);
      showError((video ? '摄像头' : '麦克风') + '已断开，请重新开启。', track.kind);
      await request(c, 'unpublish', {publication_id:p.publication.ID});
      return null;
    }
    // ontrack maps each subscription by its recvonly transceiver. A sendrecv
    // publication could receive that media instead, leaving its tile blank.
    const init = {direction:'sendonly', streams:[new MediaStream([track])]};
    if (video && source === 'camera') {
      init.sendEncodings = [
        {rid:'l',scaleResolutionDownBy:4,maxBitrate:150000},
        {rid:'m',scaleResolutionDownBy:2,maxBitrate:500000},
        {rid:'h',scaleResolutionDownBy:1,maxBitrate:1500000},
      ];
    }
    const transceiver = c.pc.addTransceiver(track, init);
    const sender = transceiver.sender;
    if(!sender)throw new Error('浏览器无法创建媒体发送器');if(video && transceiver) {
      try { preferH264(transceiver); }
      catch (err) {
        transceiver.stop();
        await request(c,'unpublish',{publication_id:p.publication.ID});
        throw err;
      }
    }
    c.own.set(p.publication.ID,{track,sender,source});if(c.snapshot)render(c.snapshot,c);return p.publication.ID;
  }
  async function publishDevice(c, track) {
    const audio = track.kind === 'audio';
    try {
      return await publishTrack(c, track, audio ? 'microphone' : 'camera');
    } catch (err) {
      if ((!err.codecRejected && !isMediaRejection(err)) || current !== c) throw err;
      if (!canCapture()) return null;
      c.stream.removeTrack(track);
      track.stop();
      reflectDevice(track.kind, null);
      showError(err.codecRejected ? videoUnsupported : (audio ? '麦克风' : '摄像头') + '发布失败，请检查会议权限后重试。', track.kind);
      return null;
    }
  }
  async function removeTrack(c,id) {
    const entry = c.own.get(id);
    if (!entry) return;
    c.pc.removeTrack(entry.sender);
    entry.track.stop();
    try {
      await request(c, 'unpublish', {publication_id:id});
    } catch (err) {
      const gone = c.snapshot?.Publications?.every(p => p.ID !== id);
      if (!isMediaRejection(err) || (!gone && c.own.has(id))) throw err;
    }
    c.own.delete(id);
    await negotiate(c);
    if (c.snapshot) render(c.snapshot, c);
  }
  function recoveryControls(r) {
    for (const kind of ['audio','video']) {
      const track = r.stream?.getTracks().find(t => t.kind === kind && t.readyState !== 'ended');
      const button = kind === 'audio' ? mute : cameraToggle;
      button.disabled = !track?.enabled || !canCapture();
      reflectDevice(kind, track);
    }
  }
  async function connect(retry = null) {
    if (roomBlocked() || inputs.audio.request || inputs.video.request) return;
    if (nvrMode && !sessionStorage.getItem('nvr_auth')) return requireLogin();
    if (nvrMode && root.dataset.auth === 'required') return;
    if(retry && recovery!==retry)return;
    if(!retry)cancelRecovery();
    closeCurrent();clearError();join.disabled=true;micDevice.disabled=true;cameraDevice.disabled=true;state('正在连接');
    showCall(true);
    leave.disabled = false;
    $('room-actions').open = false;
    const c={pending:new Map(),requestID:0,subscribed:new Map(),failedSubscriptions:new Map(),manualTracks:new Set(retry?.manualTracks),own:new Map(),media:new Map(),disabledTracks:new Set(retry?.disabledTracks||[]),bridges:new Map(),queue:Promise.resolve(),negotiated:false,syncPending:false,syncRunning:false,disconnectTimer:null,recovery:retry,roomID:retry?.roomID,deviceSelection:{audio:micDevice.value,video:cameraDevice.value}};
    watchVisibility(c);
    current=c;if(retry){c.stream=retry.stream;leave.disabled=false;recoveryControls(retry);}if(nvrMode)updateRoomControls();
    try {
      if(!nvrMode){const login=await fetch('/session',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({token:token.value})});if(!login.ok)throw new Error('访问口令无效，请检查终端中的口令');if(current!==c)return;}
      if(retry&&c.stream)for(const track of c.stream.getTracks())if(track.readyState==='ended')c.stream.removeTrack(track);
      if (!retry && canCapture()) {
        const audio = micOption.checked, video = cameraOption.checked;
        c.stream = takePreview();
        if (!c.stream && (audio || video)) {
          try {
            const stream = await navigator.mediaDevices.getUserMedia({
              audio:audio && deviceConstraint(micDevice.value),
              video:video && deviceConstraint(cameraDevice.value)
            });
            if (current !== c) {stream.getTracks().forEach(t => t.stop());return;}
            c.stream = stream;
            void refreshDevices();
          } catch (err) {
            if (current !== c) return;
            const kind = video ? 'video' : 'audio';
            showError(mediaError(kind, err), kind);
          }
        }
      }
      if (nvrMode) {
        const roomID = retry?.roomID || admission?.room.room_id || $('nvr-room').value || 'default';
        c.roomID = roomID;
        const room = roomInfo.get(roomID);
        const generation = retry?.generation || room?.generation;
        c.ticketRequest = new AbortController();
        const ticket = await roomRequest(admission ? '/api/sfu/admission/ticket' : '/api/sfu/ticket', {
          method:'POST',
          body:JSON.stringify(admission ? admissionKey() : {room_id:roomID, room_generation:generation})
        }, c.ticketRequest);
        c.ticketRequest = null;
        if (current !== c) return;
        $('room-title').textContent = admission?.room.title || room?.title || roomID;
        c.ticket = ticket.ticket;
        c.iceServers = ticket.ice_servers || [];
      }
      await openSocket(c);if(current!==c)return;
      if (retry && c.snapshot.Generation !== retry.generation) {
        const err = new Error('房间已关闭或重新创建');
        err.terminal = true;
        err.roomChanged = true;
        throw err;
      }
      const pc=new RTCPeerConnection({iceServers:c.iceServers||[]});c.pc=pc;if(networkPanel.open)startNetworkStats(c);
      pc.onconnectionstatechange=()=>{
        if(current!==c)return;
        if(['connected','failed','closed'].includes(pc.connectionState)){clearTimeout(c.disconnectTimer?.id);c.disconnectTimer=null;}
        if(pc.connectionState==='connected'){
          clearTimeout(c.connectTimer);
          c.connectedAt ??= Date.now();
          state('媒体连接正常',true);
        }
        else if(pc.connectionState==='failed')fail(c,new Error('媒体连接失败'),true);
        else if(pc.connectionState==='disconnected'){
          if (c.connectedAt != null && Date.now()-c.connectedAt >= 5000) c.attempt = 0;
          c.connectedAt = null;
          state('媒体连接中断');
          if(c.disconnectTimer===null){
            const timer={id:null};c.disconnectTimer=timer;
            timer.id=setTimeout(()=>{if(current!==c||c.disconnectTimer!==timer)return;c.disconnectTimer=null;if(pc.connectionState!=='connected'&&pc.connectionState!=='closed')fail(c,new Error('媒体连接中断超时'),true);},10000);
          }
        }
      };
      pc.ontrack=event=>{if(current!==c)return;const id=[...c.subscribed].find(([,entry])=>entry.transceiver===event.transceiver)?.[0];if(!id)return;
        if(event.track.kind==='audio'){const audio=document.createElement('audio');audio.autoplay=true;audio.srcObject=new MediaStream([event.track]);audioContainer.append(audio);c.media.set(id,audio);audio.play().catch(() => {
            if (current !== c || c.media.get(id) !== audio) return;
            showError('浏览器阻止自动播放，请点击“启用声音”。', 'playback');
            $('enable-audio').hidden = false;
          });}
        else {const video=document.createElement('video');video.autoplay=true;video.muted=true;video.playsInline=true;video.srcObject=new MediaStream([event.track]);c.media.set(id,video);if(c.snapshot)render(c.snapshot,c);}
        event.track.onended=()=>{
          if (c.subscribed.get(id)?.transceiver !== event.transceiver) return;
          c.media.get(id)?.remove();
          c.media.delete(id);
          if (current === c && c.snapshot) render(c.snapshot,c);
        };
      };
      for (const track of c.stream?.getTracks() || []) {
        if (track.readyState !== 'ended' && canCapture()) await publishDevice(c, track);
      }
      if(!c.stream?.getTracks().length)pc.createDataChannel('control');
      await negotiate(c);
      if (current !== c) return;
      c.negotiated = true;
      c.attempt = retry?.attempt || 0;
      if (pc.connectionState === 'connected') c.connectedAt ??= Date.now();
      else {
        c.connectTimer = setTimeout(() => {
          if (current === c && pc.connectionState !== 'connected') fail(c,new Error('媒体连接建立超时'),true);
        }, 15000);
      }
      startActivity(c);
      leave.disabled = false;
      mute.disabled = cameraToggle.disabled = !canCapture();
      updateShare(c);
      reportDevices(c);
      if(c.self?.MicBlocked) mute.disabled=true;
      if(c.self?.CameraBlocked) cameraToggle.disabled=true;
      c.recoveredLink = retry?.invite;
      updateHost(c,c.self?.Role ? c.self.Role==='host' : !!roomInfo.get(c.roomID)?.host);
      if (c.snapshot) render(c.snapshot,c);
      watchDevice(c, 'audio');
      watchDevice(c, 'video');
      if(retry){recovery=null;c.recovery=null;const notices=[];if(retry.screenStopped)notices.push('请重新开启屏幕共享');if(retry.hadBridge)notices.push('正在检查先前桥接的清理状态');if(notices.length)showError(`已重新连接；${notices.join('；')}。`);void cleanupRecoveredBridges(retry,c);}state(pc.connectionState==='connected'?'媒体连接正常':'正在建立媒体连接',pc.connectionState==='connected');scheduleSync(c);
    } catch (err) {
      if (c !== current) return;
      if (admission && c.ticketRequest && err.status === 403) {
        if (!await checkGrant(c) || c !== current) return;
      }
      if (admission && (err.roomChanged || (c.ticketRequest && [400,403,404,410].includes(err.status)))) {
        stopPreview();
        showAdmission('expired', admissionError(err.status || 410));
        err.terminal = true;
        err.message = '入会授权已失效';
      } else if (nvrMode && ((c.ticketRequest && err.status === 404) || err.roomChanged)) {
        roomsUnavailable = true;
        $('nvr-room').value = '';
        $('nvr-room-status').textContent = '原房间已关闭或重新创建，请刷新后重新选择房间。';
        err.message = '房间已关闭或重新创建';
        err.terminal = true;
      }
      fail(c,err);
    }
  }
  form.addEventListener('submit',event=>{event.preventDefault();void connect();});
  function leaveMeeting() {
    cancelRecovery();
    closeCurrent();
    stopPreview();
    showCall(false);
    clearError();
    state('已离开');
    $('member-count').textContent = '0 人在线';
  }
  function exitMeeting() {
    leaveMeeting();
    if (admission) void cancelAdmission(true);
  }
  leave.addEventListener('click', () => current?.host ? askModeration(current) : exitMeeting());
  $('refresh').addEventListener('click',()=>void connect());
  function reflectDevice(kind, track) {
    const audio = kind === 'audio';
    const button = audio ? mute : cameraToggle;
    const active = !!track?.enabled;
    button.setAttribute('aria-pressed', String(!active));
    const action = audio
      ? (active ? '静音' : '开启麦克风')
      : (active ? '关闭摄像头' : '开启摄像头');
    $(audio ? 'mute-label' : 'camera-toggle-label').textContent = action;
    button.title = action + (audio ? ' (M)' : ' (V)');
  }

  function watchDevice(c, kind) {
    const track = c.stream?.getTracks().find(t => t.kind === kind);
    inputs[kind].select.disabled = false;
    reflectDevice(kind, track);
    reportDevices(c);
    if (!track) return;
    $('restore-'+kind).hidden=true;
    track.onended = () => {
      if (current !== c || !c.stream.getTracks().includes(track)) return;
      track.onended = null;
      c.stream.removeTrack(track);
      reportDevices(c, kind);
      inputs[kind].select.disabled = false;
      void refreshDevices();
      reflectDevice(kind, null);
      $('restore-'+kind).hidden=false;
      showError(kind === 'audio' ? '麦克风已断开，请重新开启。' : '摄像头已断开，请重新开启。', kind);
      const publication = [...c.own].find(([, entry]) => entry.track === track);
      if (publication) void enqueue(c, () => removeTrack(c, publication[0])).catch(() => {});
    };
    if (track.readyState === 'ended') track.onended();
  }

  async function toggleDevice(kind) {
    if (!canCapture()) return;
    const c = current;
    if (recovery && !c?.negotiated) {
      const track = recovery.stream?.getTracks().find(t => t.kind === kind);
      if (track) track.enabled = false;
      recoveryControls(recovery);
      return;
    }
    if (!c?.negotiated) return;
    const mic = kind==='audio';
    if(mic ? c.self?.MicBlocked : c.self?.CameraBlocked) return;
    const revision=mic ? c.self?.MicRevision : c.self?.CameraRevision;
    const existing = c.stream?.getTracks().find(t => t.kind === kind);
    if (existing?.readyState === 'ended') {
      existing.onended?.();
      return;
    }
    if (existing) {
      existing.enabled = !existing.enabled;
      reflectDevice(kind, existing);
      reportDevices(c);
      if (kind === 'video' && c.snapshot) refreshDemand(c);
      return;
    }
    const button = kind === 'audio' ? mute : cameraToggle;
    const input = inputs[kind];
    const epoch = c.captureEpoch;
    button.disabled = true;
    input.select.disabled = true;
    clearError(kind);
    try {
      const stream = await navigator.mediaDevices.getUserMedia({[kind]:deviceConstraint(input.select.value)});
      if (c !== current || c.captureEpoch !== epoch || !canCapture() ||
          (mic ? c.self?.MicBlocked || c.self?.MicRevision!==revision : c.self?.CameraBlocked || c.self?.CameraRevision!==revision)) {
        stream.getTracks().forEach(t => t.stop());
        return;
      }
      const track = stream.getTracks()[0];
      c.stream ??= new MediaStream([]);
      c.stream.addTrack(track);
      const published = await enqueue(c, async () => {
        if (epoch !== c.captureEpoch || !canCapture()) return false;
        if (!await publishDevice(c, track)) return false;
        await negotiate(c);
        return true;
      });
      if (current !== c || !published) return;
      watchDevice(c, kind);
      void refreshDevices();
    } catch (err) {
      if (c === current && epoch === c.captureEpoch) showError(mediaError(kind, err), kind);
    } finally {
      if (c === current && epoch === c.captureEpoch) {
        button.disabled = mic ? !!c.self?.MicBlocked : !!c.self?.CameraBlocked;
        input.select.disabled = false;
      }
    }
  }
  for (const kind of ['audio','video']) {
    $('restore-'+kind).addEventListener('click',async()=>{
      const c=current;
      const button=kind==='audio'?mute:cameraToggle;
      if (!c?.negotiated || !canCapture() || button.disabled || c.stream?.getTracks().some(t=>t.kind===kind)) return;
      inputs[kind].select.value='';
      c.deviceSelection[kind]='';
      await toggleDevice(kind);
    });
  }
  mute.addEventListener('click', () => toggleDevice('audio'));
  cameraToggle.addEventListener('click', () => toggleDevice('video'));
  share.addEventListener('click',async()=>{
    const c = current;
    if (!c?.negotiated || c.sharing || (!c.screenSession && !canShare(c))) return;
    const epoch = c.shareEpoch;
    c.sharing = true;
    share.disabled=true;shareAudio.disabled=true;
    clearError('screen');
    try {
      if (c.screenSession) return await enqueue(c,()=>c.screenSession?.stop());
      const withAudio=shareAudio.checked,stream=await navigator.mediaDevices.getDisplayMedia({video:true,audio:withAudio});
      if (current !== c || epoch !== c.shareEpoch || !canShare(c)) {
        stream.getTracks().forEach(t=>t.stop());
        return;
      }
      const video=stream.getVideoTracks()[0],audio=withAudio?stream.getTracks().find(t=>t.kind==='audio'):null;
      if (!video) {
        stream.getTracks().forEach(t=>t.stop());
        showError('未获得屏幕画面，请重新选择。', 'screen');
        return;
      }
      for(const track of stream.getTracks())if(track!==video&&track!==audio)track.stop();
      const session={stream,videoID:'',audioID:'',ended:video.readyState==='ended',audioEnded:!audio||audio.readyState==='ended'};
      c.screen=stream;c.screenSession=session;
      session.stop=async()=>{
        if(c.screenSession!==session)return;
        clearError('screen');
        session.ended=true;stream.getTracks().forEach(t=>t.stop());
        for(const id of [session.audioID,session.videoID])if(id)await removeTrack(c,id);
        if(c.screenSession===session){c.screenSession=null;c.screen=null;shareAudio.disabled=false;$('share-label').textContent='共享屏幕';share.setAttribute('aria-pressed','false');}
      };
      video.onended=()=>{session.ended=true;if(current===c&&session.videoID)void enqueue(c,session.stop).catch(()=>{});};
      if(audio)audio.onended=()=>{
        session.audioEnded=true;const id=session.audioID;
        if(current===c&&id)void enqueue(c,async()=>{if(c.screenSession!==session||session.ended||session.audioID!==id)return;session.audioID='';await removeTrack(c,id);if(current===c)showError('屏幕音频已停止，画面仍在共享。','screen');}).catch(()=>{});
      };
      await enqueue(c,async()=>{
        if(session.ended){await session.stop();return;}
        try {
          session.videoID = await publishTrack(c, video, 'screen');
        } catch (err) {
          if (!err.codecRejected && !isMediaRejection(err)) throw err;
          await session.stop();
          if (current === c) showError(err.codecRejected ? videoUnsupported : '屏幕画面发布失败，请检查会议权限后重试。', 'screen');
          return;
        }
        if(session.ended){await session.stop();return;}
        if(audio&&!session.audioEnded){
          try {
            session.audioID = await publishTrack(c, audio, 'screen');
          } catch (err) {
            if (!isMediaRejection(err)) throw err;
            audio.stop();
            session.audioEnded = true;
            showError('屏幕音频发布失败，已仅共享画面。', 'screen');
          }
          if(session.ended){await session.stop();return;}
          if(session.audioEnded && session.audioID){const id=session.audioID;session.audioID='';await removeTrack(c,id);}
        }
        await negotiate(c);
      });
      if (current === c && c.screenSession === session && !session.ended) {
        $('share-label').textContent = '停止共享';
        share.setAttribute('aria-pressed','true');
        if (withAudio && session.audioEnded && !warnings.has('screen')) {
          showError('浏览器未提供屏幕音频，已仅共享画面。', 'screen');
        }
      }
    } catch (err) {
      if (current === c && epoch === c.shareEpoch) showError(mediaError('screen', err), 'screen');
    } finally {
      if (current === c) {
        c.sharing = false;
        updateShare(c);
        shareAudio.disabled = !!c.screenSession;
      }
    }
  });
  $('enable-audio').addEventListener('click', async () => {
    const c = current;
    const players = [...audioContainer.querySelectorAll('audio')];
    const results = await Promise.allSettled(players.map(async player => player.play()));
    if (current !== c) return;
    const failed = results.some((result, i) => result.status === 'rejected' && players[i].isConnected !== false);
    $('enable-audio').hidden = !failed;
    if (failed) showError('声音播放失败，请允许浏览器播放声音后重试。', 'playback');
    else clearError('playback');
  });
  window.addEventListener('pagehide', () => {
    // An explicit leave cancels the grant. Reloading only restores the
    // application reference, never the role, devices or a ticket.
    if (admission && !admission.left && root.dataset.auth === 'ready' && ['ready','pending','approved'].includes(admission.status)) {
      const {token, id, client, room} = admission;
      try {
        sessionStorage.setItem(resumeKey, JSON.stringify({
          token, id, client, room, account:$('nvr-user').textContent, until:Date.now()+600000
        }));
        stopAdmissionPoll();
        leaveMeeting();
        return;
      } catch { /* Fall back to a normal exit when storage is unavailable. */ }
    }
    exitMeeting();
  });
})();
