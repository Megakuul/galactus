// Fleet: the machines that lend compute to the agents. The list shows what
// every node is and what it is doing right now; the detail is where the user
// decides how much of a machine the agents may use (requirement R7.3), sees
// exactly what it can do (R7.2), follows its jobs and looks at its screen.

import { h, icon, mount as fill, reconcile, uid } from '../core/dom.js';
import { scope } from '../core/store.js';
import * as data from '../core/data.js';
import * as api from '../core/api.js';
import { can, level, mayManage, mayUse, shares } from '../core/me.js';
import { ownerTag, shareSetting } from '../ui/share.js';
import {
  busy, button, confirm, copyField, countdown, empty, errMsg, errorBox, field, gate, iconButton, label, major, meter, note, pill,
  pullToRefresh, section, segmented, setting, sheet, skeleton, slider, statePill, tag, timeEl, toast, toggle, vendorMark,
} from '../ui/kit.js';
import { liveLog } from '../ui/content.js';
import { installList, openMachineInstall } from './machine.js';
import { SERVER_ID, followServer, serverCard, serverDetail } from './server.js';
import { chipMark, nodeNameProblem, osMark, makerMark, computerName, vendorName } from '../lib/vendor.js';
import * as iso from '../lib/isolation.js';
import { isActive, jobsView } from '../lib/node-jobs.js';
import { SCREEN_PORT, liveScreen } from '../lib/preview.js';
import { updateCare, updateLine } from '../lib/helper-update.js';
import { grantedOf, reserveOf, shortCare, shortOf } from '../lib/reserve.js';
import { GiB, clamp, debounce, fmtBytes, fmtBytesOf, fmtCores, fmtDuration, fmtPercent, isZeroTime, plural, secondsBetween } from '../lib/format.js';

// ------------------------------------------------------------ node facts

const OS_NAME = { linux: 'Linux', darwin: 'macOS', windows: 'Windows' };
const API_NAME = { cuda: 'CUDA', metal: 'Metal', vulkan: 'Vulkan', directx: 'DirectX', opencl: 'OpenCL', opengl: 'OpenGL', rocm: 'ROCm' };
// Most telling first: what decides whether a job can run here at all.
const API_ORDER = ['cuda', 'metal', 'vulkan', 'directx', 'rocm', 'opencl', 'opengl'];
// Instruction sets that jobs actually ask for; the rest sit behind "show all".
const NOTABLE_FLAGS = new Set(['avx', 'avx2', 'avx512f', 'avx512_vnni', 'avx_vnni', 'fma', 'aes', 'sha_ni', 'sse4_2', 'bmi2', 'neon', 'asimd', 'sve', 'sve2', 'sme', 'vmx', 'svm', 'amx_tile']);
const CARD_BADGES = 6;

const capsOf = (n) => n.capabilities || {};
const cpuOf = (n) => capsOf(n).cpu || {};
const gpusOf = (n) => capsOf(n).gpus || [];
const displaysOf = (n) => capsOf(n).displays || [];
const loadOf = (n) => n.load || {};
const nodeHref = (n) => `/nodes/${encodeURIComponent(n.id)}`;
const osName = (n) => OS_NAME[capsOf(n).os] || capsOf(n).os || 'Unknown OS';
const apiName = (k) => API_NAME[k] || k;
// What the machine's owner decided on the machine; null from a helper that
// does not report it yet.
const ownerOf = (n) => capsOf(n).owner || null;
const apisOf = (g) => Object.keys(g.apis || {}).sort((a, b) => (API_ORDER.indexOf(a) + 99) % 99 - (API_ORDER.indexOf(b) + 99) % 99 || a.localeCompare(b));

function nodeIcon(n) {
  const c = capsOf(n);
  if (c.is_vm) return 'vm';
  if (c.has_battery) return 'laptop';
  return displaysOf(n).length ? 'display' : 'cpu';
}

const KIND_NAME = { vm: 'Virtual machine', laptop: 'Laptop', display: 'Desktop', cpu: 'Headless machine' };
const kindIcon = (n) => icon(nodeIcon(n), { cls: 'node-kind', label: KIND_NAME[nodeIcon(n)] });

/** The mark if there is one, else the plain icon. */
const markOr = (mark, ic) => (mark ? vendorMark(mark) : icon(ic));
/** Who made the computer, for beside the kind of machine; not said twice where that is who made its system too. */
const makerIcon = (n) => { const m = makerMark(capsOf(n)); return m && m !== osMark(capsOf(n)) ? vendorMark(m, computerName(capsOf(n))) : null; };
/** What stands for a node: the mark of its system, else the kind of machine. */
const nodeGlyph = (n) => markOr(osMark(capsOf(n)), nodeIcon(n));

/** "RTX 4090" from "NVIDIA GeForce RTX 4090": the vendor is shown elsewhere. */
function gpuShort(g) {
  const m = String(g.model || '').replace(/\([^)]*\)/g, '').replace(/\s+GPU$/i, '').replace(/^(nvidia|amd|intel|apple)\s+/i, '').replace(/^(geforce|radeon)\s+/i, '').replace(/\s+/g, ' ').trim();
  return m || g.vendor || 'GPU';
}

/** A number of GiB without a unit, at most one decimal. */
const gib = (bytes) => {
  const v = (bytes || 0) / GiB;
  return v >= 100 || Number.isInteger(v) ? String(Math.round(v)) : v.toFixed(1);
};

/**
 * What the agents may use on a node. A zero limit means "not set": the
 * helper then lends half the machine. Some of it is never lent (lib/reserve.js).
 */
function grantOf(n) {
  const l = n.limits || {};
  const threads = cpuOf(n).threads || 0;
  const mem = capsOf(n).memory_bytes || 0;
  return {
    ...grantedOf(l, threads, mem),
    paused: !!l.paused,
    defaultCores: !(l.cores > 0),
    defaultMemory: !(l.memory_bytes > 0),
  };
}

/** The one state a card leads with. */
function nodeState(n) {
  if (!n.online) return { key: 'offline', text: 'Offline', tone: 'muted' };
  if (n.limits && n.limits.paused) return { key: 'paused', text: 'Paused', tone: 'warning' };
  const short = shortOf(n);
  if (short) return { key: 'short', text: `Short of ${short}`, tone: 'warning' };
  if (loadOf(n).on_battery) return { key: 'battery', text: 'On battery', tone: 'warning' };
  return { key: 'online', text: 'Online', tone: 'ok' };
}

function findNode(idOrName) {
  return data.nodes.get(idOrName) || data.nodes.value.find((n) => n.name === idOrName) || null;
}

function fleetTotals(list) {
  const t = { nodes: list.length, online: 0, threads: 0, memory: 0, lentCores: 0, lentMemory: 0, jobs: 0, jobCores: 0, jobMemory: 0, cpuBusy: 0, memoryUsed: 0, gpus: 0, vram: 0 };
  for (const n of list) {
    if (!n.online) continue;
    const threads = cpuOf(n).threads || 0;
    const g = grantOf(n);
    const l = loadOf(n);
    t.online++;
    t.threads += threads;
    t.memory += capsOf(n).memory_bytes || 0;
    // A paused node, or one that refuses jobs, lends nothing, whatever its sliders say.
    if (!g.paused && !iso.refusal(n)) { t.lentCores += g.cores; t.lentMemory += g.memory; }
    t.jobs += l.running_jobs || 0;
    t.jobCores += l.job_cores || 0;
    t.jobMemory += l.job_memory_bytes || 0;
    t.cpuBusy += ((l.cpu_percent || 0) / 100) * threads;
    t.memoryUsed += l.memory_used_bytes || 0;
    for (const gpu of gpusOf(n)) { t.gpus++; t.vram += gpu.vram_bytes || 0; }
  }
  return t;
}

// ------------------------------------------------------------- sparklines

const WINDOW_MS = 180_000; // data.js keeps about three minutes per node
const MIN_SPAN_MS = 6_000;

/**
 * Returns spark(nodeID, field, label): an SVG area line of one load series.
 * With points (a function returning [{t, [field]}]) and span (milliseconds) it
 * draws those instead of a node's load.
 * SVG rather than canvas so that the stroke stays crisp at any pixel ratio
 * and follows the theme through CSS. Every sparkline on screen is redrawn in
 * one animation frame per load tick.
 */
function sparklines(s) {
  const live = new Set();
  let frame = 0;
  const redraw = () => {
    frame = 0;
    for (const sp of live) {
      // Cards leave through reconcile(), which cannot tell us.
      if (!sp.el.isConnected) live.delete(sp); else sp.draw();
    }
  };
  const request = () => { if (!frame && !document.hidden) frame = requestAnimationFrame(redraw); };
  s.on(data.loadTick, request);
  s.on(data.nodes, request);
  s.on(data.server, request);
  s.listen(document, 'visibilitychange', request);
  s.add(() => cancelAnimationFrame(frame));

  return (nodeID, field, labelText, { tall = false, points = null, span: longest = WINDOW_MS } = {}) => {
    const gid = uid('spark');
    const area = h('svg:path', { class: 'spark-area', fill: `url(#${gid})` });
    const line = h('svg:path', { class: 'spark-line' });
    const el = h('svg:svg', { class: ['spark', 'fleet-spark', tall && 'tall'], viewBox: '0 0 100 100', preserveAspectRatio: 'none', role: 'img', aria: { label: `${labelText} , recent history` } },
      h('svg:defs', null, h('svg:linearGradient', { id: gid, x1: '0', y1: '0', x2: '0', y2: '1' },
        h('svg:stop', { class: 'spark-stop-top', offset: '0' }), h('svg:stop', { class: 'spark-stop-end', offset: '1' }))),
      h('svg:line', { class: 'spark-base', x1: '0', y1: '100', x2: '100', y2: '100' }),
      area, line);
    const draw = () => {
      const node = data.nodes.get(nodeID);
      const all = points ? points() : node && node.online ? data.loadHistory(nodeID) : [];
      const end = all.length ? all[all.length - 1].t : 0;
      const pts = all.filter((p) => p[field] != null && end - p.t <= longest);
      if (pts.length < 2) {
        el.dataset.empty = 'true';
        line.setAttribute('d', '');
        area.setAttribute('d', '');
        return;
      }
      el.dataset.empty = 'false';
      // A page that was just opened has seconds of history: it fills the
      // width instead of sitting in the corner, and scrolls once it is full.
      const span = clamp(end - pts[0].t, MIN_SPAN_MS, longest);
      let d = '';
      for (const p of pts) {
        const x = 100 - ((end - p.t) / span) * 100;
        // Kept just inside the box so the stroke is not cut at 0% and 100%.
        const y = 100 - clamp(p[field], 1.5, 98.5);
        d += `${d ? 'L' : 'M'}${x.toFixed(2)} ${y.toFixed(2)}`;
      }
      line.setAttribute('d', d);
      area.setAttribute('d', `${d}L100 100L${(100 - ((end - pts[0].t) / span) * 100).toFixed(2)} 100Z`);
    };
    draw();
    live.add({ el, draw });
    return el;
  };
}

