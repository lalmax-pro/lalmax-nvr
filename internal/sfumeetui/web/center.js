'use strict';
// The center owns paging, late responses and the shared replay container.
function createMeetCenter({rooms, unavailable, roomAction, updateRoomControls,
                           setDrawer, roomRequest, clearRecordingFiles, showFiles}) {
  const $=id=>document.getElementById(id);
  const join=$('join');
  let centerVersion = 0, historyOffset = 0;
  let historyRows = [];
  {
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
    for (const room of rooms().values()) {
      if (!room.participants || unavailable()) continue;
      const button=document.createElement('button');
      button.type='button';
      button.textContent=(room.title || room.id)+' · '+room.participants+' 人'+(room.host?' · 我主持':'');
      button.addEventListener('click',()=>{
        if (rooms().get(room.id)?.generation!==room.generation) return;
        $('nvr-room').value=room.id;
        $('nvr-room-status').textContent='';
        updateRoomControls();
        setDrawer('');
        join.focus();
      });
      live.append(button);
    }
    if (!live.children.length) live.textContent=unavailable()?'暂时无法获取房间。':'暂无进行中的会议。';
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

  function close() {
    centerVersion++;
    historyRows=[];
    clearHistory();
  }
  return {open:loadCenter,close};
}
