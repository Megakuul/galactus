// Home: built for a short window after hours away. What needs the user
// (answerable in place), the turns that finished, what happened meanwhile (per
// project), and a place to drop an idea.

import { h, icon, mount as render, reconcile, leave } from '../core/dom.js';
import * as api from '../core/api.js';
import * as data from '../core/data.js';
import * as prefs from '../core/prefs.js';
import { seesAll, mayUse, shares } from '../core/me.js';
import { scope, signal } from '../core/store.js';
import { buildOverview, digestSummary, finishedTurns } from '../lib/overview.js';
import { clusterPath, lostText } from '../lib/cluster.js';
import { ideaDest } from '../lib/auto-ideas.js';
import { canWork, freeLine } from '../lib/usage.js';
import { agentLabel, agentShort, STATE_LABEL, stateTone, plural, fmtCountdown, shortCommit } from '../lib/format.js';
import { markdown } from '../ui/content.js';
import { projectRef, projectSig } from '../ui/project-icon.js';
import { avatar, timeEl, countdown, segmented, skeleton, empty, button, busy, toast, toastError, select, sheet, errorBox, pullToRefresh, autoGrow, menu, iconButton } from '../ui/kit.js';
import { priorityFlag } from '../ui/priority.js';
import { openNotifications } from '../ui/notify.js';
import { answerBox } from './session/toolviews.js';
import { loginButton, openHandoff } from './session/handoff.js';
import { free, lookForFree, moveButton } from './session/elsewhere.js';
import { attachments, attachedFiles, dropZone, ideaFiles } from '../ui/attach.js';
import { autoIdeasBar } from './ideas-auto.js';

const DAY = 86_400_000;

function sinceLastVisit() {
  try { return Number(sessionStorage.getItem('galactus.since')) || 0; } catch { return 0; }
}

function greeting() {
  const hr = new Date().getHours();
  return hr < 5 ? 'Still up' : hr < 12 ? 'Good morning' : hr < 18 ? 'Good afternoon' : 'Good evening';
}

/** Project choice for an idea: unsorted or one of the projects. */
function projectSelect(value = '', { unsorted = 'Unsorted' } = {}) {
  // Ideas without a project are the administrators'.
  const opts = [...(seesAll() ? [{ value: '', label: unsorted }] : []), ...data.workable().map((p) => ({ value: p.id, label: p.name }))];
  return select(opts, value || (opts[0] && opts[0].value), { 'aria-label': 'Project' });
}

/** The idea capture form, live while the scope `s` is. onSaved(idea) after it is stored. */
export function ideaBox(s, { projectID = '', onSaved, autofocus = false } = {}) {
  const text = h('textarea', { class: 'textarea idea-text', rows: 2, placeholder: 'An idea, a bug, something to try later…', aria: { label: 'Idea' }, autofocus });
  autoGrow(text, 220);
  const files = attachments({ small: true, onchange: () => ready() });
  files.pasteFrom(text);
  const proj = projectSelect(projectID);
  const err = h('div');
  const save = h('button', { class: 'btn btn-primary', type: 'submit', disabled: true }, 'Save idea');
  const start = h('button', { class: 'btn', type: 'button', disabled: true, title: 'Start a session with this as the prompt' }, icon('play'), 'Start now');
  const ready = () => { save.disabled = start.disabled = !text.value.trim() || files.pending(); };
  text.addEventListener('input', ready);
  // Says where the text goes: the message box of a session looks alike and does something else.
  const says = h('span');
  const dest = h('p', { class: 'idea-dest' }, icon('bulb'), says);
  const paintDest = () => { const [point, rest] = ideaDest(data.autoIdeas.value, proj.value); render(says, h('b', null, point), rest); };
  proj.addEventListener('change', paintDest);
  s.watch([data.autoIdeas], paintDest);
  data.need('autoIdeas').catch(() => {});
  const form = h('form', { class: 'idea-form' }, dest, text, files.el, h('div', { class: 'idea-bar' }, files.button, files.input, proj, h('span', { class: 'grow' }), start, save), err);
  form.addEventListener('submit', (e) => {
    e.preventDefault();
    if (save.disabled) return;
    busy(save, async () => {
      const idea = await api.ideas.add(proj.value, text.value.trim(), files.refs());
      files.clear();
      data.ideas.upsert(idea);
      text.value = '';
      text.dispatchEvent(new Event('input'));
      toast(proj.value ? `Saved to ${data.projectName(proj.value)}.` : 'Saved. Sort it into a project when you like.', { tone: 'ok' });
      if (onSaved) onSaved(idea);
    }, err);
  });
  text.addEventListener('keydown', (e) => { if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) { e.preventDefault(); form.requestSubmit(); } });
  dropZone(form, files.add);
  form.startButton = start;
  /** Takes in projects that were loaded or shared since; keeps the choice. */
  form.refresh = () => { const next = projectSelect(proj.value); if (next.innerHTML !== proj.innerHTML) { const was = proj.value; proj.replaceChildren(...next.children); proj.value = was; if (proj.selectedIndex < 0) proj.selectedIndex = 0; paintDest(); } };
  /** Empties the box into what openNewSession takes. */
  form.take = () => { const v = { prompt: text.value.trim(), projectID: proj.value, files: files.take() }; text.value = ''; text.dispatchEvent(new Event('input')); return v; };
  return form;
}