// ------------------------------------------------------------- fleet list

function cardBadges(n) {
  const c = capsOf(n);
  const cpu = cpuOf(n);
  const out = [];
  // First, so that it is never among the badges cut off at the end.
  const warn = iso.isolationWarning(n);
  if (warn) out.push({ text: warn.refuses ? 'runs no jobs' : 'not isolated', icon: 'alert', tone: 'warning', title: `${warn.text}. ${warn.title}.` });
  if (cpu.threads) out.push({ text: `${cpu.threads} threads`, icon: 'cpu', mark: chipMark(cpu), title: [cpu.model || vendorName(chipMark(cpu)), `${cpu.cores || cpu.threads} cores, ${cpu.threads} threads`].filter(Boolean).join(': ') });
  if (c.memory_bytes) out.push({ text: fmtBytes(c.memory_bytes, 0), icon: 'memory', title: 'Memory' });
  for (const g of gpusOf(n)) {
    out.push({ text: gpuShort(g) + (g.vram_bytes ? ` · ${fmtBytes(g.vram_bytes, 0)}` : ''), icon: 'gpu', mark: chipMark(g), tone: 'accent', title: g.model });
    const apis = apisOf(g).slice(0, 2).map(apiName);
    if (apis.length) out.push({ text: apis.join(' · '), title: 'Graphics and compute APIs' });
  }
  if (iso.isolated(n)) out.push({ text: c.isolation_level === 'strong' ? 'strong isolation' : c.isolation === 'sandbox' ? 'sandbox' : (iso.runtime(n) || { name: 'containers' }).name, icon: c.isolation_level === 'strong' ? 'shield' : 'box', title: `${iso.current(n)}. ${iso.meaning(n, iso.levelOf(n))}` });
  out.push(displaysOf(n).length ? { text: 'display', icon: 'display', title: displaysOf(n).join(', ') } : { text: 'headless', title: 'No display' });
  if (c.kvm_jobs) out.push({ text: 'KVM', icon: 'vm', title: 'Hardware virtualisation is usable' });
  if (c.nix) out.push({ text: 'Nix', icon: 'nix', title: `Nix ${c.nix}` });
  return out;
}

function nodeCard(spark, n) {
  const name = h('div', { class: 'card-title truncate' });
  const sub = h('div', { class: 'card-sub truncate' });
  const glyph = h('span', { class: 'node-glyph', 'aria-hidden': 'true' });
  const state = h('span', { class: 'node-card-state' });
  const cpu = h('b', { class: 'num' });
  const mem = meter('Memory', { thin: true });
  const jobs = h('span', { class: 'node-card-jobs' });
  const tags = h('div', { class: 'node-tags' });
  const el = h('a', { class: 'card node-card', href: nodeHref(n) },
    h('div', { class: 'card-head' }, glyph, h('div', { class: 'grow' }, name, sub), state),
    h('div', { class: 'node-card-live' }, spark(n.id, 'cpu', 'CPU load'), h('div', { class: 'node-card-fig' }, cpu, label('CPU'))),
    h('div', { class: 'node-card-use' }, mem, jobs),
    tags);
  const seen = {};
  // Rebuilds a part only when what it shows changed, so a load tick touches
  // two text nodes and a width.
  const part = (key, sig, build) => { if (seen[key] !== sig) { seen[key] = sig; build(); } };
  el.update = (node, selected) => {
    const c = capsOf(node);
    const l = loadOf(node);
    const st = nodeState(node);
    el.dataset.state = st.key;
    el.classList.toggle('is-active', selected);
    if (selected) el.setAttribute('aria-current', 'true'); else el.removeAttribute('aria-current');
    part('name', node.name, () => { name.textContent = node.name; });
    part('glyph', osMark(c) + nodeIcon(node), () => fill(glyph, nodeGlyph(node)));
    part('state', st.key, () => fill(state, pill(st.text, st.tone)));
    part('sub', [nodeIcon(node), c.maker, c.model, c.os_version, c.os, c.arch, node.online, node.last_seen].join('|'), () => fill(sub,
      osMark(c) ? kindIcon(node) : null, makerIcon(node),
      node.online ? null : [timeEl(node.last_seen, { prefix: 'last seen ' }), ' · '],
      [c.os_version || osName(node), c.arch].filter(Boolean).join(' · ')));
    cpu.textContent = node.online ? fmtPercent(l.cpu_percent) : '–';
    if (node.online && c.memory_bytes) mem.update((l.memory_used_bytes / c.memory_bytes) * 100, { valueText: fmtBytesOf(l.memory_used_bytes, c.memory_bytes, { digits: 0 }) });
    else mem.update(node.online ? -1 : 0, { valueText: c.memory_bytes ? fmtBytes(c.memory_bytes, 0) : 'unknown', tone: 'muted' });
    const running = node.online ? l.running_jobs || 0 : 0;
    part('jobs', running, () => fill(jobs, running ? tag(plural(running, 'job'), { tone: 'live', icon: 'activity' }) : h('span', { class: 'xs faint' }, 'no jobs')));
    part('tags', JSON.stringify(c), () => {
      const all = cardBadges(node);
      const shown = all.length > CARD_BADGES ? all.slice(0, CARD_BADGES - 1) : all;
      fill(tags, shown.map((b) => tag(b.text, b)), all.length > shown.length ? tag(`+${all.length - shown.length}`, { title: all.slice(shown.length).map((b) => b.text).join(', ') }) : null);
    });
  };
  return el;
}

function fleetList(s, spark, getSelected) {
  const sub = h('div', { class: 'page-sub' });
  const figure = (name) => {
    const value = h('span');
    const of = h('span', { class: 'xs faint truncate' });
    const unit = h('small');
    return { el: h('div', { class: 'fleet-total' }, label(name), h('b', { class: 'num' }, value, unit), of), set(v, rest, u = '') { value.textContent = v; of.textContent = rest; unit.textContent = u; } };
  };
  const tOnline = figure('Online');
  const tCores = figure('Cores');
  const tMemory = figure('Memory');
  const tJobs = figure('Jobs');
  const totals = h('div', { class: 'fleet-totals', role: 'group', aria: { label: 'Fleet totals' } }, tOnline.el, tCores.el, tMemory.el, tJobs.el);
  const host = h('div', { class: 'fleet-cards' });
  const ownCard = can('instance.manage') ? serverCard(s, spark) : null;
  const scroller = h('div', { class: 'fleet-scroll' },
    h('header', { class: 'page-head fleet-head' },
      h('div', { class: 'grow' }, h('h1', { class: 'page-title' }, major('Fleet')), sub),
      can('nodes.enrol') ? button('Add a node', { icon: 'plus', kind: 'primary', onclick: () => openEnrol() }) : null),
    ownCard, totals, can('instance.manage') ? installList(s) : null, host);
  pullToRefresh(scroller, () => data.refresh('nodes', 'installs', ...(ownCard ? ['server'] : [])));

  const online = h('div', { class: 'node-list' });
  const offlineLabel = h('div', { class: 'label fleet-group' }, 'Offline');
  const offline = h('div', { class: 'node-list' });
  const none = !can('nodes.enrol') ? empty('fleet', 'No machine is shared with you', 'Machines appear here as soon as their owner or an administrator shares them with you.') : empty('fleet', 'No machine yet. Yes, you can.', 'A node is any machine that lends cores, memory or a GPU to your agents. Add one and its capabilities show up here.',
    button('Add a node', { icon: 'plus', onclick: () => openEnrol() }));

  const render = () => {
    const list = data.nodes.value;
    const t = fleetTotals(list);
    sub.textContent = list.length ? `${plural(list.length, 'machine')} lending compute` : 'Machines that lend compute to your agents';
    tOnline.set(String(t.online), `of ${t.nodes}`);
    tCores.set(fmtCores(t.lentCores), `of ${t.threads} lent`);
    tMemory.set(gib(t.lentMemory), `of ${gib(t.memory)} lent`, 'GiB');
    tJobs.set(String(t.jobs), 'running');
    totals.hidden = !list.length;
    none.hidden = list.length > 0;
    const selected = getSelected();
    if (ownCard) ownCard.select(selected === SERVER_ID);
    const paint = (el, n) => el.update(n, selected === n.id);
    const make = (n) => { const el = nodeCard(spark, n); paint(el, n); return el; };
    const off = list.filter((n) => !n.online);
    reconcile(online, list.filter((n) => n.online), (n) => n.id, make, paint);
    reconcile(offline, off, (n) => n.id, make, paint);
    offlineLabel.hidden = !off.length;
  };

  gate(s, host, data.stateOf('nodes'), {
    loading: () => h('div', { class: 'node-list', role: 'status', aria: { label: 'Loading nodes' } }, Array.from({ length: 3 }, () => h('div', { class: 'skel node-card-skel' }))),
    retry: () => { data.need('nodes').catch(() => {}); },
    content: () => { fill(host, none, online, offlineLabel, offline); render(); },
  });
  s.on(data.nodes, () => { if (host.contains(online)) render(); });
  return { el: scroller, render };
}

// --------------------------------------------------------- fleet overview

