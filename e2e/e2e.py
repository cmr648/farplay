import subprocess,json,time,sys,os,shutil
from playwright.sync_api import sync_playwright
loss=sys.argv[1] if len(sys.argv)>1 else '0'
d='/tmp/fp';shutil.rmtree(d,ignore_errors=True);os.makedirs(d)
kind=sys.argv[2:] 
sim=subprocess.Popen((['./sim_pa',d+'/pad.log']+kind) if kind else ['./sim',d+'/pad.log'],stdout=subprocess.PIPE,text=True);pty=sim.stdout.readline().strip()
json.dump(dict(code='abc123',port=8787,udpPort=8788,settings=dict(video='test',audio='auto',serial=pty,encoder='libx264',height=720,mbps=5)),open(d+'/c.json','w'))
host=subprocess.Popen(['/tmp/farplay','-config',d+'/c.json','-loopback','-no-browser','-test-loss',loss],stdout=open(d+'/host.log','w'),stderr=subprocess.STDOUT)
GP='''(()=>{const gp={index:0,connected:true,timestamp:1,mapping:'standard',axes:[0,0,0,0],buttons:Array.from({length:17},()=>({pressed:false,value:0}))};
window.gp=gp;window.btn=(i,on)=>{gp.buttons[i]={pressed:on,value:+on};gp.timestamp++};window.axis=(i,v)=>{gp.axes[i]=v;gp.timestamp++};
navigator.getGamepads=()=>[gp]})()'''
def last():
  return open(d+'/pad.log').read().split('\n')[-2].split()[1:]
ok=True
def check(n,got,want):
  global ok; r=got==want; ok&=r; print('PASS' if r else 'FAIL',n,'' if r else f'got {got} want {want}')
