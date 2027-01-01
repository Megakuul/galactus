// The session's context panel: everything around the conversation in one
// place. A third pane on a desktop, a slide-over on a phone.

import { h, icon, mount, leave } from '../../core/dom.js';
import * as api from '../../core/api.js';
import * as data from '../../core/data.js';
import { seesAll, mayUse, shares } from '../../core/me.js';
import { agentLabel, fmtCount, fmtBytes, STATE_LABEL, stateTone, plural, isZeroTime, usageLimits, fmtDuration, secondsBetween, shortCommit } from '../../lib/format.js';
import { activity, touchedFiles, toolsIn } from '../../lib/timeline.js';
import { followUpText } from '../../lib/followup.js';
import { cleanupText } from '../../lib/cleanup.js';
import { shortPath } from '../../lib/tools.js';
import { isScreen, previewName } from '../../lib/preview.js';
import { diffStat, fileDiff, fileView, markdown } from '../../ui/content.js';
import { pill, statePill, tag, meter, timeEl, countdown, sheet, button, busy, avatar, progress, toggle, toastError } from '../../ui/kit.js';
import { accountFor, limitCovers, modelLimits, needsLogin } from '../../lib/usage.js';
import { loginButton } from './handoff.js';
import { passRow } from '../../ui/pass.js';
import { planList, answerBox, openJobLog } from './toolviews.js';
import { projectBadges, pushes } from '../project-settings.js';

function block(title, { count, action } = {}) {
  const countEl = h('span', { class: 'count', hidden: count == null }, count ?? '');
  const body = h('div', { class: 'panel-body' });
  const el = h('section', { class: 'panel-block' }, h('div', { class: 'panel-head' }, h('h3', { class: 'label' }, title), countEl, h('span', { class: 'grow' }), action || null), body);
  el.body = body;
  el.setCount = (n) => { countEl.hidden = n == null || n === 0; countEl.textContent = n ?? ''; };
  return el;
}

// The edits the agent made to the given files, in order, as diffs. This is
// what the conversation holds; it is shown when the server has no diff route.
function editsOf(files) {
  const parts = [];
  for (const f of files) {
    for (const item of f.calls) {
      const v = item.view;
      if (v.kind === 'edit') for (const e of v.edits) parts.push(fileDiff(f.path, { old: e.old, new: e.new }, { open: parts.length < 12 }));
      else if (v.kind === 'write') parts.push(h('div', { class: 'diff' }, h('div', { class: 'diff-head static' }, icon('file-plus'), h('span', { class: 'diff-path mono truncate' }, f.path), tag('written', { tone: 'ok' })), fileView(f.path, v.content, { maxLines: 40 })));
      else if (v.kind === 'files') parts.push(h('div', { class: 'diff' }, h('div', { class: 'diff-head static' }, icon('file-diff'), h('span', { class: 'diff-path mono truncate' }, f.path), tag('changed')), h('div', { class: 'diff-empty' }, 'This agent reports which files it changed, not the change itself.')));
    }
  }
  return parts;
}

/** Opens the diff of one file (or of everything) of a session. */
export function openDiff(model, path) {
  return sheet({ title: path ? shortPath(path, 4) : 'All changes', size: 'xwide' }, () => {
    const files = touchedFiles(model.tl).filter((f) => !path || f.path === path);
    const parts = editsOf(files);
    return [h('p', { class: 'muted small diff-note' }, 'The edits the agent made in the loaded part of this conversation, in order. The pull request shows the final difference.'),
      parts.length ? h('div', { class: 'vstack gap-3' }, parts) : h('p', { class: 'muted' }, 'No edits to show.')];
  });
}