/** The detail pane when nothing is selected: what the fleet adds up to. */
function overview(s) {
  const tile = (name) => {
    const value = h('span');
    const small = h('small');
    return { el: h('div', { class: 'stat' }, label(name), h('div', { class: 'stat-value' }, value, small)), set(v, rest) { value.textContent = v; small.textContent = rest; } };
  };
  const cpu = tile('CPU load');
  const mem = tile('Memory in use');
  const gpu = tile('GPUs online');
  const lent = tile('Cores lent');
  const coreUse = meter('Cores in use by jobs', { warnAt: 101, dangerAt: 101 });
  const memUse = meter('Memory in use by jobs', { warnAt: 101, dangerAt: 101 });
  const gpuSec = section('Graphics');
  const gpuList = h('div', { class: 'list boxed' });
  const gpuNone = h('p', { class: 'small muted' }, 'No online node has a GPU. Jobs that need one will wait.');
  gpuSec.append(gpuList, gpuNone);
  const canSec = section('What the fleet can run');
  const can = h('div', { class: 'node-tags' });
  canSec.append(h('p', { class: 'small muted fleet-lead' }, 'Jobs are placed by matching what they need against these, across the nodes that are online.'), can);
  const careSec = section('Needs a look');
  const care = h('div', { class: 'list boxed' });
  const careNone = h('p', { class: 'small muted' }, 'Every node is online and lending.');
  careSec.append(care, careNone);
  const capSec = section('Lent to agents');
  capSec.append(h('div', { class: 'card fleet-capacity' }, coreUse, memUse));

  const el = h('div', { class: 'page' }, h('div', { class: 'page-inner fleet-overview' },
    h('header', { class: 'page-head' }, h('div', { class: 'grow' }, h('h2', { class: 'page-title' }, major('Overview')),
      h('div', { class: 'page-sub' }, 'Choose a node to set its limits, follow its load and see its jobs.'))),
    h('div', { class: 'stats' }, cpu.el, mem.el, gpu.el, lent.el),
    capSec, gpuSec, canSec, careSec));

  const gpuRow = (g) => {
    const m = meter('Utilisation', { thin: true });
    const glyph = h('span', { class: 'node-glyph', 'aria-hidden': 'true' });
    const title = h('div', { class: 'row-title' });
    const sub = h('div', { class: 'row-sub' });
    const row = h('a', { class: 'row', href: nodeHref(g.node) }, glyph, h('div', { class: 'row-body' }, title, sub), h('div', { class: 'fleet-gpu-meter' }, m));
    let mark = null;
    row.update = (x) => {
      if (mark !== chipMark(x.gpu)) { mark = chipMark(x.gpu); fill(glyph, markOr(mark, 'gpu')); }
      title.textContent = gpuShort(x.gpu);
      sub.textContent = [x.node.name, x.gpu.vram_bytes ? `${fmtBytes(x.gpu.vram_bytes, 0)} VRAM` : null, apisOf(x.gpu).map(apiName).join(', ')].filter(Boolean).join(' · ');
      m.update(x.load ? x.load.util_percent : -1);
    };
    row.update(g);
    return row;
  };
  const careRow = (c) => {
    const row = h('a', { class: 'row', href: nodeHref(c.node) }, h('span', { class: 'node-glyph', 'aria-hidden': 'true' }, icon(c.icon)),
      h('div', { class: 'row-body' }, h('div', { class: 'row-title' }, c.node.name), h('div', { class: 'row-sub' }, c.text, c.time ? timeEl(c.time) : null)),
      icon('chevron-right', { cls: 'chev' }));
    return row;
  };

  s.watch([data.nodes], (list) => {
    const t = fleetTotals(list);
    const on = list.filter((n) => n.online);
    cpu.set(t.threads ? fmtPercent((t.cpuBusy / t.threads) * 100) : '–', t.threads ? `of ${t.threads} threads` : '');
    mem.set(t.memory ? gib(t.memoryUsed) : '–', t.memory ? `of ${fmtBytes(t.memory, 0)}` : '');
    gpu.set(String(t.gpus), t.vram ? `${fmtBytes(t.vram, 0)} VRAM` : '');
    lent.set(fmtCores(t.lentCores), `of ${t.threads} threads`);
    coreUse.update(t.lentCores ? (t.jobCores / t.lentCores) * 100 : 0, { valueText: `${fmtCores(t.jobCores)} of ${fmtCores(t.lentCores)} cores` });
    memUse.update(t.lentMemory ? (t.jobMemory / t.lentMemory) * 100 : 0, { valueText: `${gib(t.jobMemory)} of ${gib(t.lentMemory)} GiB` });

    const gpus = on.flatMap((n) => gpusOf(n).map((g, i) => ({ key: `${n.id}/${i}`, node: n, gpu: g, load: (loadOf(n).gpus || [])[i] })));
    reconcile(gpuList, gpus, (g) => g.key, gpuRow, (row, g) => row.update(g));
    gpuList.hidden = !gpus.length;
    gpuNone.hidden = gpus.length > 0;

    const count = new Map();
    const add = (text, ic, mark) => count.set(text, { n: (count.get(text)?.n || 0) + 1, icon: ic, mark });
    for (const n of on) {
      const c = capsOf(n);
      add(`${osName(n)} ${c.arch || ''}`.trim(), nodeIcon(n), c.os === 'linux' ? 'linux' : osMark(c));
      if (c.isolation === 'container') add('containers', 'box');
      if (c.kvm_jobs) add('KVM', 'vm');
      if (c.nix) add('Nix', 'nix');
      if (displaysOf(n).length) add('display', 'display');
      for (const api of new Set(gpusOf(n).flatMap(apisOf))) add(apiName(api), 'gpu');
    }
    const sig = JSON.stringify([...count]);
    if (can.dataset.sig !== sig) {
      can.dataset.sig = sig;
      fill(can, count.size ? [...count].sort((a, b) => b[1].n - a[1].n).map(([text, v]) => tag(`${text} ×${v.n}`, { icon: v.icon, mark: v.mark, title: `${plural(v.n, 'node')} online` })) : h('span', { class: 'small muted' }, 'Nothing while no node is online.'));
    }

    const cares = [];
    for (const n of list) {
      if (!n.online) cares.push({ key: `${n.id}/offline/${n.last_seen}`, node: n, icon: 'offline', text: 'Offline, last seen ', time: n.last_seen });
      else if (grantOf(n).paused) cares.push({ key: `${n.id}/paused`, node: n, icon: 'pause', text: 'Paused: no jobs start here and running ones are frozen' });
      else if (iso.refusal(n)) cares.push({ key: `${n.id}/refuses`, node: n, icon: 'alert', text: `No jobs start here: ${iso.refusal(n)}` });
      else if (shortOf(n)) cares.push({ key: `${n.id}/short/${shortOf(n)}`, node: n, icon: 'database', text: shortCare(shortOf(n)) });
      if (n.online && loadOf(n).on_battery) cares.push({ key: `${n.id}/battery`, node: n, icon: 'battery', text: 'Running on battery' });
      if (n.online && !capsOf(n).hard_limits && !capsOf(n).ends_at_memory_limit) cares.push({ key: `${n.id}/advisory`, node: n, icon: 'info', text: 'Limits are advisory: this machine cannot enforce them' });
      const update = n.online && updateCare(n);
      if (update) cares.push({ key: `${n.id}/${update.key}`, node: n, icon: 'info', text: update.text });
    }
    reconcile(care, cares, (c) => c.key, careRow);
    care.hidden = !cares.length;
    careNone.hidden = cares.length > 0;
  });
  return el;
}

// ------------------------------------------------------------ node detail

/** Asks for another name. The certificate and everything else goes by the ID. */
function openRename(n) {
  return sheet({ title: `Rename ${n.name}` }, (close) => {
    const name = h('input', { class: 'input', type: 'text', value: n.name, maxlength: 63, required: true, autocomplete: 'off', autocapitalize: 'off', spellcheck: 'false', autofocus: true });
    const err = h('div');
    const ok = h('button', { class: 'btn btn-primary', type: 'button', onclick: () => form.requestSubmit() }, 'Save');
    const form = h('form', { novalidate: true }, field('Name', name, 'Agents and you use it to pick this machine, as in galactus run --on NAME. The old name stops working at once; the machine’s own host name stays.'), err);
    form.addEventListener('submit', (e) => {
      e.preventDefault();
      busy(ok, async () => {
        const next = name.value.trim();
        const problem = nodeNameProblem(next);
        if (problem) throw new Error(problem);
        if (next !== n.name) {
          await api.nodes.rename(n.id, next);
          data.nodes.patch(n.id, { name: next });
          toast(`${n.name} is now ${next}`, { tone: 'ok' });
        }
        close(true);
      }, err);
    });
    return { body: form, foot: [button('Cancel', { kind: 'ghost', onclick: () => close() }), ok] };
  });
}

