import { test } from 'node:test';
import assert from 'node:assert/strict';
import { settingsOf, changedFields, rebase, audienceOf, tracesOf, deliveryOf } from '../ui/static/js/lib/project.js';

const project = { id: 'orbit', slug: 'orbit', name: 'Orbit', default_agent: 'claude', account_id: 'acc-1', ai_traces: 'hidden', audience: 'production', delivery: 'pull_request', archived: false };

test('settingsOf keeps the editable fields only', () => {
  assert.deepEqual(settingsOf(project), { name: 'Orbit', default_agent: 'claude', account_id: 'acc-1', ai_traces: 'hidden', audience: 'production', delivery: 'pull_request', auto_push: '' });
  // An older server does not send the newer fields.
  assert.deepEqual(settingsOf({ name: 'Old', default_agent: 'codex' }), { name: 'Old', default_agent: 'codex', account_id: '', ai_traces: '', audience: '', delivery: '', auto_push: '' });
  assert.deepEqual(settingsOf(null), { name: '', default_agent: '', account_id: '', ai_traces: '', audience: '', delivery: '', auto_push: '' });
});

test('changedFields is the body of a PATCH', () => {
  const base = settingsOf(project);
  assert.deepEqual(changedFields(base, { ...base }), {});
  assert.deepEqual(changedFields(base, { ...base, audience: 'library' }), { audience: 'library' });
  assert.deepEqual(changedFields(base, { ...base, delivery: 'push' }), { delivery: 'push' });
  // Removing the pin is sent as the empty string, not left out.
  assert.deepEqual(changedFields(base, { ...base, account_id: '', name: 'Orbit Notes' }), { name: 'Orbit Notes', account_id: '' });
  assert.deepEqual(Object.keys(changedFields(base, { ...base, id: 'x', slug: 'y' })), []);
});

test('rebase: untouched fields follow the server, edited ones stay', () => {
  const base = settingsOf(project);
  const draft = { ...base, name: 'My edit', audience: 'library' };
  const next = { ...base, name: 'Renamed elsewhere', ai_traces: 'visible', audience: 'agents' };
  assert.deepEqual(rebase(draft, base, next), { name: 'My edit', default_agent: 'claude', account_id: 'acc-1', ai_traces: 'visible', audience: 'library', delivery: 'pull_request', auto_push: '' });
  // After a save the draft equals the new base: nothing is left to send.
  const saved = rebase(draft, base, { ...base, name: 'My edit', audience: 'library' });
  assert.deepEqual(changedFields({ ...base, name: 'My edit', audience: 'library' }, saved), {});
});

test('audienceOf', () => {
  const profiles = [{ id: 'balanced', name: 'Balanced' }, { id: 'agents', name: 'For AI agents' }];
  assert.equal(audienceOf('agents', profiles).name, 'For AI agents');
  assert.equal(audienceOf('', profiles).id, 'balanced');
  assert.equal(audienceOf(undefined, profiles).id, 'balanced');
  // A profile that was removed is unknown, not silently another one.
  assert.equal(audienceOf('house-style', profiles), null);
  // A server without a profile called "balanced": the first listed stands for the default.
  assert.equal(audienceOf('', [{ id: 'plain', name: 'Plain' }]).id, 'plain');
  assert.equal(audienceOf('', []), null);
  assert.equal(audienceOf('agents', undefined), null);
});

test('tracesOf', () => {
  assert.equal(tracesOf(''), 'hidden');
  assert.equal(tracesOf(undefined), 'hidden');
  assert.equal(tracesOf('visible'), 'visible');
});

test('deliveryOf: a project without the field pushes', () => {
  assert.equal(deliveryOf(''), 'push');
  assert.equal(deliveryOf(undefined), 'push');
  assert.equal(deliveryOf('pull_request'), 'pull_request');
});
