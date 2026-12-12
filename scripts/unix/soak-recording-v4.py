"""Run an isolated external lalmax + FFmpeg publisher + compiled recorder test."""
import contextlib
import json
import os
import pathlib
import socket
import subprocess
import sys
import tempfile
import time

root = pathlib.Path(__file__).resolve().parents[2]
seconds = int(sys.argv[1]) if len(sys.argv) > 1 else 12
assert 8 <= seconds <= 86400
run = pathlib.Path(tempfile.mkdtemp(prefix="nvr-soak-"))
print(run, flush=True)
for target, package in [('engine','github.com/q191201771/lalmax'),('probe','./internal/recorder')]:
    subprocess.run(['go',*(['test','-c'] if target=='probe' else ['build']),'-o',run/target,package],cwd=root,check=True)
conf = json.loads((root/'third/lalmax/conf/lalmax.conf.json').read_text())
lal, mx = conf['lal'],conf['lalmax']
with contextlib.ExitStack() as stack:
    def addr():
        s = stack.enter_context(socket.socket())
        s.bind(('127.0.0.1',0))
        return '127.0.0.1:'+str(s.getsockname()[1])
    for section in [*lal.values(),*mx.values()]:
        if isinstance(section,dict):
            for k in section:
                if 'enable' in k and isinstance(section[k],bool):
                    section[k]=False
    mx['fmp4_config']['hls']['enable']=False
    lal['rtmp'].update(enable=True,addr=addr())
    lal['httpflv']['enable']=True
    lal['default_http']['http_listen_addr']=addr()
    mx['http_config']['http_listen_addr']=addr()
    urls = dict(rtmp='rtmp://'+lal['rtmp']['addr']+'/live/fixture',
                flv='http://'+lal['default_http']['http_listen_addr']+'/live/fixture.flv',
                fmp4='http://'+mx['http_config']['http_listen_addr']+'/live/m4s/fixture.mp4')
(run/'conf.json').write_text(json.dumps(conf))
def stop(p):
    p.terminate()
    try:
        p.wait(5)
    except subprocess.TimeoutExpired:
        p.kill()
        p.wait()
with contextlib.ExitStack() as stack:
    def start(cmd,log):
        f=stack.enter_context(open(run/log,'w'))
        proc=subprocess.Popen(cmd,cwd=run,stdout=f,stderr=subprocess.STDOUT,start_new_session=False)
        stack.callback(stop,proc)
        return proc
    engine=start(['./engine','-c','conf.json'],'engine.log')
    time.sleep(1)
    assert engine.poll() is None
    pub=start(['ffmpeg','-nostdin','-v','error','-re','-f','lavfi','-i','testsrc2=size=192x128:rate=25','-f','lavfi','-i','sine=frequency=700:sample_rate=48000','-threads','1','-c:v','libx264','-g','25','-bf','2','-sc_threshold','0','-c:a','aac','-t',str(seconds+15),'-f','flv',urls['rtmp']],'publish.log')
    time.sleep(2)
    assert pub.poll() is None
    subprocess.run(['./probe','-test.v','-test.parallel','3','-test.run','^TestLiveExternalV4$','-test.timeout',str(seconds+90)+'s'],cwd=run,env=dict(os.environ,V4_URLS=json.dumps(urls),V4_SECONDS=str(seconds)),check=True)
