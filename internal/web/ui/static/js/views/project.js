// One project: its memory (the four files every agent reads), sessions,
// ideas, pull requests and deployments.

import { h, icon, mount as render, reconcile } from '../core/dom.js';
import * as api from '../core/api.js';
import * as data from '../core/data.js';
import * as prefs from '../core/prefs.js';
import { can, seesAll, mayUse, mayManage } from '../core/me.js';
import { ownerTag } from '../ui/share.js';
import { scope } from '../core/store.js';
import * as seen from '../core/seen.js';
import { agentLabel, agentShort, plural, STATE_LABEL, stateTone, atWork, shortCommit, isZeroTime, fmtTime } from '../lib/format.js';
import { markdown, fileDiff } from '../ui/content.js';
import { projectMark } from '../ui/project-icon.js';
import { avatar, timeEl, tabs, segmented, skeleton, empty, button, busy, confirm, toast, toastError, pageHead, pill, statePill, sessionPill, tag, errorBox, menu, iconButton, spinner, major } from '../ui/kit.js';
import { openGoBack } from './go-back.js';
import { openExport } from './move-project.js';
import { openChat } from '../ui/chat.js';
import { priorityFlag } from '../ui/priority.js';
import { ideaBox } from './home.js';
import { openSecrets } from './deploy/secrets.js';
import { missingSecrets, secretsOf } from '../lib/secrets.js';
import { cancelButton, clusterPath, inProgress, openDeploySheet, rollback } from './deploy/shared.js';
import { rollbackCommit, projectURL } from '../lib/cluster.js';
import { attachedFiles, ideaFiles } from '../ui/attach.js';
import { ideaButtons, ideaSig } from './idea-edit.js';
import { waitsLine } from './idea-after.js';
import { autoIdeasBar, autoLine, autoSig, holdButton } from './ideas-auto.js';
import { onwardPanel } from './onward.js';
import { settingsPanel, projectBadges, badgeSig, hasProjectSettings, pushes } from './project-settings.js';

const FILES = [
  { id: 'status', label: 'Status', file: 'docs/STATUS.md', hint: 'Where the work stands right now.' },
  { id: 'idea', label: 'Idea', file: 'docs/IDEA.md', hint: 'What this project is and why.' },
  { id: 'requirements', label: 'Requirements', file: 'docs/REQUIREMENTS.md', hint: 'What it must do.' },
  { id: 'decisions', label: 'Decisions', file: 'docs/DECISIONS.md', hint: 'What was decided, and why.' },
];

// The API returns the memory files without history. To show what changed,
// the version last read in this browser is kept and compared.
const memKey = (pid, file) => `mem.${pid}.${file}`;

