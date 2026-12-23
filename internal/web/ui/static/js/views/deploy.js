// Deployments: the servers projects run on. /deploy is one page with four
// tabs (targets, cluster, history, SSH keys); a target and a deployment each have
// their own page. The parts live in ./deploy/.

import { h } from '../core/dom.js';
import * as data from '../core/data.js';
import { scope } from '../core/store.js';
import { button, tabs, pageHead, pullToRefresh } from '../ui/kit.js';
import { plural } from '../lib/format.js';
import { inProgress, targetPath } from './deploy/shared.js';
import { targetsTab, openTargetSheet } from './deploy/targets.js';
import { targetScreen } from './deploy/target.js';
import { historyTab, deploymentScreen } from './deploy/history.js';
import { keysTab } from './deploy/keys.js';
import { clusterTab } from './deploy/cluster.js';
import { CLUSTER } from '../lib/cluster.js';

const TABS = ['targets', 'cluster', 'history', 'keys'];
const tabOf = (params) => (TABS.includes(params.query?.tab) ? params.query.tab : 'targets');

function indexScreen(root, params, ctx) {
  const s = scope();
  ctx.setTitle('Deploy');
  data.need('targets', 'deployments').catch(() => {});
  data.need('keys').catch(() => {});
  data.need('cluster', 'projects').catch(() => {});

  const addTarget = async () => {
    const saved = await openTargetSheet();
    // The next step for a new target (authorise the key, check) is on its page.
    if (saved) ctx.navigate(targetPath(saved.id));
  };
  const head = pageHead('Deploy', { actions: button('Add target', { icon: 'plus', kind: 'primary', onclick: addTarget }) });
  let tab = tabOf(params);
  const bar = tabs([
    { id: 'targets', label: 'Targets', render: (panel) => targetsTab(panel, s, ctx, addTarget) },
    { id: 'cluster', label: 'Cluster', render: (panel) => clusterTab(panel, s, ctx) },
    { id: 'history', label: 'History', render: (panel) => historyTab(panel, s, ctx, params.query || {}) },
    { id: 'keys', label: 'SSH keys', render: (panel) => keysTab(panel, s) },
  ], {
    initial: tab,
    label: 'Deploy sections',
    onchange: (id) => { tab = id; ctx.navigate(id === 'targets' ? '/deploy' : `/deploy?tab=${id}`, { replace: true }); },
  });
  const page = h('div', { class: 'page' }, h('div', { class: 'page-inner' }, head, bar));
  root.append(page);
  pullToRefresh(page, () => data.refresh('targets', 'deployments', 'keys', 'cluster', 'installs'));

  s.watch([data.targets, data.deployments, data.keys, data.stateOf('targets'), data.stateOf('keys'), data.cluster], (all, deps, keys, targetState, keyState, cluster) => {
    // The cluster is a target too, with a tab of its own.
    const targets = all.filter((t) => t.id !== CLUSTER);
    const running = deps.filter(inProgress).length;
    const prod = targets.filter((t) => t.kind === 'production').length;
    head.setSub(targetState.status !== 'ready' ? 'Servers your projects run on.'
      : !targets.length ? 'Servers your projects run on, for testing and for production.'
        : [plural(targets.length, 'target'), prod ? `${prod} production` : null, running ? `${running} deploying now` : 'nothing deploying'].filter(Boolean).join(' · '));
    bar.setCount('targets', targetState.status === 'ready' ? targets.length : null);
    bar.setCount('cluster', cluster.machines.length || null);
    bar.setCount('history', running || null);
    bar.setCount('keys', keyState.status === 'ready' ? keys.length : null);
  });

  return {
    update(p) {
      const next = tabOf(p);
      if (next !== tab) { tab = next; bar.select(next); }
    },
    dispose: () => s.dispose(),
  };
}

export function mount(root, params, ctx) {
  let screen = null;
  let key = null;
  const show = (p) => {
    if (p.kind === 'targets' && p.id === CLUSTER) { ctx.navigate(`/deploy?tab=${CLUSTER}`, { replace: true }); return; }
    const next = p.kind ? `${p.kind}:${p.id}` : 'index';
    if (next === key) { screen.update?.(p); return; }
    screen?.dispose();
    root.replaceChildren();
    key = next;
    screen = p.kind === 'targets' ? targetScreen(root, p.id, ctx) : p.kind === 'deployments' ? deploymentScreen(root, p.id, ctx) : indexScreen(root, p, ctx);
  };
  show(params);
  return { update: show, dispose: () => { screen?.dispose(); screen = null; } };
}
