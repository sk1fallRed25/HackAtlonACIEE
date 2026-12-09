'use strict';
// Touchscreen dashboard. Golden rule: the UI never assumes a physical
// change. Buttons only send a request; what is displayed always comes from
// the state the Arduino reports back through the hub.

const $ = (id) => document.getElementById(id);
let S = null;          // latest state from the hub
let events = [];       // newest first
let logFilter = '';

// ------------------------------------------------------------------ API
async function api(path, body) {
  const r = await fetch(path, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', 'X-Smarthome': '1' },
    body: JSON.stringify(body || {}),
  });
  const j = await r.json().catch(() => ({}));
  if (!r.ok) throw new Error(j.error || r.statusText);
  return j;
}
async function run(fn, okMsg) {
  try { await fn(); if (okMsg) toast(okMsg); } catch (e) { toast(e.message, true); }
}

let toastTimer;
function toast(msg, err) {
  const t = $('toast');
  t.textContent = msg;
  t.className = 'toast' + (err ? ' err' : '');
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => t.classList.add('hidden'), 3500);
}

// ------------------------------------------------------------------ helpers
const fmtTime = (iso) => new Date(iso).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit' });
function el(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}
const setText = (id, v) => { const e = $(id); if (e.textContent !== v) e.textContent = v; };

// ------------------------------------------------------------------ tabs
document.querySelectorAll('.rail button').forEach((b) => b.addEventListener('click', () => showTab(b.dataset.tab)));
function showTab(name) {
  document.querySelectorAll('.rail button').forEach((b) => b.classList.toggle('active', b.dataset.tab === name));
  document.querySelectorAll('.tab').forEach((t) => t.classList.toggle('active', t.id === 'tab-' + name));
  // Only stream video while the camera tab is open (saves CPU on the Pi).
  if (name === 'camera') $('cam-img').src = '/api/camera.mjpg?t=' + Date.now();
  else $('cam-img').removeAttribute('src');
}

// ------------------------------------------------------------------ PIN pad + keyboard
function askPIN(title) {
  return new Promise((resolve) => {
    let pin = '';
    $('pin-title').textContent = title || 'Enter PIN';
    const dots = $('pin-dots');
    const draw = () => { dots.replaceChildren(...Array.from({ length: Math.max(4, pin.length) }, (_, i) => el('i', i < pin.length ? 'f' : ''))); };
    const pad = $('keypad');
    pad.replaceChildren();
    const close = (v) => { $('pin').classList.add('hidden'); resolve(v); };
    ['1', '2', '3', '4', '5', '6', '7', '8', '9', '✕', '0', '⌫'].forEach((k) => {
      const b = el('button', '', k);
      b.addEventListener('click', () => {
        if (k === '✕') return close(null);
        if (k === '⌫') pin = pin.slice(0, -1); else if (pin.length < 8) pin += k;
        draw();
        if (pin.length >= 4 && k !== '⌫') { clearTimeout(pad.t); pad.t = setTimeout(() => pin.length >= 4 && close(pin), 700); }
      });
      pad.appendChild(b);
    });
    draw();
    $('pin').classList.remove('hidden');
  });
}

function askText(title) {
  return new Promise((resolve) => {
    let txt = '';
    $('kbd-title').textContent = title;
    const out = $('kbd-input');
    const kb = $('keyboard');
    kb.replaceChildren();
    const close = (v) => { $('kbd').classList.add('hidden'); resolve(v); };
    const keys = 'QWERTYUIOPASDFGHJKL-ZXCVBNM.'.split('');
    keys.forEach((k) => {
      const b = el('button', '', k);
      b.addEventListener('click', () => { if (txt.length < 32) txt += txt.length && txt.slice(-1) !== ' ' ? k.toLowerCase() : k; out.textContent = txt; });
      kb.appendChild(b);
    });
    const special = [['⌫', 'w2', () => { txt = txt.slice(0, -1); }], ['Cancel', 'w2', () => close(null)],
      ['Space', 'w4', () => { txt += ' '; }], ['OK', 'w2', () => close(txt.trim())]];
    special.forEach(([k, cls, fn]) => {
      const b = el('button', cls, k);
      b.addEventListener('click', () => { fn(); out.textContent = txt; });
      kb.appendChild(b);
    });
    out.textContent = '';
    $('kbd').classList.remove('hidden');
  });
}