function memoryPanel(panel, project, s, ctx) {
  let which = prefs.ui.get('project.memfile', 'status');
  let memory = null;
  let showDiff = false;
  const body = h('div', { class: 'memory-body' }, skeleton({ rows: 6 }));
  const changedBar = h('div', { class: 'memory-changed', hidden: true });
  const seg = segmented(FILES.map((f) => ({ value: f.id, label: f.label })), which, (v) => { which = v; showDiff = false; prefs.ui.set('project.memfile', v); paint(); }, { label: 'Memory file' });
  const meta = h('div', { class: 'memory-meta small muted' });
  // A repository that came from GitHub, or is older than these files.
  const missingBar = h('div', { class: 'memory-changed memory-missing', hidden: true });
  const write = button('Have a session write them', { size: 'sm', kind: 'primary', icon: 'agents', onclick: () => busy(write, async () => {
    const { session, started } = await api.projects.writeMemory(project.id);
    data.sessions.upsert(session);
    if (!started) toast('A session is already at it. This is it.');
    ctx.navigate(`/sessions/${session.id}`);
  }) });
  render(panel, h('div', { class: 'memory-head' }, seg, meta), missingBar, changedBar, body);

  function paint() {
    if (!memory) return;
    const f = FILES.find((x) => x.id === which);
    const lacks = FILES.filter((x) => !(memory[x.id] || '').trim());
    missingBar.hidden = !lacks.length || !mayUse('project', project.id);
    if (!missingBar.hidden) {
      render(missingBar, icon('file'), h('span', { class: 'grow' }, h('b', null, `${lacks.map((x) => x.label).join(', ')} ${lacks.length === 1 ? 'is' : 'are'} missing. `),
        'A session can write what is missing from the code and the documents the project has. It changes no other file.'), write);
    }
    const text = memory[which] || '';
    const stored = prefs.ui.get(memKey(project.id, which), null);
    render(meta, h('span', { class: 'mono' }, f.file), ' · ', f.hint);
    // First sight of a file: remember it, nothing to compare with yet.
    if (!stored && text) prefs.ui.set(memKey(project.id, which), { text, at: new Date().toISOString() });
    const changed = stored && stored.text !== text;
    changedBar.hidden = !changed;
    // Mark the files that changed since they were last read here.
    for (const x of FILES) {
      const st = prefs.ui.get(memKey(project.id, x.id), null);
      const btn = seg.querySelector(`[data-value="${x.id}"]`);
      btn.classList.toggle('has-dot', !!(st && st.text !== (memory[x.id] || '')));
    }
    if (changed) {
      const toggleBtn = button(showDiff ? 'Show the file' : 'Show what changed', { size: 'sm', icon: showDiff ? 'file' : 'file-diff', onclick: () => { showDiff = !showDiff; paint(); } });
      const read = button('Mark as read', { size: 'sm', kind: 'ghost', onclick: () => { prefs.ui.set(memKey(project.id, which), { text, at: new Date().toISOString() }); showDiff = false; paint(); } });
      render(changedBar, icon('history'), h('span', { class: 'grow' }, 'Changed since you last read it', isZeroTime(stored.at) ? null : ` (${fmtTime(stored.at)})`), toggleBtn, read);
    }
    if (!text.trim()) {
      render(body, empty('file', `${f.label} is empty`, 'The agent fills this in as part of its work; an end-of-turn check keeps it current.', null, { compact: true }));
    } else if (changed && showDiff) {
      render(body, fileDiff(f.file, { old: stored.text, new: text }));
    } else {
      render(body, markdown(text, { cls: 'md doc' }));
    }
  }

  const load = () => api.projects.memory(project.id, { signal: s.abort() }).then((m) => { memory = m || {}; paint(); })
    .catch((err) => { if (err.name !== 'AbortError') render(body, errorBox(err, () => { render(body, skeleton({ rows: 6 })); load(); }, 'The memory files could not be read')); });
  load();
  // A finished turn may have rewritten the files.
  s.on(data.sessions, (() => {
    let sig = '';
    return (list) => {
      const next = list.filter((x) => x.project_id === project.id && x.state === 'idle').map((x) => x.updated_at).join();
      if (sig && next !== sig) api.projects.memory(project.id).then((m) => { memory = m || {}; paint(); }).catch(() => {});
      sig = next;
    };
  })());
}

/** The button below a list that shows or hides what is finished in it. */
function moreButton(onclick) {
  const label = h('span');
  const b = button('', { size: 'sm', kind: 'ghost', icon: 'archive', onclick });
  b.append(label);
  b.show = (n, shown, noun) => {
    b.hidden = !n;
    b.setAttribute('aria-expanded', String(shown));
    label.textContent = `${shown ? 'Hide' : 'Show'} ${plural(n, noun)}`;
  };
  return b;
}

