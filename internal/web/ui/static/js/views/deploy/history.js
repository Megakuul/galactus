// The History tab (every deployment, filterable) and the page of one
// deployment with its live log.

import { h, icon, mount, reconcile } from '../../core/dom.js';
import * as api from '../../core/api.js';
import * as data from '../../core/data.js';
import { scope, signal } from '../../core/store.js';
import { button, iconButton, copyButton, select, tag, toast, statePill, timeEl, gate, skeleton, empty, errorBox, note, section, pageHead, label } from '../../ui/kit.js';
import { liveLog } from '../../ui/content.js';
import { shortCommit, fmtTime, isZeroTime, shortID } from '../../lib/format.js';
import { projectURL } from '../../lib/cluster.js';
import { domainsOf } from '../../lib/domains.js';
import { clusterPath, deploymentPath, whoEl, durationEl, tickDurations, stepper, inProgress, liveDeployment, canUndo, openDeploySheet, rollback, cancelButton } from './shared.js';
import { domainList } from './domains.js';

const STATES = [
  { id: '', label: 'All', match: () => true },
  { id: 'running', label: 'In progress', match: (d) => inProgress(d) },
  { id: 'live', label: 'Live', match: (d) => d.state === 'live' },
  { id: 'failed', label: 'Failed', match: (d) => d.state === 'failed' },
  { id: 'rolled_back', label: 'Rolled back', match: (d) => d.state === 'rolled_back' },
  { id: 'canceled', label: 'Canceled', match: (d) => d.state === 'canceled' },
];

function historyRow(d) {
  const what = h('div', { class: 'dp-h-what' });
  const state = h('div', { class: 'dp-h-state' });
  const commit = h('span');
  const when = h('span');
  const dur = durationEl(d);
  const who = h('span', { class: 'dp-h-who' });
  const err = h('div', { class: 'dp-h-err clamp-2', hidden: true });
  const el = h('div', { class: 'row dp-hrow' }, what, state, h('div', { class: 'dp-h-meta' }, commit, when, h('span', { class: 'dp-h-dur' }, icon('clock'), dur), who), err);
  let sig = '';
  el.update = (dep) => {
    dur.update(dep);
    const next = [dep.state, dep.commit, dep.error, dep.session_id, data.projectName(dep.project_id), data.clusterName(dep.cluster_id), data.sessions.get(dep.session_id)?.title].join('|');
    if (next === sig) return el;
    sig = next;
    mount(what, h('a', { class: 'dp-h-link', href: deploymentPath(dep.id) },
      h('span', { class: 'truncate' }, data.projectName(dep.project_id)), icon('arrow-right'), h('span', { class: 'truncate' }, data.clusterName(dep.cluster_id))));
    mount(state, statePill(dep.state));
    mount(commit, dep.commit ? tag(shortCommit(dep.commit), { icon: 'branch' }) : h('span', { class: 'faint' }, 'no commit'));
    mount(when, timeEl(dep.started_at));
    mount(who, whoEl(dep.session_id, dep.automatic));
    err.hidden = !(dep.state === 'failed' && dep.error);
    err.textContent = dep.error || '';
    return el;
  };
  return el.update(d);
}

const filterOf = (query) => ({ project: query.project || '', cluster: query.cluster || '', state: STATES.some((x) => x.id === query.state) ? query.state : '' });