// ------------------------------------------------------------------ actions
$('btn-unlock').addEventListener('click', () => run(() => api('/api/door/unlock'), 'Unlock sent — waiting for the Arduino'));
$('btn-lock').addEventListener('click', () => run(() => api('/api/door/lock'), 'Lock sent'));
$('btn-mode').addEventListener('click', async () => {
  if (S && S.security.mode === 'AWAY') {
    const pin = await askPIN('PIN to disarm');
    if (pin) run(() => api('/api/security/disarm', { pin }), 'Disarmed');
  } else run(() => api('/api/security/arm'), 'Away mode — leave the house');
});
$('btn-ld-on').addEventListener('click', () => run(() => api('/api/security/lockdown', { on: true }), 'Lockdown requested'));
$('btn-ld-off').addEventListener('click', async () => {
  const pin = await askPIN('PIN to release lockdown');
  if (pin) run(() => api('/api/security/lockdown', { on: false, pin }), 'Release requested');
});
$('btn-ack').addEventListener('click', () => run(() => api('/api/security/ack')));
for (const kind of ['replay', 'spoof']) {
  $('btn-test-' + kind).addEventListener('click', () => run(async () => {
    const r = await api('/api/security/test', { kind });
    $('test-result').textContent = kind + ' → ' + r.verdict;
  }));
}
document.querySelectorAll('[data-sim]').forEach((b) => b.addEventListener('click', () => {
  const s = b.dataset.sim;
  if (s === 'motion') run(() => api('/api/sim/motion'), 'PIR motion injected');
  else run(() => api('/api/sim/gas', { on: s === 'gas-on' }));
}));
$('btn-add-user').addEventListener('click', async () => {
  const name = await askText('Name of the new user');
  if (!name) return;
  const pin = await askPIN('Admin PIN');
  if (pin) run(() => api('/api/users/enroll', { name, pin }));
});
$('btn-enroll-cancel').addEventListener('click', () => run(() => api('/api/users/enroll/cancel')));
$('log-filters').addEventListener('click', (e) => {
  const f = e.target.dataset && e.target.dataset.f;
  if (f === undefined) return;
  logFilter = f;
  document.querySelectorAll('#log-filters .chip').forEach((c) => c.classList.toggle('active', c.dataset.f === f));
  renderLog();
});

// ------------------------------------------------------------------ render
function render(s) {
  S = s;
  renderHeader(s);
  renderDoor(s);
  renderSensors(s);
  renderMode(s);
  renderSecurity(s);
  renderAppliances(s);
  renderCamera(s);
  renderUsers(s);
  renderBanner(s);
}

function renderHeader(s) {
  const l = s.link;
  const p = $('pill-link');
  if (l.online) { p.textContent = `Arduino online · seq ${l.seq}`; p.className = 'pill ok'; }
  else if (l.connected) { p.textContent = 'Arduino: no valid data'; p.className = 'pill warn'; }
  else { p.textContent = 'Arduino disconnected'; p.className = 'pill bad'; }
  if (s.sim) p.textContent += ' (sim)';
  const sig = $('pill-sig');
  const rejected = l.stats.bad_sig + l.stats.replays;
  sig.textContent = `sig ${l.sig_mode} · ${rejected} rejected`;
  sig.className = 'pill ' + (l.sig_mode === 'none' ? 'warn' : rejected ? 'warn' : 'ok');
  const m = $('pill-mode');
  m.textContent = s.security.mode === 'AWAY' ? (s.security.armed ? 'ARMED' : `ARMING ${s.security.arm_in_s}s`) : 'HOME';
  m.className = 'pill ' + (s.security.mode === 'AWAY' ? 'bad' : 'ok');
}