function sessionsPanel(panel, project, s, ctx) {
  const host = h('div', { class: 'list boxed' });
  // Finished sessions stay out of the way until they are asked for.
  let showDone = false;
  const none = h('p', { class: 'small muted' }, 'No open sessions.');
  const doneBtn = moreButton(() => { showDone = !showDone; paint(); });
  const view = h('div', { class: 'sess-panel' }, none, host, doneBtn);
  const row = (x) => h('a', { class: 'row', href: `/sessions/${x.id}` }, h('span', { class: 'sess-row-mark' }), h('div', { class: 'row-body' }, h('div', { class: 'row-title' }), h('div', { class: 'row-sub' })), h('div', { class: 'row-trail' }, h('span', { class: 'row-meta' }), h('span', { class: 'row-pill' })));
  const paintRow = (el, x) => {
    const sig = `${x.state}|${data.waitsForName(x)}|${!!x.waits_for_room}${!!x.waits_for_disk}|${x.title}|${x.updated_at}`;
    if (el.dataset.sig === sig) return;
    el.dataset.sig = sig;
    render(el.querySelector('.sess-row-mark'), avatar(x.agent, { live: atWork(x) }));
    el.querySelector('.row-title').textContent = data.sessionTitle(x);
    render(el.querySelector('.row-sub'), agentShort(x.agent), x.own ? ' · Galactus’s own' : '', x.model ? ` · ${x.model}` : '', x.branch ? h('span', { class: 'mono' }, ` · ${x.branch}`) : '');
    render(el.querySelector('.row-meta'), timeEl(x.updated_at));
    render(el.querySelector('.row-pill'), sessionPill(x, data.waitsForName(x)));
  };
  const paint = () => {
    const all = data.sessions.value.filter((x) => x.project_id === project.id);
    const isDone = (x) => data.finished.value.sessions.has(x.id);
    const open = all.filter((x) => !isDone(x));
    if (!all.length) {
      render(panel, empty('agents', 'No sessions yet', `Start an agent on ${project.name}. It works on its own branch and ${pushes(project) ? `ships finished work to ${project.default_branch || 'the default branch'}` : 'opens a pull request'}.`, !mayUse('project', project.id) ? null : button('New session', { kind: 'primary', icon: 'plus', onclick: () => ctx.newSession({ projectID: project.id }) }), { compact: true }));
      return;
    }
    if (!view.isConnected) render(panel, view);
    const list = showDone ? [...open, ...all.filter(isDone)] : open;
    none.hidden = open.length > 0;
    host.hidden = !list.length;
    doneBtn.show(all.length - open.length, showDone, 'finished session');
    reconcile(host, list, (x) => x.id, row, paintRow);
    for (const el of host.children) { const x = data.sessions.get(el.dataset.key); if (x) paintRow(el, x); }
  };
  s.on(data.sessions, paint);
  s.on(data.questions, paint);
  s.on(data.users, paint);
  s.on(data.finished, paint);
  if (data.stateOf('sessions').value.status === 'ready') paint(); else { render(panel, skeleton({ rows: 4 })); data.need('sessions').then(paint).catch((err) => render(panel, errorBox(err, () => data.refresh('sessions').then(paint)))); }
}