/** Returns a function that filters the list as another link asks for. */
export function historyTab(panel, s, ctx, query) {
  const filter = signal(filterOf(query));
  const host = h('div');
  panel.append(host);
  tickDurations(s, panel);
  // Titles for "started by"; the list reads fine without them.
  data.need('sessions').catch(() => {});
  gate(s, host, data.stateOf('deployments'), {
    loading: () => skeleton({ rows: 6 }),
    retry: () => data.need('deployments').catch(() => {}),
    content: (el) => {
      const projectSel = select([], '', { aria: { label: 'Project' } });
      const clusterSel = select([], '', { aria: { label: 'Cluster' } });
      const chips = h('div', { class: 'dp-chips', role: 'group', aria: { label: 'State' } }, STATES.map((st) => h('button', {
        class: 'chip', type: 'button', dataset: { state: st.id }, onclick: () => filter.update((f) => ({ ...f, state: st.id })),
      }, st.label)));
      const count = h('p', { class: 'dp-count small faint', role: 'status' });
      const head = h('div', { class: 'dp-hhead', 'aria-hidden': 'true' }, ['Deployment', 'State', 'Commit', 'Started', 'Duration', 'Started by'].map((t) => label(t)));
      const list = h('div', { class: 'list boxed' });
      const none = h('div');
      el.append(h('div', { class: 'dp-toolbar' }, projectSel, clusterSel, chips), count, head, list, none);

      // The collection holds the newest 100 overall; a filter reaches further back for its own subject.
      let reached = '|';
      const reach = async () => {
        const { project, cluster } = filter.value;
        const subject = `${project}|${cluster}`;
        if (subject === reached) return;
        reached = subject;
        if (subject === '|') return;
        try {
          for (const d of await api.deploy.list({ project, cluster, limit: 100 }, { signal: abort })) data.deployments.upsert(d);
        } catch { /* the loaded part still shows */ }
      };
      const abort = s.abort();
      projectSel.addEventListener('change', () => { filter.update((f) => ({ ...f, project: projectSel.value })); });
      clusterSel.addEventListener('change', () => { filter.update((f) => ({ ...f, cluster: clusterSel.value })); });
      s.on(filter, reach);
      reach();

      const options = (sel, all, ids, name, value) => {
        const want = ['', ...ids];
        if (want.join() !== [...sel.options].map((o) => o.value).join() || [...sel.options].some((o, i) => i && o.textContent !== name(o.value))) {
          mount(sel, h('option', { value: '' }, all), ids.map((id) => h('option', { value: id }, name(id))));
        }
        sel.value = want.includes(value) ? value : '';
      };

      s.watch([data.deployments, filter, data.projects, data.clusters, data.sessions], (deps, f) => {
        const ids = (field, known) => [...new Set([...deps.map((d) => d[field]), ...known])].filter(Boolean);
        options(projectSel, 'All projects', ids('project_id', f.project ? [f.project] : []).sort((a, b) => data.projectName(a).localeCompare(data.projectName(b))), data.projectName, f.project);
        const known = ids('cluster_id', data.clusters.value.map((c) => c.id));
        options(clusterSel, 'All clusters', known.sort((a, b) => data.clusterName(a).localeCompare(data.clusterName(b))), data.clusterName, f.cluster);
        clusterSel.hidden = known.length < 2 && !f.cluster;
        for (const c of chips.children) c.setAttribute('aria-pressed', String(c.dataset.state === f.state));
        const match = STATES.find((x) => x.id === f.state).match;
        const shown = deps.filter((d) => (!f.project || d.project_id === f.project) && (!f.cluster || d.cluster_id === f.cluster) && match(d));
        reconcile(list, shown, (d) => d.id, historyRow, (row, d) => row.update(d));
        list.hidden = head.hidden = !shown.length;
        const filtered = f.project || f.cluster || f.state;
        count.textContent = shown.length ? `${shown.length} ${shown.length === 1 ? 'deployment' : 'deployments'}${filtered ? ` of ${deps.length}` : ''}` : '';
        count.hidden = !shown.length;
        if (shown.length) none.replaceChildren();
        else if (!deps.length) mount(none, empty('history', 'Nothing has been deployed', 'Every deployment, by you or by an agent, is listed here with its log, and can be rolled back.', button('Deploy…', { icon: 'rocket', kind: 'primary', onclick: () => openDeploySheet(ctx) })));
        else mount(none, empty('filter', 'No deployment matches', 'Nothing in the history fits this filter.', button('Clear the filter', { onclick: () => filter.set({ project: '', cluster: '', state: '' }) }), { compact: true }));
      });
    },
  });
  return (q) => filter.set(filterOf(q));
}

