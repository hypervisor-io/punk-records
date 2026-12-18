import * as THREE from './vendor/three.module.min.js';
import {
  MAX_REGIONS, decay, glow, lcg, decodeMesh, triangleAreas, sampleSurface, nearestNeighbours,
  buildAdjacency, topIndex, farthestPoints, slotAnchor, signalPath,
  eventWeight, seedActivity, parseSSE, coalesce,
} from './brain-core.js';

const reduced = window.matchMedia('(prefers-reduced-motion: reduce)').matches;
const canvas = document.getElementById('scene');
// Authentication, activity and navigation must work without WebGL.
let renderer = null;
try {
  renderer = new THREE.WebGLRenderer({ canvas, antialias: true, alpha: false });
} catch {
  canvas.hidden = true;
}
renderer?.setPixelRatio(Math.min(window.devicePixelRatio, 2));
renderer?.setClearColor(0x050507, 1);
if (renderer) renderer.toneMapping = THREE.NoToneMapping;
const scene = new THREE.Scene();
const camera = new THREE.PerspectiveCamera(38, 1, 0.1, 50);
const rig = new THREE.Group();
rig.rotation.x = -Math.PI / 2; // mesh is z-up
scene.add(rig);
function resize() { renderer?.setSize(window.innerWidth, window.innerHeight, false); camera.aspect = window.innerWidth / window.innerHeight; camera.updateProjectionMatrix(); }
window.addEventListener('resize', resize); resize();

export const activity = new Float32Array(MAX_REGIONS);
export const hooks = { onFrame: null };
let focus = -1;
export function setFocus(slot) { focus = slot; }

// Shell uniforms are shared by the front and back passes: region glow is
// emitted on the cortex surface around each anchor, and a scan band sweeps
// the shell so the glass reads as a hologram with depth.
const shellUniforms = {
  uColor: { value: new THREE.Color(0xff2d55) },
  uFire: { value: new THREE.Color(0xff7a94) },
  uAnchor: { value: Array.from({ length: 12 }, () => new THREE.Vector3(0, 0, 99)) },
  uGlow: { value: new Float32Array(12) },
  uScan: { value: -2 },
};
const fresnel = (side, rim, fill) => new THREE.ShaderMaterial({
  uniforms: { ...shellUniforms, uRim: { value: new THREE.Color(rim) }, uFill: { value: fill } },
  vertexShader: `varying vec3 vN; varying vec3 vV; varying vec3 vP;
    void main(){ vec4 mv = modelViewMatrix*vec4(position,1.0); vN = normalize(normalMatrix*normal); vV = normalize(-mv.xyz); vP = position; gl_Position = projectionMatrix*mv; }`,
  fragmentShader: `uniform vec3 uColor; uniform vec3 uRim; uniform vec3 uFire; uniform float uFill; uniform vec3 uAnchor[12]; uniform float uGlow[12]; uniform float uScan;
    varying vec3 vN; varying vec3 vV; varying vec3 vP;
    void main(){
      float f = pow(1.0 - max(dot(normalize(vN), normalize(vV)), 0.0), 2.4);
      float e = 0.0;
      for (int i = 0; i < 12; i++) { e += uGlow[i] * smoothstep(0.7, 0.0, distance(vP, uAnchor[i])); }
      e = min(e, 1.4);
      float scan = smoothstep(0.05, 0.0, abs(vP.z - uScan)) * 0.35;
      vec3 c = uColor * uFill + uRim * f * 1.15 + mix(uColor, uFire, min(e, 1.0)) * e * 4.0 + uRim * scan;
      gl_FragColor = vec4(c, uFill * 1.2 + f * 0.9 + e * 0.8 + scan);
    }`,
  transparent: true, depthWrite: false, blending: THREE.AdditiveBlending, side,
});

let anchors = [];            // neuron indices (12)
let anchorPos = [];          // THREE.Vector3 in rig space
let neuronPos, adjacency, fireLayers = [], groundGroup, dustGroup;
const signals = [];          // { path: number[], t: 0..1, opacity }
let signalPoints;

