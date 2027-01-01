// Agents: every session in a list, the selected one next to it (or instead
// of it on a phone).

import { h, mount as render, reconcile, isPhone } from '../core/dom.js';
import * as data from '../core/data.js';
import * as prefs from '../core/prefs.js';
import * as seen from '../core/seen.js';
import { shares } from '../core/me.js';
import { scope } from '../core/store.js';
import { agentShort, STATE_LABEL, sessionLabel, sessionTone, atWork, fmtCountdown } from '../lib/format.js';
import { needing } from '../lib/overview.js';
import { filterSessions, startFilter, SESSION_FILTERS } from '../lib/sessions.js';
import { avatar, timeEl, segmented, gate, skeleton, empty, button, pullToRefresh, pill, iconButton, major } from '../ui/kit.js';
import { projectRef, projectSig } from '../ui/project-icon.js';
import { mountSession } from './session/screen.js';
import { mountDraft } from './session/new.js';

// The place of a session that is being set up: /sessions/new.
const DRAFT = 'new';

const ORDER = { waiting: 1, running: 1, failed: 1, limited: 2, idle: 3, paused: 4, closed: 5 };

function rowFor(s) {
  return h('a', { class: 'row sess-row', href: `/sessions/${s.id}` },
    h('span', { class: 'sess-row-mark' }),
    h('div', { class: 'row-body' }, h('div', { class: 'row-title' }), h('div', { class: 'row-sub' })),
    h('div', { class: 'row-trail' }, h('span', { class: 'row-meta' }), h('span', { class: 'sess-row-state' })));
}

function paintRow(el, s, activeID) {
  const unseen = s.state === 'idle' && !seen.has(s.id, s.updated_at);
  const who = data.waitsForName(s);
  const sig = `${s.state}|${who}|${!!s.waits_for_room}${!!s.waits_for_disk}|${s.title}|${s.updated_at}|${s.project_id}|${unseen}|${s.queued_messages}|${projectSig(s.project_id)}`;
  el.classList.toggle('is-active', s.id === activeID);
  if (s.id === activeID) el.setAttribute('aria-current', 'true'); else el.removeAttribute('aria-current');
  if (el.dataset.sig === sig) return;
  el.dataset.sig = sig;
  el.classList.toggle('is-closed', s.state === 'closed');
  render(el.querySelector('.sess-row-mark'), avatar(s.agent, { live: atWork(s) }));
  el.querySelector('.row-title').textContent = data.sessionTitle(s);
  const limited = s.state === 'limited' && fmtCountdown(s.limited_until) ? ` · lifts in ${fmtCountdown(s.limited_until)}` : '';
  render(el.querySelector('.row-sub'), projectRef(s.project_id), ' · ', agentShort(s.agent), s.own ? ' · Galactus’s own' : '', limited, s.queued_messages ? ` · ${s.queued_messages} queued` : '');
  render(el.querySelector('.row-meta'), timeEl(s.updated_at));
  render(el.querySelector('.sess-row-state'), unseen ? h('span', { class: 'unread-dot', title: 'New output' }) : null,
    s.state === 'idle' || s.state === 'closed' ? (unseen ? h('span', { class: 'xs faint' }, 'New output') : h('span', { class: 'xs faint' }, STATE_LABEL[s.state])) : pill(sessionLabel(s, who), sessionTone(s, who)));
}

