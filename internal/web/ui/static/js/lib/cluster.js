// The clusters, as far as it can be worked out without a page.

import { fmtTime, sentence } from './format.js';

/** What services reserve on a machine, and what of it there is, in MB. */
export function reserved(machine, services) {
  return services.filter((v) => v.machine_id === machine.id).reduce((sum, v) => sum + v.spec.memory_mb, 0);
}

/** [[projectID, services]], in the order of `name(projectID)`. */
export function byProject(services, name) {
  const out = new Map();
  for (const v of services) out.set(v.project_id, [...(out.get(v.project_id) || []), v]);
  return [...out].map(([id, vs]) => [id, vs.sort((a, b) => a.name.localeCompare(b.name))]).sort((a, b) => name(a[0]).localeCompare(name(b[0])));
}

/**
 * The commit a rollback of the project would return to in a cluster, or ''. `deps` is
 * newest first. After a rollback there is no second one, as on the server.
 */
export function rollbackCommit(deps, projectID, clusterID) {
  const ran = deps.filter((d) => d.project_id === projectID && d.cluster_id === clusterID && (d.state === 'live' || d.state === 'rolled_back'));
  if (!ran.length || ran[0].state !== 'live') return '';
  return ran.find((d) => d.commit !== ran[0].commit)?.commit || '';
}

/** Where the project is reachable in a cluster, or ''. */
export const projectURL = (cluster, projectID) => cluster?.services.find((v) => v.project_id === projectID && v.url)?.url || '';

/** The host names of the user's own that a project has in a cluster. */
export const ownDomains = (cluster, projectID) => cluster?.services.find((v) => v.project_id === projectID && v.own_domains)?.own_domains || [];