export const ready = (async () => {
  if (!renderer) return;
  const buf = await (await fetch('/brain/mesh/brain.bin')).arrayBuffer();
  const mesh = decodeMesh(buf);
  const geo = new THREE.BufferGeometry();
  geo.setAttribute('position', new THREE.BufferAttribute(mesh.positions, 3));
  geo.setIndex(new THREE.BufferAttribute(mesh.index, 1));
  geo.computeVertexNormals();

  const body = new THREE.Mesh(geo, new THREE.MeshBasicMaterial({ color: 0x2a0812, transparent: true, opacity: 0.5, depthWrite: true }));
  const back = new THREE.Mesh(geo, fresnel(THREE.BackSide, 0xa3122f, 0.04));
  const front = new THREE.Mesh(geo, fresnel(THREE.FrontSide, 0xff4d6d, 0.12));
  body.renderOrder = 0; back.renderOrder = 1; front.renderOrder = 2;
  const edges = new THREE.LineSegments(new THREE.EdgesGeometry(geo, 38), new THREE.LineBasicMaterial({ color: 0xff2d55, transparent: true, opacity: 0.45, blending: THREE.AdditiveBlending, depthWrite: false }));
  edges.renderOrder = 3;
  rig.add(body, back, front, edges);

  const { cdf } = triangleAreas(mesh.positions, mesh.index);
  neuronPos = sampleSurface(mesh.positions, mesh.index, cdf, 1800, lcg(7));
  const pairs = nearestNeighbours(neuronPos, 2, 0.02);
  adjacency = buildAdjacency(pairs);
  const axonPos = new Float32Array(pairs.length * 3);
  for (let p = 0; p < pairs.length; p++) axonPos.set(neuronPos.subarray(pairs[p] * 3, pairs[p] * 3 + 3), p * 3);
  const axons = new THREE.LineSegments(new THREE.BufferGeometry().setAttribute('position', new THREE.BufferAttribute(axonPos, 3)),
    new THREE.LineBasicMaterial({ color: 0xff2d55, transparent: true, opacity: 0.14, blending: THREE.AdditiveBlending, depthWrite: false, depthTest: false }));
  axons.renderOrder = 3;
  const neurons = new THREE.Points(new THREE.BufferGeometry().setAttribute('position', new THREE.BufferAttribute(neuronPos, 3)),
    new THREE.PointsMaterial({ color: 0xff8296, size: 0.02, transparent: true, opacity: 0.6, blending: THREE.AdditiveBlending, depthWrite: false, depthTest: false }));
  neurons.renderOrder = 4;
  rig.add(axons, neurons);

  anchors = farthestPoints(neuronPos, 12, topIndex(neuronPos));
  anchorPos = anchors.map((i) => new THREE.Vector3(neuronPos[i * 3], neuronPos[i * 3 + 1], neuronPos[i * 3 + 2]));
  anchors.forEach((ai, a) => {
    shellUniforms.uAnchor.value[a].copy(anchorPos[a]);
    const near = [];
    for (let k = 0; k < 1800; k++) {
      const dx = neuronPos[k * 3] - anchorPos[a].x, dy = neuronPos[k * 3 + 1] - anchorPos[a].y, dz = neuronPos[k * 3 + 2] - anchorPos[a].z;
      if (dx * dx + dy * dy + dz * dz < 0.09) near.push(neuronPos[k * 3], neuronPos[k * 3 + 1], neuronPos[k * 3 + 2]);
    }
    const fire = new THREE.Points(new THREE.BufferGeometry().setAttribute('position', new THREE.BufferAttribute(new Float32Array(near), 3)),
      new THREE.PointsMaterial({ color: 0xffc2cc, size: 0.03, transparent: true, opacity: 0, blending: THREE.AdditiveBlending, depthWrite: false, depthTest: false }));
    fire.renderOrder = 5;
    fireLayers.push(fire);
    rig.add(fire);
  });

  // depth cues: holographic ground rings under the brain and drifting dust around it
  const ground = new THREE.Group();
  ground.position.y = -1.35;
  [[1.15, 0.28], [1.55, 0.16], [1.95, 0.08]].forEach(([r, op]) => {
    const pts = [];
    for (let i = 0; i <= 128; i++) { const a = i / 128 * Math.PI * 2; pts.push(Math.cos(a) * r, 0, Math.sin(a) * r); }
    const ring = new THREE.Line(new THREE.BufferGeometry().setAttribute('position', new THREE.BufferAttribute(new Float32Array(pts), 3)),
      new THREE.LineBasicMaterial({ color: 0xff2d55, transparent: true, opacity: op, blending: THREE.AdditiveBlending, depthWrite: false }));
    ground.add(ring);
  });
  const spokes = [];
  for (let i = 0; i < 24; i++) { const a = i / 24 * Math.PI * 2; spokes.push(Math.cos(a) * 1.15, 0, Math.sin(a) * 1.15, Math.cos(a) * 1.95, 0, Math.sin(a) * 1.95); }
  ground.add(new THREE.LineSegments(new THREE.BufferGeometry().setAttribute('position', new THREE.BufferAttribute(new Float32Array(spokes), 3)),
    new THREE.LineBasicMaterial({ color: 0xff2d55, transparent: true, opacity: 0.06, blending: THREE.AdditiveBlending, depthWrite: false })));
  const pool = new THREE.Mesh(new THREE.CircleGeometry(1.5, 64), new THREE.MeshBasicMaterial({ map: groundTexture(), transparent: true, opacity: 0.55, blending: THREE.AdditiveBlending, depthWrite: false }));
  pool.rotation.x = -Math.PI / 2;
  ground.add(pool);
  scene.add(ground);
  groundGroup = ground;

  const dustRng = lcg(1234);
  const dustN = 600, dust = new Float32Array(dustN * 3);
  for (let i = 0; i < dustN; i++) {
    let x, y, z, r;
    do { x = dustRng() * 2 - 1; y = dustRng() * 2 - 1; z = dustRng() * 2 - 1; r = Math.hypot(x, y, z); } while (r > 1 || r < 0.42);
    dust[i * 3] = x * 3.4; dust[i * 3 + 1] = y * 2.4; dust[i * 3 + 2] = z * 3.4;
  }
  dustGroup = new THREE.Points(new THREE.BufferGeometry().setAttribute('position', new THREE.BufferAttribute(dust, 3)),
    new THREE.PointsMaterial({ color: 0xff2d55, size: 0.012, transparent: true, opacity: 0.35, blending: THREE.AdditiveBlending, depthWrite: false }));
  scene.add(dustGroup);

  const sp = new Float32Array(96 * 3);
  const sa = new Float32Array(96);
  const sgeo = new THREE.BufferGeometry();
  sgeo.setAttribute('position', new THREE.BufferAttribute(sp, 3));
  sgeo.setAttribute('alpha', new THREE.BufferAttribute(sa, 1));
  // signals fade individually, so they need a per-point alpha attribute
  signalPoints = new THREE.Points(sgeo, new THREE.ShaderMaterial({
    uniforms: { uPixelRatio: { value: renderer.getPixelRatio() } },
    vertexShader: `attribute float alpha; varying float vA; uniform float uPixelRatio;
      void main(){ vA = alpha; vec4 mv = modelViewMatrix*vec4(position,1.0); gl_PointSize = 0.035 * uPixelRatio * (300.0 / -mv.z) * 3.6; gl_Position = projectionMatrix*mv; }`,
    fragmentShader: `varying float vA; void main(){ vec2 c = gl_PointCoord - 0.5; float d = dot(c, c); if (d > 0.25) discard; float soft = smoothstep(0.25, 0.0, d); gl_FragColor = vec4(vec3(1.0), soft * vA); }`,
    transparent: true, blending: THREE.AdditiveBlending, depthWrite: false, depthTest: false,
  }));
  signalPoints.renderOrder = 7;
  rig.add(signalPoints);
})();