export function mount(root, params, ctx) {
  const s = scope();
  let activeID = params.id || '';
  let query = params.query || {};
  let session = null;
  let filter = startFilter(prefs.ui.get('sessions.filter', 'active'));
  let needle = '';

  const listHost = h('div', { class: 'list' });
  const scroller = h('div', { class: 'pane-scroll' }, listHost);
  const filterEl = segmented(SESSION_FILTERS, filter, (v) => { filter = v; prefs.ui.set('sessions.filter', v); paintList(); }, { label: 'Filter sessions', block: true });
  const search = h('input', { class: 'input', type: 'search', placeholder: 'Filter by title or project', aria: { label: 'Filter sessions' } });
  search.addEventListener('input', () => { needle = search.value.trim().toLowerCase(); paintList(); });
  const newBtn = iconButton('plus', 'New session (C)', { onclick: () => ctx.newSession() });
  s.watch([data.projects, shares], () => { newBtn.hidden = !data.mayStart(); });
  const listPane = h('aside', { class: 'split-list', aria: { label: 'Sessions' } },
    h('div', { class: 'pane-head' }, h('h1', { class: 'pane-title grow' }, major('Agents')),
      newBtn),
    h('div', { class: 'pane-tools' }, filterEl, search),
    scroller);
  const detail = h('section', { class: 'split-detail' });
  const split = h('div', { class: 'split', dataset: { detail: activeID ? 'open' : 'closed' } }, listPane, detail);
  render(root, split);
  pullToRefresh(scroller, () => data.refresh('sessions', 'projects'));

  function visible() {
    const finished = data.finished.value.sessions;
    const needy = needing(data.needs.value);
    let list = filterSessions(data.sessions.value, filter, finished, needy);
    // The one being read does not vanish from the list when it finishes.
    const active = filter === 'active' && finished.has(activeID) && data.sessions.get(activeID);
    if (active && active.state !== 'closed') list = [...list, active];
    if (needle) list = list.filter((x) => `${data.sessionTitle(x)} ${data.projectName(x.project_id)} ${x.branch || ''}`.toLowerCase().includes(needle));
    const rank = (x) => (needy.has(x.id) ? 0 : ORDER[x.state] ?? 9);
    // What needs the user first, then by recency. Stable between updates so
    // rows do not jump under the finger while the user reads.
    return [...list].sort((a, b) => rank(a) - rank(b) || String(b.updated_at).localeCompare(String(a.updated_at)));
  }

  let ready = false;
  function paintList() {
    if (!ready) return;
    const list = visible();
    if (!list.length) {
      render(listHost, filter === 'finished' && !needle ? empty('archive', 'No finished sessions', 'Sessions whose idea is fixed, and all closed ones, are kept here.', null, { compact: true })
        : needle || data.sessions.value.some((x) => !data.finished.value.sessions.has(x.id))
        ? empty('filter', 'Nothing matches', needle ? (filter === 'finished' ? 'No finished session matches.' : 'Finished sessions are listed separately, under Finished.') : 'No session needs you.', null, { compact: true })
        : !data.mayStart() ? empty('agents', 'No agents at work', 'Nothing runs in the projects shared with you.')
        : empty('agents', 'No agents at work', 'Nothing runs. Start an agent on a project; it keeps working after you close this page.', button('New session', { kind: 'primary', icon: 'plus', onclick: () => ctx.newSession() })));
      return;
    }
    if (listHost.querySelector('.empty')) listHost.replaceChildren();
    reconcile(listHost, list, (x) => x.id, rowFor, (el, x) => paintRow(el, x, activeID));
    for (const el of listHost.children) { const x = data.sessions.get(el.dataset.key); if (x) paintRow(el, x, activeID); }
  }

  gate(s, listHost, data.stateOf('sessions'), {
    loading: () => skeleton({ rows: 7 }),
    retry: () => data.refresh('sessions'),
    content: () => { ready = true; paintList(); },
  });
  data.need('sessions', 'projects').catch(() => {});
  data.needFinished().catch(() => {});
  data.needNeeds().catch(() => {});
  s.on(data.sessions, paintList);
  s.on(data.finished, paintList);
  s.on(data.needs, paintList);
  s.on(data.questions, paintList);
  s.on(data.users, paintList);
  s.on(data.projects, paintList);
  s.on(seen.marks, paintList);

  function showDetail() {
    session?.dispose();
    session = null;
    split.dataset.detail = activeID ? 'open' : 'closed';
    if (activeID === DRAFT) {
      session = mountDraft(detail, query, ctx, { back: '/sessions' });
    } else if (activeID) {
      session = mountSession(detail, activeID, ctx, { back: '/sessions' });
    } else {
      ctx.setTitle('Agents');
      const running = data.sessions.value.filter(atWork).length;
      render(detail, h('div', { class: 'pane-empty' }, empty('agents', running ? `${running} working. Yes, they can.` : 'Pick a session',
        data.mayStart() ? 'Select a session to read its conversation, answer its questions and steer it. Press C to start a new one.' : 'Select a session to read its conversation.',
        !data.mayStart() ? null : button('New session', { kind: 'primary', icon: 'plus', onclick: () => ctx.newSession() }))));
    }
    paintList();
  }
  showDetail();

  return {
    update(p) {
      const next = p.id || '';
      const q = p.query || {};
      // A draft opened again with other choices (another project's "New
      // session") is a new draft.
      if (next === activeID && (next !== DRAFT || JSON.stringify(q) === JSON.stringify(query))) return;
      activeID = next;
      query = q;
      showDetail();
      if (!activeID && isPhone()) scroller.focus?.();
    },
    dispose() { session?.dispose(); s.dispose(); },
  };
}

