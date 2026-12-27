const http=require('node:http');
const fs=require('node:fs');
const assert=require('node:assert/strict');
const path=require('node:path');
const {execFileSync}=require('node:child_process');
const {chromium,webkit}=require('playwright');
const root=path.resolve(__dirname,'../../../internal/sfumeetui/web');
const media=execFileSync('ffmpeg',['-hide_banner','-loglevel','error','-f','lavfi','-i','color=blue:s=320x180:d=2','-an','-c:v','libx264','-pix_fmt','yuv420p','-movflags','frag_keyframe+empty_moov','-f','mp4','pipe:1']);
let downloads=0,ranges=0,roomReads=0;
const server=http.createServer((req,res)=>{
  const url=new URL(req.url,'http://localhost');
  const name=url.pathname.slice('/sfu-meet/'.length)||'index.html';
  if(url.pathname.startsWith('/sfu-meet/') && /^[a-z-]+[.](js|css|html)$/.test(name)&&fs.existsSync(path.join(root,name))){
    res.setHeader('Content-Type',name.endsWith('css')?'text/css':name.endsWith('js')?'text/javascript':'text/html; charset=utf-8');
    res.setHeader('Content-Security-Policy',"default-src 'self'; connect-src 'self' ws: wss:; media-src 'self' blob:; img-src 'self' blob:; style-src 'self'; script-src 'self'; base-uri 'none'; frame-ancestors 'none'");
    return res.end(fs.readFileSync(path.join(root,name),'utf8').replace('<html lang="zh-CN">','<html lang="zh-CN" data-mode="nvr">'));
  }
  if(!req.headers.authorization){res.writeHead(401);return res.end();}
  if(url.pathname.endsWith('/download')){
    downloads++;
    const headers={'Content-Type':'video/mp4','Accept-Ranges':'bytes'};
    let start=0,end=media.length-1;
    if(req.headers.range){
      ranges++;
      const m=/bytes=(\d+)-(\d*)/.exec(req.headers.range);
      start=Number(m[1]);if(m[2])end=Math.min(end,Number(m[2]));
      headers['Content-Range']='bytes '+start+'-'+end+'/'+media.length;
    }
    headers['Content-Length']=end-start+1;
    res.writeHead(req.headers.range?206:200,headers);
    return res.end(media.subarray(start,end+1));
  }
  if(url.pathname.endsWith('/rooms/'))roomReads++;
  if(url.pathname.endsWith('/admission/preview')){
    res.setHeader('Content-Type','application/json');
    return res.end(JSON.stringify({room_id:'daily',generation:'demo',title:'Daily meeting',host_name:'Host'}));
  }
  const data=url.pathname.endsWith('/rooms/')?[{id:'default',generation:'demo'}]:url.pathname.endsWith('/history')?[{title:'Demo',started_at:1000,ended_at:5100,peak:2,recordings:[{source:'camera',stream_id:'demo'}]}]:{total:2,recordings:[1,2].map(i=>({stream_id:'demo',duration:2,started_at:1000*i,id:String(i)}))};
  res.setHeader('Content-Type','application/json');res.end(JSON.stringify(data));
});
async function run(){
  await new Promise(resolve=>server.listen(0,'127.0.0.1',resolve));
  const browser=process.argv.includes('webkit')?await webkit.launch():await chromium.launch(process.argv.includes('chrome')?{channel:'chrome'}:{});
  try {
    for(const [width,height] of [[1280,844],[390,844],[844,390]]){
      const page=await browser.newPage({viewport:{width,height},hasTouch:width<1000});
      page.setDefaultTimeout(6500);
      const errors=[];
      page.on('pageerror',e=>errors.push(e.message));
      await page.addInitScript(()=>{
        if(location.protocol==='http:')sessionStorage.setItem('nvr_auth',btoa('demo:local'));
      });
      await page.goto('http://127.0.0.1:'+server.address().port+'/sfu-meet/');
      const before=downloads;
      await page.waitForSelector('#center-prepare');
      await page.click('#center-prepare');
      await page.waitForSelector('#join');
      await page.click('#open-center');
      await page.waitForSelector('#panel-center');
      await page.click('#center-history article button');
      await page.waitForSelector('#record-list video');
      assert.equal(before,downloads);
      await page.getByText('播放录制',{exact:true}).click();
      await page.waitForFunction(()=>document.querySelector('#record-list video')?.readyState>=2);
      console.log('loaded',width,'ranges',ranges,'downloads',downloads,await page.locator('#record-list video').evaluate(v=>v.currentSrc.includes('/clip/')));
      await page.waitForFunction(()=>document.querySelector('#record-list select')?.value==='1');
      assert.equal(await page.evaluate(()=>document.documentElement.scrollWidth>innerWidth),false);
      await page.click('#drawer-close');
      assert.equal(await page.locator('#record-list video').count(),0);
      const reads=roomReads;
      await page.goto('about:blank');
      await page.goto('http://127.0.0.1:'+server.address().port+'/sfu-meet/#invite='+'a'.repeat(64));
      await page.waitForSelector('#admission-apply');
      assert.equal(new URL(page.url()).hash,'');
      assert.equal(roomReads,reads);
      assert.equal(await page.locator('#panel-center').isVisible(),false);
      assert.deepEqual(errors,[]);
      await page.close();
    }
  } finally {await browser.close();}
}
run().catch(e=>{console.error(e);process.exitCode=1;}).finally(()=>server.close());
