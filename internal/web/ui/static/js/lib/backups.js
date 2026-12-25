// What the console says about the backups of the installation, as text, and
// which access keys go with which kind of storage.

import { fmtBytes, fmtRelative, fmtTime, isZeroTime, plural, sentence } from './format.js';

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
  if (trialView(b)?.state === 'bad' && !b.trial.own_password) return { text: 'Cannot be restored', tone: 'danger' };
  if (b.overdue) return { text: 'Overdue', tone: 'warning' };
  if (b.warning) return { text: 'Incomplete', tone: 'warning' };
  return isZeroTime(b.last_success) && !(b.items || []).length ? { text: 'On', tone: 'ok' } : isZeroTime(b.last_success) ? { text: 'No backup yet', tone: 'warning' } : { text: 'On', tone: 'ok' };
}

/**
 * Whether the newest backup of Galactus itself was tried, and what came of it:
 * {state: 'never'|'running'|'ok'|'bad'|'open', title, text, fraction?}; null for other backups.
 */
export function trialView(b, now = Date.now()) {
  if (b.kind !== 'state' || b.source === 'none') return null;
  const t = b.trial;
  if (!t) return { state: 'never', title: 'Never tested', text: 'That a backup was saved does not say that Galactus can be set up from it. The test reads all of it, as a restore would, and opens the database. The running Galactus is not touched.' };
  const which = isZeroTime(t.backup) ? '' : fmtTime(t.backup);
  if (isZeroTime(t.ended_at)) {
    return { state: 'running', title: t.step === 'read' ? `Reading the backup from ${which}` : 'Looking for the newest backup',
      fraction: t.total_bytes ? Math.min(0.99, t.read_bytes / t.total_bytes) : null,
      text: t.step === 'read' ? `${fmtBytes(t.read_bytes)}${t.total_bytes ? ` of ${fmtBytes(t.total_bytes)}` : ''}. You can leave this page; it goes on.` : 'You can leave this page; it goes on.' };
  }
  const when = fmtRelative(t.ended_at, now);
  if (t.error && t.unfinished) return { state: 'open', title: 'The test did not finish', text: `${sentence(t.error)}. So it is still not known whether this backup can be restored. Tried ${when}.` };
  if (t.error) return { state: 'bad', title: t.own_password && /password does not open/.test(t.error) ? 'The password you typed does not open the backup' : 'This backup could not be restored', text: `${sentence(t.error)}${which ? ` (backup from ${which})` : ''}. Tested ${when}.` };
  return { state: 'ok', title: `It can be restored: ${plural(t.projects, 'project')}, ${plural(t.sessions, 'session')}`,
    text: `The backup from ${which} was read to its end (${plural(t.files, 'file')}, ${fmtBytes(t.read_bytes)}) and its database works. ${t.own_password ? 'Your own password opened it. ' : ''}Tested ${when}.` };
}

const quote = (s) => `'${String(s).replaceAll("'", "'\\''")}'`;

/** What to do when the server is lost, as a text to keep somewhere else. It names no secret. */
export function recoveryGuide(b, host) {
  const configured = b.source === 'config';
  const copy = configured ? '/var/backup/galactus-state/galactus.db' : '/var/lib/galactus/backup/dump/galactus.db';
  return `If the server of Galactus (${host}) is lost
=======================================

You need:
- the recovery password
- ${b.keys?.length ? `the access keys of the storage (${b.keys.join(', ')})` : schemeOf(b.repository) === 'sftp' ? 'an SSH key of the new server\'s root user that the storage accepts' : 'the access keys of the storage, if it has any'}
- this address of the storage: ${b.repository}

1. Install Galactus on a new server, for the same address: ${host}.
   With another one, your passkeys do not work.
   https://github.com/megakuul/galactus/blob/main/docs/deploy.md
   Do not set up its backup yet: the newest one would then be of an empty Galactus.

2. Point the DNS records of ${host} to the new server.

3. Log in to the new server as root, fill in the dots and run:

systemctl stop galactus
mv /var/lib/galactus /var/lib/galactus.empty
export RESTIC_REPOSITORY=${quote(b.repository)}
export RESTIC_PASSWORD='...'
${(b.keys || []).map((k) => `export ${k}='...'\n`).join('')}nix shell nixpkgs#restic -c restic restore latest --tag galactus-state --target /
mv ${copy} /var/lib/galactus/galactus.db
chown -R galactus:galactus /var/lib/galactus
chmod 0700 /var/lib/galactus
systemctl start galactus

4. Open https://${host} and log in with your passkey. Projects, sessions,
   machines and clusters are as they were when the backup was made.
${configured ? '' : `
5. Settings > Backups > Galactus itself: set it up again with the same address
   and password. These settings are not in the backup.
`}`;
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
