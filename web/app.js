import {Input, ACTIONS, LABEL, defaultProfile, bindName, pressed, translate} from '/input.js';

const app = document.getElementById('app');
const role = location.pathname === '/deck' ? 'deck' : location.pathname === '/setup' ? 'setup' : 'play';
// True when opened from the Home screen icon rather than a browser tab.
const installed = ['fullscreen', 'standalone'].some(m => matchMedia(`(display-mode: ${m})`).matches);
const session = {get: k => { try { return sessionStorage[k]; } catch { } }, set: (k, v) => { try { sessionStorage[k] = v; } catch { } }};
const PRESETS = [['Best',1080,20],['Good',1080,10],['Mobile',720,5],['Weak',540,2]];
const sleep = ms => new Promise(r => setTimeout(r, ms));

function el(tag, props = {}, ...kids) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(props)) {
    if (k.startsWith('on')) e.addEventListener(k.slice(2), v);
    else if (k === 'class') e.className = v;
    else if (k in e && k !== 'list') e[k] = v;
    else e.setAttribute(k, v);
  }
  e.append(...kids.filter(k => k != null));
  return e;
}
let toastTimer;
function toast(msg) {
  const t = document.getElementById('toast');
  t.textContent = msg; t.hidden = false;
  clearTimeout(toastTimer); toastTimer = setTimeout(() => t.hidden = true, 3500);
}
async function api(path, body) {
  const r = await fetch('/api/' + path, body === undefined ? {} : {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(body)});
  const j = await r.json().catch(() => ({}));
  if (!r.ok) throw Object.assign(new Error(j?.error || 'The PC sent an unexpected reply'), {status: r.status});
  return j;
}
const say = e => toast(e instanceof TypeError && /fetch/i.test(e.message) ? "Can't reach the PC" : e.message);

// ---- profiles ----
let profiles, rev = -1;
async function loadProfiles() {
  const p = await api('profiles');
  profiles = p?.list?.length ? p : {active: 0, list: [defaultProfile('Standard')]};
  profiles.active = Math.min(profiles.active | 0, profiles.list.length - 1);
  input.profile = profiles.list[profiles.active];
}
const saveProfiles = () => { input.profile = profiles.list[profiles.active]; api('profiles', profiles).catch(say); };
const checkRev = r => { if (rev >= 0 && r !== rev) loadProfiles().catch(() => {}); rev = r; };
const input = new Input();

// ---- updates ----
// The PC serves this page, so a new PC version means a new page: reload as soon as it changes.
let pageVersion;
const checkVersion = v => { if (pageVersion && v !== pageVersion) location.reload(); pageVersion = v; };
function updateBox(u) {
  if (!u?.enabled || (!u.available && !u.status)) return null;
  return el('div', {class: 'row'}, u.status ? el('span', {class: u.busy ? '' : 'bad'}, u.status) : null,
    u.available && !u.busy ? el('button', {onclick: async e => {
      e.target.disabled = true;
      try { await api('update', {}); waitForUpdate(); } catch (x) { say(x); e.target.disabled = false; }
    }}, `Update to ${u.available}`) : null);
}
function waitForUpdate() {
  const text = el('p', {class: 'dim'}, 'Downloading…');
  const box = el('div', {id: 'ask'}, el('strong', {}, 'Updating Farplay'), text);
  document.body.append(box);
  const t = setInterval(async () => {
    try {
      const s = await api('state');
      checkVersion(s.version);
      if (s.update.status) text.textContent = s.update.status;
      if (!s.update.busy) { clearInterval(t); setTimeout(() => location.reload(), 4000); }
    } catch (e) { text.textContent = 'Restarting. This takes a few seconds…'; }
  }, 700);
}

