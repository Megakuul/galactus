// Who may do what, as docs/API.md ("Users, roles and sharing") defines it:
// a role gives permissions, ownership and sharing give each user a level per
// project, account and node. The server decides; the UI only leaves out what
// it would refuse.

const ORDER = { none: 0, read: 1, use: 2, manage: 3 };

export const EVERYONE = '*';

export const ROLES = [
  { value: 'admin', label: 'Admin', text: 'Everything: also users and roles, settings, GitHub apps, backups, and unblocking. Is never blocked, and checked only for pranks in projects of others.' },
  { value: 'maintainer', label: 'Maintainer', text: 'All projects, accounts, machines and deployments, but no settings and no say over other people.' },
  { value: 'member', label: 'Member', text: 'Own projects, model accounts and machines, plus what is shared with them.' },
  { value: 'guest', label: 'Guest', text: 'Only what is shared with them. Cannot create or add anything.' },
];

/** What the guard found (core.GuardReport): its category, and where the message was written. */
export const GUARD_CATEGORY = { attack: 'Attack', injection: 'Injection', foreign: 'Not their project', unclear: 'No verdict', reported: 'Reported by the agent' };
export const GUARD_SOURCE = { session: 'a message to a session', aside: 'a side question', chat: 'the project chat', question: 'the answer to a question', idea: 'an idea', file: 'an attached file', project: 'the name of a project', agent: 'a message its agent reported', repo: 'the repository' };

/** Whether the role reaches every project, account and node, whoever owns it. */
export const reachesAll = (role) => role === 'admin' || role === 'maintainer';

/** Orders people by role, the one with the most first. */
export const byRole = (a, b) => ROLES.findIndex((r) => r.value === a.role) - ROLES.findIndex((r) => r.value === b.role);

export const roleLabel = (role) => ROLES.find((r) => r.value === role)?.label || role || '';

/** What a thing can be shared for, the strongest last. */
export const GRANTS = {
  project: [{ value: 'read', label: 'Can view' }, { value: 'use', label: 'Can work in it' }],
  account: [{ value: 'use', label: 'Can use it' }],
  node: [{ value: 'use', label: 'Can use it' }],
};

/** user is the `user` of GET /auth/state; without one (an older server) nothing is held back. */
export const can = (user, permission) => !user || (user.permissions || []).includes(permission);

export function levelOf(user, shares, kind, id) {
  if (!user || reachesAll(user.role)) return 'manage';
  const info = shares && shares[kind] && shares[kind][id];
  return (info && info.level) || 'none';
}

export const reaches = (level, want) => (ORDER[level] || 0) >= ORDER[want];

/**
 * The people a thing can be shared with: everybody but its owner and the
 * administrators and maintainers, who have it anyway. A disabled or blocked
 * user is listed only while a grant is left to withdraw.
 */
export function shareable(users, info) {
  const grants = (info && info.grants) || {};
  return users.filter((u) => !reachesAll(u.role) && u.id !== (info && info.owner) && (!(u.disabled || u.blocked) || grants[u.id]));
}

/** Who has access besides owner and administrators, in one line. */
export function shareSummary(info, users) {
  const grants = (info && info.grants) || {};
  const names = shareable(users, info).filter((u) => grants[u.id]).map((u) => u.name);
  const who = names.length > 2 ? `${names.slice(0, 2).join(', ')} and ${names.length - 2} more` : names.join(' and ');
  if (grants[EVERYONE]) return `Shared with everyone${who ? `, and with ${who}` : ''}`;
  return who ? `Shared with ${who}` : 'Not shared';
}

/** The token of an invitation link (/#/invite/<token>); '' for any other fragment. */
export function inviteToken(hash) {
  const m = /^#\/invite\/([^/?#]+)$/.exec(hash || '');
  if (!m) return '';
  try { return decodeURIComponent(m[1]); } catch { return ''; }
}

/** One or two letters for a person. */
export function initials(name) {
  const words = String(name || '').trim().split(/\s+/).filter(Boolean);
  const first = (w) => [...w][0] || '';
  return (words.length > 1 ? first(words[0]) + first(words[words.length - 1]) : first(words[0] || '?')).toUpperCase();
}
