// Installing machines, as far as it can be worked out without a page.

const HOST = /^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$/;

/** "user@host:port" with user and port optional. */
export function loginOf(text) {
  const m = /^(?:([^@]*)@)?(.*?)(?::(\d+))?$/.exec(text.trim());
  // More than one colon is an IPv6 address, which has no port here.
  if ((text.match(/:/g) || []).length > 1) {
    const at = text.lastIndexOf('@');
    return { user: at < 0 ? 'root' : text.slice(0, at).trim(), host: text.slice(at + 1).trim(), port: 22 };
  }
  return { user: m[1] || 'root', host: m[2], port: m[3] ? Number(m[3]) : 22 };
}

/** Why `text` is no address to log in to, or ''. */
export function hostProblem(text) {
  const { user, host, port } = loginOf(text);
  if (!host) return 'Enter the address of the machine.';
  if (!HOST.test(host) && !/^[0-9a-fA-F]*(:[0-9a-fA-F]*){2,}$/.test(host)) return 'That is not a host name or IP address.';
  if (!/^[a-z_][a-z0-9_-]{0,31}$/.test(user)) return 'That is not a user name.';
  if (port < 1 || port > 65535) return 'The port must be between 1 and 65535.';
  return '';
}

/** What of `name` can be a host name. */
export function machineName(name) {
  return (name || '').replace(/[^A-Za-z0-9-]/g, '').replace(/^-+/, '').slice(0, 63).replace(/-+$/, '');
}

/** Ended without a machine: it failed, or was cut off halfway. */
export const notInstalled = (m) => m.state === 'failed' || m.state === 'interrupted';

/** What a restart of Galactus waits for, as a sentence, or ''. */
export function restartWaits(installs) {
  const names = installs.filter((m) => m.holds_restart).map((m) => m.name);
  return names.length ? `Galactus was asked to restart. It waits until the installation of ${names.join(', ')} is over.` : '';
}

/** [text, tone] of an installation's state. */
export function installState(m) {
  return { queued: ['waiting', 'muted'], installing: ['installing', 'live'], installed: ['installed', 'ok'], failed: ['failed', 'danger'], interrupted: ['interrupted', 'danger'] }[m.state] || ['unknown', 'muted'];
}

/**
 * The installations for a cluster ('' is the fleet) still worth showing, first
 * come first: those that have not ended, and failed or interrupted ones that nobody
 * dismissed or tried again since.
 */
export function openInstalls(installs, clusterID = '') {
  const mine = installs.filter((m) => (clusterID ? m.cluster_id === clusterID : m.role !== 'cluster'));
  const at = (m) => Date.parse(m.started_at) || 0;
  return mine
    .filter((m) => m.state === 'installing' || m.state === 'queued' || (notInstalled(m) && !mine.some((o) => o.host === m.host && at(o) > at(m))))
    .sort((a, b) => at(a) - at(b));
}

/** Drops what a follower has seen already from a log that is sent from its start again. */
export function resumeLog(onChunk) {
  let seen = 0;
  let at = 0;
  return {
    restart() { at = 0; },
    push(chunk) {
      const fresh = chunk.slice(Math.max(0, seen - at));
      at += chunk.length;
      if (!fresh) return;
      seen = at;
      onChunk(fresh);
    },
  };
}
