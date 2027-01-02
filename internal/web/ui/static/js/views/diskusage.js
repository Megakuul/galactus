// The disks of the server: what uses each, by project and session, and what
// can be done about a full one. On Fleet > This server and in Settings > About.

import { h, icon, mount as fill } from '../core/dom.js';
import * as api from '../core/api.js';
import * as data from '../core/data.js';
import { busy, button, confirm, errorBox, iconButton, menu, meter, note, progress, setting, sheet, skeleton, tag, timeEl, toast, toastError } from '../ui/kit.js';
import { cleanedText, diskTitle, freeText, limitRows, lossText, moveChoices, moveText, othersRows, packNote, projectParts, roomChoices, sessionParts, storeText, usageRows, workActive, workText } from '../lib/disk.js';
import { fmtBytes } from '../lib/format.js';

/** Sessions of a project that are shown before "Show all". */
const FIRST = 8;

/** Each disk with what is on it and the actions, and what is being done. */
export function diskRoom(s) {
  const box = h('div', { class: 'vstack gap-3 dr' }, h('div', { class: 'card' }, skeleton({ rows: 5 })));
  let timer;
  let usage = null;
  let sig = '';
  const open = new Set(); // what the user opened, across repaints
  s.add(() => clearTimeout(timer));

  /** Runs an action that answers with the work under way. */
  const act = async (call) => {
    try {
      const work = await call();
      if (usage) { usage = { ...usage, work }; paint(); }
      clearTimeout(timer);
      timer = setTimeout(() => load(), 1000);
    } catch (err) { toastError(err); }
  };

  const move = async (what, to) => {
    if (await confirm({ title: `Move to ${diskTitle(to)}?`, message: moveText(what, to), confirmLabel: 'Move' })) {
      await act(() => api.disk.move({ project_id: what.project_id, session_id: what.session_id || '', to: to.id }));
    }
  };
  const free = async (d) => {
    const t = freeText(d);
    if (await confirm({ title: `Free space on ${diskTitle(d)}?`, message: t.message, detail: t.detail, confirmLabel: 'Free space now' })) await act(() => api.disk.free(d.id));
  };
  const remove = async (x) => {
    let f;
    try { f = await api.disk.files(x.session_id); } catch (err) { toastError(err); return; }
    const t = lossText(f);
    const yes = await sheet({ title: 'Remove its files?' }, (close) => {
      const ok = h('button', { class: 'btn btn-danger', type: 'button', disabled: !!f.lost, onclick: () => close(true) }, f.lost ? 'Delete it and the work' : 'Remove the files');
      const sure = h('input', { type: 'checkbox', onchange: () => { ok.disabled = !sure.checked; } });
      return {
        body: [h('p', null, h('b', null, x.title)), h('p', null, t.gives), h('p', { class: 'muted small' }, t.keeps),
          f.lost ? [note(t.lost, { tone: 'danger', icon: 'alert' }), h('label', { class: 'dr-sure' }, sure, h('span', null, 'Delete this work. It cannot be brought back.'))] : null],
        foot: [button('Cancel', { kind: 'ghost', onclick: () => close(false) }), ok],
      };
    });
    if (yes) await act(() => api.disk.remove(x.session_id, !!f.lost));
  };

  const makeRoom = async (x) => {
    let r;
    try { r = await api.disk.room(x.session_id); } catch (err) { toastError(err); return; }
    const said = packNote(r);
    const c = await sheet({ title: 'Make room in this session' }, (close) => ({
      body: [h('p', null, h('b', null, x.title)), said ? note(said.text, { tone: said.tone }) : null,
        h('div', { class: 'list' }, roomChoices(r).map((o) => h('div', { class: 'dr-row' },
          h('div', { class: 'grow' }, h('div', { class: 'dr-name' }, o.label), h('div', { class: 'xs muted' }, o.hint)),
          button(o.disabled ? 'Nothing' : o.frees ? `Frees ${fmtBytes(o.frees)}` : o.label.split(' ')[0], { size: 'sm', disabled: o.disabled, title: o.label, onclick: () => close(o) }))))],
      foot: [button('Close', { kind: 'ghost', onclick: () => close(null) })],
    }));
    if (!c) return;
    try {
      const done = await api.disk.makeRoom(x.session_id, c.action);
      toast(c.action === 'pack' ? 'It is being stopped and packed.' : c.action === 'start' ? 'Its files are being put back.' : cleanedText(done));
      await load(true);
    } catch (err) { toastError(err); }
  };

  const moves = (what) => moveChoices(usage.disks, what).map((c) => ({ icon: 'database', label: `Move to ${diskTitle(c.disk)}`, hint: c.hint, disabled: !c.fits, run: () => move(what, c.disk) }));
  const actions = (title, items) => {
    const b = iconButton('more', `Actions for ${title}`, { onclick: () => menu(b, items(), { title }) });
    return b;
  };

  const sessionRow = (p, x) => h('div', { class: 'dr-row' },
    h('div', { class: 'grow' },
      h('a', { class: 'dr-name', href: `/sessions/${x.session_id}` }, x.title),
      h('div', { class: 'xs muted' }, sessionParts(x))),
    h('span', { class: 'dr-size' }, fmtBytes(x.bytes)),
    actions(x.title, () => [...moves({ ...x, project_id: p.project_id }), 'sep',
      { icon: 'archive', label: 'Make room in it', hint: 'Caches, generated assets, or pack it', run: () => makeRoom(x) },
      { icon: 'trash', label: 'Remove its files', hint: 'You see first what is lost', danger: true, run: () => remove(x) }]));

  const projectPart = (d, p) => {
    const key = `${d.id}/${p.project_id}`;
    const all = open.has(`${key}/all`);
    const shown = all ? p.sessions : p.sessions.slice(0, FIRST);
    const el = h('details', { class: 'dr-project', open: open.has(key) },
      h('summary', null, icon('chevron-right'), h('span', { class: 'grow' }, h('span', { class: 'dr-name' }, p.name), h('span', { class: 'xs muted dr-parts' }, projectParts(p))),
        h('span', { class: 'dr-size' }, fmtBytes(p.bytes))),
      h('div', { class: 'dr-sessions' },
        shown.map((x) => sessionRow(p, x)),
        shown.length < p.sessions.length ? button(`Show all ${p.sessions.length} sessions`, { size: 'sm', kind: 'ghost', onclick: () => { open.add(`${key}/all`); paint(true); } }) : null,
        usage.disks.length > 1 ? h('div', { class: 'dr-all' }, moves(p).map((m) => button(`${m.label.replace('Move to', 'Move all of it to')}`, { size: 'sm', icon: 'database', disabled: m.disabled, title: m.hint, onclick: m.run }))) : null));
    el.addEventListener('toggle', () => { if (el.open) open.add(key); else open.delete(key); });
    return el;
  };

  const diskCard = (d) => {
    const m = meter(diskTitle(d), { thin: true });
    m.classList.add('disk-meter');
    const short = d.level === 'low' || d.level === 'full';
    m.update(d.total_bytes ? ((d.total_bytes - d.free_bytes) / d.total_bytes) * 100 : -1, { valueText: `${fmtBytes(d.free_bytes)} free of ${fmtBytes(d.total_bytes)}`, tone: d.level === 'full' ? 'danger' : short ? 'warning' : undefined });
    const status = (data.disk.value && (d.id === 'main' ? data.disk.value : (data.disk.value.further || []).find((x) => x.name === d.name))) || {};
    return h('section', { class: 'card dr-disk', aria: { label: diskTitle(d) }, dataset: { disk: d.id } }, m,
      short && status.doing ? h('p', { class: 'small dr-doing' }, status.doing) : null,
      h('div', { class: 'dr-head' }, button('Free space now', { size: 'sm', icon: 'trash', onclick: () => free(d) })),
      d.projects.length || d.others.length
        ? h('div', { class: 'dr-list' }, d.projects.map((p) => projectPart(d, p)),
          othersRows(d).map((o) => h('div', { class: 'dr-row dr-other' }, h('div', { class: 'grow' }, h('div', { class: 'dr-name' }, o.title), h('div', { class: 'xs muted' }, o.hint)), h('span', { class: 'dr-size' }, o.size))))
        : h('p', { class: 'small muted' }, usage.measuring ? 'Being measured.' : 'Nothing of Galactus is on it.'));
  };

  const workCard = (work) => {
    if (!work.length) return null;
    const now = work.filter(workActive);
    const done = work.filter((w) => !workActive(w)).slice(0, open.has('work') ? 20 : 3);
    const row = (w) => {
      const t = workText(w);
      return h('div', { class: 'dr-work', dataset: { state: w.state } },
        h('div', { class: 'dr-work-top' }, h('span', { class: 'grow' }, t.title), tag(t.state, { tone: t.tone })),
        t.fraction == null ? null : progress(t.fraction),
        h('div', { class: 'xs muted' }, [t.text, w.ended_at ? [t.text ? ' · ' : '', timeEl(w.ended_at)] : null]));
    };
    return h('section', { class: 'card', aria: { label: 'What is being done', live: 'polite' } },
      now.map(row), done.map(row),
      work.length > now.length + 3 && !open.has('work') ? button('Show earlier ones', { size: 'sm', kind: 'ghost', onclick: () => { open.add('work'); paint(true); } }) : null);
  };

  /** What is cleaned without anybody asking, and how the Nix store is doing. */
  const upkeepCard = () => {
    const rows = limitRows(usage);
    const st = storeText(usage.store);
    if (!rows.length && !st) return null;
    const row = (title, ...text) => h('div', { class: 'dr-row' }, h('div', { class: 'grow' }, h('div', { class: 'dr-name' }, title), text.map((t) => h('div', { class: 'xs muted' }, t))));
    const el = h('details', { class: 'dr-project', open: open.has('upkeep') },
      h('summary', null, icon('chevron-right'), h('span', { class: 'grow' }, h('span', { class: 'dr-name' }, 'Cleaned by itself'), h('span', { class: 'xs muted dr-parts' }, 'Logs, leftovers and old versions, and after how long'))),
      h('div', { class: 'dr-sessions' }, rows.map((r) => row(r.title, r.text))));
    el.addEventListener('toggle', () => { if (el.open) open.add('upkeep'); else open.delete('upkeep'); });
    return h('section', { class: 'card', aria: { label: 'Cleaned by itself' }, dataset: { upkeep: '' } },
      st ? row('Nix store of the server', st.rule, [st.last, st.at ? [' · ', timeEl(st.at)] : null]) : null, rows.length ? el : null);
  };

  const paint = (force) => {
    if (!usage) return;
    const next = JSON.stringify([usage.limits, usage.store, usage.disks, usage.work, usage.measured_at, usage.measuring, data.disk.value]);
    if (next === sig && !force) return;
    sig = next;
    const disks = usage.disks || [];
    // The focus stays on what the user is at: a progress paints every second.
    const at = box.contains(document.activeElement) ? [...box.querySelectorAll('a, button, summary')].indexOf(document.activeElement) : -1;
    const name = at >= 0 && (document.activeElement.getAttribute('aria-label') || document.activeElement.textContent);
    fill(box, workCard(usage.work || []), disks.map(diskCard), upkeepCard(),
      disks.length === 1 ? h('p', { class: 'small muted' }, 'There is no other disk to move anything to. Add one to the server at its provider; Galactus takes it by itself within five minutes and moves files there.') : null,
      h('p', { class: 'xs muted' }, usage.measured_at && usage.disks.some((d) => d.projects.length) ? ['Measured ', timeEl(usage.measured_at)] : null, usage.measuring ? ' · measuring' : '', ' ',
        button('Measure again', { size: 'sm', kind: 'ghost', disabled: !!usage.measuring, onclick: () => load(true) })));
    if (name) {
      const el = [...box.querySelectorAll('a, button, summary')].filter((x) => (x.getAttribute('aria-label') || x.textContent) === name);
      if (el.length) el[0].focus({ preventScroll: true });
    }
  };
  const load = async (refresh) => {
    clearTimeout(timer);
    let wait = 30_000;
    try {
      const u = await api.disk.usage(refresh);
      if (!s.alive) return;
      const before = usage;
      usage = { ...u, disks: u.disks || [], work: u.work || [] };
      // The result of what somebody asked for is said once, wherever they look.
      if (before) for (const w of usage.work) {
        const was = before.work.find((x) => x.id === w.id);
        if (was && workActive(was) && !workActive(w) && !w.auto) { const t = workText(w); toast(`${t.title}: ${t.text}`, { tone: w.state === 'failed' ? 'danger' : 'ok' }); }
      }
      box.hidden = !usage.disks.length;
      paint();
      if (u.measuring || usage.work.some(workActive)) wait = 2000;
    } catch (err) {
      if (!s.alive) return;
      if (api.isMissing(err)) { box.hidden = true; return; }
      if (!usage) { fill(box, errorBox(err, () => load(), 'The use of the disks could not be read')); return; }
    }
    if (s.alive) timer = setTimeout(() => (document.hidden ? load.later() : load()), wait);
  };
  load.later = () => { timer = setTimeout(() => (document.hidden ? load.later() : load()), 5000); };
  s.on(data.disk, () => paint());
  load();
  return box;
}

