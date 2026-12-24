import { test } from 'node:test';
import assert from 'node:assert/strict';
import { backupBanner, backupState, backupTag, keysFor, lastText, needsConfirmation, scheduleText, schemeOf } from '../ui/static/js/lib/backups.js';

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