function renderDoor(s) {
  const d = s.door;
  const card = $('door-card');
  const lockdown = d.lockdown === 1 || d.want_lockdown;
  card.classList.toggle('unlocked', d.known && d.relay === 1);
  card.classList.toggle('lockdown', lockdown && d.relay !== 1);
  card.classList.toggle('pending', !!d.pending);
  if (!d.known) { setText('door-state', 'UNKNOWN'); setText('door-sub', 'no telemetry from the Arduino'); return; }
  setText('door-state', (d.relay === 1 ? 'UNLOCKED' : 'LOCKED') + (lockdown ? ' · LOCKDOWN' : ''));
  let sub = `relay ${d.relay} · last trigger ${d.trigger}`;
  if (d.pending) sub = `${d.pending.cmd} sent (${d.pending.source}${d.pending.user ? ' · ' + d.pending.user : ''}) — waiting for Arduino…`;
  else if (d.last_scan && Date.now() - new Date(d.last_scan.at) < 8000) {
    sub = d.last_scan.granted ? `RFID: ${d.last_scan.name} — access granted` : `RFID ${d.last_scan.tag} — access denied`;
  }
  if (lockdown && d.lockdown !== 1) sub += ' · lockdown not yet confirmed';
  setText('door-sub', sub);
  $('btn-unlock').disabled = lockdown || !s.link.online || d.relay === 1;
  $('btn-lock').disabled = !s.link.online || d.relay === 0 || s.security.gas_emergency;
}

function renderSensors(s) {
  const x = s.sensors;
  if (!x) return;
  setText('s-temp', x.t == null ? '—' : x.t.toFixed(1) + '°C');
  setText('s-temp-sub', 'DHT11' + (x.temp_alarm_above ? ` · alarm ≥ ${x.temp_alarm_above}°C` : ''));
  $('temp-tile').classList.toggle('alarm', x.temp_level === 'alarm');
  setText('s-hum', x.h == null ? '—' : x.h.toFixed(0) + '%');
  // MQ module: ~1017 in clean air, drops below the alarm level with gas.
  const leak = x.gas_level === 'emergency';
  setText('s-gas', leak ? 'GAS!' : 'OK');
  setText('s-gas-sub', `sensor ${x.gas}` + (x.gas_alarm_below ? ` · alarm < ${x.gas_alarm_below}` : ''));
  $('gas-tile').classList.toggle('alarm', leak);
  const pirNow = x.pir === 1;
  const camNow = s.camera.motion;
  const ai = aiView(s);
  const personNow = ai.persons.length > 0;
  setText('s-motion', personNow ? 'PERSON' : pirNow || camNow ? 'MOTION' : 'clear');
  $('motion-tile').classList.toggle('active', pirNow || camNow || personNow);
  setText('s-motion-sub', `PIR ${pirNow ? '●' : '○'} · cam ${!s.camera.enabled ? 'off' : s.camera.ok ? (camNow ? '●' : '○') : 'n/a'}` +
    (ai.looking ? ` · AI ${personNow ? '●' : '○'}` : ''));
}

function renderMode(s) {
  const sec = s.security;
  const card = $('mode-card');
  card.classList.toggle('away', sec.mode === 'AWAY');
  card.classList.toggle('armed', sec.armed);
  setText('mode-state', sec.mode === 'AWAY' ? (sec.armed ? 'ARMED' : 'ARMING') : 'HOME');
  const watch = s.ai && s.ai.ready ? 'PIR + camera AI watching' : 'PIR + camera watching';
  setText('mode-sub', sec.mode === 'AWAY' ? (sec.armed ? watch : `leave now · ${sec.arm_in_s}s`) : 'intruder detection off');
  setText('btn-mode', sec.mode === 'AWAY' ? 'Disarm (PIN)' : 'Arm (Away)');
}

