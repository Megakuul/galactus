// One session: header with the live activity line, the pinned plan, the
// conversation, the message box and the context panel.

import { createAside } from './aside.js';
import { openChat } from '../../ui/chat.js';
import { h, icon, mount, isPhone } from '../../core/dom.js';
import * as api from '../../core/api.js';
import * as data from '../../core/data.js';
import * as prefs from '../../core/prefs.js';
import { can, mayUse, shares } from '../../core/me.js';
import { scope } from '../../core/store.js';
import { agentShort, fmtClock, plural } from '../../lib/format.js';
import { activity } from '../../lib/timeline.js';
import { statePill, avatar, iconButton, menu, sheet, confirm, busy, toast, toastError, errorBox, skeleton, field, select, note, progress, button } from '../../ui/kit.js';
import * as ambience from '../../ui/ambience.js';
import { screenKeys } from '../../ui/shortcuts.js';
import { createModel } from './model.js';
import { createTimelineView } from './timeline.js';
import { createComposer } from './composer.js';
import { createPanel } from './panel.js';
import { planList } from './toolviews.js';
import { openHandoff } from './handoff.js';
import { githubMissingNote } from '../integrations.js';
import { pushes } from '../project-settings.js';

const SYNC_PROMPT = (base) => `The default branch (${base}) has new commits. They are fetched as origin/${base}. Bring this branch up to date with it (rebase or merge, whichever keeps history clearer), resolve conflicts carefully, and run the tests afterwards.`;

/**
 * Mounts the session `id` into `root`. Returns {dispose()}.
 * @param {{back?: string}} opts back: where the phone's back arrow goes
 */
