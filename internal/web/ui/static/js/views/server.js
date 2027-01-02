// Fleet > This server: the machine Galactus itself runs on. A card on top of
// the list of nodes, and its page. Administrators only (GET /server).

import { h, icon, mount as fill, reconcile } from '../core/dom.js';
import * as data from '../core/data.js';
import { isMissing } from '../core/api.js';
import { button, copyField, empty, errorBox, label, meter, note, pill, section, skeleton, tag, timeEl } from '../ui/kit.js';
import { fmtBytes, fmtBytesOf, fmtPercent } from '../lib/format.js';
import { diskName, diskPercent, diskPurpose, diskTotal, memoryPercent, loadTexts, serverState, sessionsText, since } from '../lib/server.js';
import { commitURL, runningText, shortRev, updateState } from '../lib/server-update.js';
import { diskRoom, diskUsage } from './diskusage.js';

/** The server in place of a node's ID. No node can be called this. */
export const SERVER_ID = '@server';
export const SERVER_HREF = `/nodes/${SERVER_ID}`;

const REFRESH_MS = 10_000;
const HOUR_MS = 3_600_000;

/** Keeps data.server fresh for as long as the scope lives. */
export function followServer(s) {
  const load = () => data.refresh('server');
  data.need('server').catch(() => {});
  s.timer(() => { if (!document.hidden) load(); }, REFRESH_MS);
  s.listen(document, 'visibilitychange', () => { if (!document.hidden) load(); });
}

const points = (field) => () => ((data.server.value || {}).history || []).map((p) => ({ t: new Date(p.time).getTime(), [field]: p[field] }));

export function serverCard(s, spark) {
  const state = h('span', { class: 'node-card-state' });
  const sub = h('div', { class: 'card-sub truncate' });
  const cpu = h('b', { class: 'num' });
  const mem = meter('Memory', { thin: true });
  const disk = meter('Disk', { thin: true });
  const version = h('span', { class: 'truncate' });
  const update = h('span');
  const el = h('a', { class: 'card node-card server-card', href: SERVER_HREF, hidden: true },
    h('div', { class: 'card-head' }, h('span', { class: 'node-glyph', 'aria-hidden': 'true' }, icon('database')),
      h('div', { class: 'grow' }, h('div', { class: 'card-title truncate' }, 'This server'), sub), state),
    h('div', { class: 'node-card-live' }, spark('', 'cpu_percent', 'CPU load', { points: points('cpu_percent'), span: HOUR_MS }), h('div', { class: 'node-card-fig' }, cpu, label('CPU'))),
    h('div', { class: 'server-card-use' }, mem, disk),
    h('div', { class: 'server-card-update' }, version, update));
  const paint = () => {
    const st = data.server.value;
    el.hidden = !st;
    if (!st) return;
    const is = serverState(st);
    fill(state, pill(is.text, is.tone));
    sub.textContent = [st.hostname, sessionsText(st)].filter(Boolean).join(' · ');
    cpu.textContent = fmtPercent(st.cpu_percent);
    mem.update(memoryPercent(st), { valueText: fmtBytesOf(st.memory_used_bytes, st.memory_bytes) });
    const d = diskTotal(st.disks);
    disk.update(d.percent, { valueText: `${fmtBytes(d.free)} free` });
    const up = updateState(st);
    version.textContent = runningText(st);
    fill(update, pill(up.text, up.tone));
  };
  el.select = (on) => {
    el.classList.toggle('is-active', on);
    if (on) el.setAttribute('aria-current', 'true'); else el.removeAttribute('aria-current');
  };
  s.on(data.server, paint);
  paint();
  return el;
}

function diskRow(d) {
  const m = meter(diskName(d), { thin: true });
  const tags = h('div', { class: 'node-tags' });
  const more = h('div', { class: 'server-disk-note' });
  const row = h('div', { class: 'node-disk' }, m, tags, more);
  m.classList.add('disk-meter');
  let sig = '';
  row.update = (x) => {
    const unused = x.use === 'unused';
    m.update(unused ? 0 : diskPercent(x), { valueText: unused ? fmtBytes(x.total_bytes) : `${fmtBytes(x.free_bytes)} free of ${fmtBytes(x.total_bytes)}`, tone: unused ? 'muted' : undefined });
    const next = JSON.stringify([x.use, x.mount, x.note, x.erase, x.grown]);
    if (next === sig) return;
    sig = next;
    fill(tags, tag(diskPurpose(x), { tone: unused ? 'warning' : undefined }), x.mount && x.device ? tag(x.mount) : null);
    fill(more, unused ? h('p', { class: 'small muted' }, x.note, x.erase ? ' To give it to Galactus, run this as root on the server. It deletes everything on that disk; Galactus takes it within five minutes.' : null) : x.note ? h('p', { class: 'small muted' }, x.note) : null,
      x.grown ? h('p', { class: 'small muted' }, `The disk grew: Galactus took the new space from ${fmtBytes(x.grown.from_bytes)} to ${fmtBytes(x.grown.to_bytes)} by itself, `, timeEl(x.grown.at), '.') : null,
      x.erase ? copyField(x.erase, { wrap: true, label: 'Copy the command' }) : null);
  };
  row.update(d);
  return row;
}

