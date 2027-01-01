import subprocess,json,time,os,shutil,hashlib,threading,http.server,urllib.request as U
from playwright.sync_api import sync_playwright
S=os.path.dirname(os.path.dirname(os.path.abspath(__file__)));d='/tmp/upd';api='http://127.0.0.1:9009'
def build(v,out,src=S):subprocess.run(['go','build','-ldflags',f'-X main.version={v} -X main.updateRepo=me/farplay -X main.updateAPI={api}','-o',out,'.'],cwd=src,check=True)
shutil.rmtree(d,ignore_errors=True);os.makedirs(d+'/app')
build('0.3.1',d+'/app/farplay.exe');build('0.3.2',d+'/good')
bad=d+'/src';shutil.copytree(S,bad);p=bad+'/main.go';t=open(p).read();open(p,'w').write(t.replace('	cfg, err := loadConfig(path)','	panic("broken release")\n	cfg, err := loadConfig(path)'));build('0.3.3',d+'/bad',bad)
rel={}
def offer(v,f,sha=None):rel.update(v=v,b=open(f,'rb').read());rel['sha']=sha or hashlib.sha256(rel['b']).hexdigest()
class H(http.server.BaseHTTPRequestHandler):
  def do_GET(s):
    b=rel['b'] if s.path=='/dl' else json.dumps(dict(tag_name='v'+rel['v'],assets=[dict(name='farplay.exe',browser_download_url=api+'/dl',digest='sha256:'+rel['sha'])])).encode()
    s.send_response(200);s.end_headers();s.wfile.write(b)
  def log_message(s,*a):pass
threading.Thread(target=http.server.ThreadingHTTPServer(('127.0.0.1',9009),H).serve_forever,daemon=True).start()
json.dump(dict(code='abc123',tokens=['tok'],settings=dict(video='test',audio='none',serial='none',encoder='libx264',height=720,mbps=5)),open(d+'/app/farplay.json','w'))
def call(p,body=None):return json.load(U.urlopen(U.Request('http://localhost:8787/api/'+p,headers={'Cookie':'farplay=tok'},data=None if body is None else json.dumps(body).encode())))
def ver():
  try:return U.urlopen('http://localhost:8787/api/version',timeout=2).read().decode()
  except Exception:return None
def settle(f,t=40):
  e=time.time()+t
  while time.time()<e:
    try:
      if f():return True
    except Exception:pass
    time.sleep(.2)
  return False
ck=lambda n,ok,x='':print('PASS' if ok else 'FAIL',n,x)
offer('0.3.2',d+'/good','00'*32)
subprocess.Popen([d+'/app/farplay.exe','-loopback','-no-browser'],stdout=open(d+'/log','w'),stderr=subprocess.STDOUT)
try:
  settle(lambda:call('state')['update'].get('available')=='0.3.2')
  call('update',{});settle(lambda:not call('state')['update']['busy']);ck('damaged download refused',ver()=='0.3.1',call('state')['update']['status'])
  offer('0.3.2',d+'/good');call('check',{})
  with sync_playwright() as pw:
    b=pw.chromium.launch(executable_path='/usr/bin/google-chrome',args=['--no-sandbox','--disable-features=WebRtcHideLocalIpsWithMdns']);cx=b.new_context(viewport=dict(width=768,height=432),bypass_csp=True);pg=cx.new_page()
    pg.goto('http://localhost:8787/');pg.fill('#code','abc123');pg.click('button[type=submit]');pg.wait_for_selector('text=Update to 0.3.2');pg.screenshot(path=d+'/ready.png')
    t=time.time();pg.click('text=Update to 0.3.2');time.sleep(.9);pg.screenshot(path=d+'/busy.png')
    ck('updated from the Thor page',settle(lambda:ver()=='0.3.2'),'%.1fs'%(time.time()-t));pg.wait_for_selector('text=Ready when',timeout=15000);time.sleep(1);ck('Thor page reloaded, still logged in',pg.locator('text=Updating').count()==0)
    pg.click('button:text-is("Play")');pg.wait_for_function("document.querySelector('#note')?.hidden",timeout=20000)
    offer('0.3.3',d+'/bad');call('check',{})
    try:call('update',{});ck('blocked while playing',False)
    except U.HTTPError as e:ck('blocked while playing',e.code==400,e.read().decode().strip())
    st=cx.new_page();st.set_viewport_size(dict(width=900,height=700));st.goto('http://localhost:8787/setup');st.wait_for_selector('text=Update to 0.3.3');st.screenshot(path=d+'/setup.png');b.close()
  settle(lambda:call('update',{}) is not None,20)
  time.sleep(4);ck('broken release rolled back',settle(lambda:ver()=='0.3.2'),call('state')['update']['status'])
  offer('0.3.4',d+'/good');build('0.3.4',d+'/auto');offer('0.3.4',d+'/auto');call('settings',{'autoUpdate':True});call('check',{})
  time.sleep(8);ck('automatic mode stays put after a failure',ver()=='0.3.2')
  call('update',{});ck('manual update still works',settle(lambda:ver()=='0.3.4'));build('0.3.5',d+'/a5');offer('0.3.5',d+'/a5');settle(lambda:call('check',{}) is not None);ck('automatic update when idle',settle(lambda:ver()=='0.3.5'))
  ck('settings kept',call('state')['settings']['autoUpdate']);time.sleep(32);ck('only one copy left',sorted(os.listdir(d+'/app'))==['farplay.exe','farplay.json'],os.listdir(d+'/app'))
finally:
  subprocess.run(['pkill','-f',d+'/app/farplay.exe']);print(open(d+'/log').read()[-2500:])