export function mountSession(root, id, ctx, opts = {}) {
  const s = scope();
  const model = createModel(id);
  s.add(() => model.dispose());

  // ------------------------------------------------------------- header
  const titleEl = h('h1', { class: 'sess-title truncate', tabindex: '-1' }, 'Session');
  const subEl = h('div', { class: 'sess-sub truncate' });
  const pillSlot = h('span', { class: 'sess-pill' });
  const mark = h('span', { class: 'sess-mark' });
  const actEl = h('div', { class: 'sess-activity', role: 'status', aria: { live: 'polite' } });
  const searchBtn = iconButton('search', 'Search this session (Ctrl F)', { onclick: () => openSearch() });
  const outlineBtn = iconButton('outline', 'Turn outline (O)', { onclick: () => openOutline() });
  const panelBtn = iconButton('panel', 'Context panel (I)', { onclick: () => togglePanel(), pressed: false });
  const moreBtn = iconButton('more-v', 'Session actions', { onclick: () => menu(moreBtn, actions(), { title: 'Session' }) });
  moreBtn.setAttribute('aria-haspopup', 'menu');
  const asideBtn = iconButton('message', 'Ask a side question (b)', { onclick: () => toggleAside() });
  const pauseBtn = iconButton('pause', 'Pause: the agent writes down where it is and stops', { onclick: () => togglePause() });
  pauseBtn.classList.add('sess-pause');
  const header = h('header', { class: 'sess-head' },
    h('a', { class: 'icon-btn sess-back', href: opts.back || '/sessions', aria: { label: 'Back to sessions' } }, icon('chevron-left')),
    mark,
    h('div', { class: 'grow sess-heading' }, h('div', { class: 'hstack' }, titleEl, pillSlot), subEl),
    h('div', { class: 'sess-actions' }, pauseBtn, asideBtn, searchBtn, outlineBtn, panelBtn, moreBtn));

  // -------------------------------------------------------- search bar
  const searchInput = h('input', { class: 'input', type: 'search', placeholder: 'Search this session…', aria: { label: 'Search this session' }, enterkeyhint: 'search' });
  const searchCount = h('span', { class: 'small muted num sess-search-count' });
  const searchMore = h('button', { class: 'btn btn-sm btn-ghost', type: 'button', hidden: true }, 'Search earlier too');
  const searchBar = h('div', { class: 'sess-search', hidden: true, role: 'search' },
    icon('search'), searchInput, searchCount,
    iconButton('chevron-up', 'Previous match', { small: true, onclick: () => paintHits(view.stepHit(-1)) }),
    iconButton('chevron-down', 'Next match', { small: true, onclick: () => paintHits(view.stepHit(1)) }),
    searchMore,
    iconButton('x', 'Close search', { small: true, onclick: () => closeSearch() }));

  // ---------------------------------------------------------- plan bar
  const planBar = h('button', { class: 'planbar', type: 'button', hidden: true, aria: { expanded: 'false' } });
  const planBody = h('div', { class: 'planbody', hidden: true });
  const planProgress = progress(0);

  const body = h('div', { class: 'sess-body' }, skeleton({ rows: 6 }));
  const main = h('section', { class: 'sess-main' }, header, actEl, searchBar, planBar, planBody, body);
  const side = h('aside', { class: 'sess-side', aria: { label: 'Session context' }, hidden: true });
  const el = h('div', { class: 'sess' }, main, side);
  mount(root, el);

  // Side questions: built on first use, part of this screen until it closes.
  let aside = null;
  /** False for someone the project is only shared with to view. */
  const steers = () => !!model.session.value && mayUse('project', model.session.value.project_id);
  function toggleAside() {
    if (!steers()) return;
    if (!aside) {
      aside = createAside(id, { onClose: () => asideBtn.setAttribute('aria-pressed', 'false') });
      main.append(aside.el);
    }
    aside.toggle();
    asideBtn.setAttribute('aria-pressed', String(aside.isOpen()));
  }

  let view = null;
  let composer = null;
  let panel = null;
  let panelOpen = false;
  let sidePanel = null;

  // ------------------------------------------------------------ painting

  async function togglePause() {
    const paused = model.session.value?.state === 'paused';
    const ok = await busy(pauseBtn, async () => { await (paused ? model.resume() : model.pause()); return true; });
    if (ok && !paused && model.session.value?.state === 'running') toast({ title: 'Pausing', body: 'The agent writes down where it and its sub-agents are, then everything stops.' });
  }

  function paintPause() {
    const state = model.session.value?.state;
    const paused = state === 'paused';
    pauseBtn.hidden = !state || state === 'closed' || !steers();
    asideBtn.hidden = !steers();
    pauseBtn.disabled = model.tl.pausing;
    const text = paused ? 'Resume where it left off' : 'Pause: the agent writes down where it is and stops';
    if (pauseBtn.title === text) return;
    pauseBtn.title = text;
    pauseBtn.setAttribute('aria-label', text);
    mount(pauseBtn, icon(paused ? 'play' : 'pause'));
  }

  function paintHead() {
    const sess = model.session.value;
    if (!sess) return;
    const title = data.sessionTitle(sess);
    titleEl.textContent = title;
    ctx.setTitle(title);
    mount(pillSlot, statePill(sess.state));
    mount(mark, avatar(sess.agent, { live: sess.state === 'running' }));
    mount(subEl, h('a', { href: `/projects/${sess.project_id}` }, data.projectName(sess.project_id)), ' · ', agentShort(sess.agent),
      sess.model ? [' · ', h('span', { class: 'mono' }, sess.model)] : null,
      sess.branch ? [' · ', h('span', { class: 'mono' }, sess.branch)] : null);
    paintPause();
    paintActivity();
    ambience.working(`session ${id}`, sess.state === 'running');
  }

  let lastAct = '';
  function paintActivity() {
    const sess = model.session.value;
    if (!sess) return;
    const act = activity(model.tl, sess.state);
    const key = act.tone + act.text;
    if (key === lastAct) return;
    lastAct = key;
    actEl.dataset.tone = act.tone;
    mount(actEl, act.tone === 'live' ? h('span', { class: 'orbit is-live' }) : h('span', { class: 'act-dot' }), h('span', { class: ['truncate', act.code && 'mono'] }, act.text));
  }

  let planOpen = false;
  function paintPlan() {
    const p = model.tl.plan;
    planBar.hidden = !p || !p.items.length;
    if (planBar.hidden) { planBody.hidden = true; return; }
    const current = p.items.find((t) => t.status === 'in_progress') || p.items.find((t) => t.status === 'pending');
    const done = p.done === p.total;
    planProgress.update(p.total ? p.done / p.total : 0);
    mount(planBar, icon('plan'),
      h('span', { class: 'planbar-text truncate' }, h('b', null, 'Plan'), ' ', done ? 'All steps done' : current ? current.active || current.text : ''),
      h('span', { class: 'planbar-count num' }, `${p.done}/${p.total}`), icon('chevron-down', { cls: 'planbar-chev' }), planProgress);
    planBar.setAttribute('aria-expanded', String(planOpen));
    planBody.hidden = !planOpen;
    if (planOpen) mount(planBody, planList(p.items), h('div', { class: 'xs faint' }, `Updated ${fmtClock(p.time)}`));
  }
  planBar.addEventListener('click', () => { planOpen = !planOpen; paintPlan(); });

  // -------------------------------------------------------------- panel

  function ensurePanel() {
    if (!panel) panel = createPanel(model, ctx, { onShowPlan: showPlan, onShip: ship, onHandoff: handoff, onSync: sync, onJump: (key) => view.scrollToKey(key, { block: 'center' }) });
    return panel;
  }

  function togglePanel(force) {
    if (isPhone()) {
      // A slide-over on a phone; the panel element moves into the sheet and
      // back, so its state (a half-typed answer) is kept.
      if (sidePanel) return;
      const p = ensurePanel();
      sidePanel = sheet({ title: 'Context', side: true, focus: false, onClose: () => { sidePanel = null; side.append(p.el); } }, () => p.el);
      return;
    }
    panelOpen = force ?? !panelOpen;
    side.hidden = !panelOpen;
    el.classList.toggle('has-side', panelOpen);
    panelBtn.setAttribute('aria-pressed', String(panelOpen));
    if (panelOpen && !side.firstChild) side.append(ensurePanel().el);
    prefs.ui.set('panel', panelOpen);
  }

  function showPlan() {
    const p = model.tl.plan;
    if (!p) return;
    document.querySelector('dialog.side[open]')?.close();
    view.scrollToKey('s' + p.seq) || toast('That part of the conversation is not loaded. Scroll up to load earlier messages.');
  }

  // -------------------------------------------------------------- search

  function paintHits({ count, index }) {
    searchCount.textContent = searchInput.value.trim() ? (count ? `${index + 1} of ${count}` : 'No matches') : '';
    searchMore.hidden = !model.hasEarlier.value || !searchInput.value.trim();
  }
  function openSearch() {
    searchBar.hidden = false;
    searchInput.focus();
    searchInput.select();
  }
  function closeSearch() {
    searchBar.hidden = true;
    searchInput.value = '';
    if (view) paintHits(view.setQuery(''));
  }
  let searchTimer = null;
  searchInput.addEventListener('input', () => {
    clearTimeout(searchTimer);
    searchTimer = setTimeout(() => paintHits(view.setQuery(searchInput.value)), 160);
  });
  searchInput.addEventListener('keydown', (e) => {
    if (e.key === 'Enter') { e.preventDefault(); clearTimeout(searchTimer); paintHits(view.hitState().count && searchInput.dataset.q === searchInput.value ? view.stepHit(e.shiftKey ? 1 : -1) : view.setQuery(searchInput.value)); searchInput.dataset.q = searchInput.value; }
    if (e.key === 'Escape') { e.preventDefault(); closeSearch(); }
  });
  searchMore.addEventListener('click', () => busy(searchMore, async () => {
    await model.loadAll((n) => { searchCount.textContent = `Loading… ${n} events`; });
    paintHits(view.setQuery(searchInput.value));
  }));

  // -------------------------------------------------------------- outline

  function openOutline() {
    const turns = model.tl.turns;
    sheet({ title: 'Turns', side: !isPhone(), focus: false }, (close) => {
      const rows = turns.map((t, i) => h('button', { class: 'row outline-row', type: 'button', onclick: () => { close(); view.scrollToKey(t.key); } },
        h('span', { class: 'outline-n num' }, String(i + 1)),
        h('div', { class: 'row-body' }, h('div', { class: 'row-title' }, t.text), h('div', { class: 'row-sub' }, fmtClock(t.time)))));
      const parts = [];
      if (model.hasEarlier.value) {
        const more = h('button', { class: 'btn btn-sm btn-block', type: 'button' }, icon('history'), 'Load the whole session');
        more.addEventListener('click', () => busy(more, async () => { await model.loadAll(); close(); openOutline(); }));
        parts.push(note('Only the latest part of this session is loaded.'), more);
      }
      parts.push(rows.length ? h('div', { class: 'list outline-list' }, rows.reverse()) : h('p', { class: 'muted' }, 'No messages from you yet.'));
      return {
        body: parts,
        foot: [button('Jump to latest', { icon: 'arrow-down', onclick: () => { close(); view.toBottom(); } })],
      };
    });
  }

  // -------------------------------------------------------------- actions

  // Delivers the session's commits the way its project is set up: onto the
  // default branch, or as a pull request.
  function ship() {
    const sess = model.session.value;
    const project = data.projects.get(sess.project_id);
    const base = (project && project.default_branch) || 'the default branch';
    if (!pushes(project)) return openPR();
    sheet({ title: `Ship to ${base}` }, (close) => {
      const title = h('input', { class: 'input', type: 'text', value: sess.title || '', maxlength: '200' });
      const err = h('div');
      const ok = h('button', { class: 'btn btn-primary', type: 'submit' }, icon('upload'), 'Ship');
      const form = h('form', null,
        note(['Puts the commits of ', h('span', { class: 'mono' }, sess.branch || 'the session branch'), ' straight onto ', h('span', { class: 'mono' }, base), ': no review step, and whatever deploys from that branch deploys at once. Only a fast-forward is pushed; if ', h('span', { class: 'mono' }, base), ' has moved, sync and let the agent rebase first. The agent can also do this itself with ', h('span', { class: 'mono' }, 'galactus ship'), '.']),
        field('What is shipped', title, 'Shown in the activity and in Discord. Empty: the last commit’s subject.'), err);
      form.addEventListener('submit', (e) => {
        e.preventDefault();
        busy(ok, async () => {
          const d = await api.sessions.ship(id, title.value.trim(), '');
          const short = String(d.commit || '').slice(0, 10);
          close();
          if (d.unchanged) { toast(`${d.branch} already has these commits. Nothing to ship.`); return; }
          model.delivery.set({ project_id: sess.project_id, session_id: id, mode: d.mode, commit: d.commit, branch: d.branch, title: title.value.trim(), url: d.url || '', delivered_at: new Date().toISOString() });
          toast({ title: `Shipped ${short} to ${d.branch}`, body: title.value.trim() }, { tone: 'ok' });
        }, err);
      });
      ok.addEventListener('click', () => form.requestSubmit());
      return { body: form, foot: [h('button', { class: 'btn btn-ghost', type: 'button', onclick: () => close() }, 'Cancel'), ok] };
    });
  }

  function openPR() {
    const sess = model.session.value;
    sheet({ title: 'Open pull request' }, (close) => {
      const title = h('input', { class: 'input', type: 'text', value: sess.title || '', maxlength: '200', required: true });
      const text = h('textarea', { class: 'textarea', rows: 5, placeholder: 'What changed and why (Markdown). Leave empty to let the title speak.' });
      const err = h('div');
      const ok = h('button', { class: 'btn btn-primary', type: 'submit' }, icon('pr'), 'Open pull request');
      const form = h('form', null,
        githubMissingNote('the pull request cannot be opened', () => close()),
        note(['Pushes ', h('span', { class: 'mono' }, sess.branch || 'the session branch'), ' and opens (or updates) its pull request on GitHub. The agent can also do this itself with ', h('span', { class: 'mono' }, 'galactus ship'), '.']),
        field('Title', title), field('Description', text), err);
      form.addEventListener('submit', (e) => {
        e.preventDefault();
        busy(ok, async () => {
          const d = await api.sessions.ship(id, title.value.trim(), text.value);
          const pr = d.pr || d;
          model.pr.set({ project_id: sess.project_id, session_id: id, pr, opened_at: new Date().toISOString() });
          close();
          toast({ title: `Pull request #${pr.number} is open`, body: pr.title }, { tone: 'ok' });
        }, err);
      });
      ok.addEventListener('click', () => form.requestSubmit());
      return { body: form, foot: [h('button', { class: 'btn btn-ghost', type: 'button', onclick: () => close() }, 'Cancel'), ok] };
    });
  }

  async function sync() {
    try {
      const res = await api.sessions.sync(id);
      model.refreshAround();
      const base = res.default_branch || 'main';
      if (!res.new_commits) { toast(res.message || `Already up to date with ${base}.`, { tone: 'ok' }); return; }
      // The server only fetches; merging is the agent's work. Offer the
      // instruction rather than sending it unasked.
      toast({ title: `${plural(res.new_commits, 'new commit')} on ${base}`, body: res.message || '' }, { tone: 'info', ms: 9000, action: { label: 'Ask the agent to merge', run: () => composer.setText(SYNC_PROMPT(base)) } });
      composer.setText(SYNC_PROMPT(base));
    } catch (err) {
      if (api.isMissing(err)) composer.setText(SYNC_PROMPT((model.checkout.value && model.checkout.value.default_branch) || 'main'));
      else toastError(err);
    }
  }

  function handoff() {
    openHandoff(model.session.value, ctx);
  }

  function deployTo() {
    const sess = model.session.value;
    data.need('targets').catch(() => {});
    sheet({ title: 'Deploy this branch' }, (close) => {
      const targets = data.targets.value;
      if (!targets.length) return { body: [h('p', { class: 'muted' }, 'No deployment targets yet.'), button('Add a target', { href: '/deploy', kind: 'primary' })] };
      const sel = select(targets.map((t) => ({ value: t.id, label: `${t.name} (${t.kind})` })), targets[0].id);
      const warn = h('div');
      const paint = () => {
        const t = data.targets.get(sel.value);
        mount(warn, t && t.kind === 'production' ? note('This is a production target. A backup is taken first; the previous system stays available for rollback.', { tone: 'warning', icon: 'production' }) : null);
      };
      sel.addEventListener('change', paint);
      paint();
      const err = h('div');
      const ok = h('button', { class: 'btn btn-primary', type: 'button' }, icon('rocket'), 'Deploy');
      ok.addEventListener('click', () => busy(ok, async () => {
        const dep = await api.deploy.start({ project_id: sess.project_id, session_id: id, target: sel.value });
        data.deployments.upsert(dep);
        model.deployments.set([dep, ...model.deployments.value]);
        close();
        toast('Deployment started.', { tone: 'ok', action: { label: 'Watch', run: () => ctx.navigate(`/deploy/deployments/${dep.id}`) } });
      }, err));
      return {
        body: [h('p', { class: 'muted small' }, 'Deploys the tip of ', h('span', { class: 'mono' }, sess.branch || 'the session branch'), ' as a NixOS rebuild of the project flake.'), field('Target', sel), warn, err],
        foot: [h('button', { class: 'btn btn-ghost', type: 'button', onclick: () => close() }, 'Cancel'), ok],
      };
    });
  }

  async function closeSession() {
    const ok = await confirm({ title: 'Close this session?', message: 'The agent stops and queued messages are dropped. The branch and the conversation are kept; you can start a follow-up session later.', confirmLabel: 'Close session' });
    if (!ok) return;
    try { await api.sessions.close(id); toast('Session closed.', { tone: 'ok' }); } catch (err) { toastError(err); }
  }

  async function deleteSession() {
    const ok = await confirm({ title: 'Delete this session?', message: 'The conversation and its events are removed for good. The branch on GitHub is not touched.', confirmLabel: 'Delete', danger: true });
    if (!ok) return;
    try {
      await api.sessions.remove(id);
      data.sessions.remove(id);
      toast('Session deleted.', { tone: 'ok' });
      ctx.navigate('/sessions', { replace: true });
    } catch (err) { toastError(err); }
  }

  function followUp() {
    const sess = model.session.value;
    ctx.newSession({ projectID: sess.project_id, agent: sess.agent, prompt: `Continue the work of the session "${data.sessionTitle(sess)}" (branch ${sess.branch || 'unknown'}). Read docs/STATUS.md first.` });
  }

  /** The quick actions: the composer's bolt menu and the header's menu. */
  function actions() {
    const sess = model.session.value;
    if (!sess) return [];
    const closed = sess.state === 'closed';
    const running = sess.state === 'running';
    const pr = model.pr.value;
    if (!steers()) {
      return [
        pr ? { icon: 'pr', label: `Pull request #${pr.pr.number}`, hint: pr.pr.title, href: pr.pr.url, external: true } : null,
        { icon: 'file-diff', label: 'Files changed', hint: 'What this session edited', run: () => import('./panel.js').then((m) => m.openDiff(model, '')) },
      ];
    }
    const project = data.projects.get(sess.project_id);
    const base = (project && project.default_branch) || 'the default branch';
    const shipAction = pushes(project)
      ? { icon: 'upload', label: `Ship to ${base}`, hint: 'Put the commits straight onto the default branch', run: ship }
      : { icon: 'pr', label: 'Open pull request', hint: 'Push the branch and open a PR', run: ship };
    return [
      running ? { icon: 'stop', label: 'Interrupt', hint: 'Stop the current turn', run: () => model.interrupt().then(() => toast('Interrupt sent.')).catch(toastError) } : null,
      closed || model.tl.pausing ? null : sess.state === 'paused' ? { icon: 'play', label: 'Resume', hint: 'Continue where it left off', run: togglePause } : { icon: 'pause', label: 'Pause session', hint: 'Write down the exact state, then stop everything', run: togglePause },
      pr ? { icon: 'pr', label: `Pull request #${pr.pr.number}`, hint: pr.pr.title, href: pr.pr.url, external: true } : closed ? null : shipAction,
      { icon: 'question', label: 'Ask about the project', hint: 'How it is doing as a whole, not just here', run: () => openChat(sess.project_id) },
      closed ? null : { icon: 'refresh', label: 'Sync with the default branch', hint: 'Fetch it and ask the agent to merge', run: sync },
      closed || !can('instance.manage') ? null : { icon: 'rocket', label: 'Deploy to a target', hint: 'NixOS rebuild of this branch', run: deployTo },
      closed ? null : { icon: 'handoff', label: 'Switch model or account', hint: 'Continue with the queue and a written handover', run: handoff },
      closed || sess.state === 'paused' ? null : { icon: 'terminal', label: 'Open terminal', hint: 'The agent CLI itself, attached', run: () => ctx.navigate(`/sessions/${id}/terminal`) },
      { icon: 'file-diff', label: 'Files changed', hint: 'What this session edited', run: () => import('./panel.js').then((m) => m.openDiff(model, '')) },
      'sep',
      closed ? { icon: 'plus', label: 'Start a follow-up session', run: followUp } : { icon: 'archive', label: 'Close session', run: closeSession },
      closed ? { icon: 'trash', label: 'Delete session', danger: true, run: deleteSession } : null,
    ];
  }

  // ---------------------------------------------------------------- wire

  s.on(shares, paintHead);
  s.watch([model.status], (st) => {
    if (st.status === 'loading') { mount(body, skeleton({ rows: 6 })); return; }
    if (st.status === 'error') {
      const gone = st.error && st.error.status === 404;
      mount(body, h('div', { class: 'sess-error' }, errorBox(st.error, gone ? null : () => model.reload(), gone ? 'This session does not exist (any more)' : 'The session could not be loaded'),
        gone ? button('All sessions', { href: '/sessions' }) : null));
      ctx.setTitle('Session');
      return;
    }
    if (view) return;
    view = createTimelineView(model);
    composer = createComposer(model, {
      actions,
      onSent: () => view.toBottom(),
      onHandoff: handoff,
      onFollowUp: followUp,
      onShowQuestion: () => {
        const ask = [...model.tl.items].reverse().find((it) => it.type === 'tool' && it.view.kind === 'galactus' && it.view.sub === 'ask' && !it.done);
        if (ask) view.scrollToKey(ask.key, { block: 'center' }); else togglePanel(true);
      },
    });
    mount(body, view.el, composer.el);
    paintHead();
    paintPlan();
    // The panel is part of the desktop layout unless the user closed it.
    if (!isPhone() && prefs.ui.get('panel', true) && window.innerWidth >= 1180) togglePanel(true);
    if (!isPhone()) composer.focus();
  });
  s.on(model.session, paintHead);
  s.add(() => ambience.working(`session ${id}`, false));
  s.on(model.changed, () => { paintPause(); paintActivity(); paintPlan(); });
  s.on(model.streamed, paintActivity);
  s.on(data.projects, paintHead);

  // Files dropped anywhere on the session go to the message box.
  let dragDepth = 0;
  s.listen(el, 'dragenter', (e) => { if (e.dataTransfer && [...e.dataTransfer.types].includes('Files')) { dragDepth++; el.classList.add('is-drop'); e.preventDefault(); } });
  s.listen(el, 'dragover', (e) => { if (dragDepth) e.preventDefault(); });
  s.listen(el, 'dragleave', () => { if (dragDepth && --dragDepth === 0) el.classList.remove('is-drop'); });
  s.listen(el, 'drop', (e) => {
    if (!dragDepth) return;
    e.preventDefault();
    dragDepth = 0;
    el.classList.remove('is-drop');
    if (composer && steers() && e.dataTransfer.files.length) composer.addFiles(e.dataTransfer.files);
  });

  s.add(screenKeys({
    '/': () => composer?.focus(),
    'mod+f': () => openSearch(),
    j: () => view?.stepTurn(1),
    k: () => view?.stepTurn(-1),
    e: () => view?.toBottom(),
    i: () => togglePanel(),
    b: () => toggleAside(),
    o: () => openOutline(),
    t: () => { if (steers() && model.session.value.state !== 'closed') ctx.navigate(`/sessions/${id}/terminal`); },
  }));
  s.add(() => { clearTimeout(searchTimer); view?.dispose(); composer?.dispose(); panel?.dispose(); aside?.dispose(); document.querySelector('dialog.side[open]')?.close(); });

  return { dispose: () => s.dispose() };
}