export function openIdeaCapture(init = {}) {
  data.need('projects').catch(() => {});
  const s = scope();
  return sheet({ title: 'Capture an idea', onClose: () => s.dispose() }, (close) => {
    const form = ideaBox(s, { projectID: init.projectID, autofocus: true, onSaved: () => close() });
    s.on(data.projects, form.refresh);
    form.startButton.addEventListener('click', async () => {
      const v = form.take();
      close();
      (await import('./session/new.js')).openNewSession(v, { navigate: (to) => { history.pushState(null, '', to); window.dispatchEvent(new PopStateEvent('popstate')); } });
    });
    return form;
  });
}

// ----------------------------------------------------------- need cards

function sessionLine(s) {
  return h('div', { class: 'need-meta' }, avatar(s.agent, { small: true, label: true }), h('span', { class: 'truncate' }, projectRef(s.project_id), ' · ', data.sessionTitle(s)));
}

function needCard(n, ctx) {
  const s = n.session;
  if (n.kind === 'question') {
    const q = n.question;
    const el = h('article', { class: 'card card-stripe need', dataset: { tone: 'attention', kind: n.kind } },
      h('div', { class: 'need-top' }, h('span', { class: 'label' }, 'Question'), h('span', { class: 'grow' }), h('span', { class: 'xs faint' }, timeEl(q.asked_at))),
      h('div', { class: 'need-question' }, markdown(q.text)),
      answerBox(q, { onAnswered: () => toast('Answered. The agent continues.', { tone: 'ok' }) }),
      h('a', { class: 'need-foot', href: `/sessions/${q.session_id}` }, s ? sessionLine(s) : h('span', { class: 'muted small' }, projectRef(q.project_id)), icon('chevron-right', { cls: 'chev' })));
    return el;
  }
  if (n.kind === 'login') {
    const a = n.account;
    return h('article', { class: 'card card-stripe need', dataset: { tone: 'danger', kind: n.kind } },
      h('div', { class: 'need-top' }, h('span', { class: 'label' }, 'Account needs a login')),
      h('div', { class: 'need-title' }, a.label),
      h('p', { class: 'small muted' }, `This ${agentLabel(a.provider)} account has no working login and gets no work until you log in again.`),
      h('div', { class: 'need-actions' }, loginButton(a), button('Accounts', { size: 'sm', kind: 'ghost', href: '/accounts' })));
  }
  if (n.kind === 'server') {
    return h('article', { class: 'card card-stripe need', dataset: { tone: 'danger', kind: n.kind } },
      h('div', { class: 'need-top' }, h('span', { class: 'label' }, 'Server gone'), h('span', { class: 'grow' }), h('span', { class: 'xs faint' }, timeEl(n.machine.last_seen, { prefix: 'last answer ' }))),
      h('div', { class: 'need-title' }, `${n.machine.name} in ${n.cluster.name} does not answer`),
      h('p', { class: 'small muted' }, `${lostText(n.services, data.projectName)}. Wait for the server, or start ${n.services.length === 1 ? 'it' : 'them'} on another one.`),
      h('div', { class: 'need-actions' }, button('Decide', { size: 'sm', icon: 'rocket', href: clusterPath(n.cluster.id) })));
  }
  if (n.kind === 'trouble') {
    const t = n.trouble;
    const [label, action] = { service: ['Service failing', 'Open cluster'], backup: ['Backup', 'Backups'], update: ['Update failed', 'Open server'], disk: ['Disk', 'Limits and cleanup'] }[t.kind] || ['Trouble', 'Open'];
    return h('article', { class: 'card card-stripe need', dataset: { tone: t.kind === 'disk' && !t.severe ? 'warning' : 'danger', kind: n.kind } },
      h('div', { class: 'need-top' }, h('span', { class: 'label' }, label), h('span', { class: 'grow' }), h('span', { class: 'xs faint' }, timeEl(t.since, { prefix: 'since ' }))),
      h('div', { class: 'need-title' }, t.title),
      h('p', { class: 'small muted' }, t.text),
      h('div', { class: 'need-actions' }, button(action, { size: 'sm', href: t.url })));
  }
  if (n.kind === 'deploy-failed') {
    const d = n.deployment;
    return h('article', { class: 'card card-stripe need', dataset: { tone: 'danger', kind: n.kind } },
      h('div', { class: 'need-top' }, h('span', { class: 'label' }, 'Deployment failed'), h('span', { class: 'grow' }), h('span', { class: 'xs faint' }, timeEl(d.ended_at))),
      h('div', { class: 'need-title' }, projectRef(d.project_id, { size: 20 }), ' → ', data.clusterName(d.cluster_id)),
      d.error ? h('p', { class: 'small muted clamp-2' }, d.error) : null,
      h('div', { class: 'need-actions' }, button('Open log', { size: 'sm', icon: 'terminal', href: `/deploy/deployments/${d.id}` }),
        button('Mark as seen', { size: 'sm', kind: 'ghost', onclick: () => prefs.markSeen({ id: `d:${d.id}`, updated_at: d.ended_at }) })));
  }
  const tone = n.kind === 'failed' ? 'danger' : 'warning';
  const what = n.kind === 'failed' ? 'Session failed' : 'Usage limit';
  const actions = h('div', { class: 'need-actions' }, button('Open', { size: 'sm', href: `/sessions/${s.id}` }));
  const other = n.kind === 'limited' ? free.value[s.id] : null;
  if (n.kind === 'limited') {
    if (other && !other.by_itself) actions.prepend(moveButton(s, other));
    actions.append(button('Hand off', { size: 'sm', icon: 'handoff', onclick: () => openHandoff(s, ctx) }));
  } else if (n.kind === 'failed') {
    const retry = button('Try again', { size: 'sm', icon: 'refresh' });
    retry.addEventListener('click', () => busy(retry, async () => { await api.sessions.send(s.id, 'Try again.'); toast('Asked the agent to try again.', { tone: 'ok' }); }));
    actions.append(retry);
  }
  return h('article', { class: 'card card-stripe need', dataset: { tone, kind: n.kind } },
    h('div', { class: 'need-top' }, h('span', { class: 'label' }, what), h('span', { class: 'grow' }),
      n.kind === 'limited' && fmtCountdown(n.until) ? h('span', { class: 'xs' }, 'lifts in ', countdown(n.until, { done: 'a moment' })) : h('span', { class: 'xs faint' }, timeEl(s.updated_at))),
    h('a', { class: 'need-title', href: `/sessions/${s.id}` }, data.sessionTitle(s)),
    h('div', { class: 'need-meta' }, avatar(s.agent, { small: true }), h('span', { class: 'truncate' }, projectRef(s.project_id), ' · ', agentShort(s.agent))),
    other ? h('p', { class: 'small muted' }, freeLine(other)) : null,
    actions);
}

