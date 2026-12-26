// The home screen's data: what needs the user now, which turns finished, and
// what happened since they last looked, grouped by project. Composed from the
// collections the app holds; GET /overview only fills them faster. Pure.

import { atWork, isZeroTime } from './format.js';
import { needsLogin } from './usage.js';
import { lostServers } from './cluster.js';

const ts = (t) => (isZeroTime(t) ? 0 : new Date(t).getTime());

/** A deployment that failed longer ago than this is no news any more. */
const FAILED_FOR = 7 * 86_400_000;

/**
 * What waits for the user: questions, lost logins and servers, what is wrong in the background, failures and
 * limits, the most urgent first. A finished turn does not, see finishedTurns.
 * @param {{sessions, questions, accounts, deployments, clusters, trouble}} d arrays
 * @param {{seen?: Record<string,string>, now?: number}} opts
 *   seen: 'd:' + deploymentID -> ended_at of failures the user has put aside
 */
export function needsOf(d, { seen = {}, now = Date.now() } = {}) {
  const byID = new Map((d.sessions || []).map((s) => [s.id, s]));
  const needs = [];
  for (const q of d.questions || []) {
    if (q.answered) continue;
    needs.push({ kind: 'question', key: 'q:' + q.id, time: ts(q.asked_at), question: q, session: byID.get(q.session_id) || null, projectID: q.project_id, rank: 0 });
  }
  // First of all: nothing runs on the account until somebody has logged in.
  for (const a of d.accounts || []) {
    if (needsLogin(a)) needs.push({ kind: 'login', key: 'a:' + a.id, time: ts(a.info && a.info.checked_at), account: a, rank: 0 });
  }
  for (const l of lostServers(d.clusters || [])) needs.push({ kind: 'server', key: 'm:' + l.machine.id, time: ts(l.machine.last_seen), ...l, rank: 0 });
  for (const t of d.trouble || []) needs.push({ kind: 'trouble', key: 't:' + t.id, time: ts(t.since), trouble: t, rank: t.severe ? 0 : 1 });
  for (const s of d.sessions || []) {
    if (s.state === 'failed') needs.push({ kind: 'failed', key: 's:' + s.id, time: ts(s.updated_at), session: s, projectID: s.project_id, rank: 1 });
    else if (s.state === 'limited') needs.push({ kind: 'limited', key: 's:' + s.id, time: ts(s.updated_at), session: s, projectID: s.project_id, until: s.limited_until, rank: 2 });
  }
  for (const dep of d.deployments || []) {
    if (dep.state !== 'failed' || now - ts(dep.ended_at) > FAILED_FOR || seen['d:' + dep.id]) continue;
    // A later deployment to the same cluster supersedes the failure.
    const later = d.deployments.some((o) => o.project_id === dep.project_id && o.cluster_id === dep.cluster_id && ts(o.started_at) > ts(dep.started_at));
    if (later) continue;
    needs.push({ kind: 'deploy-failed', key: 'd:' + dep.id, time: ts(dep.ended_at), deployment: dep, projectID: dep.project_id, rank: 1 });
  }
  return needs.sort((a, b) => a.rank - b.rank || b.time - a.time);
}

/** The sessions whose last answer nobody has looked at, newest first. */
export function finishedTurns(sessions, seen = {}) {
  return sessions.filter((s) => s.state === 'idle' && (!seen[s.id] || ts(s.updated_at) > ts(seen[s.id]))).sort((a, b) => ts(b.updated_at) - ts(a.updated_at));
}

/**
 * @param {{sessions, accounts, projects, pullRequests, deployments, ideas, nodes}} d arrays
 * @param {{since: number, now?: number}} opts since: epoch ms the digest starts at
 */