// ---- connection ----
class Link {
  constructor(role, {video, audio, onstate}) { Object.assign(this, {role, video, audio, onstate}); this.alive = true; this.loop(); }
  async loop() {
    while (this.alive) {
      try { await this.once(); } catch (e) { if (e.status === 401) { location.reload(); return; } this.onstate('retry', e instanceof TypeError ? "Can't reach the PC. Is Farplay running?" : e.message); }
      input.channel = null;
      this.pc?.close();
      if (this.alive) await sleep(1200);
    }
  }
  async once() {
    this.onstate('connecting');
    checkVersion((await api('state')).version);
    const pc = this.pc = new RTCPeerConnection({bundlePolicy: 'max-bundle'});
    const ch = pc.createDataChannel('pad', {negotiated: true, id: 0, ordered: false, maxRetransmits: 0, priority: 'high'});
    ch.onopen = () => input.channel = ch;
    if (this.role === 'play') {
      pc.addTransceiver('video', {direction: 'recvonly'});
      pc.addTransceiver('audio', {direction: 'recvonly'});
      pc.ontrack = e => {
        e.receiver.playoutDelayHint = 0;
        if ('jitterBufferTarget' in e.receiver) e.receiver.jitterBufferTarget = e.track.kind === 'audio' ? 20 : 0;
        const m = e.track.kind === 'video' ? this.video : this.audio;
        m.srcObject = new MediaStream([e.track]);
        m.play().catch(() => {});
      };
    }
    await pc.setLocalDescription(await pc.createOffer());
    const {sdp} = await api('offer', {sdp: pc.localDescription.sdp, role: this.role});
    await pc.setRemoteDescription({type: 'answer', sdp});
    const t0 = performance.now(); let down = 0, was = false;
    while (this.alive) {
      const s = pc.connectionState;
      if (s === 'connected') { down = 0; if (!was) { was = true; this.onstate('connected'); } }
      else if (s === 'failed' || s === 'closed') break;
      else if (s === 'disconnected' && (down ||= performance.now()) && performance.now() - down > 2500) break;
      else if (!was && performance.now() - t0 > 9000) throw new Error("The PC answered, but video can't get through. Check that Windows Firewall allows Farplay, and that Tailscale is on.");
      await sleep(150);
    }
    if (this.alive) this.onstate('retry', 'Connection lost');
  }
  close() { this.alive = false; input.channel = null; this.pc?.close(); }
  async stats() {
    const o = {}, p = this.prev || {}, n = {};
    (await this.pc.getStats()).forEach(r => {
      if (r.type === 'candidate-pair' && r.nominated && r.currentRoundTripTime != null) o.rtt = r.currentRoundTripTime * 1000;
      if (r.type === 'inbound-rtp' && r.kind === 'video') {
        Object.assign(n, {jb: r.jitterBufferDelay, je: r.jitterBufferEmittedCount, dt: r.totalDecodeTime, dn: r.framesDecoded, b: r.bytesReceived, l: r.packetsLost, r: r.packetsReceived, t: r.timestamp});
        o.w = r.frameWidth; o.h = r.frameHeight; o.freezes = r.freezeCount; o.decoder = r.decoderImplementation;
      }
    });
    const s = (n.t - p.t) / 1000;
    if (s > 0) {
      o.fps = (n.dn - p.dn) / s; o.mbps = (n.b - p.b) * 8 / 1e6 / s;
      o.buffer = (n.jb - p.jb) * 1000 / Math.max(1, n.je - p.je); o.decode = (n.dt - p.dt) * 1000 / Math.max(1, n.dn - p.dn);
      o.loss = Math.max(0, (n.l - p.l) * 100 / Math.max(1, n.l - p.l + n.r - p.r));
    }
    this.prev = n;
    for (const k in o) if (typeof o[k] === 'number') o[k] = Math.round(o[k] * 10) / 10;
    return o;
  }
}
const describe = s => s?.fps == null ? 'Measuring…' : `${Math.round(s.fps)} fps  ping ${Math.round(s.rtt ?? 0)} ms  buffer ${Math.round(s.buffer)} ms  decode ${Math.round(s.decode)} ms  ${s.mbps.toFixed(1)} Mbps  loss ${s.loss.toFixed(1)}%`;