function ideasPanel(panel, project, s, ctx) {
  const mine = h('div', { class: 'list boxed idea-list' });
  const other = h('div', { class: 'list boxed idea-list' });
  const mineEmpty = h('div');
  // Fixed ideas stay out of the way until they are asked for.
  let showFixed = false;
  const fixedBtn = moreButton(() => { showFixed = !showFixed; paint(); });
  const fixed = (i) => data.finished.value.ideas.get(i.id) || '';
  const stopped = (i) => data.finished.value.stopped.get(i.id) || '';
  // It may only have wanted an answer.
  const resting = (i) => data.sessions.get(i.session_id)?.state === 'idle';
  const stage = (i) => {
    const [text, tone] = { shipped: ['Shipped', 'ok'], done: ['Done', 'ok'], closed: ['Session closed', 'muted'] }[fixed(i)]
      || { stopped: ['Stopped, not finished', 'warning'], 'pull-request': ['Pull request opened', 'warning'] }[stopped(i)]
      || [i.auto ? 'Started automatically' : 'Started', 'ok'];
    return pill(text, tone, { dot: false });
  };
  const otherWrap = h('section', { class: 'section', hidden: true }, h('div', { class: 'section-head' }, h('h2', { class: 'section-title' }, major('Unsorted ideas', { face: true })), h('span', { class: 'small muted' }, 'not in a project yet')), other);
  const work = mayUse('project', project.id);
  render(panel, work ? h('div', { class: 'card idea-capture' }, ideaBoxFor(project, s, ctx)) : null, work ? autoIdeasBar(s) : null, h('section', { class: 'section' }, h('div', { class: 'section-head' }, h('h2', { class: 'section-title' }, major(`Ideas for ${project.name}`, { face: true }))), h('div', { class: 'sess-panel' }, mineEmpty, mine, fixedBtn)), otherWrap);

  const rowFor = (here) => (idea) => {
    const el = h('div', { class: 'idea-row' });
    const actions = h('div', { class: 'idea-row-actions' });
    if (idea.session_id) {
      const how = fixed(idea);
      if (work && how !== 'shipped' && (how || stopped(idea) || resting(idea))) {
        const done = button(how === 'done' ? 'Not done' : 'Done', { size: 'sm', kind: 'ghost', icon: how === 'done' ? null : 'check', title: how === 'done' ? 'Take the mark back' : 'Nothing is left to do for this idea' });
        done.addEventListener('click', () => busy(done, async () => { data.ideas.upsert(await api.ideas.done(idea.id, how !== 'done')); }));
        if (how !== 'closed') actions.append(done);
        if (stopped(idea) || how === 'closed') actions.append(button('Start again', { size: 'sm', icon: 'refresh', onclick: () => ctx.newSession({ prompt: idea.text, ideaID: idea.id, projectID: project.id, files: ideaFiles(idea) }) }));
      }
      if (data.sessions.get(idea.session_id)) actions.append(button('Open session', { size: 'sm', href: `/sessions/${idea.session_id}` }));
    } else if (work) {
      const moveBtn = button(here ? 'Move' : `Move here`, { size: 'sm', kind: 'ghost', icon: 'swap' });
      moveBtn.addEventListener('click', () => {
        if (!here) { busy(moveBtn, async () => { data.ideas.upsert(await api.ideas.move(idea.id, project.id)); }); return; }
        // Ideas without a project are the administrators'.
        const targets = [...(seesAll() ? [{ label: 'Unsorted', id: '' }] : []), ...data.workable().filter((p) => p.id !== project.id).map((p) => ({ label: p.name, id: p.id }))];
        menu(moveBtn, targets.map((t) => ({ icon: t.id ? 'projects' : 'inbox', label: t.label, run: async () => { try { data.ideas.upsert(await api.ideas.move(idea.id, t.id)); toast(`Moved to ${t.label}.`, { tone: 'ok' }); } catch (err) { toastError(err); } } })), { title: 'Move idea to' });
      });
      actions.append(...ideaButtons(idea), ...[here && holdButton(idea)].filter(Boolean), moveBtn, button('Start session', { size: 'sm', icon: 'play', onclick: () => ctx.newSession({ prompt: idea.text, ideaID: idea.id, projectID: project.id, files: ideaFiles(idea) }) }));
    }
    if (!idea.session_id && work) el.append(priorityFlag(idea.priority, async (p) => data.ideas.upsert(await api.ideas.prioritize(idea.id, p))));
    el.append(h('div', { class: 'grow' }, h('div', { class: 'idea-row-text' }, idea.text), idea.reason ? h('div', { class: 'small muted' }, 'Because: ', idea.reason) : null, attachedFiles(idea.files, (name) => api.ideas.file(idea.id, name)), waitsLine(idea),
      h('div', { class: 'xs faint hstack gap-1' }, idea.source === 'discord' ? [icon('discord', { size: 13 }), 'Discord · '] : idea.source === 'chat' ? 'Ask · ' : idea.source === 'galactus' ? 'Galactus’s own · ' : null, timeEl(idea.created_at), idea.session_id ? [' · ', stage(idea)] : null, here ? autoLine(idea) : null)), actions);
    return el;
  };
  const paint = () => {
    const all = data.ideas.value;
    const own = all.filter((i) => i.project_id === project.id);
    const loose = all.filter((i) => !i.project_id && !i.session_id);
    // First what would be forgotten otherwise.
    const open = own.filter((i) => !fixed(i)).sort((a, b) => Number(!!stopped(b)) - Number(!!stopped(a)));
    const list = showFixed ? [...open, ...own.filter(fixed)] : open;
    fixedBtn.show(own.length - open.length, showFixed, 'fixed idea');
    mineEmpty.hidden = open.length > 0;
    render(mineEmpty, open.length ? null : h('p', { class: 'muted small' }, own.length ? 'No open ideas.' : 'Nothing here yet. Ideas also arrive from Discord and from Ask, when you tell it to write one down.'));
    mine.hidden = !list.length;
    reconcile(mine, list, (i) => `${i.id}:${i.session_id}:${fixed(i)}${stopped(i)}:${resting(i)}:${data.sessions.has(i.session_id)}:${i.project_id}:${i.priority}:${autoSig(i)}:${ideaSig(i)}`, rowFor(true));
    otherWrap.hidden = !loose.length;
    reconcile(other, loose, (i) => `${i.id}:${i.priority}:${ideaSig(i)}`, rowFor(false));
  };
  s.on(data.ideas, paint);
  s.on(data.finished, paint);
  s.on(data.autoIdeas, paint);
  s.on(data.projects, paint);
  data.need('ideas').then(paint).catch((err) => render(mineEmpty, errorBox(err, () => data.refresh('ideas'))));
}