/** The host names in what somebody typed or pasted, also as addresses. */
export const readDomains = (text) => [...new Set(String(text || '').toLowerCase().split(/[\s,;]+/).map((d) => d.replace(/^https?:\/\//, '').replace(/[/?#].*$/, '').replace(/\.$/, '')).filter(Boolean))];

/** Why `domains` cannot lead to a project, or ''. */
export function domainsProblem(domains, preview, clusterDomain) {
  for (const d of domains) {
    if (d.length > 253 || !/^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$/.test(d)) return `“${d}” is not a full host name like app.example.org.`;
    if (preview && (d === preview || d.endsWith(`.${preview}`))) return `${d} is under the preview domain: use the address for that.`;
    if (clusterDomain && d.slice(d.indexOf('.') + 1) === clusterDomain) return `${d} is under the cluster’s domain: use the address for that.`;
  }
  return '';
}

/** What was typed as a cluster's domain, without the wildcard. */
export const domainOf = (v) => String(v || '').trim().toLowerCase().replace(/^\*\./, '').replace(/\.$/, '');

/** Why a cluster cannot have this domain, or ''. Empty takes it away. */
export const domainProblem = (v) => (!v || /^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$/.test(v) ? '' : 'A domain name such as apps.example.org, without https://.');

/** The name a project gets as its address when none is chosen, as the server makes it. */
export const addressName = (name) => String(name || '').toLowerCase().replace(/[^a-z0-9]+/g, '-').slice(0, 50).replace(/^-+|-+$/g, '') || 'app';

/** Why `name` cannot be a project's address, or ''. */
export const addressProblem = (name) => (/^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/.test(name) ? '' : 'Lowercase letters, digits and dashes, at most 63.');

/** [text, tone] of a machine's state. */
export function machineState(m) {
  if (!m.reachable) return ['no answer', 'danger'];
  return m.drained ? ['set aside', 'warning'] : ['running', 'ok'];
}

/**
 * What there is to know about the updates of a machine's base system: {text, hint, tone}, or null when they just work.
 * `problem` is why they could not be set up.
 */
export function updateState(m) {
  return {
    off: { text: 'updates not set up yet', hint: m.update_detail ? `Galactus ${m.update_detail}.` : 'Galactus turns them on by itself, one server at a time, while nothing is deployed or backed up in the cluster.' },
    setup: { text: 'setting up updates', tone: 'live', hint: `The server builds the newest version of its base system and switches to it. The services keep running, and it goes back if something does not work.${m.update_detail ? ` Now it ${m.update_detail}.` : ''}` },
    setup_failed: { text: 'updates not set up', tone: 'danger', hint: 'The server runs the version from before. On the server: journalctl -u galactus-machine-setup', problem: `Updates could not be set up: ${m.update_detail || 'the reason is not known'}` },
    disabled: { text: 'updates switched off by you', hint: 'Its configuration in /etc/nixos says so (galactus.machine.autoUpdate.enable = false). Galactus leaves it alone.' },
    manual: { text: 'does not update itself', tone: 'warning', hint: 'It runs a NixOS of your own, which Galactus does not change. docs/cluster.md, "Updates of the servers", says how to turn updates on there.' },
    failed: { text: 'update failed', tone: 'danger', hint: 'The server runs the version from before. On the server: journalctl -u galactus-machine-update' },
    restart: { text: 'restart due', hint: 'A new kernel is installed. The server restarts for it at night, when nothing is deployed or backed up and the other servers answer.' },
  }[m.update] || null;
}

/** Where a cluster is shown. */
export const clusterPath = (id) => `/deploy?cluster=${encodeURIComponent(id)}`;

/** The machines that are gone while services on them wait for the user: [{cluster, machine, services}]. As core.LostServers. */
export const lostServers = (clusters) => clusters.flatMap((c) => c.machines.filter((m) => m.gone)
  .map((machine) => ({ cluster: c, machine, services: c.services.filter((v) => v.machine_id === machine.id && v.waiting) }))).filter((x) => x.services.length);

/**
 * How the matter of a lost machine stands: 'open', 'over' or 'gone' (removed).
 * As core.ServerSettled: after a restart of Galactus the silence counts anew,
 * which settles nothing.
 */
export function serverMatter(clusters, id) {
  for (const c of clusters) {
    const m = c.machines.find((x) => x.id === id);
    if (m) return !m.reachable && c.services.some((v) => v.machine_id === id && (v.waiting || !m.gone)) ? 'open' : 'over';
  }
  return 'gone';
}

/** What becomes of a service whose server is gone, to follow its name. As core.ClusterService.Outlook. */
export function outlook(v, now = Date.now()) {
  if (v.failover_at) return `starts from its latest backup in about ${Math.max(1, Math.round((Date.parse(v.failover_at) - now) / 60e3))} min unless the server answers`;
  if (v.failover_minutes && v.move_error) return `could not start from its backup: ${v.move_error.split('\n')[0]}`;
  if (v.copy_problem) return `did not go on with the copy of its data: ${v.copy_problem}. It waits for your decision`;
  return '';
}

/** What waits on a lost server: "2 services wait for you: Shop: db, Shop: cache", and what happens by itself. `name(projectID)`. */
export function lostText(services, name, now = Date.now()) {
  const full = (v) => `${name(v.project_id)}: ${v.name}`;
  const yours = services.filter((v) => !outlook(v, now));
  return [yours.length ? `${yours.length === 1 ? '1 service waits' : `${yours.length} services wait`} for you: ${yours.map(full).join(', ')}` : '',
    ...services.filter((v) => outlook(v, now)).map((v) => `${full(v)} ${outlook(v, now)}`)].filter(Boolean).join('. ');
}

const over = (t) => !!t && !t.startsWith('0001');
export const restoring = (v) => !!v.restore && !over(v.restore.ended_at);

const RESTORE = [
  ['save', 'Save', 'Its present data is backed up first.'],
  ['stop', 'Stop', 'The service is being stopped.'],
  ['copy', 'Copy', 'The data of the backup is being copied back. The service is off meanwhile.'],
  ['start', 'Start', 'The service is being started.'],
  ['check', 'Check', 'Waiting until it answers.'],
];

/**
 * How the last restore of a service goes or went, or null:
 * {running, failed, back, steps: [{text, status}], text, more, tone}. back: it failed, but the data is that of the backup.
 */
export function restoreView(v) {
  const r = v.restore;
  if (!r) return null;
  const running = restoring(v);
  const failed = !running && !!r.error;
  const at = RESTORE.findIndex(([id]) => id === r.step);
  const steps = RESTORE.map(([id, text], i) => ({
    text,
    status: id === 'save' && r.save_error ? 'warn' : !running && !failed ? 'done' : i < at ? 'done' : i > at ? 'todo' : failed ? 'failed' : 'active',
  }));
  const from = fmtTime(r.backup);
  const saved = over(r.saved_at) ? `The data it had before is the backup of ${fmtTime(r.saved_at)}.`
    : r.save_error ? `The data it had before could not be saved: ${r.save_error}` : '';
  if (running) return { running, failed, steps, tone: 'live', text: `Restoring the data from ${from}`, more: RESTORE[at]?.[2] || '' };
  if (!failed) return { running, failed, steps, tone: 'ok', text: `${v.name} has the data from ${from} and works`, more: saved };
  const back = r.step === 'start' || r.step === 'check';
  const what = back ? `The data from ${from} is back, but ${v.name} ${r.step === 'start' ? 'was not seen running' : 'does not answer'}` : `The data from ${from} was not restored`;
  return { running, failed, back, steps, tone: 'danger', text: what, more: [sentence(r.error), saved].filter(Boolean).join('\n') };
}

/** Services in `next` whose restore ended since `prev`. */
export function restoresEnded(prev, next) {
  const was = new Set(prev.flatMap((c) => c.services).filter(restoring).map((v) => v.id));
  return next.flatMap((c) => c.services).filter((v) => was.has(v.id) && v.restore && !restoring(v));
}

/** Services in `next` that run from a backup since `prev` because their server was lost. */
export function failedOver(prev, next) {
  const before = new Map(prev.flatMap((c) => c.services).map((v) => [v.id, v.restored?.at]));
  return next.flatMap((c) => c.services).filter((v) => v.restored && before.has(v.id) && before.get(v.id) !== v.restored.at);
}

const LOSSES = [1, 5, 15, 60];
const WAITS = [5, 15, 30, 60, 240, 720];
const span = (m) => (m === 1 ? '1 minute' : m % 60 ? `${m} minutes` : m === 60 ? '1 hour' : `${m / 60} hours`);

/** What is chosen for a service with data whose server dies: 'wait', 'copy:<minutes lost>' or 'backup:<after minutes>'. */
export const failoverChoice = (v) => (v.failover_loss_minutes ? `copy:${v.failover_loss_minutes}` : v.failover_minutes ? `backup:${v.failover_minutes}` : 'wait');

/** A choice as the API takes it. */
export function failoverRequest(choice) {
  const [how, n] = choice.split(':');
  return { minutes: how === 'backup' ? Number(n) : 0, loss_minutes: how === 'copy' ? Number(n) : 0 };
}

/** The choices, with the one that is set. */
export function failoverChoices(v) {
  const all = (known, set) => [...new Set([...known, ...(set ? [set] : [])])].sort((a, b) => a - b);
  return [{ value: 'wait', label: 'Wait for me' },
    ...all(LOSSES, v.failover_loss_minutes).map((m) => ({ value: `copy:${m}`, label: `Copy, at most ${span(m)} lost` })),
    ...all(WAITS, v.failover_minutes).map((m) => ({ value: `backup:${m}`, label: `Latest backup, after ${span(m)}` }))];
}

/** What would happen to a service if its server died now: {text, tone}, or null when it has. */
export function ifLost(v) {
  const l = v.if_lost;
  if (!l) return null;
  return { text: l.text, tone: l.does !== 'waits' ? 'ok' : v.failover_loss_minutes || v.failover_minutes || !v.spec.persistent ? 'warning' : 'muted' };
}

/** What to know when a machine could not be replaced: {text, hint}, or null when all it runs fits on the others. */
export function lossState(m) {
  const names = [...new Set(m.stranded || [])];
  if (!names.length) return null;
  return { text: 'cannot be replaced', hint: `If this server is lost, the others have no room for ${names.join(', ')}. Add a server, or lower memory_mb in galactus.json.` };
}

/** [text, tone] of a service's state. */
export function serviceState(v) {
  if (restoring(v)) return ['restoring', 'live'];
  if (v.moving) return ['moving', 'live'];
  return { running: ['running', 'ok'], failing: ['failing', 'danger'], down: ['down', 'danger'] }[v.state] || ['unknown', 'muted'];
}

/** Why `name` cannot be a cluster or a machine of one, or ''. */
export const nameProblem = (name) => (/^[a-z0-9][a-z0-9-]*$/.test(name) ? '' : 'The name may have lowercase letters, digits and dashes.');