// ------------------------------------------------------- one deployment

function download(name, text) {
  const url = URL.createObjectURL(new Blob([text], { type: 'text/plain' }));
  const a = h('a', { href: url, download: name, hidden: true });
  document.body.append(a);
  a.click();
  a.remove();
  // The download has its own reference once the click was handled.
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

function buildDeployment(host, s, ctx, id, current) {
  const head = pageHead('', { named: true, back: { href: '/deploy?tab=history', label: 'History' } });
  head.classList.add('dp-head');
  const actions = h('div', { class: 'page-actions' });
  head.append(actions);
  const first = current();
  const stateEl = h('span', { class: 'hstack wrap grow' });
  const dur = durationEl(first);
  const steps = stepper(first);
  const hero = h('div', { class: 'card dp-hero' }, h('div', { class: 'dp-hero-top' }, stateEl, h('span', { class: 'dp-h-dur muted' }, icon('clock'), dur)), steps);
  const errorHost = h('div');
  const cancelBtn = cancelButton(current);
  const facts = h('dl', { class: 'kv' });

  const log = liveLog((onChunk, sig) => api.deploy.followLogs(id, onChunk, { signal: sig }), { emptyText: 'This deployment wrote no output.' });
  s.add(() => log.stop());
  const pre = log.querySelector('pre');
  const wrapBtn = iconButton('wrap', 'Wrap long lines', { pressed: true });
  wrapBtn.addEventListener('click', () => {
    const wrap = pre.classList.toggle('nowrap') === false;
    wrapBtn.setAttribute('aria-pressed', String(wrap));
  });
  const fileName = () => {
    const d = current();
    const part = (v) => String(v).toLowerCase().replace(/[^a-z0-9.-]+/g, '-').replace(/^-+|-+$/g, '');
    return ['deploy', part(data.projects.get(d.project_id)?.slug || data.projectName(d.project_id)), part(data.clusterName(d.cluster_id)), shortCommit(d.commit) || shortID(id)].filter(Boolean).join('-') + '.log';
  };
  const saveBtn = iconButton('download', 'Download the log', { onclick: () => {
    const text = log.text();
    if (!text) { toast('There is no output to download yet.', { tone: 'warning' }); return; }
    download(fileName(), text);
  } });
  const logSec = section('Log', { actions: [wrapBtn, copyButton(() => log.text(), 'Copy the log', { small: false }), saveBtn] });
  logSec.append(log);
  const factsSec = section('Details');
  factsSec.append(h('div', { class: 'card' }, facts));

  const domainsSec = section('Domains');
  const domains = h('div', { class: 'dp-deps' });
  domainsSec.append(domains);

  mount(host, head, h('div', { class: 'dp-form' }, hero, errorHost), h('div', { class: 'dp-cols dp-cols-top' },
    h('div', { class: 'dp-main' }, logSec), h('div', { class: 'dp-side' }, domainsSec, factsSec)));
  tickDurations(s, host);

  const fact = (name, value) => [h('dt', null, name), h('dd', null, value)];
  const time = (t) => (isZeroTime(t) ? h('span', { class: 'faint' }, 'not yet') : [fmtTime(t), ' ', h('span', { class: 'faint' }, '(', timeEl(t), ')')]);

  s.watch([data.deployments, data.projects, data.clusters, data.sessions], () => {
    const d = current();
    const c = data.clusters.get(d.cluster_id);
    const project = data.projectName(d.project_id);
    ctx.setTitle(`${project} → ${data.clusterName(d.cluster_id)}`, { named: true });
    head.setTitle(`${project} → ${data.clusterName(d.cluster_id)}`);
    head.setSub(h('span', { class: 'dp-sub' }, c ? h('a', { class: 'dp-host', href: clusterPath(c.id) }, c.name) : h('span', { class: 'faint' }, 'This cluster was deleted'),
      d.commit ? tag(shortCommit(d.commit), { icon: 'branch' }) : null));
    mount(stateEl, statePill(d.state), h('span', { class: 'small muted' }, inProgress(d) ? timeEl(d.started_at, { prefix: 'started ' }) : timeEl(d.ended_at, { prefix: { failed: 'failed ', canceled: 'canceled ' }[d.state] || 'finished ' })));
    dur.update(d);
    steps.update(d);
    mount(errorHost, d.state === 'failed' ? errorBox(new Error(d.error || 'The deployment failed without a message. The log below has the details.'), null, 'This deployment failed')
      : d.state === 'canceled' ? note(`${(d.error || 'canceled').replace(/^c/, 'C')}.`, { icon: 'stop' }) : null);

    const url = projectURL(c, d.project_id) || (d.state === 'live' ? d.url : '');
    const canRollBack = c && liveDeployment(d.project_id, d.cluster_id)?.id === d.id && canUndo(d);
    // What runs there now, which a later deployment may have put there.
    const named = (c?.services || []).filter((v) => v.project_id === d.project_id && domainsOf(v).length);
    domainsSec.hidden = !named.length;
    reconcile(domains, named, (v) => v.id, (v) => domainList().update(v), (el, v) => el.update(v));
    mount(actions,
      inProgress(d) ? cancelBtn.update(d) : null,
      canRollBack ? button('Roll back', { icon: 'history', onclick: () => rollback(ctx, d.project_id, c) }) : null,
      url && !inProgress(d) ? button('Visit', { icon: 'external', href: url, external: true }) : null,
      c && !inProgress(d) ? button('Deploy again', { icon: 'rocket', kind: 'primary', onclick: () => openDeploySheet(ctx, { projectID: d.project_id, clusterID: d.cluster_id, ref: d.commit }) }) : null);

    mount(facts,
      fact('Project', h('a', { href: `/projects/${encodeURIComponent(d.project_id)}` }, project)),
      fact('Cluster', c ? h('a', { href: clusterPath(c.id) }, c.name) : data.clusterName(d.cluster_id)),
      url && !named.length ? fact('Address', h('a', { href: url, target: '_blank', rel: 'noopener' }, url.replace(/^https?:\/\//, ''))) : null,
      fact('Commit', d.commit ? h('span', { class: 'dp-path' }, d.commit) : h('span', { class: 'faint' }, 'not resolved')),
      fact('Started', time(d.started_at)),
      fact('Ended', time(d.ended_at)),
      fact('Started by', whoEl(d.session_id, d.automatic)),
      fact('ID', h('span', { class: 'dp-path' }, d.id)));
  });
}

export function deploymentScreen(root, id, ctx) {
  const s = scope();
  const inner = h('div', { class: 'page-inner dp-gate' });
  root.append(h('div', { class: 'page' }, inner));
  ctx.setTitle('Deployment');
  data.need('clusters', 'projects').catch(() => {});
  data.need('deployments').catch(() => {});
  data.need('sessions').catch(() => {});

  const state = signal({ status: 'loading', error: null });
  const abort = s.abort();
  // The collection only holds the newest ones and is replaced on refresh, so
  // this screen keeps its own copy of a deployment that may not be among them.
  let known = null;
  const current = () => { known = data.deployments.get(id) || known; return known; };
  const load = async () => {
    state.set({ status: 'loading', error: null });
    try {
      if (!current()) { known = await api.deploy.get(id, { signal: abort }); data.deployments.upsert(known); }
      state.set({ status: 'ready', error: null });
    } catch (err) {
      if (err.name !== 'AbortError') state.set({ status: 'error', error: err });
    }
  };
  gate(s, inner, state, {
    loading: () => [pageHead('Deployment', { back: { href: '/deploy?tab=history', label: 'History' } }), skeleton({ rows: 5 })],
    retry: load,
    content: (host) => buildDeployment(host, s, ctx, id, current),
  });
  load();
  return { dispose: () => s.dispose() };
}