function renderSecurity(s) {
  const d = s.door;
  const ld = d.lockdown === 1;
  setText('ld-state', ld ? 'ENGAGED' : d.want_lockdown ? 'REQUESTED…' : 'off');
  $('ld-state').style.color = ld || d.want_lockdown ? 'var(--bad)' : '';
  const i = s.security.intruder;
  setText('intr-state', i ? 'INTRUDER' : s.security.armed ? 'watching' : 'idle');
  $('intr-state').style.color = i ? 'var(--bad)' : '';
  const rule = s.ai && s.ai.ready ? 'PIR motion or a person on camera (AI), only while AWAY' : 'PIR motion, only while AWAY';
  setText('intr-sub', i ? `${fmtTime(i.at)} · ${i.reason}` : rule);
  const snap = $('intr-snap');
  if (i && i.snapshot) { if (!snap.src.endsWith(i.snapshot)) snap.src = '/api/snapshots/' + i.snapshot; snap.classList.remove('hidden'); }
  else snap.classList.add('hidden');

  const st = s.link.stats;
  const items = [['frames', st.frames], ['bad signature', st.bad_sig, 1], ['replays', st.replays, 1],
    ['malformed', st.malformed], ['seq gaps', st.gaps], ['reboots', st.reboots]];
  const box = $('link-stats');
  if (box.children.length !== items.length) box.replaceChildren(...items.map(() => { const d = el('div', 'stat'); d.append(el('b'), el('span')); return d; }));
  items.forEach(([name, v, bad], k) => {
    const c = box.children[k];
    c.className = 'stat' + (bad && v ? ' bad' : '');
    c.firstChild.textContent = v;
    c.lastChild.textContent = name;
  });
  setText('link-raw', s.link.last_raw || s.link.error || '—');

  $('sim-card').classList.toggle('hidden', !s.sim);
  if (s.sim) {
    const key = JSON.stringify(s.users.map((u) => u.id));
    const box2 = $('sim-tags');
    if (box2.dataset.key !== key) {
      box2.dataset.key = key;
      box2.replaceChildren(el('span', 'sub', 'Scan tag:'));
      // Fixed demo tags (enrol them via Users → Add user), plus a random unknown tag.
      const demo = [['Demo tag A', () => 'A1B2C3D4'], ['Demo tag B', () => 'B5B6B7B8'],
        ['Unknown tag', () => 'DEAD' + Math.floor(Math.random() * 9000 + 1000)]];
      demo.forEach(([label, tag]) => {
        const b = el('button', 'btn', label);
        b.addEventListener('click', () => run(() => api('/api/sim/rfid', { tag: tag() }), label + ' scanned'));
        box2.appendChild(b);
      });
    }
  }
}

