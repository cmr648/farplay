import subprocess,json,time,os,shutil,urllib.request as U
d='/tmp/fp2';shutil.rmtree(d,ignore_errors=True);os.makedirs(d)
sim=subprocess.Popen(['./sim_pa',d+'/p.log','1100'],stdout=subprocess.PIPE,text=True);pty=sim.stdout.readline().strip()
json.dump(dict(code='abc123',tokens=['tok'],settings=dict(video='test',audio='none',serial=pty,encoder='libx264',height=720,mbps=5)),open(d+'/c.json','w'))
h=subprocess.Popen(['/tmp/farplay','-config',d+'/c.json','-loopback','-no-browser'],stdout=open(d+'/h.log','w'),stderr=subprocess.STDOUT)
openp=lambda:any(os.path.realpath(f'/proc/{h.pid}/fd/{f}')==pty for f in os.listdir(f'/proc/{h.pid}/fd'))
def get(p):return json.load(U.urlopen(U.Request('http://localhost:8787/api/'+p,headers={'Cookie':'farplay=tok'})))
try:
  time.sleep(1);print('idle at start, port open:',openp(),'|',get('state')['pad'])
  get('devices');time.sleep(1.5);print('setup page check, port open:',openp(),'|',get('state')['pad'])
  time.sleep(61);print('a minute later, port open:',openp(),'|',get('state')['pad'])
finally:h.terminate();sim.kill()
