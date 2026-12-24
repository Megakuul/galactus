// The clusters, as far as it can be worked out without a page.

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

/** What there is to know about the updates of a machine's base system: {text, hint, tone}, or null when they just work. */
export function updateState(m) {
  return {
    off: { text: 'does not update itself', tone: 'warning', hint: 'Its base system stays as it is until you update it. docs/cluster.md, "Updates of the servers", has the command that turns updates on.' },
    failed: { text: 'update failed', tone: 'danger', hint: 'The server runs the version from before. On the server: journalctl -u galactus-machine-update' },
    restart: { text: 'restart due', hint: 'A new kernel is installed. The server restarts for it at night, when nothing is deployed or backed up and the other servers answer.' },
  }[m.update] || null;
}

/** [text, tone] of a service's state. */
export function serviceState(v) {
  if (v.moving) return ['moving', 'live'];
  return { running: ['running', 'ok'], failing: ['failing', 'danger'], down: ['down', 'danger'] }[v.state] || ['unknown', 'muted'];
}

/** Why `name` cannot be a cluster or a machine of one, or ''. */
export const nameProblem = (name) => (/^[a-z0-9][a-z0-9-]*$/.test(name) ? '' : 'The name may have lowercase letters, digits and dashes.');
