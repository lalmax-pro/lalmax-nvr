const MeetReplay = (() => {
  'use strict';
  let current;
  const clock=seconds=>{
    const n=Math.floor(seconds);
    return [Math.floor(n/3600),Math.floor(n/60)%60,n%60].map(v=>String(v).padStart(2,'0')).join(':');
  };
  const node=(tag,text='')=>{
    const el=document.createElement(tag);
    el.textContent=text;
    if (tag==='button') el.type='button';
    return el;
  };
  function clear() {
    const old=current;
    current=null;
    if (!old) return;
    old.requests.abort();
    old.clip?.abort();
    old.player?.pause?.();
    old.player?.removeAttribute('src');
    old.player?.load?.();
    if (old.url) URL.revokeObjectURL(old.url);
    old.list.replaceChildren();
  }
  const worker=globalThis.navigator?.serviceWorker;
  worker?.addEventListener('message',event=>{
    const s=current;
    if (!s?.path || event.data?.type!=='meet-range' || event.data.path!==s.path ||
        event.source!==worker.controller || !event.ports[0]) return;
    event.ports[0].postMessage({id:s.id,auth:s.auth()});
  });
  async function show(list,stream,request,auth) {
    clear();
    const s=current={list,auth,requests:new AbortController()};
    const status=node('p','正在加载录像索引…');
    status.setAttribute('role','status');
    list.replaceChildren(status);
    const rows=[],seen=new Set();
    let duration=0,offset=0;
    try {
      while (current===s) {
        const data=await request('/api/recordings/?stream_id='+encodeURIComponent(stream)+'&order=asc&limit=100&offset='+offset,{},s.requests);
        if (current!==s) return;
        const page=data.recordings||[],before=rows.length;
        for (const row of page) {
          if (row.stream_id!==stream || !row.id || seen.has(row.id) || !(row.duration>0)) continue;
          seen.add(row.id);
          rows.push({...row,start:duration});
          duration+=Number(row.duration);
        }
        offset+=page.length;
        if (offset>=data.total || !page.length || page.length<100 || rows.length===before) break;
      }
    } catch {
      status.textContent='录像索引加载失败，请重试。';
      return;
    }
    if (!rows.length) {status.textContent='没有可播放的片段，录像可能尚未封存或已过期。';return;}
    if (worker && window.isSecureContext && crypto.randomUUID && location.pathname==='/sfu-meet/') {
      try {await worker.register('./replay-worker.js',{scope:'./'});} catch { /* Use authenticated blob playback. */ }
      if (s!==current) return;
    }
    const player=s.player=node('video'),slider=node('input'),time=node('output'),download=node('button','下载当前片段');
    const prev=node('button','上一段'),next=node('button','下一段'),picker=node('select'),rate=node('select');
    const controls=node('div');
    controls.className='replay-controls';
    player.controls=player.playsInline=true;
    slider.type='range'; slider.min='0';slider.max=String(duration);slider.step='0.1';
    slider.setAttribute('aria-label','整场录制进度');
    picker.setAttribute('aria-label','录像片段');
    rate.setAttribute('aria-label','播放倍速');
    for (const speed of [0.5,1,1.25,1.5,2]) {
      const option=node('option',speed+'×');option.value=String(speed);rate.append(option);
    }
    rate.value='1';
    rows.forEach((row,i)=>{
      const opt=node('option',(i+1)+' · '+new Date(row.started_at).toLocaleString()+' · '+clock(row.duration));
      opt.value=String(i);picker.append(opt);
    });
    controls.append(prev,next,rate,download);
    const play=node('button','播放录制');
    list.replaceChildren(player,slider,time,status,picker,controls,play);
    let index=0,seeking=false;
    function position(t) {
      time.textContent=clock(t)+' / '+clock(duration);
      slider.value=String(t);
    }
    function select(i) {
      index=i;
      picker.value=String(i);
      prev.disabled=!i;
      next.disabled=i===rows.length-1;
      position(rows[i].start);
    }
    select(0);
    status.textContent=rows.length+' 个片段 · 连续播放';
    const url=row=>'/api/recordings/'+encodeURIComponent(row.id)+'/download';
    async function load(i,at=0,blobOnly=false) {
      if (s!==current || !rows[i]) return;
      s.clip?.abort();
      const clip=s.clip=new AbortController(),row=rows[i];
      const valid=()=>current===s && s.clip===clip;
      s.path=null;
      player.pause?.();
      player.onended=player.onloadedmetadata=player.onerror=player.ontimeupdate=null;
      player.removeAttribute('src');player.load?.();
      if (s.url) URL.revokeObjectURL(s.url);
      s.url=null;
      select(i);position(row.start+at);
      status.textContent='正在加载第 '+(i+1)+' 段…';
      play.hidden=true;
      const failed=()=>{
        if (!valid()) return;
        status.textContent='此片段不可用，可重试、下载或跳到下一段。';
        play.hidden=false;play.textContent='重试当前片段';
      };
      try {
        let src;
        if (!blobOnly && worker?.controller?.scriptURL===location.origin+'/sfu-meet/replay-worker.js' && crypto.randomUUID) {
          s.id=row.id;
          src=s.path='/sfu-meet/clip/'+crypto.randomUUID();
        } else {
          const result=await fetch(url(row),{headers:{Authorization:auth()},signal:clip.signal,cache:'no-store'});
          if (!result.ok) throw new Error();
          const blob=await result.blob();
          if (!valid()) return;
          src=s.url=URL.createObjectURL(blob);
        }
        player.onerror=()=>{if(valid() && s.path) void load(i,at,true);else failed();};
        player.onloadedmetadata=()=>{
          if (!valid()) return;
          player.playbackRate=Number(rate.value);
          if (at>0) player.currentTime=Math.min(at,player.duration||at);
          status.textContent='第 '+(i+1)+' / '+rows.length+' 段';
        };
        player.ontimeupdate=()=>{if(valid()&&!seeking)position(row.start+Math.min(row.duration,player.currentTime||0));};
        player.onended=()=>{
          if (!valid()) return;
          if (i+1<rows.length) void load(i+1);
          else status.textContent='播放完毕';
        };
        player.src=src;
        await player.play().catch(()=>{if(valid())status.textContent='请点击播放器继续播放。';});
      } catch {failed();}
    }
    play.addEventListener('click',()=>load(index));
    prev.addEventListener('click',()=>load(index-1));
    next.addEventListener('click',()=>load(index+1));
    picker.addEventListener('change',()=>load(Number(picker.value)));
    rate.addEventListener('change',()=>{player.playbackRate=Number(rate.value);});
    slider.addEventListener('input',()=>{seeking=true;position(Number(slider.value));});
    slider.addEventListener('change',()=>{
      seeking=false;
      const t=Number(slider.value),i=Math.max(0,rows.findLastIndex(r=>r.start<=t));
      return load(i,t-rows[i].start);
    });
    download.addEventListener('click',async()=>{
      const row=rows[index];
      download.disabled=true;
      try {
        const res=await fetch(url(row),{headers:{Authorization:auth()},signal:s.requests.signal,cache:'no-store'});
        if(!res.ok)throw new Error();
        const data=await res.blob();
        if(current!==s)return;
        const link=node('a');
        link.href=URL.createObjectURL(data);link.download=row.id+'.mp4';link.click();
        setTimeout(()=>URL.revokeObjectURL(link.href),30000);
      } catch {if(current===s)status.textContent='下载失败，请检查权限或文件状态。';}
      finally {download.disabled=false;}
    });
  }
  return {show,clear};
})();
