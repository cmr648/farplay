import subprocess,json,time,os,shutil,sys
from playwright.sync_api import sync_playwright
d='/tmp/inst';shutil.rmtree(d,ignore_errors=True);os.makedirs(d)
json.dump(dict(code='abc123',tokens=['tok'],settings=dict(video='test',audio='auto',serial='none',encoder='libx264',height=720,mbps=5)),open(d+'/c.json','w'))
h=subprocess.Popen(['/tmp/farplay','-config',d+'/c.json','-loopback','-no-browser'],stdout=open(d+'/log','w'),stderr=subprocess.STDOUT);time.sleep(1)
try:
  with sync_playwright() as p:
    b=p.chromium.launch_persistent_context(d+'/prof',headless=True,executable_path='/usr/bin/google-chrome',args=['--no-sandbox','--disable-features=WebRtcHideLocalIpsWithMdns'],viewport=dict(width=768,height=432),bypass_csp=True)
    b.add_cookies([dict(name='farplay',value='tok',url='http://localhost:8787')])
    for path in ['/','/deck']:
      pg=b.new_page();pg.goto('http://localhost:8787'+path);time.sleep(1.5);c=b.new_cdp_session(pg)
      m=c.send('Page.getAppManifest');print(path,m['url'],json.loads(m['data'] or '{}').get('name'),'manifest errors',m['errors'],'install errors',c.send('Page.getInstallabilityErrors')['installabilityErrors']);pg.close()
    if len(sys.argv)>1:
      pg=b.new_page();pg.add_init_script("const mm=window.matchMedia.bind(window);window.matchMedia=q=>q.includes('display-mode')?{matches:true}:mm(q)")
      pg.goto('http://localhost:8787/');t=time.time();pg.wait_for_function("document.querySelector('#note')?.hidden",timeout=15000);print('PASS auto start, picture after %.1fs'%(time.time()-t))
      pg.click('video');time.sleep(.5);print('sound on after first touch:',pg.evaluate("!document.querySelector('audio').paused"));pg.click('text=Disconnect');pg.wait_for_selector('text=Ready when');time.sleep(1.5);print('PASS' if pg.locator('#note').is_visible() else 'FAIL','stays disconnected')
      pg.click('button:text-is("Play")');pg.wait_for_function("document.querySelector('#note')?.hidden",timeout=15000);print('PASS play again')
      q=b.new_page();q.goto('http://localhost:8787/');time.sleep(2);print('PASS' if q.locator('text=Ready when').count() else 'FAIL','plain browser tab still waits for Play')
    b.close()
finally:h.terminate()