export function buildOverview(d, opts) {
  const now = opts.now ?? Date.now();
  const since = opts.since || 0;
  const projects = new Map((d.projects || []).map((p) => [p.id, p]));
  const sessions = (d.sessions || []).filter((s) => s);
  const byID = new Map(sessions.map((s) => [s.id, s]));

  // -------------------------------------------------------------- limits
  const limits = (d.accounts || [])
    .filter((a) => !a.disabled && !a.needs_login && a.usage && ts(a.usage.limited_until) > now)
    .map((a) => ({ account: a, until: a.usage.limited_until }))
    .sort((a, b) => ts(a.until) - ts(b.until));

  // -------------------------------------------------------------- digest
  const groups = new Map();
  const group = (pid) => {
    const id = pid || '';
    if (!groups.has(id)) groups.set(id, { projectID: id, project: projects.get(id) || null, entries: [], latest: 0, counts: {} });
    return groups.get(id);
  };
  const add = (pid, entry) => {
    const g = group(pid);
    g.entries.push(entry);
    g.latest = Math.max(g.latest, entry.time);
    g.counts[entry.kind] = (g.counts[entry.kind] || 0) + 1;
  };
  for (const s of sessions) {
    const updated = ts(s.updated_at);
    if (updated < since) continue;
    const started = ts(s.created_at) >= since;
    let kind = 'worked';
    if (s.state === 'running') kind = atWork(s) ? 'working' : 'queued';
    else if (s.state === 'closed') kind = 'closed';
    else if (s.state === 'failed') kind = 'failed';
    else if (s.state === 'limited') kind = 'limited';
    else if (s.state === 'paused') kind = 'paused';
    else if (s.state === 'waiting') kind = 'waiting';
    add(s.project_id, { kind, time: updated, session: s, started });
  }
  for (const pr of d.pullRequests || []) {
    if (ts(pr.opened_at) < since) continue;
    add(pr.project_id, { kind: 'pr', time: ts(pr.opened_at), pr, session: byID.get(pr.session_id) || null });
  }
  for (const dep of d.deployments || []) {
    const t = ts(dep.ended_at) || ts(dep.started_at);
    if (t < since) continue;
    add(dep.project_id, { kind: 'deploy', time: t, deployment: dep });
  }
  for (const idea of d.ideas || []) {
    if (ts(idea.created_at) < since || idea.session_id) continue;
    add(idea.project_id, { kind: 'idea', time: ts(idea.created_at), idea });
  }
  const digest = [...groups.values()];
  for (const g of digest) g.entries.sort((a, b) => b.time - a.time);
  digest.sort((a, b) => b.latest - a.latest);

  const running = sessions.filter(atWork).length;
  const nodesOnline = (d.nodes || []).filter((n) => n.online).length;
  return {
    limits, digest,
    stats: {
      running,
      nodesOnline,
      nodesTotal: (d.nodes || []).length,
      jobs: (d.nodes || []).reduce((n, node) => n + ((node.online && node.load && node.load.running_jobs) || 0), 0),
    },
  };
}

/** One line for a digest group: "2 sessions worked · 1 pull request · deployed to prod". */
export function digestSummary(g) {
  const c = g.counts;
  const parts = [];
  const n = (k) => c[k] || 0;
  const worked = n('worked') + n('closed');
  if (n('working')) parts.push(`${n('working')} working now`);
  if (n('queued')) parts.push(`${n('queued')} waiting for room`);
  if (worked) parts.push(`${worked} session${worked === 1 ? '' : 's'} finished a turn`);
  if (n('waiting')) parts.push(`${n('waiting')} waiting for you`);
  if (n('failed')) parts.push(`${n('failed')} failed`);
  if (n('limited')) parts.push(`${n('limited')} hit a limit`);
  if (n('paused')) parts.push(`${n('paused')} paused`);
  if (n('pr')) parts.push(`${n('pr')} pull request${n('pr') === 1 ? '' : 's'}`);
  if (n('deploy')) parts.push(`${n('deploy')} deployment${n('deploy') === 1 ? '' : 's'}`);
  if (n('idea')) parts.push(`${n('idea')} new idea${n('idea') === 1 ? '' : 's'}`);
  return parts.join(' · ');
}
