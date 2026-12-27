// The video element cannot add the NVR Authorization header. Ask only the
// initiating Meet tab for its current selection. Never cache credentials or media.
self.addEventListener('activate',event=>event.waitUntil(self.clients.claim()));
self.addEventListener('fetch',event=>{
  const req=event.request, url=new URL(req.url);
  if (req.method!=='GET' || req.destination!=='video' || url.origin!==self.location.origin ||
      !/^\/sfu-meet\/clip\/[a-f0-9-]+$/.test(url.pathname) || !event.clientId) return;
  event.respondWith(serve(event,url.pathname));
});

async function serve(event,path) {
  const client=await self.clients.get(event.clientId);
  if (!client || new URL(client.url).pathname!=='/sfu-meet/') return new Response(null,{status:403});
  const channel=new MessageChannel();
  const selection=await new Promise(resolve=>{
    const timer=setTimeout(()=>resolve(null),5000);
    channel.port1.onmessage=e=>{clearTimeout(timer);resolve(e.data);};
    client.postMessage({type:'meet-range',path},[channel.port2]);
  });
  channel.port1.close();
  if (!selection?.id || !selection.auth) return new Response(null,{status:403});
  const headers=new Headers({Authorization:selection.auth});
  const range=event.request.headers.get('Range');
  if (range) headers.set('Range',range);
  return fetch('/api/recordings/'+encodeURIComponent(selection.id)+'/download?inline=1',
    {headers,signal:event.request.signal,cache:'no-store',redirect:'error'});
}