function ideaBoxFor(project, s, ctx) {
  const form = ideaBox(s, { projectID: project.id });
  form.startButton.addEventListener('click', () => { const v = form.take(); ctx.newSession({ ...v, projectID: v.projectID || project.id }); });
  return form;
}

function prsPanel(panel, project, s) {
  const paint = () => {
    const list = data.pullRequests.value.filter((p) => p.project_id === project.id);
    if (!list.length) { render(panel, empty('pr', 'No pull requests yet', pushes(project) ? `This project pushes finished work straight to ${project.default_branch || 'the default branch'}. Pull requests are a choice in its settings.` : 'Agents push work branches and open a pull request per session; you merge.', null, { compact: true })); return; }
    render(panel, h('div', { class: 'list boxed' }, list.map((p) => {
      const sess = data.sessions.get(p.session_id);
      return h('div', { class: 'row pr-row' }, h('span', { class: 'digest-ic', dataset: { tone: 'ok' } }, icon('pr')),
        h('div', { class: 'row-body' },
          h('a', { class: 'row-title pr-title', href: p.pr.url, target: '_blank', rel: 'noopener noreferrer' }, `#${p.pr.number} ${p.pr.title}`),
          h('div', { class: 'row-sub' }, h('span', { class: 'mono' }, p.pr.branch), sess ? [' · from ', h('a', { href: `/sessions/${sess.id}` }, data.sessionTitle(sess))] : null)),
        h('div', { class: 'row-trail' }, h('span', { class: 'row-meta' }, timeEl(p.opened_at)), h('a', { class: 'icon-btn icon-btn-sm', href: p.pr.url, target: '_blank', rel: 'noopener noreferrer', aria: { label: 'Open on GitHub' } }, icon('external'))));
    })));
  };
  s.on(data.pullRequests, paint);
  s.on(data.sessions, paint);
  render(panel, skeleton({ rows: 3 }));
  data.need('pullRequests').then(paint).catch((err) => render(panel, errorBox(err, () => data.refresh('pullRequests').then(paint))));
}