// ---- screens ----
function loginScreen(msg) {
  const code = el('input', {type: 'text', autocomplete: 'off', autocapitalize: 'off', spellcheck: false, id: 'code'});
  const err = el('p', {class: 'bad', role: 'alert'}, msg || '');
  const go = el('button', {class: 'main', type: 'submit'}, 'Log in');
  app.replaceChildren(el('div', {class: 'center'}, el('form', {class: 'login', onsubmit: async e => {
    e.preventDefault(); go.disabled = true; err.textContent = '';
    try { await api('login', {code: code.value}); start(); } catch (x) { err.textContent = x instanceof TypeError ? "Can't reach the PC" : x.message; go.disabled = false; }
  }}, el('h1', {}, 'Log in to your Switch'), el('label', {}, el('span', {class: 'dim'}, 'Login code from the Farplay window on your PC'), code), go, err)));
}

let showMeter = true;
try { showMeter = localStorage.meter !== '0'; } catch {}

function playScreen() {
  const video = el('video', {autoplay: true, playsInline: true, muted: true, disablePictureInPicture: true});
  const audio = el('audio', {autoplay: true});
  const meter = el('div', {id: 'meter', hidden: true});
  const note = el('div', {id: 'note'});
  const stage = el('div', {id: 'stage'}, video, audio, meter, note);
  app.replaceChildren(stage);
  let link, sheet, lock, state = {};
  const begin = async () => {
    session.set('stopped', '');
    document.documentElement.requestFullscreen?.({navigationUI: 'hide'}).then(() => screen.orientation?.lock?.('landscape')).catch(() => {});
    navigator.wakeLock?.request('screen').then(l => lock = l).catch(() => {});
    audio.play().catch(() => {});
    addEventListener('pointerdown', () => { if (audio.paused) audio.play().catch(() => {}); });
    link = new Link('play', {video, audio, onstate(s, why) {
      if (s === 'connected') note.replaceChildren(el('p', {class: 'dim'}, 'Connected. Waiting for the first picture…'));
      else { note.hidden = false; note.replaceChildren(el('h2', {}, s === 'retry' ? 'Reconnecting' : 'Connecting'), el('p', {class: 'dim'}, why || '')); }
    }});
  };
  const shown = () => { note.hidden = true; video.requestVideoFrameCallback?.(shown); };
  video.requestVideoFrameCallback?.(shown);
  setInterval(async () => {
    if (link?.pc?.connectionState !== 'connected') { meter.hidden = true; return; }
    const s = window.farplayStats = await link.stats();
    meter.hidden = !showMeter || !note.hidden; meter.textContent = describe(s);
    if (!note.hidden) { state = await api('state').catch(() => state); if (!note.hidden) note.replaceChildren(el('h2', {}, 'Waiting for the picture'), el('p', {class: 'dim'}, state.video || '')); }
    api('stats', s).then(r => checkRev(r.rev)).catch(() => {});
  }, 1500);
  document.addEventListener('visibilitychange', () => { if (!document.hidden && link && lock?.released) navigator.wakeLock.request('screen').then(l => lock = l).catch(() => {}); });
  const closeSheet = () => { sheet?.remove(); sheet = null; input.paused = false; };
  const openSheet = async () => {
    input.paused = true;
    sheet = el('div', {id: 'sheet'}, el('button', {class: 'main', onclick: closeSheet}, 'Back to game'));
    stage.append(sheet);
    const q = el('div', {class: 'stack'}), pr = el('div', {class: 'stack'});
    sheet.append(el('h2', {}, 'Picture'), q, el('h2', {}, 'Controls'), pr,
      el('button', {'aria-pressed': showMeter, onclick: e => { showMeter = !showMeter; e.target.setAttribute('aria-pressed', showMeter); try { localStorage.meter = showMeter ? '1' : '0'; } catch {} }}, 'Show lag meter'),
      el('button', {onclick: () => { session.set('stopped', '1'); link?.close(); document.exitFullscreen?.().catch(() => {}); location.reload(); }}, 'Disconnect'));
    pr.append(profilePicker(), el('button', {onclick: () => remapScreen(() => { overlay.remove(); closeSheet(); })}, 'Remap buttons'));
    try { q.append(presetPicker((await api('state')).settings)); } catch (e) { say(e); }
  };
  let overlay = {remove() {}};
  const remapScreen = done => { overlay = el('div', {id: 'stage'}); overlay.style.overflow = 'auto'; overlay.style.background = 'var(--bg)'; stage.append(overlay); overlay.append(remap(done)); };
  video.addEventListener('click', () => sheet ? closeSheet() : openSheet());
  const news = el('div');
  api('state').then(s => { checkVersion(s.version); const b = updateBox(s.update); if (b) news.replaceChildren(b); else if (installed && !link && !session.get('stopped')) begin(); }).catch(() => {});
  note.replaceChildren(...[el('h1', {}, 'Ready when you are'),
    el('button', {class: 'main', onclick: begin}, 'Play'),
    el('p', {class: 'dim'}, 'Tap the picture any time to open the menu.'),
    el('button', {onclick: () => remapScreen(() => overlay.remove())}, 'Remap buttons'), news,
    navigator.getGamepads ? null : el('p', {class: 'bad'}, "This browser is blocking the controller because the address isn't https. See “Away from home” in the README.")].filter(Boolean));
}

