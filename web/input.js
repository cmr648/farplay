// Gamepad -> Switch controller state, with remapping, chords and per-stick tuning.
export const ACTIONS = [
  ['y','Y',0],['b','B',1],['a','A',2],['x','X',3],['l','L',4],['r','R',5],['zl','ZL',6],['zr','ZR',7],
  ['minus','−',8],['plus','+',9],['ls','Left stick press',10],['rs','Right stick press',11],['home','Home',12],['capture','Capture',13],
  ['up','Up',16],['right','Right',17],['down','Down',18],['left','Left',19],
];
const BIT = Object.fromEntries(ACTIONS.map(([id,,bit]) => [id, bit]));
export const LABEL = Object.fromEntries(ACTIONS.map(([id,l]) => [id, l]));

export const defaultProfile = name => ({
  name, dead: 10, invertL: false, invertR: false, swapSticks: false,
  // Positions follow the standard layout: 0 bottom, 1 right, 2 left, 3 top.
  binds: {b:[['b0']],a:[['b1']],y:[['b2']],x:[['b3']],l:[['b4']],r:[['b5']],zl:[['b6']],zr:[['b7']],minus:[['b8']],plus:[['b9']],
    ls:[['b10']],rs:[['b11']],up:[['b12']],down:[['b13']],left:[['b14']],right:[['b15']],home:[['b16'],['b8','b9']],capture:[['b17']]},
});

const NAMES = {b0:'Bottom',b1:'Right face',b2:'Left face',b3:'Top',b4:'L1',b5:'R1',b6:'L2',b7:'R2',b8:'Select',b9:'Start',b10:'L3',b11:'R3',
  b12:'D-pad ↑',b13:'D-pad ↓',b14:'D-pad ←',b15:'D-pad →',b16:'Home key'};
export const sourceName = s => NAMES[s] || (s[0] === 'b' ? 'Button ' + s.slice(1) : 'Axis ' + s.slice(1));
export const bindName = b => (b || []).map(c => c.map(sourceName).join(' + ')).join(' or ') || 'Not set';

export function pressed(gp) {
  const s = new Set();
  gp.buttons.forEach((b, i) => { if (b.pressed || b.value > .35) s.add('b' + i); });
  for (let i = 4; i < gp.axes.length; i++) if (gp.axes[i] > .6) s.add('a' + i + '+');
  return s;
}

const byte = v => Math.max(0, Math.min(255, Math.round(128 + v * 127)));

export function translate(gp, prof) {
  const on = pressed(gp);
  let bits = 0;
  const used = new Set();
  const all = [];
  for (const [id, alts] of Object.entries(prof.binds)) for (const c of alts) if (c.length && c.every(s => on.has(s))) all.push([id, c]);
  for (const [id, c] of all) if (c.length > 1) { bits |= 1 << BIT[id]; c.forEach(s => used.add(s)); }
  for (const [id, c] of all) if (c.length === 1 && !used.has(c[0])) bits |= 1 << BIT[id];
  const dead = prof.dead / 100;
  const stick = (x = 0, y = 0, inv) => {
    const m = Math.hypot(x, y);
    if (m <= dead) return [128, 128];
    const k = Math.min(1, (m - dead) / (.97 - dead)) / m;
    return [byte(x * k), byte(y * k * (inv ? -1 : 1))];
  };
  let L = [gp.axes[0], gp.axes[1]], R = [gp.axes[2], gp.axes[3]];
  if (prof.swapSticks) [L, R] = [R, L];
  return {bits, axes: [...stick(...L, prof.invertL), ...stick(...R, prof.invertR)]};
}

export class Input {
  constructor() {
    this.profile = defaultProfile('Standard');
    this.touch = 0; this.paused = false; this.seq = 1; this.channel = null; this.last = ''; this.lastAt = 0; this.ignore = new Map();
    const tick = () => this.tick();
    setInterval(tick, 4);
    const frame = () => { tick(); requestAnimationFrame(frame); };
    requestAnimationFrame(frame);
    // Android sends buttons to whichever screen was touched last and can leave the other with stale
    // "held" buttons. Forget the old state until the pad actually reports something new.
    addEventListener('blur', () => { for (const g of this.pads()) this.ignore.set(g.index, g.timestamp); });
  }
  pads() { return [...(navigator.getGamepads?.() || [])].filter(g => g && g.connected); }
  live() {
    return this.pads().filter(g => {
      if (this.ignore.has(g.index)) { if (g.timestamp === this.ignore.get(g.index)) return false; this.ignore.delete(g.index); }
      return true;
    });
  }
  hold(id, on) { const b = 1 << BIT[id]; this.touch = on ? this.touch | b : this.touch & ~b; this.tick(); }
  state() {
    let bits = 0, axes = [128,128,128,128];
    if (!this.paused && !document.hidden) {
      bits = this.touch;
      for (const g of this.live()) {
        const t = translate(g, this.profile);
        bits |= t.bits;
        for (const i of [0, 2]) if (Math.hypot(t.axes[i]-128, t.axes[i+1]-128) > Math.hypot(axes[i]-128, axes[i+1]-128)) { axes[i] = t.axes[i]; axes[i+1] = t.axes[i+1]; }
      }
    }
    return {bits, axes};
  }
  tick() {
    const ch = this.channel;
    if (!ch || ch.readyState !== 'open') return;
    const {bits, axes} = this.state(), key = bits + ',' + axes, now = performance.now();
    if (key === this.last && now - this.lastAt < 15) return;
    if (ch.bufferedAmount > 2000) return; // never queue old input
    this.last = key; this.lastAt = now;
    const v = new DataView(new ArrayBuffer(13));
    v.setUint8(0, 0x49); v.setUint32(1, this.seq++, true); v.setUint16(5, bits & 0x3fff, true); v.setUint8(7, bits >> 16 & 15);
    axes.forEach((a, i) => v.setUint8(8 + i, a));
    ch.send(v.buffer);
  }
}
