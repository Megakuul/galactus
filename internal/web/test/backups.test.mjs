import { test } from 'node:test';
import assert from 'node:assert/strict';
import { backupBanner, backupState, backupTag, keysFor, lastText, needsConfirmation, recoveryGuide, scheduleText, schemeOf, trialView } from '../ui/static/js/lib/backups.js';

const zero = '0001-01-01T00:00:00Z';
const on = { kind: 'state', source: 'console', enabled: true, recovery_confirmed: true, last_success: new Date().toISOString(), last_error: '', items: [] };

test('the access keys follow from the address', () => {
  assert.equal(schemeOf(' s3:https://h/b'), 's3');
  assert.equal(schemeOf('/srv/backup'), '');
  assert.deepEqual(keysFor('b2:bucket').map((k) => k.name), ['B2_ACCOUNT_ID', 'B2_ACCOUNT_KEY']);
  assert.ok(keysFor('s3:h/b').find((k) => k.name === 'AWS_SECRET_ACCESS_KEY').secret);
  assert.deepEqual(keysFor('sftp:u@h:/x'), []);
});

test('the worst thing about a backup is what its label says', () => {
  assert.equal(backupState(on).tone, 'ok');
  assert.equal(backupState({ ...on, source: 'none' }).text, 'Not set up');
  assert.equal(backupState({ ...on, enabled: false, last_error: 'x' }).text, 'Switched off');
  assert.equal(backupState({ ...on, recovery_confirmed: false }).text, 'Waits for you');
  assert.equal(backupState({ ...on, overdue: true }).text, 'Overdue');
  assert.equal(backupState({ ...on, overdue: true, last_error: 'x' }).text, 'Failed');
  assert.equal(backupState({ ...on, warning: 'x' }).text, 'Incomplete');
  assert.equal(backupState({ ...on, last_error: 'x', running: true }).text, 'Running');
});

test('only what the console set up needs a confirmation', () => {
  assert.equal(needsConfirmation({ ...on, recovery_confirmed: false }), true);
  assert.equal(needsConfirmation({ ...on, source: 'config', recovery_confirmed: false }), false);
  assert.equal(needsConfirmation({ ...on, kind: 'projects', recovery_confirmed: false }), false);
});

test('the label in About looks at every backup', () => {
  const m = (state, projects) => ({ backup_configured: state.on && projects.on, backups: { state, projects } });
  assert.equal(backupTag(m({ on: true }, { on: true })).tone, 'ok');
  assert.match(backupTag(m({ on: false }, { on: true })).text, /projects only/);
  assert.match(backupTag(m({ on: true }, { on: false })).text, /Galactus only/);
  assert.equal(backupTag(m({ on: false }, { on: false })).text, 'Backups not set up');
  assert.match(backupTag(m({ on: true, attention: true }, { on: true })).text, /need a look/);
  assert.equal(backupTag({ backup_configured: true }).text, 'Backups on');
});

test('the banner names what needs a look', () => {
  assert.equal(backupBanner(null), '');
  assert.equal(backupBanner({ backups: { state: { on: true }, projects: { on: false } } }), '');
  assert.equal(backupBanner({ backups: { state: { attention: true }, projects: {} } }), 'The backup of Galactus itself needs a look.');
  assert.equal(backupBanner({ backups: { state: { attention: true }, projects: { attention: true } } }), 'The backups of Galactus itself and project data need a look.');
});

test('times and schedules', () => {
  assert.equal(scheduleText('03:00'), 'Every night at 03:00');
  assert.equal(scheduleText('Tue 05:00'), 'Tue 05:00');
  assert.equal(lastText({ ...on, last_success: zero }), 'No successful backup yet');
  assert.match(lastText({ ...on, kind: 'projects' }), /No service/);
});

test('a backup counts as proven only when it was read and opened', () => {
  const trial = (t) => trialView({ ...on, trial: { started_at: on.last_success, backup: on.last_success, ended_at: on.last_success, read_bytes: 0, total_bytes: 0, ...t } });
  assert.equal(trialView({ ...on, kind: 'projects' }), null);
  assert.equal(trialView({ ...on, source: 'none' }), null);
  assert.equal(trialView(on).state, 'never');
  const half = trial({ ended_at: undefined, step: 'read', read_bytes: 512, total_bytes: 1024 });
  assert.equal(half.state, 'running');
  assert.equal(half.fraction, 0.5);
  assert.equal(trial({ ended_at: undefined, step: 'read', read_bytes: 5 }).fraction, null, 'no made-up progress');
  assert.equal(trial({ projects: 12, sessions: 1, files: 3 }).title, 'It can be restored: 12 projects, 1 session');
  assert.match(trial({ projects: 1, sessions: 1, files: 3, own_password: true }).text, /Your own password opened it/);
  assert.equal(trial({ error: 'the database is missing' }).state, 'bad');
  const open = { ended_at: on.last_success, error: 'it was interrupted', unfinished: true };
  assert.equal(trial(open).state, 'open');
  assert.match(trial(open).text, /^It was interrupted\. So it is still not known/);
  assert.equal(backupState({ ...on, trial: open }).tone, 'ok');
  assert.match(trial({ own_password: true, error: 'the repository exists, but this password does not open it' }).title, /password you typed/);
  assert.equal(backupState({ ...on, trial: { ended_at: on.last_success, error: 'x' } }).tone, 'danger');
  assert.equal(backupState({ ...on, trial: { ended_at: on.last_success, error: 'x', own_password: true } }).tone, 'ok');
});

test('the recovery guide can be used without the server and names no secret', () => {
  const g = recoveryGuide({ ...on, repository: "s3:https://h/it's", keys: ['AWS_ACCESS_KEY_ID', 'AWS_SECRET_ACCESS_KEY'] }, 'galactus.example.org');
  assert.match(g, /for the same address: galactus\.example\.org/);
  assert.ok(g.includes("export RESTIC_REPOSITORY='s3:https://h/it'\\''s'\n"), g);
  assert.ok(g.includes("export AWS_SECRET_ACCESS_KEY='...'\nnix shell"));
  assert.ok(g.includes('mv /var/lib/galactus/backup/dump/galactus.db /var/lib/galactus/galactus.db'));
  const c = recoveryGuide({ ...on, source: 'config', repository: 'sftp:u@h:/x', keys: [] }, 'g');
  assert.ok(c.includes('mv /var/backup/galactus-state/galactus.db') && c.includes('SSH key') && !c.includes('5. '));
});