/** What uses the disks by kind of data, and the button that cleans the caches. */
export function diskUsage(s, title = 'By kind of data') {
  const box = h('div', { class: 'st-disk', hidden: true });
  let timer;
  s.add(() => clearTimeout(timer));
  const clean = button('Clean caches now', { icon: 'trash', size: 'sm', onclick: () => busy(clean, async () => {
    try {
      toast(cleanedText(await api.disk.clean()));
      await load(true);
    } catch (err) { toastError(err); }
  }) });
  const paint = (u) => {
    const rows = usageRows(u);
    fill(box, h('div', { class: 'list boxed st-group' },
      setting(title, rows.length ? ['Measured ', timeEl(u.measured_at), u.measuring ? ', measuring again' : ''] : 'Being measured', clean),
      rows.length ? rows.map((r) => setting(r.title, r.hint, h('span', { class: 'muted st-size' }, r.size))) : skeleton({ rows: 5 })));
  };
  const load = async (refresh) => {
    clearTimeout(timer);
    try {
      const u = await api.disk.usage(refresh);
      if (!s.alive) return;
      box.hidden = false;
      paint(u);
      if (u.measuring) timer = setTimeout(() => load(false), 2000);
    } catch (err) {
      if (s.alive && !api.isMissing(err)) { box.hidden = false; fill(box, errorBox(err, () => load(false), 'The use of the disk could not be read')); }
    }
  };
  load(false);
  return box;
}