try:
  time.sleep(1)
  with sync_playwright() as p:
    b=p.chromium.launch(executable_path='/usr/bin/google-chrome',args=['--no-sandbox','--autoplay-policy=no-user-gesture-required','--disable-features=WebRtcHideLocalIpsWithMdns'])
    cx=b.new_context(viewport=dict(width=768,height=432),device_scale_factor=2,bypass_csp=True)
    pg=cx.new_page();errs=[];pg.on('pageerror',lambda e:errs.append(str(e)));pg.on('console',lambda m:m.type=='error' and errs.append(m.text))
    pg.add_init_script(GP)
    pg.goto('http://localhost:8787/');pg.fill('#code','wrong');pg.click('text=Log in >> nth=-1');pg.wait_for_selector('text=doesn\'t match');pg.screenshot(path=d+'/login.png')
    pg.fill('#code','abc123');pg.click('button[type=submit]');pg.wait_for_selector('text=Ready when');pg.screenshot(path=d+'/ready.png')
    t=time.time();pg.click('text=Play');pg.wait_for_function("document.querySelector('#note')?.hidden",timeout=20000);print('first picture after %.2fs'%(time.time()-t))
    time.sleep(8 if loss=='0' else 14);print(pg.evaluate('JSON.stringify(farplayStats)'))
    lat=pg.evaluate('''()=>new Promise(r=>{const v=document.querySelector('video'),o=[];const f=(n,m)=>{if(m.receiveTime)o.push(m.expectedDisplayTime-m.receiveTime);o.length<150?v.requestVideoFrameCallback(f):(o.sort((a,b)=>a-b),r({median:o[75],p95:o[142]}))};v.requestVideoFrameCallback(f)})''');print('receive->display ms',lat)
    pg.screenshot(path=d+'/play.png')
    print('audio',pg.evaluate("(()=>{const a=document.querySelector('audio');return [a.paused,a.currentTime]})()"))
    for i,bit,n in [(1,2,'A'),(0,1,'B'),(6,6,'ZL')]:
      pg.evaluate(f'btn({i},true)');time.sleep(.15);check('press '+n,last(),[f'{1<<bit:04x}','8','128','128','128','128']);pg.evaluate(f'btn({i},false)');time.sleep(.15)
    check('release',last(),['0000','8','128','128','128','128'])
    pg.evaluate('btn(12,true);btn(15,true);axis(0,1);axis(1,-1)');time.sleep(.15);x=last();check('dpad up-right + stick',[x[1],int(x[2])>200,int(x[3])<60],['1',True,True])
    pg.evaluate('btn(12,false);btn(15,false);axis(0,0);axis(1,0)');time.sleep(.1)
    pg.evaluate('btn(8,true);btn(9,true)');time.sleep(.15);check('Select+Start = Home',last()[0],'1000');pg.evaluate('btn(8,false);btn(9,false)');time.sleep(.1)
    # latency browser -> controller report
    L=[]
    for k in range(40):
      t=pg.evaluate('(()=>{btn(3,true);return performance.timeOrigin+performance.now()})()');time.sleep(.06)
      l=[z.split() for z in open(d+'/pad.log').read().strip().split('\n')]
      c=[float(z[0]) for z in l if z[1]=='0008' and float(z[0])>=t-2];
      if c:L.append(c[0]-t)
      pg.evaluate('btn(3,false)');time.sleep(.04)
    L.sort();print('button -> report ms: n=%d median %.1f max %.1f'%(len(L),L[len(L)//2],L[-1]))
    # deck
    dk=cx.new_page();dk.add_init_script('navigator.getGamepads=()=>[]');dk.set_viewport_size(dict(width=496,height=432));dk.goto('http://localhost:8787/deck');time.sleep(3.5)
    bb=dk.locator('text=Home').bounding_box();dk.mouse.move(bb['x']+20,bb['y']+20);dk.mouse.down();time.sleep(.3);check('deck Home',last()[0],'1000');dk.screenshot(path=d+'/deck.png');dk.mouse.up();time.sleep(.3);check('deck release',last()[0],'0000')
    dk.close();pg.bring_to_front();time.sleep(.5)
    pg.click('video');time.sleep(.6);pg.screenshot(path=d+'/sheet.png');pg.click('text=Remap buttons');time.sleep(.3);pg.screenshot(path=d+'/remap.png',full_page=False)
    pg.locator('.key:has(b:text-is("A"))').click();time.sleep(.2);pg.screenshot(path=d+'/ask.png');pg.evaluate('btn(5,true)');time.sleep(.2);pg.evaluate('btn(5,false)');time.sleep(.3)
    pg.click('text=Done');time.sleep(.2);pg.evaluate('btn(5,true)');time.sleep(.2);check('remapped R1 -> A',last()[0],'0004')
    pg.evaluate('btn(5,false)');time.sleep(.1)
    # quality change survives, tab crash releases
    pg.click('video');time.sleep(.5);pg.click('text=Weak');time.sleep(4);s=pg.evaluate('farplayStats');check('540p after switch',s.get('h'),540);pg.click('text=Back to game')
    pg.evaluate('axis(0,1)');time.sleep(.2);check('stick held',int(last()[2])>=254,True);time.sleep(1.5);check('still held after 1.5s',int(last()[2])>=254,True);pg.goto('about:blank');time.sleep(1);check('released when browser dies',last()[2],'128')
    st=cx.new_page();st.set_viewport_size(dict(width=900,height=900));st.goto('http://localhost:8787/setup');time.sleep(1.5);check('setup lists devices',st.locator('select').count()>=5,True);st.screenshot(path=d+'/setup.png');
    r=cx.request.post('http://localhost:8787/api/settings',data={'mbps':5},headers={'Origin':'http://evil.example'});check('foreign origin blocked',r.status,403)
    time.sleep(12);s=cx.request.get('http://localhost:8787/api/state').json();print('pad status:',s['pad']);check('ffmpeg stopped when idle',subprocess.run(['pgrep','-c','-P',str(host.pid)],capture_output=True,text=True).stdout.strip(),'0')
    errs=[e for e in errs if '401' not in e];check('no page errors',errs,[])
    b.close()
finally:
  host.terminate();sim.kill();print(open(d+'/host.log').read())
print('ALL OK' if ok else 'FAILURES')