function detailHead(n) {
  const title = h('h1', { class: 'page-title truncate', tabindex: '-1' });
  const glyph = h('span', { class: 'node-glyph node-glyph-lg', 'aria-hidden': 'true' });
  const rename = mayManage('node', n.id) ? iconButton('edit', 'Rename this node', { onclick: () => openRename(findNode(n.id) || n) }) : null;
  const pills = h('div', { class: 'node-pills' });
  const meta = h('dl', { class: 'node-meta' });
  const el = h('header', { class: 'page-head node-head' }, h('div', { class: 'grow' },
    h('a', { class: 'back', href: '/nodes' }, icon('chevron-left'), major('Fleet')),
    h('div', { class: 'node-title' }, glyph, title, rename, pills),
    meta));
  let sig = '';
  el.update = (node) => {
    const c = capsOf(node);
    const l = loadOf(node);
    const whose = ownerTag('node', node.id);
    const next = JSON.stringify([whose && whose.textContent, node.name, nodeIcon(node), node.online, node.limits?.paused, shortOf(node), l.on_battery, c.is_vm, c.maker, c.model, c.os_version, c.os, c.arch, c.kernel, node.helper_version, node.enrolled_at, node.online ? '' : node.last_seen, updateLine(node), l.updating, c.isolation, iso.isolationWarning(node)]);
    if (next === sig) return;
    sig = next;
    const warn = iso.isolationWarning(node);
    title.textContent = node.name;
    fill(glyph, nodeGlyph(node));
    fill(pills,
      node.online ? pill('Online', 'ok') : pill('Offline', 'muted'),
      node.limits?.paused ? pill('Paused', 'warning') : null,
      node.online && shortOf(node) ? pill(`Short of ${shortOf(node)}`, 'warning') : null,
      node.online && l.updating ? pill('Updating', 'muted') : null,
      node.online && l.on_battery ? pill('On battery', 'warning') : null,
      whose,
      c.is_vm ? tag('virtual machine', { icon: 'vm' }) : null,
      warn ? tag(warn.text, { tone: 'warning', icon: 'alert', title: warn.title }) : null);
    const item = (name, value) => h('div', null, h('dt', { class: 'label' }, name), h('dd', null, value));
    fill(meta,
      computerName(c) ? item('Computer', [makerIcon(node), computerName(c)]) : null,
      item('System', [osMark(c) ? kindIcon(node) : null, [c.os_version || osName(node), c.arch].filter(Boolean).join(' · ')]),
      item('Kernel', c.kernel || 'unknown'),
      item('Helper', node.helper_version ? `galactus-node ${node.helper_version}` : 'unknown'),
      updateLine(node) ? item('Helper updates', updateLine(node)) : null,
      item('Enrolled', timeEl(node.enrolled_at)),
      item('Last seen', node.online ? 'connected now' : timeEl(node.last_seen)));
  };
  el.update(n);
  el.focusTitle = () => title.focus({ preventScroll: true });
  return el;
}

function loadSection(spark, n) {
  const sec = section('Live load');
  const tile = (name, field, labelText) => {
    const value = h('span');
    const sub = h('div', { class: 'xs muted truncate' });
    const el = h('div', { class: 'card load-tile' }, label(name), h('div', { class: 'stat-value' }, value), sub, spark(n.id, field, labelText, { tall: true }));
    return { el, set(v, rest) { value.textContent = v; sub.textContent = rest; } };
  };
  const cpu = tile('CPU', 'cpu', 'CPU load');
  const mem = tile('Memory', 'mem', 'Memory use');
  const gpus = gpusOf(n);
  const gpu = gpus.length ? tile(gpus.length > 1 ? 'GPU (busiest)' : 'GPU', 'gpu', 'GPU utilisation') : null;
  const grid = h('div', { class: 'load-grid' }, cpu.el, mem.el, gpu && gpu.el);
  // One utilisation and one VRAM bar per GPU; a sparkline each would need
  // per-GPU history, which data.js does not keep.
  const perGpu = gpus.map((g) => ({ g, util: meter('Utilisation', { thin: true }), vram: meter('VRAM', { thin: true }) }));
  const gpuCard = perGpu.length ? h('div', { class: 'card gpu-loads' }, perGpu.map((p) => h('div', { class: 'gpu-load' },
    h('div', { class: 'gpu-load-name' }, icon('gpu'), h('span', { class: 'truncate' }, gpuShort(p.g))), p.util, p.vram))) : null;
  sec.append(...[grid, gpuCard].filter(Boolean));
  sec.update = (node) => {
    const c = capsOf(node);
    const l = loadOf(node);
    const cp = cpuOf(node);
    if (!node.online) {
      cpu.set('–', 'offline');
      mem.set('–', 'offline');
      if (gpu) gpu.set('–', 'offline');
    } else {
      cpu.set(fmtPercent(l.cpu_percent), cp.threads ? `${cp.cores || cp.threads} cores · ${cp.threads} threads` : '');
      mem.set(c.memory_bytes ? fmtPercent((l.memory_used_bytes / c.memory_bytes) * 100) : 'unknown', c.memory_bytes ? fmtBytesOf(l.memory_used_bytes, c.memory_bytes, { digits: 0, sep: ' of ' }) : '');
      const gl = l.gpus || [];
      if (gpu) gpu.set(gl.length ? fmtPercent(Math.max(...gl.map((x) => x.util_percent || 0))) : 'unknown', gpus.length > 1 ? plural(gpus.length, 'GPU') : gpuShort(gpus[0]));
    }
    perGpu.forEach((p, i) => {
      const x = node.online ? (l.gpus || [])[i] : null;
      p.util.update(x ? x.util_percent : -1);
      if (x && p.g.vram_bytes) p.vram.update((x.vram_used_bytes / p.g.vram_bytes) * 100, { valueText: fmtBytesOf(x.vram_used_bytes, p.g.vram_bytes, { digits: 0 }) });
      else p.vram.update(-1, { valueText: p.g.vram_bytes ? fmtBytes(p.g.vram_bytes, 0) : 'unknown' });
    });
  };
  sec.update(n);
  return sec;
}

/**
 * The limit controls. Local edits win while the user is touching a control
 * or a save is on its way; the server's value is taken again once things
 * have settled, so a live `node` event never pulls a slider from under a
 * finger.
 */
function limitsSection(s, n) {
  const id = n.id;
  const threads = cpuOf(n).threads || 0;
  const total = capsOf(n).memory_bytes || 0;
  const known = threads > 0 && total > 0;
  // Zero means "use the helper's default" on the wire, so the sliders stop
  // one step above it; Pause is how nothing is lent.
  const keep = reserveOf(threads, total);
  const most = total - keep.memory;
  const coreMax = Math.max(0.5, Math.floor((threads - keep.cores) * 2) / 2);
  const memStep = total / GiB <= 17 ? 0.5 : 1;
  const memMax = Math.max(memStep, Math.floor(most / GiB / memStep) * memStep);
  // The top of the slider is all that can be lent, not the rounded-down figure.
  const toBytes = (v) => (v >= memMax && total ? most : Math.round(v * GiB));
  const fromBytes = (b) => clamp(Math.round(b / GiB / memStep) * memStep, memStep, memMax);
  const fromCores = (c) => clamp(Math.round(c * 2) / 2, 0.5, coreMax);

  let node = n;
  let dirty = false;
  let holding = false;
  let inflight = 0;
  let seq = 0;
  let fade = 0;

  const status = h('div', { class: 'limit-status small', role: 'status', aria: { live: 'polite' } });
  const error = h('div');
  const setStatus = (kind, text) => {
    clearTimeout(fade);
    status.dataset.kind = kind;
    fill(status, kind === 'saving' ? h('span', { class: 'spinner' }) : kind === 'applied' ? icon('check') : null, text || '');
    if (kind === 'applied') fade = setTimeout(() => { status.dataset.kind = 'idle'; }, 2600);
  };
  s.add(() => clearTimeout(fade));

  const coreHint = h('span', { class: 'small muted' });
  const memHint = h('span', { class: 'small muted' });
  const coreUse = meter('In use by jobs', { thin: true, warnAt: 101, dangerAt: 101 });
  const memUse = meter('In use by jobs', { thin: true, warnAt: 101, dangerAt: 101 });

  const draft = () => ({ cores: cores.get(), memory_bytes: toBytes(mem.get()), paused: pause.input.checked });
  const describe = () => {
    const d = draft();
    const g = grantOf(node);
    const l = loadOf(node);
    const fresh = !dirty;
    coreHint.textContent = `${fmtCores(d.cores)} of ${threads || '?'} threads${fresh && g.defaultCores ? ' · helper default, half the machine' : ''}`;
    memHint.textContent = `${gib(d.memory_bytes)} of ${total ? fmtBytes(total, 0) : '?'}${fresh && g.defaultMemory ? ' · helper default, half the machine' : ''}`;
    const jc = node.online ? l.job_cores || 0 : 0;
    const jm = node.online ? l.job_memory_bytes || 0 : 0;
    // Over the limit is legal (running jobs are squeezed, nothing new starts) but worth seeing.
    coreUse.update(d.cores ? (jc / d.cores) * 100 : 0, { valueText: `${fmtCores(jc)} of ${fmtCores(d.cores)} cores`, tone: jc > d.cores + 0.01 ? 'warning' : '' });
    memUse.update(d.memory_bytes ? (jm / d.memory_bytes) * 100 : 0, { valueText: `${gib(jm)} of ${gib(d.memory_bytes)} GiB`, tone: jm > d.memory_bytes ? 'warning' : '' });
    box.dataset.paused = String(d.paused);
  };
  const fromServer = () => {
    const g = grantOf(node);
    cores.set(fromCores(g.cores));
    mem.set(fromBytes(g.memory));
    pause.input.checked = g.paused;
    describe();
  };
  const settle = () => { if (!dirty && !holding && !inflight) fromServer(); };

  const save = debounce(async () => {
    const want = draft();
    const have = node.limits || {};
    if (have.cores === want.cores && have.memory_bytes === want.memory_bytes && !!have.paused === want.paused) { dirty = false; settle(); return; }
    const mine = ++seq;
    inflight++;
    error.replaceChildren();
    setStatus('saving', 'Applying…');
    let failed = null;
    try {
      await api.nodes.setLimits(id, want);
      // The `node` event will say the same; until it does the rest of the
      // screen (card, totals) should not show the old grant.
      data.nodes.patch(id, { limits: { ...(findNode(id) || node).limits, ...want } });
    } catch (err) {
      failed = err;
    }
    inflight--;
    // A newer edit is already on its way: its result is the one that counts.
    if (mine !== seq || save.pending()) return;
    dirty = false;
    if (failed) {
      setStatus('idle');
      fill(error, h('p', { class: 'inline-error', role: 'alert' }, `Not applied, so the controls are back to what the node has. ${errMsg(failed)}`));
      holding = false;
      fromServer();
      return;
    }
    setStatus('applied', node.online ? 'Applied' : 'Saved, applies when the node reconnects');
    settle();
  }, 350);
  // Leaving within the debounce must not drop the last change.
  s.add(() => save.flush());

  const edited = (now) => {
    dirty = true;
    describe();
    save();
    if (now) save.flush();
  };
  const cores = slider({ min: 0.5, max: coreMax, step: 0.5, value: 0.5, unit: 'cores', label: 'Cores the agent may use', format: fmtCores, oninput: () => edited(false), onchange: () => edited(true) });
  const mem = slider({ min: memStep, max: memMax, step: memStep, value: memStep, unit: 'GiB', label: 'Memory the agent may use', format: (v) => String(v), oninput: () => edited(false), onchange: () => edited(true) });
  const pause = toggle(false, () => edited(true), 'Pause this node');
  if (!known) { cores.disable(true); mem.disable(true); }

  const control = (title, ctl, hint, use) => {
    const el = h('div', { class: 'limit-ctl' }, h('div', { class: 'limit-top' }, h('span', { class: 'setting-title' }, title), hint), ctl, use);
    // Pressing and typing both count as "the user is here".
    el.addEventListener('pointerdown', () => { holding = true; });
    el.addEventListener('focusin', (e) => { if (e.target.type === 'number') holding = true; });
    el.addEventListener('focusout', () => { holding = false; settle(); });
    return el;
  };
  const release = () => { if (holding) { holding = false; settle(); } };
  s.listen(window, 'pointerup', release);
  s.listen(window, 'pointercancel', release);

  const box = h('div', { class: 'card node-limits' },
    control('Cores the agent may use', cores, coreHint, coreUse),
    control('Memory', mem, memHint, memUse),
    setting('Pause this node', 'No new jobs start here and running ones are frozen until you resume.', pause));
  const kept = h('p', { class: 'small muted' }, `${fmtCores(keep.cores)} ${keep.cores === 1 ? 'core' : 'cores'} and ${gib(keep.memory)} GiB always stay with the machine, so that it keeps running at the highest setting. If its memory runs out all the same, it gets no new jobs, and then the job that holds the most is ended.`);
  kept.hidden = !known;
  const advisory = note('Limits are advisory on this machine. It has no way to enforce them, so jobs are scheduled within them but a job can use more than it was given.', { tone: 'warning', icon: 'alert' });
  const ends = note('This system does not enforce limits itself. The helper ends a job that holds more memory than it was given, so that it cannot slow the machine down; cores are shared out but not enforced.');
  const unknown = note('This node has not reported its hardware yet, so there is nothing to divide. The controls unlock when it connects.');
  unknown.hidden = known;

  const sec = section('Limits', { actions: status });
  sec.append(box, kept, error, advisory, ends, unknown);
  sec.update = (next) => {
    node = next;
    const c = capsOf(node);
    advisory.hidden = !!c.hard_limits || !!c.ends_at_memory_limit || !known;
    ends.hidden = !!c.hard_limits || !c.ends_at_memory_limit || !known;
    if (!dirty && !holding && !inflight) fromServer(); else describe();
  };
  sec.update(n);
  return sec;
}