/** How Galactus itself is updated on this server. */
function updatePart() {
  const state = h('span');
  const line = h('p', { class: 'grow' });
  const facts = h('dl', { class: 'node-meta' });
  const more = h('div', { class: 'server-update-more' });
  const el = section('Updates of Galactus', { id: 'updates' });
  el.append(h('div', { class: 'card server-update' }, h('div', { class: 'server-update-head' }, line, state), facts, more));
  const commit = (v) => {
    const url = commitURL(v);
    const name = h('code', null, shortRev(v.commit));
    return [url ? h('a', { href: url, target: '_blank', rel: 'noopener noreferrer' }, name) : name, v.committed_at ? [' from ', timeEl(v.committed_at)] : null];
  };
  let sig = '';
  el.update = (st) => {
    const next = JSON.stringify([st.version, st.update]);
    if (next === sig) return;
    sig = next;
    const is = updateState(st);
    const u = st.update || {};
    const cur = u.current;
    fill(state, pill(is.text, is.tone));
    line.textContent = is.line;
    const rows = [
      ['Running', st.version],
      u.phase && u.target && [u.phase === 'reverting' ? 'Not working' : 'New version', commit(u.target)],
      u.phase && u.target && u.phase_since && ['This step began', timeEl(u.phase_since)],
      cur && ['Installed', commit(cur)],
      u.updated_at && ['Last update', timeEl(u.updated_at)],
      u.checked_at && ['Last look', timeEl(u.checked_at)],
      cur && cur.repository && ['Follows', [cur.repository.replace('https://github.com/', ''), cur.branch].filter(Boolean).join(', ')],
      u.failed && ['Failed', [h('code', null, shortRev(u.failed.commit)), ' ', timeEl(u.failed.at)]],
    ].filter(Boolean);
    fill(facts, rows.map(([k, v]) => h('div', null, h('dt', { class: 'label' }, k), h('dd', null, v))));
    const log = (u.failed && u.failed.log) || u.check_error;
    fill(more, log ? h('pre', { class: 'log', tabindex: '0', aria: { label: 'What it said' } }, log) : null,
      u.failed || u.check_error ? [h('p', { class: 'small muted' }, 'All of it, as root on the server:'), copyField('journalctl -u galactus-self-update -n 200', { wrap: true, label: 'Copy the command' })] : null);
  };
  return el;
}