function presetPicker(s) {
  const box = el('div', {class: 'seg'});
  for (const [name, height, mbps] of PRESETS) box.append(el('button', {title: `${height}p, ${mbps} Mbps`, 'aria-pressed': s.height === height && s.mbps === mbps, onclick: async e => {
    try { await api('settings', {height, mbps}); [...box.children].forEach(b => b.setAttribute('aria-pressed', b === e.target)); toast(`${height}p at ${mbps} Mbps`); } catch (x) { say(x); }
  }}, name));
  return box;
}
const profilePicker = () => el('select', {'aria-label': 'Button profile', onchange: e => { profiles.active = +e.target.value; saveProfiles(); }},
  ...profiles.list.map((p, i) => el('option', {value: i, selected: i === profiles.active}, p.name)));

function deckScreen() {
  const facts = el('div', {class: 'facts dim'}, 'Connecting…'), picker = el('div');
  const key = id => {
    const b = el('button', {}, LABEL[id]);
    const set = on => { input.hold(id, on); b.classList.toggle('held', on); };
    b.addEventListener('pointerdown', e => { b.setPointerCapture(e.pointerId); set(true); navigator.vibrate?.(12); });
    for (const n of ['pointerup', 'pointercancel', 'lostpointercapture']) b.addEventListener(n, () => set(false));
    b.addEventListener('contextmenu', e => e.preventDefault());
    return b;
  };
  app.replaceChildren(el('div', {class: 'deck'}, el('div', {class: 'keys'}, ...['home', 'capture', 'minus', 'plus'].map(key)), picker, facts));
  let up = '';
  new Link('deck', {onstate(s, why) { up = s === 'connected' ? '' : why || 'Connecting…'; if (up) facts.textContent = up; }});
  let sig = '';
  const poll = async () => {
    try {
      const s = await api('state');
      checkRev(s.rev); checkVersion(s.version);
      const k = s.settings.height + 'x' + s.settings.mbps;
      if (k !== sig) { sig = k; picker.replaceChildren(presetPicker(s.settings)); }
      if (!up) facts.textContent = !s.padOk || !s.padUsb ? s.pad : s.player ? describe(s.player) : 'Ready. Press Play on the top screen.';
    } catch (e) { facts.textContent = "Can't reach the PC"; }
  };
  poll(); setInterval(poll, 2000);
}