/** What a card shows of things that may load, or be renamed, after it was drawn. */
const needSig = (n) => [n.projectID ? projectSig(n.projectID) : '', n.session ? data.sessionTitle(n.session) : '', n.deployment ? data.clusterName(n.deployment.cluster_id) : '',
  n.kind === 'server' ? `${n.cluster.name}|${lostText(n.services, data.projectName)}` : '',
  n.kind === 'trouble' ? `${n.trouble.title}|${n.trouble.text}|${n.trouble.severe}` : '',
  n.kind === 'limited' && free.value[n.session.id] ? freeLine(free.value[n.session.id]) : ''].join('|');

/** Brings a card up to date; what is half typed into a question stays. */
function paintNeed(el, n, ctx) {
  const sig = needSig(n);
  if (el.dataset.sig === sig) return;
  el.dataset.sig = sig;
  const now = needCard(n, ctx);
  if (n.kind === 'question') el.querySelector('.need-foot').replaceWith(now.querySelector('.need-foot'));
  else el.replaceChildren(...now.childNodes);
}

/** Finished turns shown before the rest is asked for. */
const TURNS = 5;

function turnRow(s) {
  return h('a', { class: 'row digest-row', href: `/sessions/${s.id}` }, avatar(s.agent, { small: true }),
    h('div', { class: 'row-body' }, h('div', { class: 'row-title' }, data.sessionTitle(s)), h('div', { class: 'row-sub' }, projectRef(s.project_id), ' · ', agentShort(s.agent))),
    h('span', { class: 'row-meta' }, timeEl(s.updated_at)));
}

