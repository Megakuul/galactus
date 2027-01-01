// The two settings screens and what is on them: Profile is everybody's own,
// Settings is the installation's and for administrators.

export const PROFILE_SECTIONS = [
  { id: 'passkeys', label: 'Passkeys', icon: 'fingerprint' },
  { id: 'commits', label: 'Your commits', icon: 'edit' },
  { id: 'notifications', label: 'Notifications', icon: 'bell' },
  { id: 'appearance', label: 'Appearance', icon: 'sun' },
  { id: 'sound', label: 'Sound', icon: 'activity' },
  { id: 'prompts', label: 'Quick prompts', icon: 'slash' },
  { id: 'this-app', label: 'This app', icon: 'info' },
];

export const SETTINGS_SECTIONS = [
  { id: 'users', label: 'Users and roles', icon: 'user' },
  { id: 'guard', label: 'Security reports', icon: 'shield' },
  { id: 'integrations', label: 'Integrations', icon: 'link' },
  { id: 'rules', label: 'Rules', icon: 'edit' },
  { id: 'checks', label: 'Checks', icon: 'check' },
  { id: 'backups', label: 'Backups', icon: 'database' },
  { id: 'follow-up', label: 'Follow-up', icon: 'message' },
  { id: 'cleanup', label: 'Cleanup', icon: 'archive' },
  { id: 'about', label: 'About', icon: 'info' },
];

/**
 * Where an address from before the split leads now (bookmarks, notifications
 * already delivered); null when it is fine as it is.
 */
export function movedTo(path, hash, admin) {
  if (path === '/users') return '/settings#users';
  if (path !== '/settings') return null;
  if (PROFILE_SECTIONS.some((x) => `#${x.id}` === hash)) return `/profile${hash}`;
  return admin ? null : '/profile';
}
