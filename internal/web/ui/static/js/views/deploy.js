// Deployments: the clusters projects run in. /deploy is one page with three
// tabs (clusters, history, SSH keys); a deployment has its own page. The
// parts live in ./deploy/.

import { h } from '../core/dom.js';
import * as data from '../core/data.js';
import { scope } from '../core/store.js';
import { button, tabs, pageHead, pullToRefresh } from '../ui/kit.js';
import { plural } from '../lib/format.js';
import { inProgress } from './deploy/shared.js';
import { clustersTab, newCluster, showCluster } from './deploy/clusters.js';
import { historyTab, deploymentScreen } from './deploy/history.js';
import { keysTab } from './deploy/keys.js';

const TABS = ['clusters', 'history', 'keys'];
// Links from before there were several clusters name tabs that are gone.
const tabOf = (params) => (TABS.includes(params.query?.tab) ? params.query.tab : 'clusters');

function indexScreen(root, params, ctx) {
  const s = scope();
  ctx.setTitle('Deploy');
  data.need('clusters', 'deployments').catch(() => {});
  data.need('keys').catch(() => {});
  data.need('projects').catch(() => {});

  let tab = tabOf(params);
  let filterHistory = null;
  const create = () => {
    if (tab !== 'clusters') { bar.select('clusters'); tab = 'clusters'; ctx.navigate('/deploy', { replace: true }); }
    newCluster();
  };
  const head = pageHead('Deploy', { actions: button('New cluster', { icon: 'plus', onclick: create }) });
  const bar = tabs([
    { id: 'clusters', label: 'Clusters', icon: 'production', render: (panel) => clustersTab(panel, s, ctx, params.query || {}) },
    { id: 'history', label: 'History', icon: 'history', render: (panel) => { filterHistory = historyTab(panel, s, ctx, params.query || {}); } },
    { id: 'keys', label: 'SSH keys', icon: 'key', render: (panel) => keysTab(panel, s) },
  ], {
    initial: tab,
    label: 'Deploy sections',
    onchange: (id) => { tab = id; ctx.navigate(id === 'clusters' ? '/deploy' : `/deploy?tab=${id}`, { replace: true }); },
  });
  const page = h('div', { class: 'page' }, h('div', { class: 'page-inner' }, head, bar));
  root.append(page);
  pullToRefresh(page, () => data.refresh('clusters', 'deployments', 'keys', 'installs'));

  s.watch([data.clusters, data.deployments, data.keys, data.stateOf('clusters'), data.stateOf('keys')], (clusters, deps, keys, clusterState, keyState) => {
    const running = deps.filter(inProgress).length;
    const servers = clusters.reduce((sum, c) => sum + c.machines.length, 0);
    head.setSub(clusterState.status !== 'ready' || !clusters.length ? 'Servers of yours that run what your projects deploy.'
      : [clusters.length > 1 ? plural(clusters.length, 'cluster') : null, plural(servers, 'server'), running ? `${running} deploying now` : 'nothing deploying'].filter(Boolean).join(' · '));
    bar.setCount('clusters', clusters.length > 1 ? clusters.length : null);
    bar.setCount('history', running || null);
    bar.setCount('keys', keyState.status === 'ready' ? keys.length : null);
  });

  return {
    update(p) {
      const next = tabOf(p);
      params = p;
      if (next !== tab) { tab = next; bar.select(next); }
      if (!p.query?.cluster) return;
      if (next === 'clusters') showCluster(p.query.cluster);
      else filterHistory?.(p.query);
    },
    dispose: () => s.dispose(),
  };
}

export function mount(root, params, ctx) {
  let screen = null;
  let key = null;
  const show = (p) => {
    // The targets of old links are gone.
    if (p.kind === 'targets') { ctx.navigate('/deploy', { replace: true }); return; }
    const next = p.kind ? `${p.kind}:${p.id}` : 'index';
    if (next === key) { screen.update?.(p); return; }
    screen?.dispose();
    root.replaceChildren();
    key = next;
    screen = p.kind === 'deployments' ? deploymentScreen(root, p.id, ctx) : indexScreen(root, p, ctx);
  };
  show(params);
  return { update: show, dispose: () => { screen?.dispose(); screen = null; } };
}