function deployPanel(panel, project, s, ctx) {
  const host = h('div', { class: 'grid wide-cards' });
  const backups = new Map(); // cluster id -> {status, snapshots} | 'none'

  function paint() {
    const clusters = data.clusters.value;
    if (!clusters.length) {
      render(panel, empty('rocket', 'No cluster yet', 'A cluster is a few servers of yours that run what your projects deploy.', button('Set one up', { kind: 'primary', href: '/deploy' }), { compact: true }));
      return;
    }
    const mine = data.deployments.value.filter((d) => d.project_id === project.id);
    const cards = clusters.map((c) => {
      const list = mine.filter((d) => d.cluster_id === c.id);
      const latest = list[0];
      const url = projectURL(c, project.id);
      const b = backups.get(c.id);
      const bk = b && b !== 'none' && b.status ? b.status : null;
      const stale = bk && !isZeroTime(bk.last_success) && Date.now() - new Date(bk.last_success).getTime() > 48 * 3_600_000;
      const actions = h('div', { class: 'card-foot' }, button('Deploy', { size: 'sm', icon: 'rocket', onclick: () => openDeploySheet(ctx, { projectID: project.id, clusterID: c.id }) }));
      const lacks = missingSecrets(c, project.id);
      if (inProgress(latest)) actions.append(cancelButton(() => latest, { small: true }));
      if (rollbackCommit(list, project.id, c.id)) actions.append(button('Roll back', { size: 'sm', icon: 'history', onclick: () => rollback(ctx, project.id, c) }));
      actions.append(button(secretsOf(c, project.id).length ? `Secrets (${secretsOf(c, project.id).length})` : 'Secrets', { size: 'sm', kind: 'ghost', icon: 'key', onclick: () => openSecrets({ projectID: project.id, clusterID: c.id }) }));
      if (bk && bk.configured) {
        const now = button('Back up now', { size: 'sm', kind: 'ghost', icon: 'database' });
        now.addEventListener('click', () => busy(now, async () => { await api.deploy.backupNow(project.id, c.id); toast('Backup taken.', { tone: 'ok' }); loadBackup(c); }));
        actions.append(now);
      }
      return h('div', { class: 'card', dataset: { key: c.id } },
        h('div', { class: 'card-head' }, h('span', { class: 'digest-ic', dataset: { tone: 'muted' } }, icon('layers')),
          h('div', { class: 'grow', style: { 'min-width': '0' } }, h('a', { class: 'card-title', href: clusterPath(c.id) }, c.name), h('div', { class: 'card-sub truncate' }, plural(c.machines.length, 'server')))),
        latest ? h('a', { class: 'deploy-latest', href: `/deploy/deployments/${latest.id}` }, statePill(latest.state),
          h('span', { class: 'mono small' }, shortCommit(latest.commit) || 'no commit'), h('span', { class: 'grow' }), h('span', { class: 'xs faint' }, timeEl(isZeroTime(latest.ended_at) ? latest.started_at : latest.ended_at)))
          : h('p', { class: 'small muted deploy-latest' }, 'Not deployed here yet.'),
        url ? h('p', { class: 'small truncate' }, h('a', { href: url, target: '_blank', rel: 'noopener' }, url.replace(/^https?:\/\//, ''))) : null,
        latest && latest.state === 'failed' && latest.error ? h('p', { class: 'inline-error clamp-2' }, latest.error) : null,
        lacks.length ? h('div', { class: 'small backup-line', dataset: { tone: 'warning' } }, icon('key'), `Needs a value before it can be deployed: ${lacks.join(', ')}`) : null,
        h('div', { class: 'small backup-line', dataset: { tone: stale || (bk && (bk.last_error || bk.warning)) ? 'warning' : '' } }, icon('database'),
          b === undefined ? 'Checking backups…' : !bk || !bk.configured ? ['No backups of project data are set up.', can('settings.manage') ? [' ', h('a', { href: '/settings#backups' }, 'Set them up')] : null]
            : [isZeroTime(bk.last_success) ? 'No successful backup yet' : ['Last backup ', timeEl(bk.last_success)], ` · ${plural((b.snapshots || []).length, 'snapshot')}`, bk.last_error ? ` · last error: ${bk.last_error}` : '', bk.warning ? ` · ${bk.warning}` : '']),
        actions,
        list.length > 1 ? h('details', { class: 'deploy-history' }, h('summary', null, icon('chevron-right', { cls: 'twist' }), `${list.length - 1} earlier`), h('div', { class: 'list' }, list.slice(1, 8).map((d) =>
          h('a', { class: 'row', href: `/deploy/deployments/${d.id}` }, h('div', { class: 'row-body' }, h('div', { class: 'row-title mono small' }, shortCommit(d.commit) || d.id.slice(-6)), h('div', { class: 'row-sub' }, timeEl(d.started_at))), pill(STATE_LABEL[d.state] || d.state, stateTone(d.state)))))) : null);
    });
    render(host, cards);
    if (!host.isConnected) render(panel, host);
  }

  function loadBackup(c) {
    api.deploy.backups(project.id, c.id).then((b) => { backups.set(c.id, b || 'none'); paint(); }).catch(() => { backups.set(c.id, 'none'); paint(); });
  }

  render(panel, skeleton({ cards: 2 }));
  data.need('clusters', 'deployments').then(() => {
    paint();
    for (const c of data.clusters.value) if (data.deployments.value.some((d) => d.project_id === project.id && d.cluster_id === c.id)) loadBackup(c); else backups.set(c.id, 'none');
    paint();
    s.on(data.deployments, paint);
    s.on(data.clusters, paint);
  }).catch((err) => render(panel, errorBox(err, () => data.refresh('clusters', 'deployments'))));
}

export function mount(root, params, ctx) {
  const s = scope();
  const id = params.id;
  const page = h('div', { class: 'page' }, h('div', { class: 'page-inner' }, h('div', { class: 'page-head' }), h('div', { class: 'pane-empty' }, spinner())));
  render(root, page);
  let tabsEl = null;

  function build(initial) {
    // A copy of its own, kept current below: the panels read it when they paint.
    const project = { ...initial };
    const work = mayUse('project', id);
    const manage = mayManage('project', id);
    const withSettings = hasProjectSettings() && manage;
    ctx.setTitle(project.name, { named: true });
    seen.markOpened(id);
    const moreBtn = iconButton('more-v', 'Project actions', { onclick: () => menu(moreBtn, [
      project.github_repo ? { icon: 'external', label: 'Open on GitHub', href: `https://github.com/${project.github_repo}`, external: true } : null,
      work ? { icon: 'bulb', label: 'Capture an idea', run: () => tabsEl.select('ideas') } : null,
      withSettings ? { icon: 'settings', label: 'Project settings', run: () => tabsEl.select('settings') } : null,
      manage ? { icon: 'history', label: 'Go back to an earlier state…', run: () => openGoBack(project) } : null,
      manage ? { icon: 'download', label: 'Export…', run: () => openExport(project) } : null,
      manage ? 'sep' : null,
      manage ? { icon: 'archive', label: 'Archive project', danger: true, run: archive } : null,
    ], { title: project.name }) });
    async function archive() {
      const ok = await confirm({ title: `Archive ${project.name}?`, message: 'The project disappears from the lists. Its repository and GitHub are not touched; open sessions should be closed first.', confirmLabel: 'Archive', danger: true });
      if (!ok) return;
      try { await api.projects.archive(project.id); data.projects.patch(project.id, { archived: true }); toast(`${project.name} archived.`, { tone: 'ok' }); ctx.navigate('/projects', { replace: true }); } catch (err) { toastError(err); }
    }
    async function resync() {
      const ok = await confirm({
        title: 'Resync requirements?',
        message: `A session goes through everything that was ever asked for in ${project.name}, in its documents, ideas and sessions, closed ones too. It checks each against what is really there and finishes what is missing.`,
        detail: 'It uses allowance of an account like any other session, for a large project a lot of it.',
        confirmLabel: 'Start',
      });
      if (!ok) return;
      await busy(resyncBtn, async () => {
        const { session, started } = await api.projects.resync(project.id);
        data.sessions.upsert(session);
        if (!started) toast('An earlier check has not ended yet. This is its session; close it to start over.');
        ctx.navigate(`/sessions/${session.id}`);
      });
    }
    const resyncBtn = button('Resync requirements', { icon: 'refresh', title: 'Check everything ever asked for in this project and finish what is missing', onclick: resync });
    resyncBtn.classList.add('project-resync');
    const sub = () => h('span', { class: 'hstack wrap' }, project.github_repo ? tag(project.github_repo, { icon: 'branch' }) : tag('not on GitHub', { tone: 'warning' }),
      tag(project.default_branch || 'main', { title: 'Default branch' }), h('span', { class: 'hstack gap-1 small muted' }, avatar(project.default_agent, { small: true }), agentLabel(project.default_agent)),
      ownerTag('project', id), work ? null : tag('view only', { icon: 'eye', title: 'You can look at its sessions but not steer them' }), projectBadges(project));
    const head = pageHead(project.name, {
      named: true,
      back: { href: '/projects', label: 'Projects' },
      sub: sub(),
      actions: [work ? button('New session', { kind: 'primary', icon: 'plus', onclick: () => ctx.newSession({ projectID: project.id }) }) : null, work ? button('Ask', { icon: 'question', title: 'Ask how this project is doing', onclick: () => openChat(project.id) }) : null, work ? resyncBtn : null, work || project.github_repo ? moreBtn : null],
    });
    head.classList.add('project-head');
    const count = (list) => (list.length ? list.length : null);
    tabsEl = tabs([
      { id: 'memory', label: 'Memory', icon: 'file', render: (p) => memoryPanel(p, project, s, ctx) },
      { id: 'sessions', label: 'Sessions', icon: 'agents', count: count(data.sessions.value.filter((x) => x.project_id === id && !data.finished.value.sessions.has(x.id))), render: (p) => sessionsPanel(p, project, s, ctx) },
      { id: 'ideas', label: 'Ideas', icon: 'bulb', count: count(data.waitingIdeas(id)), render: (p) => ideasPanel(p, project, s, ctx) },
      { id: 'onward', label: 'On its own', icon: 'bolt', render: (p) => onwardPanel(p, project, s) },
      { id: 'prs', label: 'Pull requests', icon: 'pr', count: count(data.pullRequests.value.filter((x) => x.project_id === id)), render: (p) => prsPanel(p, project, s) },
      !can('instance.manage') ? null : { id: 'deploy', label: 'Deployments', icon: 'rocket', render: (p) => deployPanel(p, project, s, ctx) },
      withSettings ? { id: 'settings', label: 'Settings', icon: 'settings', render: (p) => settingsPanel(p, id, s, ctx) } : null,
      // Settings are visited, not lived in: the next project opens on the tab used before them.
    ].filter(Boolean), { initial: params.query.tab || prefs.ui.get('project.tab', 'memory'), label: 'Project sections', onchange: (t) => { if (t !== 'settings') prefs.ui.set('project.tab', t); history.replaceState(null, '', `/projects/${id}?tab=${t}`); } });
    render(page.firstChild, head, tabsEl);
    // The project changed, here or elsewhere (live topic `project`).
    let headSig = '';
    const follow = () => {
      const p = data.projects.get(id);
      if (p) Object.assign(project, p);
      const sig = [project.name, project.github_repo, project.default_branch, project.default_agent, badgeSig(project), project.icon].join('|');
      if (sig === headSig) return;
      headSig = sig;
      ctx.setTitle(project.name, { named: true });
      head.setTitle(project.name);
      // setTitle replaced the title's content; the mark goes back in front.
      head.querySelector('.page-title').prepend(projectMark(project, { size: 32 }));
      head.setSub(sub());
    };
    s.on(data.projects, follow);
    s.on(data.meta, follow);
    follow();
    const counts = () => {
      tabsEl.setCount('sessions', count(data.sessions.value.filter((x) => x.project_id === id && !data.finished.value.sessions.has(x.id))));
      tabsEl.setCount('ideas', count(data.waitingIdeas(id)));
      tabsEl.setCount('prs', count(data.pullRequests.value.filter((x) => x.project_id === id)));
    };
    for (const c of [data.sessions, data.finished, data.ideas, data.pullRequests]) s.on(c, counts);
    data.need('sessions', 'ideas', 'pullRequests').then(counts).catch(() => {});
    data.needFinished().catch(() => {});
  }

  const fail = (err) => render(page.firstChild, h('div', { class: 'page-head' }), errorBox(err, err.status === 404 ? null : () => load(), err.status === 404 ? 'This project does not exist' : 'The project could not be loaded'),
    h('p', null, button('All projects', { href: '/projects' })));
  const load = async () => {
    // /meta says whether the server has project settings, which decides the tabs.
    // The shares say what the user may do in it, the users whose it is.
    await Promise.allSettled([data.need('meta'), data.need('shares'), data.need('users')]);
    if (!s.alive) return;
    const known = data.projects.get(id);
    if (known) { build(known); return; }
    api.projects.get(id, { signal: s.abort() }).then((p) => { data.projects.upsert(p); build(p); }).catch((err) => { if (err.name !== 'AbortError') fail(err); });
  };
  load();

  return { dispose: () => s.dispose() };
}