/**
 * The isolation level. The choice is saved at once; one that would leave the
 * node without jobs is asked about first.
 */
function isolationSection(s, n) {
  const sec = section('Isolation');
  const host = h('div', { class: 'card node-isolation' });
  const error = h('div');
  sec.append(host, error);
  let node = n;
  let sig = '';
  const choose = async (level, seg) => {
    error.replaceChildren();
    const why = iso.unavailable(node, level);
    if (why && !(await confirm({ title: 'This node would run no jobs', message: `This level does not work on ${node.name}: ${why}.`, detail: 'Until that is solved or you choose another level, every job is refused there.', confirmLabel: 'Choose it anyway' }))) {
      seg.set(iso.levelOf(node));
      return;
    }
    // The grant is sent as it is; a level alone is not a request of its own.
    const want = { ...(findNode(node.id) || node).limits, isolation: level };
    try {
      await api.nodes.setLimits(node.id, want);
      data.nodes.patch(node.id, { limits: want });
      toast(node.online ? 'Applies to every job that starts from now on' : 'Saved, applies when the node reconnects', { tone: node.online ? 'ok' : 'info' });
    } catch (err) {
      if (!s.alive) return;
      seg.set(iso.levelOf(node));
      fill(error, h('p', { class: 'inline-error', role: 'alert' }, `Not changed. ${errMsg(err)}`));
    }
  };
  sec.update = (next) => {
    node = next;
    const c = capsOf(node);
    const level = iso.levelOf(node);
    const now = JSON.stringify([level, iso.ownerLevel(node), iso.knowsLevels(node), c.isolation_unavailable, c.jobs_refused, c.os, c.isolation, c.container_rt]);
    if (now === sig) return;
    sig = now;
    if (!iso.knowsLevels(node)) {
      fill(host, h('p', { class: 'small muted' }, `Now: ${iso.current(node)}. This helper is too old to change it from here; update it on the machine.`));
      return;
    }
    const options = iso.choices(node);
    const seg = segmented(options, level, (v) => choose(v, seg), { label: 'Isolation of jobs', block: true });
    const why = c.jobs_refused || '';
    fill(host, seg,
      h('p', { class: 'small isolation-meaning' }, iso.meaning(node, level)),
      iso.isolated(node) ? h('p', { class: 'small muted' }, `In use: ${iso.current(node)}.${(iso.runtime(node) || {}).name === 'bubblewrap' ? ' The helper brings it along; podman does not work on this machine.' : ''}`) : null,
      why ? note(`No jobs run here. ${why}`, { tone: 'warning', icon: 'alert' }) : null,
      h('p', { class: 'small muted' }, options.length < 2 ? 'The machine’s owner requires this level. ' : 'You can go as low as the machine’s owner allows. ', 'The least is set on the machine, for example with ', mono('galactus-node config --isolation=none'), '.'));
  };
  sec.update(n);
  return sec;
}

function yesNo(v, detail) {
  return h('span', { class: ['yes-no', !v && 'faint'] }, icon(v ? 'check' : 'x'), v ? detail || 'Yes' : 'No');
}

const kv = (rows) => h('dl', { class: 'kv' }, rows.filter((r) => r && r[1] != null && r[1] !== '').map(([k, v]) => [h('dt', null, k), h('dd', null, v)]));
const capCard = (title, ic, ...body) => h('div', { class: 'card cap-card' }, h('div', { class: 'cap-head' }, typeof ic === 'string' ? icon(ic) : ic, label(title)), body);
const mono = (text) => h('span', { class: 'mono' }, text);

function flagTags(flags) {
  const notable = flags.filter((f) => NOTABLE_FLAGS.has(f));
  const first = notable.length ? notable : flags.slice(0, 8);
  const rest = flags.filter((f) => !first.includes(f));
  const host = h('div', { class: 'node-tags' }, first.map((f) => tag(f)));
  if (rest.length) {
    const more = h('button', { class: 'btn btn-sm btn-ghost flag-more', type: 'button', aria: { expanded: 'false' } }, `Show all ${flags.length}`);
    more.addEventListener('click', () => {
      const open = more.getAttribute('aria-expanded') !== 'true';
      more.setAttribute('aria-expanded', String(open));
      more.textContent = open ? 'Show fewer' : `Show all ${flags.length}`;
      fill(host, (open ? [...first, ...rest] : first).map((f) => tag(f)), more);
    });
    host.append(more);
  }
  return host;
}

// What the owner of the machine allows the control plane. It is decided on
// the machine (galactus-node config) and only shown here.
function ownerCard(n) {
  const o = ownerOf(n);
  const where = h('p', { class: 'small muted cap-tags' }, 'Decided on the machine itself with ', mono('galactus-node config'), '. Nothing in this console can loosen it.');
  if (!o) {
    return capCard('What the owner allows', 'shield',
      kv([['Screenshots', yesNo(capsOf(n).screenshots === 'on', 'Allowed')]]),
      h('p', { class: 'small muted cap-tags' }, 'This helper is older than the control plane and does not report its other settings.'));
  }
  return capCard('What the owner allows', 'shield',
    kv([
      ['Screenshots', yesNo(o.allow_screenshots, 'Allowed')],
      ['Tunnels to its own ports', yesNo(o.allow_local_tunnels, 'Allowed')],
      ['Live screen', { view: 'Watch', control: 'Watch and operate' }[o.live_screen] || yesNo(false)],
      ['Its real display for jobs', yesNo(o.allow_display, 'Allowed')],
      ['Least isolation', { none: 'None', auto: 'Auto', standard: 'Standard', strong: 'Strong' }[iso.ownerLevel(n)] || iso.ownerLevel(n)],
      ['Most cores', o.max_cores ? fmtCores(o.max_cores) : 'No cap'],
      ['Most memory', o.max_memory_bytes ? fmtBytes(o.max_memory_bytes) : 'No cap'],
    ]),
    where);
}