const LEFT = ['zl','l','minus', null,'up',null, 'left','ls','right', null,'down','capture'];
const RIGHT = ['plus','r','zr', null,'x',null, 'y','rs','a', 'home','b',null];
function remap(done) {
  const root = el('div', {class: 'page'});
  const wasPaused = input.paused; input.paused = true;
  let stop = false;
  const draw = () => {
    const p = profiles.list[profiles.active], keys = {};
    const key = id => !id ? el('span', {class: 'gap'}) : keys[id] = el('button', {class: 'key', onclick: () => ask(id)}, el('b', {}, id === 'ls' ? 'L stick' : id === 'rs' ? 'R stick' : LABEL[id]), el('small', {}, bindName(p.binds[id])));
    const toggle = (k, text) => el('label', {class: 'check'}, el('input', {type: 'checkbox', checked: p[k], onchange: e => { p[k] = e.target.checked; saveProfiles(); }}), text);
    const deadOut = el('span', {}, p.dead + '%');
    const pick = profilePicker(); pick.addEventListener('change', draw);
    const name = el('input', {type: 'text', value: p.name, maxLength: 30, onchange: e => { p.name = e.target.value.trim() || 'Untitled'; saveProfiles(); draw(); }});
    root.replaceChildren(
      el('div', {class: 'row between'}, el('h1', {}, 'Buttons'), done && el('button', {class: 'main', onclick: () => { stop = true; input.paused = wasPaused; done(); }}, 'Done')),
      el('p', {class: 'dim'}, 'Tap a Switch button, then press what you want on your controller. Hold two together to make a combo.'),
      el('div', {class: 'pad'}, el('div', {class: 'side'}, ...LEFT.map(key)), el('div', {class: 'side'}, ...RIGHT.map(key))),
      el('div', {class: 'two'},
        el('div', {class: 'stack'},
          el('button', {onclick: () => { const b = p.binds; [b.a, b.b] = [b.b, b.a]; [b.x, b.y] = [b.y, b.x]; saveProfiles(); draw(); }}, 'Swap A/B and X/Y'),
          toggle('swapSticks', 'Swap sticks'), toggle('invertL', 'Invert left stick up/down'), toggle('invertR', 'Invert right stick up/down'),
          el('label', {}, el('span', {class: 'row between'}, 'Stick deadzone', deadOut), el('input', {type: 'range', min: 0, max: 30, value: p.dead, oninput: e => { p.dead = +e.target.value; deadOut.textContent = p.dead + '%'; }, onchange: saveProfiles}))),
        el('div', {class: 'stack'},
          el('label', {}, 'Profile', pick), el('label', {}, 'Profile name', name),
          el('div', {class: 'row'},
            el('button', {onclick: () => { const c = structuredClone(p); c.name = 'New profile'; profiles.list.push(c); profiles.active = profiles.list.length - 1; saveProfiles(); draw(); }}, 'Copy to new'),
            el('button', {onclick: () => { profiles.list[profiles.active] = {...defaultProfile(p.name)}; saveProfiles(); draw(); }}, 'Reset'),
            profiles.list.length > 1 && el('button', {onclick: () => { profiles.list.splice(profiles.active, 1); profiles.active = 0; saveProfiles(); draw(); }}, 'Delete') || null))));
    root.keys = keys;
  };
  const ask = id => {
    const p = profiles.list[profiles.active], seen = new Set(), t0 = performance.now();
    let armed = false, over = false;
    const close = () => { over = true; box.remove(); };
    const box = el('div', {id: 'ask'}, el('p', {class: 'dim'}, 'Press the button or combo for'), el('strong', {}, LABEL[id]), el('p', {class: 'dim'}, 'then let go'),
      el('div', {class: 'row'}, el('button', {onclick: () => { p.binds[id] = []; saveProfiles(); close(); draw(); }}, 'Leave unset'), el('button', {onclick: close}, 'Cancel')));
    root.append(box);
    const step = () => {
      if (over) return;
      const now = new Set(input.live().flatMap(g => [...pressed(g)]));
      if (!armed) armed = !now.size;
      else if (now.size) now.forEach(s => seen.add(s));
      else if (seen.size) {
        const combo = [...seen].slice(0, 3);
        if (combo.length === 1) for (const k in p.binds) p.binds[k] = p.binds[k].filter(c => c.length > 1 || c[0] !== combo[0]);
        p.binds[id] = [combo]; saveProfiles(); close(); draw(); return;
      }
      requestAnimationFrame(step);
    };
    step();
  };
  const show = () => {
    if (stop) return;
    let bits = 0;
    for (const g of input.live()) bits |= translate(g, profiles.list[profiles.active]).bits;
    for (const [id,, bit] of ACTIONS) root.keys[id]?.classList.toggle('live', !!(bits >> bit & 1));
    requestAnimationFrame(show);
  };
  draw(); show();
  return root;
}