// ---- appliances: tiles are built once, then updated in place
const ICONS = {
  light: '<svg viewBox="0 0 24 24"><path d="M9 21h6v-1H9zm3-19a7 7 0 0 0-4 12.7V18h8v-3.3A7 7 0 0 0 12 2z"/></svg>',
  ac: '<svg viewBox="0 0 24 24"><path d="M11 2h2v4l2-2 1.4 1.4L13 8.8V11h2.2l3.4-3.4L20 9l-2 2h4v2h-4l2 2-1.4 1.4-3.4-3.4H13v2.2l3.4 3.4L15 20l-2-2v4h-2v-4l-2 2-1.4-1.4 3.4-3.4V13H8.8l-3.4 3.4L4 15l2-2H2v-2h4L4 9l1.4-1.4L8.8 11H11V8.8L7.6 5.4 9 4l2 2z"/></svg>',
  heater: '<svg viewBox="0 0 24 24"><path d="M7 3c1.5 2 0 3.5 0 5.5S8 11 8 11H6s-1-1-1-2.5S6.5 5 5 3zm6 0c1.5 2 0 3.5 0 5.5S14 11 14 11h-2s-1-1-1-2.5S12.5 5 11 3zm6 0c1.5 2 0 3.5 0 5.5S20 11 20 11h-2s-1-1-1-2.5S18.5 5 17 3zM3 13h18v8H3z"/></svg>',
  fan: '<svg viewBox="0 0 24 24"><path d="M12 11a1 1 0 1 0 0 2 1 1 0 0 0 0-2zm1-9c3 0 4 2 4 4s-2 3.5-3.5 4.5c.3.3.5.6.6 1C16 10 19 9 21 11s1 5-1 6-4-1-5-2.5c-.3.2-.7.4-1.1.5C14 17 15 20 13 21.5S8 22 8 19s2-4 3.5-5c-.3-.3-.5-.6-.6-1C9 14 6 15 4 13s-1-5 1-6 4 1 5 2.5c.3-.2.7-.4 1.1-.5C10 7 9 4 11 2.5c.6-.4 1.3-.5 2-.5z"/></svg>',
};
const built = {};
function renderAppliances(s) {
  setText('power', Math.round(s.power_w) + ' W');
  const grid = $('appliances');
  for (const a of s.appliances) {
    let t = built[a.id];
    if (!t) { t = built[a.id] = buildAppliance(a); grid.appendChild(t.root); }
    t.update(a);
  }
}
function buildAppliance(a) {
  const root = el('div', `card appl ${a.kind}`);
  const top = el('div', 'appl-top');
  const ico = el('div', 'appl-ico');
  ico.innerHTML = ICONS[a.kind];
  const txt = el('div');
  const name = el('div', 'appl-name', a.name);
  const state = el('div', 'appl-state');
  txt.append(name, el('div', 'sub', a.room), state);
  top.append(ico, txt);
  root.appendChild(top);
  const set = (patch) => run(() => api('/api/appliances/' + a.id, patch));
  const ctl = el('div', 'ctl');
  const power = el('button', 'btn', 'Power');
  power.addEventListener('click', () => set({ on: !cur.on }));
  let cur = a;
  let update;
  if (a.kind === 'light') {
    const range = el('input');
    range.type = 'range'; range.min = 0; range.max = 100; range.step = 10;
    range.addEventListener('change', () => set({ level: Number(range.value) }));
    root.appendChild(range);
    ctl.append(power);
    update = (x) => { if (document.activeElement !== range) range.value = x.on ? x.level : 0; root.style.setProperty('--glow', (0.15 + x.level / 200).toFixed(2)); };
  } else if (a.kind === 'fan') {
    const speeds = [1, 2, 3].map((n) => { const b = el('button', 'btn', String(n)); b.addEventListener('click', () => set({ on: true, level: n })); return b; });
    ctl.append(power, ...speeds);
    update = (x) => { speeds.forEach((b, i) => b.classList.toggle('on', x.on && x.level === i + 1)); root.style.setProperty('--speed', x.level); };
  } else {
    const minus = el('button', 'btn', '−');
    const plus = el('button', 'btn', '+');
    const tgt = el('div', 'target');
    minus.addEventListener('click', () => set({ target: cur.target - 0.5 }));
    plus.addEventListener('click', () => set({ target: cur.target + 0.5 }));
    const row = el('div', 'ctl');
    row.append(minus, tgt, plus);
    root.appendChild(row);
    let modeBtn;
    if (a.kind === 'ac') {
      modeBtn = el('button', 'btn');
      const modes = ['cool', 'dry', 'fan'];
      modeBtn.addEventListener('click', () => set({ mode: modes[(modes.indexOf(cur.mode) + 1) % modes.length] }));
      ctl.append(power, modeBtn);
    } else ctl.append(power);
    update = (x) => { tgt.textContent = x.target.toFixed(1) + '°'; if (modeBtn) modeBtn.textContent = 'Mode: ' + x.mode; };
  }
  root.appendChild(ctl);
  return {
    root,
    update(x) {
      cur = x;
      root.classList.toggle('on', x.on);
      root.classList.toggle('active', x.active);
      root.classList.toggle('inhibit', !!x.inhibit);
      power.classList.toggle('on', x.on);
      power.textContent = x.on ? 'ON' : 'OFF';
      let st = x.on ? 'on' : 'off';
      if (x.kind === 'ac' && x.on) st = x.active ? `${x.mode === 'cool' ? 'cooling' : x.mode} · ${Math.round(x.watts)} W` : 'at setpoint · idle';
      if (x.kind === 'heater' && x.on) st = x.active ? `heating · ${Math.round(x.watts)} W` : 'at setpoint · idle';
      if (x.kind === 'light' && x.on) st = `${x.level}% · ${x.watts.toFixed(1)} W`;
      if (x.kind === 'fan' && x.on) st = `speed ${x.level} · ${Math.round(x.watts)} W`;
      if (x.inhibit) st = 'BLOCKED: ' + x.inhibit;
      state.textContent = st;
      update(x);
    },
  };
}