function capabilities(n) {
  const c = capsOf(n);
  const cpu = cpuOf(n);
  const sec = section('Capabilities');
  const notes = (c.notes || []).map((t) => note(t));
  const warn = iso.isolationWarning(n);
  if (warn && warn.refuses) {
    notes.unshift(note(`This node takes no jobs. ${warn.title}`, { tone: 'warning', icon: 'alert' }));
  } else if (warn) {
    notes.unshift(note('Not isolated: jobs run as the machine’s user and can read and write everything that user can. Choose a level under Isolation, or None on the machine itself if that is fine here.', { tone: 'warning', icon: 'alert' }));
  }
  const disks = (c.disks || []).map((d) => {
    const used = d.total_bytes ? ((d.total_bytes - d.free_bytes) / d.total_bytes) * 100 : -1;
    const m = meter(d.mount || 'disk', { thin: true });
    m.update(used, { valueText: `${fmtBytes(d.free_bytes)} free of ${fmtBytes(d.total_bytes)}` });
    m.classList.add('disk-meter');
    return h('div', { class: 'node-disk' }, m, h('div', { class: 'node-tags' }, d.fs ? tag(d.fs) : null, tag(d.rotational ? 'spinning disk' : 'solid state')));
  });
  const gpuCards = gpusOf(n).map((g) => capCard(gpuShort(g), markOr(chipMark(g), 'gpu'),
    kv([
      ['Model', g.model],
      ['Vendor', g.vendor],
      ['VRAM', g.vram_bytes ? fmtBytes(g.vram_bytes, 0) + (g.integrated ? ' (shared with the system)' : '') : 'unknown'],
      ['Kind', g.integrated ? 'Integrated' : 'Discrete'],
      ['Driver', g.driver ? mono(g.driver) : 'unknown'],
      ['Render node', g.render_node ? mono(g.render_node) : null],
    ]),
    apisOf(g).length ? h('div', { class: 'node-tags cap-tags' }, apisOf(g).map((a) => tag(g.apis[a] ? `${apiName(a)} ${g.apis[a]}` : apiName(a), { tone: 'accent' }))) : h('p', { class: 'small muted cap-tags' }, 'No graphics or compute API was detected.')));
  const tools = Object.entries(c.tools || {}).sort(([a], [b]) => a.localeCompare(b));
  const displays = displaysOf(n);

  sec.append(
    ...(notes.length ? [h('div', { class: 'cap-notes' }, notes)] : []),
    h('div', { class: 'cap-grid' },
      capCard('Processor', markOr(chipMark(cpu), 'cpu'),
        kv([
          ['Model', cpu.model || 'unknown'],
          ['Vendor', cpu.vendor],
          ['Sockets', cpu.sockets || null],
          ['Cores', cpu.threads ? `${cpu.cores || cpu.threads} cores · ${cpu.threads} threads` : 'unknown'],
          ['Speed', cpu.speed ? h('span', { title: 'Measured by the helper. 1.0 is one core of a Ryzen 7 3800X. Jobs go where most of it is idle.' }, `${cpu.speed.toFixed(1)} per core · ${(cpu.speed_all || 0).toFixed(1)} in all`) : null],
          ['Max clock', cpu.max_mhz ? `${(cpu.max_mhz / 1000).toFixed(2)} GHz` : null],
        ]),
        (cpu.flags || []).length ? h('div', { class: 'cap-tags' }, flagTags(cpu.flags)) : null),
      capCard('Memory', 'memory', kv([
        ['RAM', c.memory_bytes ? fmtBytes(c.memory_bytes) : 'unknown'],
        ['Swap', c.swap_bytes ? fmtBytes(c.swap_bytes) : 'none'],
      ])),
      gpuCards.length ? gpuCards : capCard('Graphics', 'gpu', h('p', { class: 'small muted' }, 'No GPU. Jobs that need one are placed on another node.')),
      capCard('System', markOr(osMark(c), 'settings'), kv([
        ['Computer', computerName(c) || null],
        ['OS', [osName(n), c.os_version].filter(Boolean).join(' · ')],
        ['Kernel', c.kernel ? mono(c.kernel) : null],
        ['Architecture', c.arch ? mono(c.arch) : null],
        ['Hostname', c.hostname ? mono(c.hostname) : null],
        ['Isolation', iso.current(n)],
        ['Containers', yesNo(!!c.container_rt, (iso.runtime(n) || {}).text)],
        ['Hard limits', c.ends_at_memory_limit && !c.hard_limits ? 'Memory only: a job above its limit is ended' : yesNo(!!c.hard_limits, 'Enforced')],
        ['cgroup v2', yesNo(!!c.cgroup_v2)],
        ['KVM', yesNo(!!c.kvm, c.kvm_jobs ? 'Usable' : 'Only once the helper is updated')],
        ['Nix', yesNo(!!c.nix, c.nix)],
        ['Virtual machine', yesNo(!!c.is_vm)],
        ['Battery', yesNo(!!c.has_battery, loadOf(n).on_battery ? 'Yes, in use' : 'Yes, on mains')],
      ])),
      ownerCard(n),
      capCard('Disks', 'disk', disks.length ? disks : h('p', { class: 'small muted' }, 'No disk was reported.')),
      capCard('Displays', 'display', displays.length ? h('div', { class: 'node-tags' }, displays.map((d) => tag(d))) : h('p', { class: 'small muted' }, 'Headless: no display server is running.'),
        c.virtual_display ? h('p', { class: 'small muted' }, 'A job that needs a display gets one of its own here. It shows only what the job draws.') : null),
      capCard('Tools', 'tool', tools.length ? kv(tools.map(([name, ver]) => [mono(name), ver ? mono(ver) : h('span', { class: 'faint' }, 'found')])) : h('p', { class: 'small muted' }, 'No tools that matter for scheduling were found on PATH.'))));
  return sec;
}

function openJobOutput(j) {
  let log = null;
  sheet({ title: 'Job output', size: 'wide', onClose: () => log && log.stop() }, () => {
    log = liveLog((onChunk, signal) => api.jobs.followLogs(j.id, onChunk, { signal }));
    return [h('p', { class: 'mono small muted node-job-cmd' }, (j.argv || []).join(' ')), log];
  });
}

function jobRow(j) {
  const el = h('div', { class: 'row node-job' });
  let sig = '';
  el.update = (job) => {
    const session = job.session_id ? data.sessionTitle(data.sessions.get(job.session_id) || { id: job.session_id }) : '';
    const next = JSON.stringify([job.state, job.ended_at, job.exit, session]);
    if (next === sig) return;
    sig = next;
    const argv = (job.argv || []).join(' ') || '(no command)';
    const active = isActive(job);
    const took = job.exit && job.exit.wall_seconds ? job.exit.wall_seconds : secondsBetween(job.created_at, job.ended_at);
    const cancel = active && mayUse('project', job.project_id) ? h('button', { class: 'btn btn-sm btn-danger-quiet', type: 'button' }, 'Cancel') : null;
    if (cancel) cancel.addEventListener('click', () => busy(cancel, async () => { await api.jobs.cancel(job.id); toast('Cancel requested', { tone: 'ok' }); }));
    fill(el,
      h('div', { class: 'row-body' },
        h('div', { class: 'node-job-argv mono truncate', title: argv }, argv),
        h('div', { class: 'node-job-meta' },
          statePill(job.state),
          job.exit && !active ? tag(`exit ${job.exit.exit_code}`, { tone: job.exit.exit_code === 0 ? 'ok' : 'danger' }) : null,
          !active && took != null ? h('span', null, fmtDuration(took)) : null,
          isZeroTime(job.created_at) ? null : timeEl(job.created_at, { prefix: 'started ' }),
          job.session_id ? h('a', { class: 'truncate', href: `/sessions/${encodeURIComponent(job.session_id)}` }, session) : null),
        job.exit && (job.exit.error || job.exit.reason) ? h('div', { class: 'small muted clamp-2' }, job.exit.error || job.exit.reason) : null),
      h('div', { class: 'node-job-actions' }, cancel, button('Output', { icon: 'terminal', size: 'sm', onclick: () => openJobOutput(job) })));
  };
  el.update(j);
  return el;
}

/**
 * The node's jobs behind one line that says how many there are: whoever opens
 * a node mostly looks for its resources. `fold.open` belongs to the visit, so
 * that a section built anew stays as it was left, and the next visit starts closed.
 */
function jobsSection(s, n, fold) {
  const count = h('span', { class: 'count', hidden: true });
  const setCount = (text) => { count.hidden = !text; count.textContent = text || ''; };
  const details = h('details', { class: 'node-jobs', open: fold.open },
    h('summary', { class: 'section-head' }, icon('chevron-right', { cls: 'twist' }), h('h2', { class: 'section-title' }, major('Jobs', { face: true })), count));
  details.addEventListener('toggle', () => { fold.open = details.open; });
  const host = h('div');
  const list = h('div', { class: 'list boxed' });
  const hint = h('p', { class: 'small muted node-jobs-hint', hidden: true }, 'Jobs of the sessions that are still open, plus everything started while this page is open.');
  details.append(host, hint);
  const fetched = new Map();
  let state = 'loading';
  let shown = '';

  const render = () => {
    if (state === 'loading') return;
    const merged = new Map(fetched);
    for (const j of data.jobs.value) if (j.node_id === n.id) merged.set(j.id, j);
    const node = findNode(n.id);
    const view = jobsView(merged.values(), node && node.online ? loadOf(node).running_jobs || 0 : 0);
    const jobs = view.rows;
    setCount(view.label);
    const want = jobs.length ? 'list' : view.hidden ? 'hidden' : 'empty';
    if (shown !== want) {
      shown = want;
      fill(host, jobs.length ? list
        : view.hidden ? empty('terminal', 'Nothing to show', 'The jobs that run here belong to sessions that are closed or not shared with you.', null, { compact: true })
          : empty('terminal', 'No jobs here yet', 'Commands that agents run on this node appear here, with their output.', null, { compact: true }));
    }
    reconcile(list, jobs, (j) => j.id, jobRow, (el, j) => el.update(j));
  };
  const load = () => {
    state = 'loading';
    shown = '';
    setCount('');
    fill(host, skeleton({ rows: 3 }));
    data.loadOpenJobs().then(() => {
      if (!s.alive) return;
      hint.hidden = false;
      state = 'ready';
      render();
    }).catch((err) => {
      if (!s.alive || (err && err.name === 'AbortError')) return;
      state = 'loading';
      setCount('could not be loaded');
      fill(host, errorBox(err, load, 'The jobs could not be loaded'));
    });
  };
  load();
  s.on(data.jobs, render);
  s.on(data.nodes, render);
  // Rows name the session a job belongs to; titles arrive with the session list.
  data.need('sessions').catch(() => {});
  s.on(data.sessions, render);
  return h('section', { class: 'section' }, details);
}

