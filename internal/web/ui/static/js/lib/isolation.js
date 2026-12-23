// How strongly a node keeps jobs away from the rest of the machine: the
// levels of internal/proto/isolation.go in words, and what this console may
// choose. The machine's owner sets the least, the console can only add.

export const LEVELS = ['none', 'auto', 'standard', 'strong'];
const NAME = { none: 'None', auto: 'Auto', standard: 'Standard', strong: 'Strong' };

const capsOf = (n) => n.capabilities || {};
const rank = (l) => { const i = LEVELS.indexOf(l || 'auto'); return i < 0 ? LEVELS.length - 1 : i; };

/** False for a helper that is too old to know levels. */
export const knowsLevels = (n) => !!capsOf(n).isolation_level;
/** Whether jobs are kept away from the files of the machine's user. */
export const isolated = (n) => ['container', 'sandbox'].includes(capsOf(n).isolation);
/** The least the owner accepts. */
export function ownerLevel(n) {
  const o = capsOf(n).owner || {};
  return o.isolation || (o.require_isolation ? 'standard' : 'auto');
}
/** The level in force: the stricter of the owner's and the console's. */
export function levelOf(n) {
  const asked = n.limits && n.limits.isolation;
  const owner = ownerLevel(n);
  return LEVELS[asked ? Math.max(rank(asked), rank(owner)) : rank(owner)];
}
/** Why the node runs no jobs at all, '' when it does. */
export function refusal(n) {
  const c = capsOf(n);
  if (knowsLevels(n)) return c.jobs_refused || '';
  return !isolated(n) && c.owner && c.owner.require_isolation ? 'Its owner only allows isolated jobs, and that does not work on it' : '';
}
/** Why a level does not work on this machine, '' when it does. */
export const unavailable = (n, level) => (capsOf(n).isolation_unavailable || {})[level] || '';

/** The levels the console offers for a node: [{value, label}]. */
export function choices(n) {
  const linux = capsOf(n).os === 'linux';
  const floor = rank(ownerLevel(n));
  return LEVELS.filter((l, i) => i >= floor)
    // Elsewhere "auto" does what "none" does: one of the two is enough.
    .filter((l) => linux || l !== 'auto' || ownerLevel(n) === 'auto')
    .map((l) => ({ value: l, label: !linux && l === 'auto' ? NAME.none : NAME[l] }));
}

/** What a level means on this machine, for the person choosing it. */
export function meaning(n, level) {
  const os = capsOf(n).os;
  const open = 'Jobs run directly as the machine’s user and can read and change everything that user can. Fine for a machine with nothing to protect.';
  if (level === 'none') return open;
  if (level === 'auto') {
    return os === 'linux' ? 'Jobs run in containers where those work on the machine, and otherwise directly as its user.' : open;
  }
  if (level === 'standard') {
    if (os === 'darwin') return 'Jobs run in macOS’s own sandbox: they cannot read home directories or keychains and write only to their workspace. The network stays open. For a machine someone works at.';
    return 'Each job runs in a container without the machine’s files. It still reaches the local network. For a machine someone works at.';
  }
  return 'A container with further walls: a second lock on files (Landlock), no privileges, and no way to the local network, a VPN, the display or services on the machine. For a machine with tokens or access to other systems. Jobs that need any of these, or start containers themselves, fail.';
}

/** The tag for a node whose jobs are not isolated, or null. */
export function isolationWarning(n) {
  if (!capsOf(n).os) return null;
  const why = refusal(n);
  if (why) return { refuses: true, text: 'Runs no jobs: isolation does not work', title: why };
  // Chosen on purpose is not worth a warning.
  if (isolated(n) || (knowsLevels(n) && levelOf(n) === 'none')) return null;
  return { refuses: false, text: 'Not isolated: jobs run as the machine’s user', title: 'Jobs can read and write everything that user can' };
}

/** What puts jobs into containers there, null without: {name, text}. */
export function runtime(n) {
  const [name, ...version] = (capsOf(n).container_rt || '').split(' ');
  if (!name) return null;
  return { name, text: [name[0].toUpperCase() + name.slice(1), ...version].join(' ') };
}

/** What jobs get right now, in a few words. */
export function current(n) {
  const rt = runtime(n);
  const how = { container: rt ? rt.text : 'Rootless containers', sandbox: 'macOS sandbox' }[capsOf(n).isolation] || 'None: jobs run as the machine’s user';
  return knowsLevels(n) ? `${how} (${NAME[capsOf(n).isolation_level] || capsOf(n).isolation_level})` : how;
}