// --------------------------------------------------------------- digest

function digestEntry(e) {
  const row = (ic, tone, href, title, sub, time, external) => h('a', { class: 'row digest-row', href, target: external ? '_blank' : null, rel: external ? 'noopener noreferrer' : null },
    h('span', { class: 'digest-ic', dataset: { tone } }, icon(ic)),
    h('div', { class: 'row-body' }, h('div', { class: 'row-title' }, title), sub ? h('div', { class: 'row-sub' }, sub) : null),
    h('span', { class: 'row-meta' }, timeEl(time)));
  if (e.kind === 'pr') return row('pr', 'ok', e.pr.pr.url, `Pull request #${e.pr.pr.number}: ${e.pr.pr.title}`, e.session ? `from ${data.sessionTitle(e.session)}` : e.pr.pr.branch, e.time, true);
  if (e.kind === 'deploy') {
    const d = e.deployment;
    return row('rocket', stateTone(d.state), `/deploy/deployments/${d.id}`, `Deployed to ${data.clusterName(d.cluster_id)}: ${(STATE_LABEL[d.state] || d.state).toLowerCase()}`, d.commit ? `commit ${shortCommit(d.commit)}` : '', e.time);
  }
  if (e.kind === 'idea') return row('bulb', 'muted', e.idea.project_id ? `/projects/${e.idea.project_id}?tab=ideas` : '/#ideas', e.idea.text.split('\n')[0], `idea from ${e.idea.source || 'web'}`, e.time);
  const s = e.session;
  const verb = { working: 'Working', queued: 'Waits for room', worked: 'Finished a turn', closed: 'Closed', failed: 'Failed', limited: 'Hit a usage limit', paused: 'Paused', waiting: 'Waiting for you' }[e.kind];
  const tone = { working: 'live', queued: 'warning', worked: 'ok', closed: 'muted', failed: 'danger', limited: 'warning', paused: 'muted', waiting: 'attention' }[e.kind];
  return row('agents', tone, `/sessions/${s.id}`, data.sessionTitle(s), `${verb}${e.started ? ' · started in this period' : ''} · ${agentShort(s.agent)}`, e.time);
}

// ----------------------------------------------------------------- view