function screenSection(s, n) {
  const sec = section('Screen');
  if (!displaysOf(n).length) {
    sec.append(h('div', { class: 'card node-shot' }, empty('display', 'No display', capsOf(n).virtual_display ? 'This node is headless, so it has no screen of its own. A program with a window still runs here: its job gets a display of its own, and its session gives you a link to watch and operate it.' : 'This node is headless, so there is no screen to capture. Jobs that need a display are placed on a node that has one.', null)));
    sec.update = () => {};
    return sec;
  }
  const id = n.id;
  let node = n;
  let url = null;
  let blob = null;
  let loading = false;
  let auto = false;
  s.add(() => { if (url) URL.revokeObjectURL(url); });

  const frame = h('div', { class: 'shot-frame' });
  const stamp = h('span', { class: 'small muted grow truncate' });
  const problem = h('div');
  const refresh = iconButton('refresh', 'Refresh screenshot', { onclick: () => take() });
  const full = iconButton('expand', 'Open full size', { onclick: () => openFull() });
  const autoSwitch = toggle(false, (on) => { auto = on; if (on) take(); }, 'Refresh every 5 seconds');
  const bar = h('div', { class: 'shot-bar' }, stamp, refresh, full);
  const autoRow = setting('Refresh every 5 seconds', 'Stops when you leave this node or the tab goes to the background.', autoSwitch);

  const openFull = () => {
    if (!blob) return;
    // Its own URL: a refresh behind the sheet revokes the one in the page.
    const big = URL.createObjectURL(blob);
    sheet({ title: `Screen of ${node.name}`, size: 'xwide', onClose: () => URL.revokeObjectURL(big) }, () => h('img', { class: 'shot-full', src: big, alt: `Screenshot of ${node.name}` }));
  };
  const idle = () => {
    const btn = button('Take screenshot', { icon: 'camera', disabled: !node.online, onclick: () => take() });
    fill(frame, h('div', { class: 'shot-empty' }, icon('camera'), h('p', { class: 'small muted' }, node.online
      ? `Captures what ${node.name} is showing right now (${displaysOf(node).join(', ')}).`
      : 'The node is offline. A screenshot needs it connected.'), btn));
  };
  const sync = () => {
    bar.hidden = !url;
    autoRow.hidden = !url;
    refresh.disabled = loading || !node.online;
    frame.dataset.busy = String(loading);
  };
  async function take() {
    if (loading || !node.online) return;
    loading = true;
    if (!url) fill(frame, h('div', { class: 'shot-empty', role: 'status' }, h('span', { class: 'orbit is-live' }), h('p', { class: 'small muted' }, `Asking ${node.name} for its screen…`)));
    sync();
    try {
      const b = await api.nodes.screenshot(id, { signal: s.abort() });
      if (!s.alive) return;
      const next = URL.createObjectURL(b);
      if (url) URL.revokeObjectURL(url);
      url = next;
      blob = b;
      fill(frame, h('button', { class: 'shot-open', type: 'button', aria: { label: 'Open the screenshot full size' }, onclick: openFull }, h('img', { class: 'shot-img', src: url, alt: `Screenshot of ${node.name}` })));
      fill(stamp, timeEl(new Date().toISOString(), { prefix: 'Captured ' }));
      problem.replaceChildren();
    } catch (err) {
      if (!s.alive || (err && err.name === 'AbortError')) return;
      // Retrying every five seconds against a failing capture helps nobody.
      auto = false;
      autoSwitch.input.checked = false;
      if (url) fill(problem, note(`The refresh failed: ${errMsg(err)}`, { tone: 'danger', icon: 'alert-circle' }));
      else fill(frame, errorBox(err, () => take(), 'The screenshot could not be taken'));
    } finally {
      loading = false;
      if (s.alive) sync();
    }
  }
  s.timer(() => { if (auto && !document.hidden && frame.isConnected) take(); }, 5000);

  const live = h('div', { class: 'node-live' });
  let liveSig = '';
  const paintLive = () => {
    const l = liveScreen(capsOf(node));
    const next = `${l.state}|${node.online}`;
    if (next === liveSig) return;
    liveSig = next;
    const open = l.state === 'view' || l.state === 'control' ? button('Open live', { icon: 'display', size: 'sm', kind: 'primary', disabled: !node.online }) : null;
    if (open) open.addEventListener('click', () => {
      // Opened now: after the request a browser takes it for a pop-up.
      const tab = window.open('', '_blank');
      busy(open, async () => {
        try {
          const p = await api.nodes.openScreen(id);
          if (tab) { tab.opener = null; tab.location.href = api.previews.openURL(p.id); } else window.location.href = api.previews.openURL(p.id);
        } catch (err) { if (tab) tab.close(); throw err; }
      });
    });
    fill(live, setting('Live screen', l.text, open), l.command ? copyField(l.command, { label: 'Command that allows it' }) : null);
  };
  sec.append(h('div', { class: 'card node-shot' }, frame, bar, problem, autoRow, live));
  sec.update = (next) => {
    const was = node.online;
    node = next;
    if (!url && !loading && was !== node.online) idle();
    sync();
    paintLive();
  };
  idle();
  sync();
  paintLive();
  return sec;
}

function removeSection(n, ctx) {
  const sec = section('Remove');
  const btn = button('Remove node…', { icon: 'trash', kind: 'danger-quiet' });
  btn.addEventListener('click', async () => {
    const node = findNode(n.id) || n;
    const running = loadOf(node).running_jobs || 0;
    const ok = await confirm({
      danger: true,
      title: `Remove ${node.name}?`,
      message: `${node.name} is disconnected and its certificate is revoked. ${running ? `${plural(running, 'job')} running on it will fail.` : 'No jobs are running on it.'}`,
      detail: 'This cannot be undone. To lend this machine again, enrol it as a new node with a fresh token.',
      confirmLabel: 'Remove node',
    });
    if (!ok) return;
    await busy(btn, async () => {
      await api.nodes.remove(node.id);
      data.nodes.remove(node.id);
      toast(`${node.name} was removed`, { tone: 'ok' });
      ctx.navigate('/nodes');
    });
  });
  sec.append(h('div', { class: 'card node-remove' },
    h('div', { class: 'grow' }, h('div', { class: 'setting-title' }, 'Remove this node'), h('div', { class: 'setting-hint' }, 'Revokes its certificate and takes it out of the fleet. Its running jobs fail.')), btn));
  return sec;
}

/** Fills `host` with the detail of one node and keeps it current. */
function nodeDetail(s, host, idOrName, ctx, spark, focus) {
  const jobsFold = { open: false };
  let built = null;
  let missing = false;
  // What the sections are made of: the hardware, and what the user may do with it.
  const sigOf = (n) => JSON.stringify([capsOf(n), level('node', n.id)]);
  const build = (n) => {
    const cs = s.child();
    const head = detailHead(n);
    const load = loadSection(spark, n);
    // Limits, screen, sharing and removal are its owner's.
    const manage = mayManage('node', n.id);
    const limits = manage ? limitsSection(cs, n) : null;
    const isolation = manage ? isolationSection(cs, n) : null;
    const screen = manage ? screenSection(cs, n) : null;
    const share = shareSetting(cs, 'node', n.id, () => (findNode(n.id) || n).name);
    const access = share ? section('Access') : null;
    if (access) access.append(h('div', { class: 'card' }, share));
    fill(host, head, load, manage ? h('div', { class: 'detail-cols' }, limits, screen) : null, isolation, jobsSection(cs, n, jobsFold), access, capabilities(n), manage ? removeSection(n, ctx) : null);
    let { name } = n;
    ctx.setTitle(name, { named: true });
    return { scope: cs, id: n.id, sig: sigOf(n), update(node) { if (node.name !== name) { name = node.name; ctx.setTitle(name, { named: true }); } head.update(node); load.update(node); limits?.update(node); isolation?.update(node); screen?.update(node); }, focus: head.focusTitle };
  };
  s.watch([data.nodes, shares], () => {
    const n = findNode(idOrName);
    if (!n) {
      if (missing) return;
      missing = true;
      if (built) built.scope.dispose();
      built = null;
      ctx.setTitle('Fleet');
      fill(host, h('a', { class: 'back missing-back', href: '/nodes' }, icon('chevron-left'), major('Fleet')),
        empty('fleet', 'This node is not in the fleet', 'It may have been removed, or the link is from another installation.', h('a', { class: 'btn', href: '/nodes' }, 'Back to the fleet')));
      return;
    }
    // What the machine is changed (new hardware report, another node under
    // this name): every section depends on it, so start over.
    if (built && (built.id !== n.id || built.sig !== sigOf(n))) { built.scope.dispose(); built = null; }
    if (built) { built.update(n); return; }
    missing = false;
    built = build(n);
    if (focus) built.focus();
  });
}

// ------------------------------------------------------------- enrolment