function setupScreen() {
  const status = el('div', {class: 'status'}), form = el('div', {class: 'two'}, el('p', {class: 'dim'}, 'Looking for devices…'));
  const upd = el('div', {class: 'stack'}), auto = el('input', {type: 'checkbox', onchange: async e => { try { await api('settings', {autoUpdate: e.target.checked}); toast('Saved'); } catch (x) { say(x); } }});
  const ver = el('span', {class: 'dim'}), news = el('div');
  let updSig = '';
  const showUpdate = s => {
    ver.textContent = 'Version ' + s.version; auto.checked = s.settings.autoUpdate;
    const k = JSON.stringify(s.update); if (k === updSig) return; updSig = k;
    upd.hidden = !s.update.enabled; news.replaceChildren(updateBox(s.update) || '');
  };
  upd.append(el('div', {class: 'row'}, ver, el('button', {onclick: async () => { try { const u = await api('check', {}); toast(u.available ? `${u.available} is available` : "You're up to date"); } catch (x) { say(x); } }}, 'Check for updates')), news,
    el('label', {class: 'check'}, auto, 'Install updates automatically when nobody is playing'));
  app.replaceChildren(el('div', {class: 'page'}, el('h1', {}, 'PC setup'), status, upd, form, el('button', {onclick: load}, 'Check devices again')), remap());
  const line = (k, v, cls) => el('div', {}, el('span', {class: 'dim'}, k), el('span', {class: cls || ''}, v));
  async function load() {
    try {
      const [s, d] = await Promise.all([api('state'), api('devices')]);
      const pick = (key, label, opts) => {
        const cur = s.settings[key]; if (!opts.some(o => o[0] === cur)) opts.push([cur, cur + ' (not connected)']);
        return el('label', {}, label, el('select', {onchange: async e => { try { await api('settings', {[key]: e.target.value}); toast('Saved'); } catch (x) { say(x); } }}, ...opts.map(([v, t]) => el('option', {value: v, selected: v === cur}, t))));
      };
      const same = a => a.map(x => [x, x]);
      form.replaceChildren(
        pick('video', 'Capture card', [['auto', 'Find automatically'], ...same(d.devices.video), ['test', 'Test pattern (no capture card)']]),
        pick('audio', 'Sound', [['auto', 'Find automatically'], ...same(d.devices.audio), ['none', 'No sound']]),
        pick('serial', 'ESP32 port', [['auto', 'Find automatically'], ...same(d.serial), ['none', 'Not connected']]),
        pick('encoder', 'Video encoder', [['auto', 'Fastest available'], ['h264_nvenc', 'NVIDIA'], ['h264_amf', 'AMD'], ['h264_qsv', 'Intel'], ['libx264', 'Processor only']]));
    } catch (e) { say(e); }
  }
  const poll = async () => {
    try {
      const s = await api('state');
      checkRev(s.rev); checkVersion(s.version); showUpdate(s);
      status.replaceChildren(...[
        line('Controller', s.pad, s.padOk && s.padUsb ? 'good' : ''),
        line('Video', s.ffmpeg ? s.video : 'FFmpeg is missing. Run: winget install Gyan.FFmpeg', s.ffmpeg ? (s.video === 'Streaming' ? 'good' : '') : 'bad'),
        s.mode && line('Capturing', `${s.mode}, ${s.encoder}, ${s.fps} fps, ${(s.kbps / 1000).toFixed(1)} Mbps`),
        s.warning && line('Heads up', s.warning, 'bad'), s.player && line('Thor', describe(s.player))].filter(Boolean));
    } catch { status.replaceChildren(line('Farplay', 'Not running', 'bad')); }
  };
  load(); poll(); setInterval(poll, 2000);
}

async function start() {
  const code = new URLSearchParams(location.hash.slice(1)).get('code');
  if (code) { history.replaceState(null, '', location.pathname); await api('login', {code}).catch(() => {}); }
  try { await loadProfiles(); } catch (e) { loginScreen(e.status === 401 ? '' : "Can't reach the PC"); return; }
  ({play: playScreen, deck: deckScreen, setup: setupScreen})[role]();
}
start();