export function serverDetail(s, host, spark, focus) {
  const title = h('h1', { class: 'page-title truncate', tabindex: '-1' }, 'This server');
  const state = h('div', { class: 'node-pills' });
  const meta = h('dl', { class: 'node-meta' });
  const tile = (name, field, labelText) => {
    const value = h('span');
    const sub = h('div', { class: 'xs muted truncate' });
    return {
      el: h('div', { class: 'card load-tile' }, label(name), h('div', { class: 'stat-value' }, value), sub, spark('', field, labelText, { tall: true, points: points(field), span: HOUR_MS })),
      set(v, rest) { value.textContent = v; sub.textContent = rest; },
    };
  };
  const cpu = tile('CPU', 'cpu_percent', 'CPU load');
  const mem = tile('Memory', 'memory_percent', 'Memory use');
  const load = section('The last hour');
  load.append(h('div', { class: 'load-grid' }, cpu.el, mem.el));

  const work = section('Sessions at work');
  const workText = h('div', { class: 'card server-update' });
  work.append(workText);
  let workSig = '';
  const paintWork = (l) => {
    work.hidden = !l;
    const sig = JSON.stringify(l);
    if (!l || sig === workSig) return;
    workSig = sig;
    const t = loadTexts(l);
    fill(workText, h('p', null, h('b', null, t.carries), `, ${l.working} do${l.waiting ? `, ${l.waiting} wait` : ''}.`),
      h('p', { class: 'small muted' }, `Galactus works this out from the free memory: ${t.need}. Further sessions wait and start by themselves, those you write to first.${t.most ? ` At most ${t.most} worked at once in the last ${l.days} days.` : ''}`),
      h('p', { class: 'small muted' }, t.heavy),
      t.programs.length ? h('div', { class: 'node-tags' }, t.programs.map((x) => tag(x))) : null);
  };

  const updates = updatePart();

  const disks = section('Disks', { id: 'disks' });
  const list = h('div', { class: 'card', hidden: true });
  disks.append(h('p', { class: 'small muted fleet-lead' }, 'What is new goes to the disk with the most room. When a disk gets short, Galactus moves files to another one by itself while the sessions go on. The system and the database stay where they are; what is old in them is deleted by itself.'), diskRoom(s), list);

  const usage = section('All disks together');
  usage.append(diskUsage(s), h('p', { class: 'small muted server-usage-note' }, 'Finished sessions are closed and their files deleted by themselves, and you are warned below a limit: ', h('a', { href: '/settings#cleanup' }, 'Settings > Cleanup'), '.'));

  const el = h('div', null,
    h('header', { class: 'page-head node-head' }, h('div', { class: 'grow' },
      h('a', { class: 'back', href: '/nodes' }, icon('chevron-left'), 'Fleet'),
      h('div', { class: 'node-title' }, h('span', { class: 'node-glyph node-glyph-lg', 'aria-hidden': 'true' }, icon('database')), title, state), meta)),
    load, disks, usage, work, updates);

  // A link to a part of the page (the warning about a full disk) stays there
  // while the parts above it load, until the user moves.
  const toHash = () => {
    const at = location.hash && el.querySelector(`[id="${CSS.escape(location.hash.slice(1))}"]`);
    if (!at) return;
    at.scrollIntoView({ block: 'start' });
    if (typeof ResizeObserver !== 'function') return;
    const follow = new ResizeObserver(() => at.scrollIntoView({ block: 'start' }));
    const stop = () => { follow.disconnect(); clearTimeout(t); };
    const t = setTimeout(stop, 3000);
    follow.observe(el);
    for (const ev of ['wheel', 'touchstart', 'pointerdown', 'keydown']) s.listen(window, ev, stop, { passive: true });
    s.add(stop);
  };

  let metaSig = '';
  const paint = () => {
    const st = data.server.value;
    if (!st) return;
    const is = serverState(st);
    fill(state, pill(is.text, is.tone));
    const facts = [
      ['Host name', st.hostname], ['System', [st.os_version, st.arch].filter(Boolean).join(' · ')], ['Kernel', st.kernel],
      ['Processor', [st.cpu_model, `${st.threads} threads`].filter(Boolean).join(', ')],
      ['Up for', since(st.booted_at)], ['Galactus', [st.version, `running for ${since(st.started_at)}`].filter(Boolean).join(', ')], ['Sessions', sessionsText(st)],
    ].filter(([, v]) => v);
    if (metaSig !== JSON.stringify(facts)) {
      metaSig = JSON.stringify(facts);
      fill(meta, facts.map(([k, v]) => h('div', null, h('dt', { class: 'label' }, k), h('dd', null, v))));
    }
    paintWork(st.session_load);
    updates.update(st);
    cpu.set(fmtPercent(st.cpu_percent), `load ${st.load.map((x) => x.toFixed(2)).join(', ')} on ${st.threads} threads`);
    mem.set(fmtPercent(memoryPercent(st)), fmtBytesOf(st.memory_used_bytes, st.memory_bytes, { sep: ' of ' }) + (st.swap_bytes ? ` · swap ${fmtBytesOf(st.swap_used_bytes, st.swap_bytes, { sep: ' of ' })}` : ''));
    // Those in use are above, with what is on them.
    const unused = st.disks.filter((d) => d.use === 'unused');
    list.hidden = !unused.length;
    reconcile(list, unused, (d) => `${d.use}/${d.device}/${d.mount}`, diskRow, (row, d) => row.update(d));
  };
  const gate = () => {
    if (data.server.value) { if (!host.contains(el)) { fill(host, el); paint(); if (focus) title.focus({ preventScroll: true }); toHash(); return; } paint(); return; }
    const st = data.stateOf('server').value;
    if (st.status !== 'error') fill(host, h('div', { class: 'detail-loading' }, skeleton({ rows: 5 })));
    else if (isMissing(st.error)) fill(host, note('This version of the server says nothing about itself.'));
    else if (st.error && st.error.status === 403) fill(host, empty('lock', 'Only for administrators', '', button('Back to the fleet', { href: '/nodes' })));
    else fill(host, errorBox(st.error, () => { data.need('server').catch(() => {}); }, 'The state of the server could not be loaded'));
  };
  serverDetail.toHash = toHash;
  s.add(() => { serverDetail.toHash = null; });
  s.on(data.server, gate);
  s.on(data.stateOf('server'), gate);
  gate();
}