function groundTexture() {
  const c = document.createElement('canvas'); c.width = c.height = 256;
  const g = c.getContext('2d'); const grad = g.createRadialGradient(128, 128, 0, 128, 128, 128);
  grad.addColorStop(0, 'rgba(255,45,85,0.35)'); grad.addColorStop(0.5, 'rgba(255,45,85,0.08)'); grad.addColorStop(1, 'rgba(255,45,85,0)');
  g.fillStyle = grad; g.fillRect(0, 0, 256, 256);
  return new THREE.CanvasTexture(c);
}

const signalRng = lcg(99);
function spawnSignal(anchorIndex, opacity) {
  if (!adjacency) return;
  const start = anchors[anchorIndex];
  const path = signalPath(adjacency, start, 3, signalRng);
  if (path.length < 2) return;
  signals.push({ path, t: 0, opacity });
  if (signals.length > 96) signals.shift();
}

export function pulse(slot, weight) {
  if (slot < 0 || slot >= MAX_REGIONS) return;
  activity[slot] += weight;
  const a = slotAnchor(slot);
  for (let i = 0; i < 6; i++) spawnSignal(a, 0.9);
}

export function anchorScreen(a) {
  if (!anchorPos[a]) return { x: 0, y: 0, visible: false };
  const v = anchorPos[a].clone().applyMatrix4(rig.matrixWorld).project(camera);
  return { x: (v.x + 1) / 2 * window.innerWidth, y: (1 - v.y) / 2 * window.innerHeight, visible: v.z < 1 };
}