export function mount(root, params, ctx) {
  const s = scope();
  ctx.setTitle('Home');
  const range = signal(prefs.ui.get('home.range', 'visit'));

  const sub = h('p', { class: 'page-sub home-sub' });
  const stats = h('div', { class: 'stats' });
  const needsHost = h('div', { class: 'needs' });
  const needsCount = h('span', { class: 'count', dataset: { tone: 'attention' }, hidden: true });
  const limitsHost = h('div', { class: 'limits', hidden: true });
  const turnsHost = h('div', { class: 'list boxed' });
  const turnsCount = h('span', { class: 'count' });
  let allTurns = false;
  const turnsMore = button('', { size: 'sm', kind: 'ghost', onclick: () => { allTurns = !allTurns; paint(); } });
  const seeAll = () => { for (const x of finishedTurns(data.sessions.value, prefs.seen.value)) prefs.markSeen(x); };
  const turnsSec = h('section', { class: 'section', id: 'turns', hidden: true },
    h('div', { class: 'section-head' }, h('h2', { class: 'section-title' }, 'Finished, not seen yet'), turnsCount, h('div', { class: 'section-actions' }, button('Mark all as seen', { size: 'sm', kind: 'ghost', onclick: seeAll }))),
    h('div', { class: 'sess-panel' }, turnsHost, turnsMore));
  const digestHost = h('div', { class: 'digest' });
  const ideasHost = h('div', { class: 'home-ideas' });
  const rangeEl = segmented([{ value: 'visit', label: 'Since last visit' }, { value: 'day', label: '24 hours' }, { value: 'week', label: '7 days' }], range.value, (v) => { range.set(v); prefs.ui.set('home.range', v); }, { label: 'Period' });

  const capture = ideaBox(s);
  capture.startButton.addEventListener('click', () => ctx.newSession(capture.take()));

  const moreBtn = iconButton('more-v', 'More', { onclick: () => menu(moreBtn, [
    { icon: 'bell', label: 'Notifications', run: () => openNotifications() },
    { icon: 'refresh', label: 'Refresh', run: () => refresh().catch(toastError) },
  ]) });

  const newBtn = h('span', { class: 'wide-only' }, button('New session', { kind: 'primary', icon: 'plus', onclick: () => ctx.newSession() }));
  const ideaBtn = button('New idea', { icon: 'bulb', onclick: () => openIdeaCapture() });
  const captureSec = h('section', { class: 'section', id: 'capture' }, h('div', { class: 'section-head' }, h('h2', { class: 'section-title' }, 'Capture an idea')), h('div', { class: 'card' }, capture), autoIdeasBar(s));
  const page = h('div', { class: 'page home' }, h('div', { class: 'page-inner' },
    h('header', { class: 'page-head' }, h('div', { class: 'grow' }, h('h1', { class: 'page-title', tabindex: '-1' }, greeting()), sub),
      h('div', { class: 'page-actions' }, ideaBtn, newBtn, moreBtn)),
    stats,
    h('div', { class: 'cols-2 home-cols' },
      h('div', null,
        h('section', { class: 'section', id: 'needs' }, h('div', { class: 'section-head' }, h('h2', { class: 'section-title' }, 'Needs you'), needsCount), limitsHost, needsHost),
        turnsSec,
        captureSec,
        h('section', { class: 'section', id: 'ideas' }, ideasHost)),
      h('section', { class: 'section home-digest' }, h('div', { class: 'section-head wrap' }, h('h2', { class: 'section-title' }, 'While you were away'), h('div', { class: 'section-actions' }, rangeEl)), digestHost))));
  const fab = h('button', { class: 'fab', type: 'button', onclick: () => ctx.newSession() }, icon('plus'), 'New session');
  render(root, page, fab);
  // Someone who may only look has nothing to start and nowhere to put an idea.
  s.watch([data.projects, shares], () => {
    newBtn.hidden = fab.hidden = !data.mayStart();
    captureSec.hidden = ideaBtn.hidden = !data.mayNote();
    capture.refresh();
  });
  const scroller = page;

  // ------------------------------------------------------------- loading
  // /overview answers the two things asked first (what needs me, can I
  // start work) in one request; the full lists load behind it.
  let state = 'loading';
  let loadError = null;
  const full = ['sessions', 'projects', 'questions', 'accounts', 'ideas', 'pullRequests', 'deployments', 'clusters', 'trouble', 'nodes'];
  async function refresh() {
    await Promise.all([data.loadOverview().catch(() => false), data.refresh(...full)]);
  }
  async function load() {
    const fast = data.loadOverview().catch(() => false);
    const rest = data.need(...full);
    rest.catch(() => {});
    if (await fast) { state = 'ready'; paint(); }
    try {
      await rest;
      state = 'ready';
    } catch (err) {
      if (state !== 'ready') { state = 'error'; loadError = err; }
    }
    paint();
  }

  // ------------------------------------------------------------ painting

  const sinceFor = (r) => (r === 'day' ? Date.now() - DAY : r === 'week' ? Date.now() - 7 * DAY : sinceLastVisit() || Date.now() - DAY);

  function paint() {
    if (!s.alive) return;
    if (state === 'loading') {
      render(stats, [0, 1, 2, 3].map(() => h('div', { class: 'skel', style: { height: '78px', 'border-radius': '14px' } })));
      render(needsHost, skeleton({ rows: 3 }));
      render(digestHost, skeleton({ rows: 5 }));
      return;
    }
    if (state === 'error') {
      render(stats);
      render(needsHost, errorBox(loadError, () => { state = 'loading'; paint(); load(); }));
      render(digestHost);
      return;
    }
    const since = sinceFor(range.value);
    const o = buildOverview({
      sessions: data.sessions.value, accounts: data.accounts.value, projects: data.projects.value,
      pullRequests: data.pullRequests.value, deployments: data.deployments.value, ideas: data.ideas.value, nodes: data.nodes.value,
    }, { since });
    const needs = data.needs.value;
    for (const x of needs) if (x.kind === 'limited') lookForFree(x.session);

    // head
    const n = needs.length;
    const asked = needs.filter((x) => x.kind === 'question').length;
    sub.textContent = n ? `${plural(n, 'thing')} ${n === 1 ? 'needs' : 'need'} you${o.stats.running ? ` · ${plural(o.stats.running, 'agent')} working` : ''}.` : o.stats.running ? `Nothing needs you. ${plural(o.stats.running, 'agent')} working.` : 'Nothing needs you. Nothing is running.';

    // stats
    const usable = data.accounts.value.filter((a) => canWork(a)).length;
    const nextLift = o.limits[0];
    const tile = (href, name, value, small, extra) => h('a', { class: 'stat', href }, h('span', { class: 'label' }, name), h('div', { class: 'stat-value' }, value, small ? h('small', null, small) : null), extra || null);
    render(stats,
      tile('/sessions', 'Working', String(o.stats.running), o.stats.running === 1 ? 'agent' : 'agents'),
      tile('#needs', 'Need you', String(n), asked ? plural(asked, 'question') : ''),
      tile('/nodes', 'Fleet', `${o.stats.nodesOnline}`, `of ${o.stats.nodesTotal} online · ${plural(o.stats.jobs, 'job')}`),
      tile('/accounts', 'Accounts free', String(usable), `of ${data.accounts.value.filter((a) => !a.disabled).length}`, nextLift ? h('div', { class: 'xs muted stat-extra' }, 'next lifts in ', countdown(nextLift.until)) : null));

    // limits
    limitsHost.hidden = !o.limits.length;
    if (o.limits.length) {
      render(limitsHost, o.limits.map((l) => h('a', { class: 'limit-row', href: '/accounts' }, icon('hourglass'), avatar(l.account.provider, { small: true, label: true }),
        h('span', { class: 'grow truncate' }, h('b', null, l.account.label), ' is limited'), h('span', { class: 'small' }, 'lifts in ', countdown(l.until, { done: 'a moment' })))));
    }

    // needs: reconciled by key so that a half-typed answer survives updates
    needsCount.hidden = !n;
    needsCount.textContent = String(n);
    // Read again by the time a card has closed: something new may have come.
    const closing = (el) => leave(el, () => { if (!needsHost.children.length) paint(); });
    if (!n && needsHost.querySelector(':scope > .need')) {
      reconcile(needsHost, [], String, null, null, closing);
    } else if (!n) {
      render(needsHost, empty('circle-check', 'Nothing requires you', 'No question or failure is waiting. Galactus keeps watch; new ones appear here.', null, { compact: false }));
    } else {
      if (needsHost.querySelector(':scope > .empty, :scope > [role=status]')) needsHost.replaceChildren();
      reconcile(needsHost, needs, (x) => x.key + ':' + x.kind, (x) => { const el = needCard(x, ctx); el.dataset.sig = needSig(x); return el; }, (el, x) => paintNeed(el, x, ctx), closing);
    }

    // finished turns: news, but nothing waits for the user
    const turns = finishedTurns(data.sessions.value, prefs.seen.value).filter((x) => mayUse('project', x.project_id));
    turnsSec.hidden = !turns.length;
    turnsCount.textContent = String(turns.length);
    render(turnsHost, (allTurns ? turns : turns.slice(0, TURNS)).map(turnRow));
    turnsMore.hidden = turns.length <= TURNS;
    turnsMore.textContent = allTurns ? 'Show fewer' : `${turns.length - TURNS} more`;

    // digest
    if (!o.digest.length) {
      render(digestHost, empty('history', 'Quiet', range.value === 'visit' ? 'Nothing happened since you were last here.' : 'Nothing happened in this period.', null, { compact: true }));
    } else {
      const open = prefs.ui.get('home.open', {});
      render(digestHost, o.digest.map((g, i) => {
        const key = g.projectID || '_';
        const d = h('details', { class: 'digest-group', open: key in open ? open[key] : i < 3 },
          h('summary', null, icon('chevron-right', { cls: 'twist' }),
            h('div', { class: 'grow' }, h('div', { class: 'digest-title' }, g.project ? g.project.name : 'Unsorted'), h('div', { class: 'small muted' }, digestSummary(g))),
            h('span', { class: 'count' }, g.entries.length)),
          h('div', { class: 'list' }, g.entries.slice(0, 12).map(digestEntry),
            g.entries.length > 12 ? h('a', { class: 'row digest-more', href: g.projectID ? `/projects/${g.projectID}` : '/sessions' }, `${g.entries.length - 12} more…`) : null));
        d.addEventListener('toggle', () => prefs.ui.set('home.open', { ...prefs.ui.get('home.open', {}), [key]: d.open }));
        return d;
      }));
    }

    paintIdeas();
  }

  function paintIdeas() {
    const unsorted = data.ideas.value.filter((i) => !i.project_id && !i.session_id);
    if (!unsorted.length) { render(ideasHost); return; }
    const rowFor = (idea) => {
      const proj = projectSelect('', { unsorted: 'Move to…' });
      proj.classList.add('idea-move');
      proj.addEventListener('change', async () => {
        if (!proj.value) return;
        try { data.ideas.upsert(await api.ideas.move(idea.id, proj.value)); toast(`Moved to ${data.projectName(proj.value)}.`, { tone: 'ok' }); } catch (err) { proj.value = ''; toastError(err); }
      });
      return h('div', { class: 'idea-row' }, priorityFlag(idea.priority, async (p) => data.ideas.upsert(await api.ideas.prioritize(idea.id, p))),
        h('div', { class: 'grow' }, h('div', { class: 'idea-row-text clamp-3' }, idea.text), attachedFiles(idea.files, (name) => api.ideas.file(idea.id, name)), h('div', { class: 'xs faint hstack gap-1' }, idea.source === 'discord' ? [icon('discord', { size: 13 }), 'Discord · '] : idea.source === 'chat' ? 'Ask · ' : null, timeEl(idea.created_at))),
        h('div', { class: 'idea-row-actions' }, proj, button('Start', { size: 'sm', icon: 'play', onclick: () => ctx.newSession({ projectID: '', prompt: idea.text, ideaID: idea.id, files: ideaFiles(idea) }) })));
    };
    if (!ideasHost.firstChild) ideasHost.append(h('div', { class: 'section-head' }, h('h2', { class: 'section-title' }, 'Ideas to sort'), h('span', { class: 'count' })), h('div', { class: 'list boxed idea-list' }));
    ideasHost.querySelector('.count').textContent = String(unsorted.length);
    reconcile(ideasHost.querySelector('.idea-list'), unsorted, (i) => `${i.id}:${i.priority}`, rowFor);
  }

  // A burst of live events repaints once, and never more than twice a second.
  let timer = null;
  const soon = () => { if (!timer) timer = setTimeout(() => { timer = null; paint(); }, 400); };
  for (const c of [data.sessions, data.accounts, data.projects, data.pullRequests, data.deployments, data.ideas, data.clusters]) s.on(c, soon);
  s.on(free, soon);
  s.on(prefs.seen, () => paint());
  // An answered question closes with the click, not with the next repaint.
  let waiting = 0;
  s.on(data.needs, (list) => { if (list.length < waiting) paint(); else soon(); waiting = list.length; }, { immediate: true });
  // Node load ticks every few seconds; only the online count matters here.
  let nodeSig = '';
  s.on(data.nodes, (list) => { const sig = list.map((x) => `${x.id}${x.online}${x.load ? x.load.running_jobs : 0}`).join(); if (sig !== nodeSig) { nodeSig = sig; soon(); } });
  s.on(range, paint);
  s.add(() => clearTimeout(timer));
  pullToRefresh(scroller, refresh);

  paint();
  load();
  if (location.hash) requestAnimationFrame(() => document.getElementById(location.hash.slice(1))?.scrollIntoView());

  return { dispose: () => s.dispose() };
}