export function createPanel(model, ctx, { onShowPlan, onShip, onHandoff, onSync, onJump }) {
  const s = model.scope.child();
  const tl = model.tl;

  // ---------------------------------------------------------------- status
  const statusB = block('Status');
  /** Whether the user may change anything about it: it is open, and the project theirs to work in. */
  const steers = (sess) => sess.state !== 'closed' && mayUse('project', sess.project_id);
  const autoSwitch = () => toggle(model.autoResume.value, async (on) => {
    try {
      await api.sessions.setAutoResume(model.id, on);
      model.autoResume.set(on);
    } catch (err) {
      toastError(err);
      paintStatus();
    }
  }, 'Continue by itself after a usage limit');
  const whyAccount = (sess) => (sess.account_why ? h('p', { class: 'faint small' }, `Why this account: ${sess.account_why}`) : null);
  const paintStatus = () => {
    const sess = model.session.value;
    if (!sess) return;
    const act = activity(tl, sess.state, sess.waits_for_room, data.waitsForName(sess));
    const acct = data.accounts.get(sess.account_id);
    const rows = h('dl', { class: 'kv' });
    const add = (k, v) => { if (v != null && v !== '') rows.append(h('dt', null, k), h('dd', null, v)); };
    add('Agent', h('span', { class: 'hstack gap-1' }, avatar(sess.agent, { small: true }), agentLabel(sess.agent)));
    add('Model', sess.model ? h('span', { class: 'mono' }, sess.model) : h('span', { class: 'faint' }, 'CLI default'));
    if (sess.effort) add('Effort', h('span', { class: 'mono' }, sess.effort));
    add('Project', h('a', { href: `/projects/${sess.project_id}` }, data.projectName(sess.project_id)));
    // Under which rules the agent works: the project's audience profile and AI traces.
    const rules = projectBadges(data.projects.get(sess.project_id));
    if (rules.length) add('Rules', h('span', { class: 'hstack wrap panel-rules' }, rules));
    add('Started', timeEl(sess.created_at));
    add('Last activity', timeEl(sess.updated_at));
    if (sess.state === 'idle') add('Cleanup', cleanupText(data.cleanup.value?.sessions.find((x) => x.session_id === sess.id)));
    if (sess.state === 'idle' || sess.state === 'failed') add('Follow-up', followUpText(data.followUps.value?.sessions.find((x) => x.session_id === sess.id)));
    if (tl.usage.turns) {
      add('Tokens', h('span', { class: 'num' }, `${fmtCount(tl.usage.input)} in · ${fmtCount(tl.usage.output)} out`));
      if (tl.usage.cost) add('Cost (reported)', h('span', { class: 'num' }, `$${tl.usage.cost.toFixed(2)}`));
      if (tl.usage.durationMs) add('Agent time', fmtDuration(tl.usage.durationMs / 1000));
    }
    if (sess.handoff_from) add('Continues', h('a', { href: `/sessions/${sess.handoff_from}` }, 'the earlier session'));
    const next = data.sessions.value.find((x) => x.handoff_from === sess.id);
    if (next) add('Continued in', h('a', { href: `/sessions/${next.id}` }, data.sessionTitle(next)));

    const parts = [h('div', { class: 'panel-activity', dataset: { tone: act.tone } }, act.tone === 'live' ? h('span', { class: 'orbit is-live' }) : null, h('span', { class: act.code ? 'mono small' : null }, act.text)), rows];
    if (acct) {
      const seen = accountFor(acct, sess.model); // with the limits of its model
      const u = acct.usage || {};
      const has = usageLimits(u);
      const win = meter('5-hour window', { thin: true });
      win.update(u.window_percent);
      const week = meter('Week', { thin: true });
      week.update(u.weekly_percent);
      const until = seen.usage?.limited_until;
      const limited = !isZeroTime(until) && new Date(until) > new Date();
      const ofModel = modelLimits(acct).filter((l) => limitCovers(acct, l, sess.model)).flatMap((l) => [['window_percent', '5-hour window'], ['weekly_percent', 'week']]
        .filter(([k]) => l[k] >= 0).map(([k, name]) => { const m = meter(`${l.name}, ${name}`, { thin: true }); m.update(l[k]); return m; }));
      const own = modelLimits(acct).some((l) => l.own && limitCovers(acct, l, sess.model));
      parts.push(h('div', { class: 'panel-account' },
        h('div', { class: 'hstack between' }, h('a', { href: '/accounts', class: 'small' }, acct.label || 'Account'), needsLogin(acct) ? h('span', { class: 'hstack' }, pill('Needs login', 'danger', { dot: false }), loginButton(acct)) : limited ? h('span', { class: 'small' }, 'limited for ', countdown(until)) : acct.disabled ? pill('Disabled', 'muted') : null),
        whyAccount(sess),
        has.window && !own ? win : null, has.week && !own ? week : null, ofModel,
        steers(sess) && model.autoResume.value != null ? h('label', { class: 'panel-auto' }, autoSwitch(), h('span', null, 'Continue by itself after a usage limit')) : null,
        steers(sess) ? button('Switch model or account', { size: 'sm', icon: 'handoff', onclick: onHandoff }) : null));
    } else if (sess.account_id) {
      parts.push(h('p', { class: 'faint small' }, seesAll() ? 'The account of this session no longer exists.' : 'It runs on an account that is not shared with you.'), whyAccount(sess));
    }
    mount(statusB.body, parts);
  };

  // ------------------------------------------------------------------ plan
  const planB = block('Plan');
  const planBar = progress(0);
  const paintPlan = () => {
    const p = tl.plan;
    planB.hidden = !p || !p.items.length;
    if (planB.hidden) return;
    planB.setCount(`${p.done}/${p.total}`);
    planBar.update(p.total ? p.done / p.total : 0);
    mount(planB.body, planBar, planList(p.items), h('button', { class: 'btn btn-ghost btn-sm', type: 'button', onclick: onShowPlan }, 'Show in conversation'));
  };

  // ---------------------------------------------------------------- branch
  const branchB = block('Branch');
  const paintBranch = () => {
    const sess = model.session.value;
    const co = model.checkout.value;
    const pr = model.pr.value;
    if (!sess) return;
    const parts = [];
    const name = (co && co.branch) || sess.branch;
    const base = (co && co.default_branch) || 'the default branch';
    parts.push(h('div', { class: 'hstack wrap' }, name ? tag(name, { icon: 'branch', title: 'Work branch' }) : h('span', { class: 'faint small' }, 'No branch yet'),
      co ? tag(`${co.ahead || 0} ahead`, { tone: co.ahead ? 'accent' : null, title: `Commits that ${base} does not have` }) : null,
      co && co.behind ? tag(`${co.behind} behind`, { tone: 'warning', title: `Commits on ${base} that this branch lacks` }) : null,
      co && co.uncommitted ? tag(`${co.uncommitted} uncommitted`, { tone: 'warning', title: 'Changed, staged or untracked files' }) : null,
      co && co.unpushed ? tag(`${co.unpushed} unpushed`, { title: 'Commits that are not on GitHub yet' }) : null));
    if (co && co.last_commit_subject) parts.push(h('p', { class: 'small muted clamp-2' }, 'Last commit: ', h('span', { class: 'panel-commit' }, co.last_commit_subject), isZeroTime(co.last_commit_time) ? null : [' · ', timeEl(co.last_commit_time)]));
    if (co === null) parts.push(h('p', { class: 'faint xs' }, 'The working tree is not available (not created yet, or already released).'));
    if (co && co.behind && steers(sess)) parts.push(button(`Sync with ${base}`, { size: 'sm', icon: 'refresh', onclick: onSync }));
    const project = data.projects.get(sess.project_id);
    const shipped = model.delivery.value;
    if (shipped && shipped.commit) {
      const line = [icon('upload'), h('span', { class: 'grow truncate' }, 'Shipped ', h('span', { class: 'mono' }, String(shipped.commit).slice(0, 10)), ` to ${shipped.branch}`)];
      parts.push(/^https:\/\//.test(shipped.url || '')
        ? h('a', { class: 'panel-link', href: shipped.url, target: '_blank', rel: 'noopener noreferrer' }, line, icon('external'))
        : h('div', { class: 'panel-link' }, line));
    }
    if (pr) {
      parts.push(h('a', { class: 'panel-link', href: pr.pr.url, target: '_blank', rel: 'noopener noreferrer' }, icon('pr'), h('span', { class: 'grow truncate' }, `#${pr.pr.number} ${pr.pr.title}`), icon('external')));
    } else if (steers(sess)) {
      parts.push(pushes(project)
        ? button(`Ship to ${base}`, { size: 'sm', icon: 'upload', onclick: onShip })
        : button('Open pull request', { size: 'sm', icon: 'pr', onclick: onShip }));
    }
    mount(branchB.body, parts);
  };

  // ----------------------------------------------------------------- files
  const filesB = block('Files changed', { action: h('button', { class: 'btn btn-ghost btn-sm', type: 'button', onclick: () => openDiff(model, '') }, 'All') });
  const paintFiles = () => {
    // What the conversation's edit calls touched; the API has no file list.
    const precise = false;
    const list = touchedFiles(tl);
    filesB.hidden = !list.length;
    if (filesB.hidden) return;
    filesB.setCount(list.length);
    const add = list.reduce((n, f) => n + (f.additions || 0), 0);
    const del = list.reduce((n, f) => n + (f.deletions || 0), 0);
    mount(filesB.body,
      h('div', { class: 'panel-sum small muted' }, plural(list.length, 'file'), ' · ', diffStat(add, del), precise ? null : h('span', { class: 'faint' }, ' · edits made here')),
      h('div', { class: 'list' }, list.slice(0, 60).map((f) => h('button', { class: 'panel-file', type: 'button', title: f.path, onclick: () => openDiff(model, f.path) },
        icon(f.status === 'added' ? 'file-plus' : f.status === 'deleted' ? 'trash' : 'file-diff'),
        h('span', { class: 'mono grow truncate rtl' }, f.path),
        f.counted === false ? null : diffStat(f.additions || 0, f.deletions || 0)))));
  };

  // ------------------------------------------------------------- questions
  const questionsB = block('Open questions');
  const paintQuestions = () => {
    const list = model.questions.value.filter((q) => !q.answered);
    // The block stays until its last question has closed.
    questionsB.hidden = !list.length && !questionsB.body.children.length;
    questionsB.setCount(list.length);
    if (questionsB.hidden) return;
    // Rebuilding would discard a half-typed answer; only add and remove.
    const have = new Map([...questionsB.body.children].filter((c) => c.dataset.leaving === undefined).map((c) => [c.dataset.q, c]));
    for (const q of list) {
      if (have.has(q.id)) { have.get(q.id).querySelector('.pass-row').paint(q); have.delete(q.id); continue; }
      questionsB.body.append(h('div', { class: 'panel-question', dataset: { q: q.id } }, h('div', { class: 'small panel-question-text' }, markdown(q.text)), mayUse('project', q.project_id) ? answerBox(q, { compact: true }) : null, passRow(q)));
    }
    for (const c of have.values()) leave(c, paintQuestions);
  };

  // ------------------------------------------------------------ sub-agents
  const agentsB = block('Sub-agents');
  const paintAgents = () => {
    const sess = model.session.value;
    const list = [...tl.tools.values()].filter((t) => t.view.kind === 'task');
    agentsB.hidden = !list.length;
    const working = list.filter((t) => !t.done && !t.stale).length;
    agentsB.setCount(working || list.length);
    if (agentsB.hidden) return;
    // Working ones first, then the latest.
    list.sort((a, b) => Number(a.done || !!a.stale) - Number(b.done || !!b.stale) || b.seq - a.seq);
    mount(agentsB.body, h('div', { class: 'list' }, list.slice(0, 20).map((t) => {
      const v = t.view;
      const live = !t.done && !t.stale;
      const steps = toolsIn(t.children).length;
      const secs = secondsBetween(t.time, t.endTime || (live ? new Date().toISOString() : null));
      const modelText = v.model ? data.modelName(sess ? sess.agent : '', v.model) : sess && sess.model ? data.modelName(sess.agent, sess.model) : 'session model';
      let top = t;
      while (top.parent) top = top.parent;
      return h('button', { class: 'panel-file', type: 'button', title: v.prompt || v.title, onclick: () => onJump && onJump(top.key) },
        h('span', { class: 'job-dot', dataset: { tone: live ? 'live' : t.isError ? 'danger' : t.stale ? '' : 'ok' } }),
        h('span', { class: 'grow', style: { 'min-width': '0' } },
          h('span', { class: 'truncate job-argv' }, v.title),
          h('span', { class: 'xs faint truncate job-sub' }, [v.agent, modelText, 'control plane', steps ? plural(steps, 'step') : '', live ? 'working' : t.isError ? 'failed' : t.stale ? 'stopped' : 'done', secs ? fmtDuration(secs) : ''].filter(Boolean).join(' · '))));
    })));
  };

  // ------------------------------------------------------------------ jobs
  const jobsB = block('Jobs');
  const paintJobs = () => {
    const list = model.jobs.value;
    jobsB.hidden = !list.length;
    const active = list.filter((j) => ['queued', 'syncing', 'preparing', 'running'].includes(j.state)).length;
    jobsB.setCount(active || list.length);
    if (jobsB.hidden) return;
    mount(jobsB.body, h('div', { class: 'list' }, list.slice(0, 30).map((j) => {
      const secs = j.exit && j.exit.wall_seconds ? j.exit.wall_seconds : secondsBetween(j.created_at, j.ended_at);
      const failed = j.state === 'failed' || (j.exit && j.exit.exit_code !== 0);
      return h('button', { class: 'panel-file', type: 'button', onclick: () => openJobLog(j), title: (j.argv || []).join(' ') },
        h('span', { class: 'job-dot', dataset: { tone: failed ? 'danger' : stateTone(j.state) } }),
        h('span', { class: 'grow', style: { 'min-width': '0' } },
          h('span', { class: 'mono truncate job-argv' }, (j.argv || []).join(' ')),
          h('span', { class: 'xs faint truncate job-sub' }, [j.node_id ? data.nodeName(j.node_id) : 'no machine yet', failed && j.exit ? `exit ${j.exit.exit_code}` : STATE_LABEL[j.state] || j.state, secs ? fmtDuration(secs) : '', j.detach ? 'background' : ''].filter(Boolean).join(' · ')),
          j.detail && !j.exit ? h('span', { class: 'xs truncate job-sub job-detail' }, j.detail) : null));
    })));
  };

  // -------------------------------------------------------------- previews
  const previewsB = block('Live screens');
  const paintPreviews = () => {
    const list = model.previews.value.filter((p) => isScreen(p.port));
    previewsB.hidden = !list.length;
    previewsB.setCount(list.length);
    if (previewsB.hidden) return;
    mount(previewsB.body, list.map((p) => {
      const close = h('button', { class: 'icon-btn icon-btn-sm', type: 'button', title: 'Stop sharing this screen', aria: { label: 'Remove live screen' } }, icon('x'));
      close.addEventListener('click', () => busy(close, async () => { await api.previews.remove(p.id); model.previews.set(model.previews.value.filter((x) => x.id !== p.id)); }));
      return h('div', { class: 'panel-row' },
        h('a', { class: 'panel-link grow', href: api.previews.openURL(p.id), target: '_blank', rel: 'noopener' }, icon('eye'), h('span', { class: 'grow truncate' }, previewName(p, data.nodeName(p.node_id))), icon('external')), model.session.value && mayUse('project', model.session.value.project_id) ? close : null);
    }));
  };

  // ------------------------------------------------------------- artifacts
  const artifactsB = block('Artifacts');
  const paintArtifacts = () => {
    const list = model.artifacts.value;
    artifactsB.hidden = !list.length;
    artifactsB.setCount(list.length);
    if (artifactsB.hidden) return;
    mount(artifactsB.body, list.map((a) => h('a', { class: 'panel-link', href: api.sessions.artifactURL(model.id, a.name), download: a.name }, icon('box'),
      h('span', { class: 'grow truncate mono' }, a.name), h('span', { class: 'xs faint num' }, fmtBytes(a.size)), icon('download'))));
  };

  // ----------------------------------------------------------- deployments
  const deploysB = block('Deployments');
  const paintDeploys = () => {
    const list = model.deployments.value;
    deploysB.hidden = !list.length;
    deploysB.setCount(list.length);
    if (deploysB.hidden) return;
    mount(deploysB.body, list.slice(0, 10).map((d) => h('a', { class: 'panel-link', href: `/deploy/deployments/${d.id}` }, icon('rocket'),
      h('span', { class: 'grow truncate' }, data.clusterName(d.cluster_id), d.commit ? h('span', { class: 'mono faint xs' }, ' ' + shortCommit(d.commit)) : null), statePill(d.state))));
  };

  const el = h('div', { class: 'panel' }, statusB, questionsB, planB, branchB, filesB, agentsB, jobsB, previewsB, artifactsB, deploysB);

  s.on(model.session, () => { paintStatus(); paintBranch(); });
  s.on(model.changed, () => { paintStatus(); paintPlan(); paintFiles(); });
  // Deltas arrive many times a second; the status only changes when the
  // activity line would read differently.
  let lastAct = '';
  s.on(model.streamed, () => {
    const sess = model.session.value;
    const act = activity(tl, sess?.state || '', sess?.waits_for_room, sess ? data.waitsForName(sess) : '').text;
    if (act !== lastAct) { lastAct = act; paintStatus(); }
  });
  s.on(shares, () => { paintStatus(); paintBranch(); paintPreviews(); });
  s.on(data.accounts, paintStatus);
  // Read again whenever the session comes to rest.
  let rest = '';
  const readCleanup = () => {
    const sess = model.session.value;
    const now = sess && (sess.state === 'idle' || sess.state === 'failed') ? sess.updated_at : '';
    if (now && now !== rest) { data.refresh('cleanup'); data.refresh('followUps'); }
    rest = now;
  };
  s.on(data.cleanup, paintStatus);
  s.on(data.followUps, paintStatus);
  s.on(model.session, readCleanup);
  readCleanup();
  s.on(model.autoResume, paintStatus);
  s.on(data.sessions, paintStatus);
  s.on(data.projects, paintStatus);
  s.on(data.meta, paintStatus);
  s.on(model.checkout, paintBranch);
  s.on(model.pr, paintBranch);
  s.on(model.delivery, paintBranch);
  s.on(model.questions, paintQuestions);
  s.on(data.questions, paintStatus);
  s.on(data.users, () => { paintQuestions(); paintStatus(); });
  s.on(model.jobs, paintJobs);
  s.on(model.changed, paintAgents);
  s.on(model.previews, paintPreviews);
  s.on(model.artifacts, paintArtifacts);
  s.on(model.deployments, paintDeploys);
  s.on(data.clusters, paintDeploys);
  for (const fn of [paintStatus, paintPlan, paintBranch, paintFiles, paintQuestions, paintAgents, paintJobs, paintPreviews, paintArtifacts, paintDeploys]) fn();

  return { el, dispose: () => s.dispose() };
}