function renderCamera(s) {
  const c = s.camera;
  const st = $('cam-status');
  st.textContent = !c.enabled ? 'camera disabled' : c.ok ? `live · ${c.fps.toFixed(1)} fps${c.motion ? ' · MOTION' : ''}` : 'camera: ' + (c.error || 'offline');
  st.classList.toggle('motion', !!c.motion);
  const pct = Math.min(100, (c.score || 0) * 100 * 4);
  const bar = $('cam-score');
  bar.style.width = pct + '%';
  bar.style.background = c.motion ? 'var(--bad)' : 'var(--ok)';
  setText('cam-score-txt', ((c.score || 0) * 100).toFixed(1) + '% of image changed');
  renderAI(s);
}

// Keep the boxes on the picture when the view changes size.
new ResizeObserver(() => { if (S) renderAI(S); }).observe($('cam-img'));

// What the AI person detection says right now: persons only from a fresh result.
function aiView(s) {
  const a = s.ai || {};
  const fresh = !!a.ok && a.age_ms >= 0 && a.age_ms < 2500;
  return { a, looking: !!a.ready && !!a.active && !!a.ok, persons: fresh ? a.persons || [] : [] };
}

function renderAI(s) {
  const { a, looking, persons } = aiView(s);
  let state, sub;
  if (!a.enabled) [state, sub] = ['off', 'not configured on this hub'];
  else if (!a.ready) [state, sub] = ['off', a.error || 'loading the model…'];
  else if (!a.active) [state, sub] = ['idle', 'runs while armed or while this view is open'];
  else if (!looking) [state, sub] = ['…', a.error || 'waiting for camera frames'];
  else {
    state = persons.length === 0 ? 'nobody' : persons.length === 1 ? '1 person' : `${persons.length} people`;
    sub = `${a.model} · ${a.infer_ms} ms · on the Pi`;
  }
  setText('ai-state', state);
  setText('ai-sub', sub);
  $('ai-state').style.color = persons.some((p) => p.moving) ? 'var(--bad)' : persons.length ? 'var(--warn)' : '';

  // Boxes over the live picture. The <img> letterboxes the picture inside
  // itself (object-fit: contain), so fit the overlay to the picture first.
  const img = $('cam-img');
  const box = $('cam-boxes');
  const nw = img.naturalWidth, nh = img.naturalHeight, cw = img.clientWidth, ch = img.clientHeight;
  if (!img.getAttribute('src') || !nw || !nh || !cw || !ch || !persons.length) {
    if (box.childElementCount) box.replaceChildren();
    box.dataset.key = '';
    return;
  }
  const k = Math.min(cw / nw, ch / nh);
  box.style.left = img.offsetLeft + (cw - nw * k) / 2 + 'px';
  box.style.top = img.offsetTop + (ch - nh * k) / 2 + 'px';
  box.style.width = nw * k + 'px';
  box.style.height = nh * k + 'px';
  const key = JSON.stringify(persons);
  if (box.dataset.key === key) return;
  box.dataset.key = key;
  box.replaceChildren(...persons.map((p) => {
    const b = el('div', 'pbox' + (p.moving ? ' moving' : '') + (p.y < 0.06 ? ' low' : ''));
    b.style.left = p.x * 100 + '%';
    b.style.top = p.y * 100 + '%';
    b.style.width = p.w * 100 + '%';
    b.style.height = p.h * 100 + '%';
    b.appendChild(el('span', '', `person ${Math.round(p.score * 100)}%${p.moving ? ' · moving' : ''}`));
    return b;
  }));
}