// camera and input
let yaw = Math.PI / 2, pitch = 0.17, dist = 3.6, dragging = false, lastX = 0, lastY = 0, idleSince = performance.now();
canvas.addEventListener('pointerdown', (e) => { dragging = true; lastX = e.clientX; lastY = e.clientY; canvas.setPointerCapture(e.pointerId); });
canvas.addEventListener('pointerup', () => { dragging = false; idleSince = performance.now(); });
canvas.addEventListener('pointermove', (e) => { if (!dragging) return; yaw += (e.clientX - lastX) * 0.006; pitch = Math.max(-0.9, Math.min(0.9, pitch + (e.clientY - lastY) * 0.006)); lastX = e.clientX; lastY = e.clientY; idleSince = performance.now(); });
canvas.addEventListener('wheel', (e) => { dist = Math.max(2.6, Math.min(5, dist + e.deltaY * 0.002)); idleSince = performance.now(); }, { passive: true });

let last = performance.now(), ambientAcc = 0;
function frame(now) {
  const dt = Math.min(0.1, (now - last) / 1000); last = now;
  const anchorGlow = new Float32Array(12);
  for (let s = 0; s < MAX_REGIONS; s++) { activity[s] = decay(activity[s], dt); anchorGlow[slotAnchor(s)] = Math.max(anchorGlow[slotAnchor(s)], glow(activity[s])); }
  const focusAnchor = focus >= 0 ? slotAnchor(focus) : -1;
  for (let a = 0; a < fireLayers.length; a++) {
    const dim = focusAnchor >= 0 && focusAnchor !== a ? 0.35 : 1;
    shellUniforms.uGlow.value[a] = anchorGlow[a] * dim;
    fireLayers[a].material.opacity = anchorGlow[a] * dim;
  }
  if (!reduced && adjacency) { ambientAcc += dt; if (ambientAcc > 1) { ambientAcc = 0; spawnSignal(Math.floor(signalRng() * 12), 0.35); } }
  if (signalPoints) {
    const pos = signalPoints.geometry.attributes.position.array;
    const alpha = signalPoints.geometry.attributes.alpha.array;
    pos.fill(0); alpha.fill(0);
    for (let i = signals.length - 1; i >= 0; i--) {
      const s = signals[i]; s.t += dt / 0.9;
      if (s.t >= 1) { signals.splice(i, 1); continue; }
      const seg = Math.min(s.path.length - 2, Math.floor(s.t * (s.path.length - 1)));
      const f = s.t * (s.path.length - 1) - seg;
      const a = s.path[seg] * 3, b = s.path[seg + 1] * 3;
      pos[i * 3] = neuronPos[a] + (neuronPos[b] - neuronPos[a]) * f;
      pos[i * 3 + 1] = neuronPos[a + 1] + (neuronPos[b + 1] - neuronPos[a + 1]) * f;
      pos[i * 3 + 2] = neuronPos[a + 2] + (neuronPos[b + 2] - neuronPos[a + 2]) * f;
      alpha[i] = s.opacity * (1 - s.t);
    }
    signalPoints.geometry.attributes.alpha.needsUpdate = true;
    signalPoints.geometry.setDrawRange(0, signals.length);
    signalPoints.geometry.attributes.position.needsUpdate = true;
  }
  if (!reduced && !dragging && now - idleSince > 4000) yaw += dt * 0.08;
  shellUniforms.uScan.value = reduced ? -2 : -1.1 + ((now / 1000) % 7) / 7 * 2.4;
  if (dustGroup) dustGroup.rotation.y += dt * 0.02;
  if (groundGroup) groundGroup.rotation.y -= dt * 0.03;
  camera.position.set(Math.sin(yaw) * Math.cos(pitch) * dist, Math.sin(pitch) * dist + 0.2, Math.cos(yaw) * Math.cos(pitch) * dist);
  camera.lookAt(0, 0, 0);
  rig.updateMatrixWorld();
  if (hooks.onFrame) hooks.onFrame(dt);
  renderer.render(scene, camera);
  requestAnimationFrame(frame);
}
if (renderer) requestAnimationFrame(frame);

