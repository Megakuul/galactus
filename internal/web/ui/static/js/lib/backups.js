// What the console says about the backups of the installation, as text, and
// which access keys go with which kind of storage.

import { fmtRelative, isZeroTime, plural } from './format.js';

export const KINDS = {
  state: {
    title: 'Galactus itself', icon: 'production',
    text: 'The database, repositories, sessions and all secrets of this server. With it you can set Galactus up again after the server is lost.',
  },
  projects: {
    title: 'Data of projects', icon: 'layers',
    text: 'What the services of your projects keep, in all clusters. Each server backs up what runs on it, on this schedule and before every deployment.',
  },
};

const KEYS = {
  s3: [['AWS_ACCESS_KEY_ID', 'Access key ID'], ['AWS_SECRET_ACCESS_KEY', 'Secret access key', true], ['AWS_DEFAULT_REGION', 'Region (if the storage needs one)'], ['AWS_SESSION_TOKEN', 'Session token (rarely needed)', true]],
  rest: [['RESTIC_REST_USERNAME', 'User name'], ['RESTIC_REST_PASSWORD', 'Password of the REST server', true]],
  b2: [['B2_ACCOUNT_ID', 'Key ID'], ['B2_ACCOUNT_KEY', 'Application key', true]],
  azure: [['AZURE_ACCOUNT_NAME', 'Account name'], ['AZURE_ACCOUNT_KEY', 'Account key', true], ['AZURE_ACCOUNT_SAS', 'or a SAS token', true], ['AZURE_ENDPOINT_SUFFIX', 'Endpoint suffix (rarely needed)']],
};

/** The kind of storage an address is for: 's3', 'sftp', ...; '' while it is none. */
export const schemeOf = (address) => (/^\s*(s3|rest|b2|azure|sftp):/.exec(address || '') || ['', ''])[1];

/** The access keys for an address: [{name, label, secret}]. */
export const keysFor = (address) => (KEYS[schemeOf(address)] || []).map(([name, label, secret]) => ({ name, label, secret: !!secret }));

export const SCHEDULES = [
  { value: 'hourly', label: 'Every hour' },
  { value: '*-*-* 00/6:00:00', label: 'Every 6 hours' },
  { value: '03:00', label: 'Every night at 03:00' },
  { value: 'daily', label: 'Every day at midnight' },
  { value: 'Sun 03:00', label: 'Sundays at 03:00' },
];

export const scheduleText = (v) => (SCHEDULES.find((s) => s.value === v) || { label: v || 'daily' }).label;

/** The state of one backup in a word or two: {text, tone}. */
export function backupState(b) {
  if (b.source === 'none') return { text: 'Not set up', tone: 'muted' };
  if (b.running) return { text: 'Running', tone: 'accent' };
  if (b.problem) return { text: 'Does not run', tone: 'danger' };
  if (!b.enabled) return { text: 'Switched off', tone: 'muted' };
  if (needsConfirmation(b)) return { text: 'Waits for you', tone: 'warning' };
  if (b.last_error) return { text: 'Failed', tone: 'danger' };
  if (b.overdue) return { text: 'Overdue', tone: 'warning' };
  if (b.warning) return { text: 'Incomplete', tone: 'warning' };
  return isZeroTime(b.last_success) && !(b.items || []).length ? { text: 'On', tone: 'ok' } : isZeroTime(b.last_success) ? { text: 'No backup yet', tone: 'warning' } : { text: 'On', tone: 'ok' };
}

/** The state is only backed up once its recovery password is kept elsewhere. */
export const needsConfirmation = (b) => b.kind === 'state' && b.source === 'console' && !b.recovery_confirmed;

/** One line about the newest backup. */
export function lastText(b, now = Date.now()) {
  if (b.kind === 'projects' && b.enabled && !(b.items || []).length) return 'No service that keeps data is deployed yet.';
  return isZeroTime(b.last_success) ? 'No successful backup yet' : `Last success ${fmtRelative(b.last_success, now)}`;
}

/** The tag in About for `backups` of /meta: {text, tone}. */
export function backupTag(meta) {
  const all = Object.values(meta.backups || {});
  if (!all.length) return meta.backup_configured ? { text: 'Backups on', tone: 'ok' } : { text: 'Backups not set up', tone: undefined };
  const on = all.filter((b) => b.on).length;
  if (all.some((b) => b.attention)) return { text: 'Backups need a look', tone: 'warning' };
  if (on === all.length) return { text: 'Backups on', tone: 'ok' };
  if (!on) return { text: 'Backups not set up', tone: undefined };
  return meta.backups.state?.on ? { text: 'Backups on for Galactus only', tone: 'warning' } : { text: 'Backups on for projects only', tone: 'warning' };
}

/** What a page that is not about backups says to administrators; '' if nothing. */
export function backupBanner(meta) {
  const m = (meta && meta.backups) || {};
  const bad = ['state', 'projects'].filter((k) => m[k]?.attention).map((k) => (k === 'state' ? 'Galactus itself' : 'project data'));
  return bad.length ? `The ${plural(bad.length, 'backup').replace(/^\d+ /, '')} of ${bad.join(' and ')} ${bad.length > 1 ? 'need' : 'needs'} a look.` : '';
}