function renderUsers(s) {
  const key = JSON.stringify(s.users);
  const ul = $('users');
  if (ul.dataset.key !== key) {
    ul.dataset.key = key;
    ul.replaceChildren(...s.users.map(userRow));
    if (!s.users.length) ul.appendChild(el('li', 'sub', 'No users yet — tap "Add user" and scan a tag.'));
  }
  const e = s.enroll;
  $('enroll-card').classList.toggle('hidden', !e);
  if (e) setText('enroll-text', `Tap the new tag for ${e.name} on the reader… (${Math.max(0, Math.round((new Date(e.until) - Date.now()) / 1000))}s)`);
}
function userRow(u) {
  const li = el('li', u.enabled ? '' : 'off');
  const who = el('div', 'who');
  who.append(el('div', 'appl-name', u.name), el('div', 'sub', `tag ${u.tag} · ${u.last_seen ? 'last seen ' + new Date(u.last_seen).toLocaleString() : 'never used'}`));
  const toggle = el('button', 'btn', u.enabled ? 'Disable' : 'Enable');
  toggle.addEventListener('click', async () => { const pin = await askPIN('Admin PIN'); if (pin) run(() => api(`/api/users/${u.id}/enable`, { on: !u.enabled, pin })); });
  const del = el('button', 'btn danger', 'Delete');
  del.addEventListener('click', async () => { const pin = await askPIN(`PIN to delete ${u.name}`); if (pin) run(() => api(`/api/users/${u.id}/delete`, { pin }), 'User removed'); });
  li.append(el('div', 'avatar', u.name.slice(0, 1).toUpperCase()), who, toggle, del);
  return li;
}

let lastBannerAt = '';
function renderBanner(s) {
  const b = s.banner;
  $('banner').classList.toggle('hidden', !b);
  if (!b || b.at === lastBannerAt) return;
  lastBannerAt = b.at;
  $('banner-title').textContent = { gas: 'GAS EMERGENCY', heat: 'HIGH TEMPERATURE' }[b.kind] || 'SECURITY ALERT';
  $('banner-msg').textContent = b.msg;
  const img = $('banner-snap');
  img.classList.toggle('hidden', !b.snapshot);
  if (b.snapshot) img.src = '/api/snapshots/' + b.snapshot;
}

// ------------------------------------------------------------------ events
function eventRow(e) {
  const li = el('li', e.level);
  const m = el('span', 'm', e.msg);
  if (e.snapshot) {
    const a = el('a', '', '📷');
    a.href = '/api/snapshots/' + e.snapshot;
    a.target = '_blank';
    m.appendChild(a);
  }
  li.append(el('span', 't', fmtTime(e.time)), el('span', 'k', e.kind), m);
  return li;
}
function renderLog() {
  const list = events.filter((e) => !logFilter || (logFilter === 'alert' ? e.level === 'alert' : e.kind === logFilter)).slice(0, 150);
  $('log').replaceChildren(...list.map(eventRow));
  $('recent').replaceChildren(...events.filter((e) => e.kind !== 'appliance').slice(0, 6).map(eventRow));
  const snaps = events.filter((e) => e.snapshot).slice(0, 8);
  $('snaps').replaceChildren(...snaps.map((e) => {
    const f = el('figure');
    const img = el('img');
    img.src = '/api/snapshots/' + e.snapshot;
    f.append(img, el('figcaption', '', fmtTime(e.time) + ' · ' + e.msg));
    return f;
  }));
}
function addEvent(e) {
  if (events.length && events[0].id >= e.id) return;
  events.unshift(e);
  if (events.length > 500) events.length = 500;
  renderLog();
  if (e.level === 'alert') toast('⚠ ' + e.msg, true);
}

// ------------------------------------------------------------------ boot
// The hub names its dashboard files at the start of every stream. After an
// update the stream reconnects to a hub with other files: load them, since
// the kiosk has no address bar and often no keyboard.
let webVersion = '';
function connect() {
  const es = new EventSource('/api/stream');
  es.addEventListener('hello', (m) => {
    const v = JSON.parse(m.data).web;
    if (webVersion && v !== webVersion) location.reload();
    webVersion = v;
  });
  es.addEventListener('state', (m) => render(JSON.parse(m.data)));
  es.addEventListener('event', (m) => addEvent(JSON.parse(m.data)));
  es.onerror = () => { $('pill-link').textContent = 'hub offline'; $('pill-link').className = 'pill bad'; };
}
// The address can open a tab directly, e.g. http://127.0.0.1:8080/#camera
if (location.hash && $('tab-' + location.hash.slice(1))) showTab(location.hash.slice(1));
fetch('/api/events?limit=300').then((r) => r.json()).then((list) => { events = list; renderLog(); }).finally(connect);
setInterval(() => { $('clock').textContent = new Date().toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }); }, 1000);
$('clock').textContent = new Date().toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