/** The "Add a node" flow. Resolves when the sheet closes. */
export function openEnrol() {
  const s = scope();
  return sheet({ title: 'Add a node', onClose: () => s.dispose() }, (close) => {
    const stage = h('div', { class: 'enrol-stage' });
    let ttl = 30;
    let wait = null;

    const step = (num, title, text) => h('li', null, h('span', { class: 'enrol-num', 'aria-hidden': 'true' }, num), h('div', null, h('div', { class: 'setting-title' }, title), h('div', { class: 'setting-hint' }, text)));
    const steps = h('ol', { class: 'enrol-steps' },
      step('1', 'Create a one-time token', 'It lets exactly one machine join, and only while it is valid.'),
      step('2', 'Run the command on that machine', 'The helper runs on Linux, macOS and Windows. The command says what the machine allows: screenshots, tunnels to its own ports and its real display stay off.'),
      step('3', 'It appears here', 'The helper connects outbound only: no port to open, nothing listens on the machine.'));

    const start = (problem) => {
      if (wait) wait.dispose();
      steps.hidden = false;
      const err = h('div');
      const create = button('Create enrolment command', { icon: 'key', kind: 'primary' });
      create.classList.add('btn-block');
      create.addEventListener('click', () => busy(create, async () => {
        // Only nodes that were not there before can be "the new one".
        await data.need('nodes');
        const known = new Set(data.nodes.value.map((n) => n.id));
        const res = await api.nodes.enrolToken(ttl);
        if (s.alive) waiting(res, known, new Date(Date.now() + ttl * 60_000).toISOString());
      }, err));
      fill(stage, problem || null,
        h('div', { class: 'field' }, h('span', { class: 'field-label' }, 'Token is valid for'),
          segmented([{ value: 15, label: '15 min' }, { value: 30, label: '30 min' }, { value: 60, label: '60 min' }], ttl, (v) => { ttl = Number(v); }, { label: 'Token validity', block: true })),
        create, err);
    };

    const waiting = (res, known, expires) => {
      wait = s.child();
      // A control plane older than this dialog returns the command in one
      // piece only.
      const whole = res.command || `galactus-node enrol --token ${res.token}`;
      // What the machine's owner sets as the least; the console can add to it.
      let least = 'standard';
      let current = null;
      const isolationFlag = () => (res.isolation_option ? `${res.isolation_option}=${least}` : least === 'none' || least === 'auto' ? null : res.isolation_flag);
      const line = (then) => `${[res.enrol, ...(res.permission_flags || []), isolationFlag()].filter(Boolean).join(' ')} && ${then}`;
      const variant = (title, hint) => {
        const cmd = h('div');
        const el = h('div', { class: 'field' }, h('span', { class: 'field-label' }, title), cmd, hint ? h('span', { class: 'field-hint' }, hint) : null);
        el.show = (text) => fill(cmd, copyField(text, { wrap: true, label: `Copy command: ${title}` }));
        return el;
      };
      const flags = () => [...(res.permission_flags || []), isolationFlag()];
      const words = (...parts) => parts.flat().filter(Boolean).join(' ');
      const LEAST = {
        none: 'Jobs run directly as your user and reach everything you can. For a machine with nothing to protect.',
        standard: 'Jobs run in a container (Linux) or in macOS’s sandbox, without your files. Where that does not work the node runs no jobs.',
        strong: 'Containers with further walls, and no way to your local network, VPN or display. For a machine with tokens or access to other systems. Linux only: elsewhere the node runs no jobs.',
      };
      const leastText = h('span', { class: 'field-hint' });
      const pickLeast = (v) => { least = v; leastText.textContent = LEAST[v]; if (current) show(); };
      const strictCard = h('div', { class: 'field' },
        h('span', { class: 'field-label' }, 'Isolation of jobs'),
        segmented([{ value: 'none', label: 'None' }, { value: 'standard', label: 'Standard' }, { value: 'strong', label: 'Strong' }], least, pickLeast, { label: 'Isolation of jobs', block: true }),
        leastText);
      // One way per kind of machine; what a control plane older than this
      // dialog does not offer is left out.
      const ways = [];
      // Only where this server can do it, and for administrators.
      const itself = h('div');
      if (can('instance.manage')) api.machines.list().then(({ unavailable }) => {
        if (unavailable || !s.alive) return;
        fill(itself, h('div', { class: 'card enrol-opts' }, setting('Let this server install it',
          'It logs in over SSH with a key it holds, shows you what it would erase, and installs. No other computer is needed, and several can be installed at the same time.',
          button('Start', { icon: 'fleet', onclick: () => { close(); openMachineInstall(); } }))));
      }).catch(() => {});
      const way = (value, label, items, card) => {
        const shown = items.filter(([command]) => command());
        if (shown.length) ways.push({ value, label, items: shown.map(([command, title, hint]) => ({ command, field: variant(title, hint) })), card });
      };
      const background = 'As a background service of your user, with a tray icon. The machine stays awake, also with its lid closed; that one step asks for sudo.';
      way('unix', 'Linux, macOS', [
        [() => res.install && words(res.install, flags()), 'With Nix', background],
        [() => res.script && words(res.script, flags()), 'Without Nix', `${background} Not for NixOS.`],
        [() => !res.install && line(res.service), 'Install as a background service', 'Keeps the node online after logout and reboot, as a service of your user (systemd on Linux, launchd on macOS). Nothing runs as root.'],
      ], strictCard);
      way('windows', 'Windows', [
        [() => res.setup && words(res.setup, res.permission_flags), 'In PowerShell, next to the downloaded program', ['Download ', h('a', { href: 'https://github.com/megakuul/galactus/releases/download/node/galactus-node-windows-amd64.exe', rel: 'noreferrer' }, 'galactus-node-windows-amd64.exe'), '. It installs a service that starts at boot and a tray icon, and switches off sleep, hibernation and the action on closing the lid. Windows asks for administrator rights.']],
        [() => res.msi, 'Or with an installer package (.msi)', ['Download ', h('a', { href: 'https://github.com/megakuul/galactus/releases/download/node/galactus-node-windows-amd64.msi', rel: 'noreferrer' }, 'galactus-node-windows-amd64.msi'), ' and run this next to it, or open it and enter the two values below. It does the same as the program above.']],
        [() => res.msi && res.node_url, 'Node URL'],
        [() => res.msi && res.token, 'Token'],
      ], note(['The Windows downloads are not signed, so Windows warns before the first start: choose “More info”, then “Run anyway”. Smart App Control, where it is on, blocks them. ', h('a', { href: 'https://github.com/megakuul/galactus/blob/main/docs/node-install.md#53-smartscreen-and-an-unsigned-binary', rel: 'noreferrer' }, 'How to check the file first')]));
      way('machine', 'Whole machine', [
        [() => res.machine, 'From any computer with Nix', 'Erases the machine at ADDRESS and installs a minimal NixOS that is only a node: jobs in containers, no sleep, and it updates itself with every new version of Galactus. It must be reachable as root over SSH, for example in a rescue system. The key is the one that logs in, now and afterwards. It asks before it erases anything.'],
      ], itself);
      way('try', 'Just try it', [
        [() => line(res.run), 'Run until I close the terminal', 'The node is online while this runs. Closing the terminal, logging out or a reboot takes it offline.'],
      ], strictCard);
      const chosen = h('div', { class: 'enrol-way' });
      current = ways[0];
      const show = () => { for (const i of current.items) i.field.show(i.command()); };
      const pick = (value) => {
        current = ways.find((w) => w.value === value) || ways[0];
        show();
        fill(chosen, current.card || null, current.items.map((i) => i.field));
      };
      const validity = h('span', { class: 'field-hint' }, 'One of these works, once. Expires in ', countdown(expires, { done: 'a moment' }), '.');
      const parts = !!(res.enrol && res.run && res.service);
      const body = parts
        ? [
          segmented(ways.map(({ value, label }) => ({ value, label })), current.value, pick, { label: 'Kind of machine', block: true }),
          chosen, validity,
          h('p', { class: 'small muted enrol-after' }, 'Enrolling stores an identity on that machine and uses up the token. From then on ', mono('galactus-node run'), ' reconnects without a new one. What the machine allows can only be changed on it, with ', mono('galactus-node config'), '.'),
        ]
        : [h('div', { class: 'field' }, h('span', { class: 'field-label' }, 'Run this on the new machine'), copyField(whole, { wrap: true, label: 'Copy command' }), validity)];
      pickLeast(least);
      if (parts) pick(current.value);
      fill(stage, body,
        h('div', { class: 'enrol-wait', role: 'status' }, h('span', { class: 'orbit is-live' }), h('span', null, 'Waiting for the node to come online…')),
        button('Create a different token', { kind: 'ghost', size: 'sm', onclick: () => start() }));
      const timer = setTimeout(() => start(note('That token expired before a machine used it. Create a new one.', { tone: 'warning', icon: 'hourglass' })), Math.max(0, new Date(expires).getTime() - Date.now()));
      wait.add(() => clearTimeout(timer));
      wait.watch([data.nodes], (list) => {
        const joined = list.find((n) => !known.has(n.id) && n.online);
        if (joined) done(joined);
      });
    };

    const done = (n) => {
      wait.dispose();
      steps.hidden = true;
      const cpu = cpuOf(n);
      const facts = [cpu.threads ? `${cpu.threads} threads` : null, capsOf(n).memory_bytes ? `${fmtBytes(capsOf(n).memory_bytes, 0)} memory` : null, ...gpusOf(n).map(gpuShort)].filter(Boolean).join(', ');
      fill(stage, empty('circle-check', `${n.name} is online`,
        `${[capsOf(n).os_version || osName(n), capsOf(n).arch].filter(Boolean).join(' · ')}${facts ? ` with ${facts}` : ''}. It lends half of itself until you set its limits.`,
        h('a', { class: 'btn btn-primary', href: nodeHref(n) }, 'Open ', n.name)));
    };

    start();
    return [steps, stage];
  });
}

// ------------------------------------------------------------------ view

export function mount(root, params, ctx) {
  const s = scope();
  const spark = sparklines(s);
  let selected;
  let detail = null;

  const list = fleetList(s, spark, () => (selected === SERVER_ID ? selected : selected ? (findNode(selected) || {}).id : null));
  const detailEl = h('div', { class: 'split-detail' });
  const split = h('div', { class: 'split wide-list fleet', dataset: { detail: 'closed' } }, h('div', { class: 'split-list' }, list.el), detailEl);
  root.append(split);
  s.add(() => split.remove());

  const show = (id, focus) => {
    if (detail) detail.dispose();
    detail = s.child();
    selected = id;
    split.dataset.detail = id ? 'open' : 'closed';
    list.render();
    if (!id) {
      ctx.setTitle('Fleet');
      fill(detailEl, overview(detail));
      return;
    }
    const inner = h('div', { class: 'page-inner node-detail' });
    fill(detailEl, h('div', { class: 'page' }, inner));
    if (id === SERVER_ID) {
      ctx.setTitle('This server');
      serverDetail(detail, inner, spark, focus);
      return;
    }
    gate(detail, inner, data.stateOf('nodes'), {
      loading: () => h('div', { class: 'detail-loading' }, skeleton({ rows: 5 })),
      retry: () => { data.need('nodes').catch(() => {}); },
      content: (host) => nodeDetail(detail, host, id, ctx, spark, focus),
    });
  };

  // Escape is "back" from a node, unless something on top owns the key.
  s.listen(document, 'keydown', (e) => {
    if (e.key !== 'Escape' || e.defaultPrevented || !selected) return;
    if (document.querySelector('dialog[open], .popover') || /^(INPUT|TEXTAREA|SELECT)$/.test(e.target.tagName)) return;
    ctx.navigate('/nodes');
  });

  if (can('instance.manage')) followServer(s);
  data.need('nodes').catch(() => {});
  data.need('users', 'shares').catch(() => {});
  show(params.id, false);
  // The command palette leads here to add one.
  const enrol = (query) => { if (query && query.enrol && can('nodes.enrol')) { history.replaceState(null, '', '/nodes'); openEnrol(); } };
  enrol(params.query);

  return {
    update(next) { if (next.id !== selected) show(next.id, true); else if (next.id === SERVER_ID && serverDetail.toHash) serverDetail.toHash(); enrol(next.query); },
    dispose() { s.dispose(); },
  };
}
