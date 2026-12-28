import { test } from 'node:test';
import assert from 'node:assert/strict';
import { settingsOf, changedFields, rebase, audienceOf, tracesOf, hiddenTracesNote, deliveryOf, isolationOf, isolatedTo, allowsAccount, patchBody } from '../ui/static/js/lib/project.js';

const project = { id: 'orbit', slug: 'orbit', name: 'Orbit', default_agent: 'claude', account_id: 'acc-1', ai_traces: 'hidden', audience: 'production', delivery: 'pull_request', archived: false };

test('settingsOf keeps the editable fields only', () => {
  assert.deepEqual(settingsOf(project), { name: 'Orbit', default_agent: 'claude', account_id: 'acc-1', ai_traces: 'hidden', audience: 'production', delivery: 'pull_request', auto_push: '', stand_in: '', isolation: '' });
  // An older server does not send the newer fields.
  assert.deepEqual(settingsOf({ name: 'Old', default_agent: 'codex' }), { name: 'Old', default_agent: 'codex', account_id: '', ai_traces: '', audience: '', delivery: '', auto_push: '', stand_in: '', isolation: '' });
  assert.deepEqual(settingsOf(null), { name: '', default_agent: '', account_id: '', ai_traces: '', audience: '', delivery: '', auto_push: '', stand_in: '', isolation: '' });
});

test('the address of Galactus says which projects never name it', () => {
  const p = (id, ai_traces, archived = false) => ({ id, ai_traces, archived });
  assert.equal(hiddenTracesNote([]), null);
  assert.equal(hiddenTracesNote([p('a', 'visible'), p('b', 'hidden', true)]), null);
  const some = hiddenTracesNote([p('a', 'visible'), p('b', 'hidden'), p('c', '')]);
  assert.deepEqual(some.hiding.map((x) => x.id), ['b', 'c']);
  assert.match(some.text, /^Galactus is not named in 2 of your 3 projects,/);
  assert.match(hiddenTracesNote([p('a', ''), p('b', '')]).text, /in all 2 of your projects,/);
  assert.match(hiddenTracesNote([p('a', '')]).text, /in your only project,/);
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
  assert.deepEqual(rebase(draft, base, next), { name: 'My edit', default_agent: 'claude', account_id: 'acc-1', ai_traces: 'visible', audience: 'library', delivery: 'pull_request', auto_push: '', stand_in: '', isolation: '' });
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

test('isolation: one form value for the switch and the accounts', () => {
  const p = { ...project, isolated: true, accounts: ['b', 'a'] };
  const base = settingsOf(p);
  assert.equal(base.isolation, 'only:a,b');
  // The order says nothing.
  assert.deepEqual(changedFields(base, { ...base, isolation: isolationOf(true, ['a', 'b']) }), {});
  assert.deepEqual(patchBody(changedFields(base, { ...base, isolation: '' })), { isolated: false, accounts: [] });
  assert.deepEqual(patchBody({ name: 'x', isolation: 'only:a' }), { name: 'x', isolated: true, accounts: ['a'] });
  assert.deepEqual(patchBody({ name: 'x' }), { name: 'x' });
  // Switched on with nothing chosen is not the same as off.
  assert.deepEqual(isolatedTo(isolationOf(true, [])), []);
  assert.equal(isolatedTo(''), null);
  assert.equal(allowsAccount(p, 'a'), true);
  assert.equal(allowsAccount(p, 'c'), false);
  assert.equal(allowsAccount({ ...p, isolated: false }, 'c'), true);
  assert.equal(allowsAccount(undefined, 'c'), true);
});