const token = () => localStorage.getItem('amk') || '';
const headers = () => (token() ? { Authorization: 'Bearer ' + token() } : {});
const $ = (s) => document.querySelector(s);
const esc = (s) => String(s).replace(/[&<>"]/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c]));
const metaEl = $('#meta'), stateEl = $('#logState'), rowsEl = $('#rows'), legendEl = $('#legendList'), labelsEl = $('#labels');
const tip = $('#tip'), tipName = $('#tipName'), tipBody = $('#tipBody');

let snapshot = { namespaces: [] };
let order = [];
let rows = [];
const eventTimes = [];

function slotOf(ns) {
  if (!ns) return -1;
  let i = order.indexOf(ns);
  if (i < 0) { order.push(ns); i = order.length - 1; renderLegend(); renderMeta(); scheduleSnapshot(2000); }
  return i;
}

let accessDenied = false;
const streamController = new AbortController();
function needsLogin(response) {
  if (response.status !== 401 && response.status !== 403) return false;
  accessDenied = true;
  streamController.abort();
  $('#consoleLink').textContent = 'Sign in to the console';
  metaEl.textContent = response.status === 401 ? 'Sign in to view live activity.' : 'This key cannot view live activity.';
  stateEl.textContent = 'access required';
  rowsEl.textContent = legendEl.textContent = labelsEl.textContent = '';
  tip.hidden = true;
  order = []; rows = []; snapshot = {namespaces:[]};
  return true;
}

async function loadSnapshot() {
  if (accessDenied) return;
  const r = await fetch('/v1/brain/snapshot', { headers: headers() });
  if (needsLogin(r) || accessDenied) return;
  if (!r.ok) throw new Error('snapshot ' + r.status);
  const data = await r.json();
  if (accessDenied) return;
  snapshot = data;
  for (const n of snapshot.namespaces) if (!order.includes(n.name)) order.push(n.name);
  snapshot.namespaces.forEach((n) => {
    const s = order.indexOf(n.name);
    const want = seedActivity(n.writes_5m);
    if (s >= 0 && s < MAX_REGIONS && activity[s] < want) activity[s] = want;
  });
  renderLegend();
  renderMeta();
}

function renderMeta() {
  if (accessDenied || snapshot.version === undefined) return;
  const overflow = Math.max(0, order.length - MAX_REGIONS);
  const regionsText = overflow ? `${MAX_REGIONS}/${order.length} regions (+${overflow} overflow)` : `${order.length} regions`;
  metaEl.innerHTML = `${esc(snapshot.version || 'dev')} · ${regionsText} · ${eventTimes.length} events/min · <a href="/brain/mesh/NOTICE">Mesh: BodyParts3D</a>`;
}

let snapshotTimer = null;
function scheduleSnapshot(ms) { clearTimeout(snapshotTimer); snapshotTimer = setTimeout(() => loadSnapshot().catch(() => {}), ms); }

function onEvent(ev) {
  eventTimes.push(performance.now());
  const w = eventWeight(ev);
  if (ev.kind === 'cost_alert') order.forEach((_, s) => pulse(s, w)); else pulse(slotOf(ev.namespace), w);
  if (ev.kind === 'claim' || /^\/tasks\//.test(ev.key || '')) scheduleSnapshot(1500);
  rows = coalesce(rows, ev, Date.now());
  renderRows();
}

function renderRows() {
  if (!rows.length) { rowsEl.innerHTML = '<li class="empty">Waiting for the first event. Write a fact or run an agent hook to see it here.</li>'; return; }
  const frag = document.createDocumentFragment();
  for (const r of rows) {
    const li = document.createElement('li');
    if (r.hot) li.className = 'hot';
    const t = new Date(r.ts);
    li.innerHTML = '<span class="t"></span><span><span class="who"></span> <span class="what"></span> <span class="count"></span></span><span class="ns"></span>';
    li.querySelector('.t').textContent = `${String(t.getHours()).padStart(2, '0')}:${String(t.getMinutes()).padStart(2, '0')}`;
    li.querySelector('.who').textContent = r.who;
    li.querySelector('.what').textContent = r.what;
    li.querySelector('.count').textContent = r.count > 1 ? `×${r.count}` : '';
    li.querySelector('.ns').textContent = r.ns || '';
    frag.append(li);
  }
  rowsEl.replaceChildren(frag);
}

async function streamEvents() {
  let backoff = 1000;
  while (!accessDenied) {
    try {
      stateEl.textContent = 'connecting'; stateEl.className = '';
      const r = await fetch('/v1/brain/events', { signal:streamController.signal, headers: { ...headers(), Accept: 'text/event-stream' } });
      if (needsLogin(r) || accessDenied) return;
      if (!r.ok || !r.body) throw new Error('events ' + r.status);
      backoff = 1000;
      const reader = r.body.getReader(); const dec = new TextDecoder(); let buf = '';
      for (;;) {
        const { value, done } = await reader.read();
        if (done) break;
        buf += dec.decode(value, { stream: true });
        const { frames, rest } = parseSSE(buf); buf = rest;
        for (const f of frames) {
          if (f.event === 'hello') { stateEl.textContent = 'live'; stateEl.className = ''; continue; }
          try { onEvent(JSON.parse(f.data)); } catch { /* skip malformed frame */ }
        }
      }
      throw new Error('stream closed');
    } catch {
      if (accessDenied) return;
      stateEl.textContent = `reconnecting in ${backoff / 1000}s`; stateEl.className = 'warn';
      await new Promise((res) => setTimeout(res, backoff));
      backoff = Math.min(15000, backoff * 2);
    }
  }
}

function nsInfo(name) {
  return snapshot.namespaces.find((m) => m.name === name) || { facts: 0, writes_5m: 0, members: [], claims: [], tasks: { done: 0, blocked: 0, pending: 0, total: 0 } };
}

function renderLegend() {
  const frag = document.createDocumentFragment();
  order.forEach((name, slot) => {
    const n = nsInfo(name);
    const li = document.createElement('li');
    li.tabIndex = 0; li.dataset.slot = String(slot);
    if (slot >= MAX_REGIONS) li.title = 'Activity tracking limited to first ' + MAX_REGIONS + ' regions';
    li.innerHTML = '<span class="sw"></span><span class="name"></span><span class="bar"><i></i></span><span class="meta"></span>';
    li.querySelector('.name').textContent = name;
    li.querySelector('.meta').textContent = `${n.members.length} agents · ${n.claims.length} claims · ${n.tasks.done}/${n.tasks.total} tasks done`;
    li.addEventListener('pointerenter', (e) => showTip(slot, e.clientX, e.clientY));
    li.addEventListener('pointerleave', hideTip);
    li.addEventListener('focus', () => { const r = li.getBoundingClientRect(); showTip(slot, r.right, r.top); });
    li.addEventListener('blur', hideTip);
    frag.append(li);
  });
  legendEl.replaceChildren(frag);
}

function showTip(slot, x, y) {
  const name = order[slot]; const n = nsInfo(name);
  tipName.textContent = name;
  tipBody.innerHTML = [
    `<div><b>${n.facts}</b> facts, <b>${n.writes_5m}</b> writes in 5 min</div>`,
    `<div>${n.members.length ? 'members: ' + esc(n.members.map((m) => m.agent).join(', ')) : 'no members registered'}</div>`,
    `<div>${n.claims.length ? 'claims: ' + esc(n.claims.map((c) => `${c.key} (${c.holder})`).join(', ')) : 'no live claims'}</div>`,
    `<div>tasks: <b>${n.tasks.done}</b> done, <b>${n.tasks.blocked}</b> blocked, <b>${n.tasks.pending}</b> pending</div>`,
  ].join('');
  tip.hidden = false;
  tip.style.left = Math.min(x + 16, window.innerWidth - 280) + 'px';
  tip.style.top = Math.min(y - 40, window.innerHeight - 160) + 'px';
  setFocus(slot);
}
function hideTip() { tip.hidden = true; setFocus(-1); }

const labelEls = new Map();
function updateLabels() {
  const seen = new Set();
  order.forEach((name, slot) => {
    if (slot >= MAX_REGIONS) return;
    const g = glow(activity[slot]);
    if (g < 0.15) return;
    const a = slotAnchor(slot);
    if (seen.has(a)) return; // one label per anchor: the first namespace on it
    seen.add(a);
    const p = anchorScreen(a);
    let el = labelEls.get(a);
    if (!el) { el = document.createElement('div'); el.className = 'label'; labelsEl.append(el); labelEls.set(a, el); }
    el.textContent = name;
    el.style.opacity = p.visible ? g.toFixed(2) : '0';
    el.style.left = Math.max(24, Math.min(window.innerWidth - 400, p.x)) + 'px';
    el.style.top = Math.max(60, Math.min(window.innerHeight - 60, p.y)) + 'px';
  });
  for (const [a, el] of labelEls) if (!seen.has(a)) el.style.opacity = '0';
}

function updateLegend() {
  for (const li of legendEl.children) {
    const slot = Number(li.dataset.slot);
    const g = slot >= 0 && slot < MAX_REGIONS ? glow(activity[slot]) : 0;
    li.querySelector('.bar i').style.width = (g * 100).toFixed(0) + '%';
    li.querySelector('.sw').style.opacity = (0.15 + 0.85 * g).toFixed(2);
  }
}

let hudAcc = 0;
hooks.onFrame = (dt) => {
  updateLabels();
  hudAcc += dt;
  if (hudAcc < 0.25) return;
  hudAcc = 0;
  updateLegend();
  const cutoff = performance.now() - 60000;
  while (eventTimes.length && eventTimes[0] < cutoff) eventTimes.shift();
  renderMeta();
};

renderRows();
function refreshSnapshot() {
  if (accessDenied) return;
  loadSnapshot().catch(() => {
    if (!accessDenied) metaEl.textContent = 'Snapshot unavailable. Retrying…';
  });
}
refreshSnapshot();
ready.catch(() => {
  if (!accessDenied) metaEl.textContent = 'Visualization unavailable. Open the console to continue.';
});
setInterval(refreshSnapshot, 30000);
if (!renderer) setInterval(() => {
  const cutoff = performance.now() - 60000;
  while (eventTimes.length && eventTimes[0] < cutoff) eventTimes.shift();
  renderMeta();
}, 1000);
streamEvents();
