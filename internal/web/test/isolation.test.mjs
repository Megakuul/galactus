import test from 'node:test';
import assert from 'node:assert/strict';
import { choices, current, isolationWarning, levelOf, meaning, refusal, runtime } from '../ui/static/js/lib/isolation.js';

const node = (capabilities, limits = {}) => ({ capabilities: { os: 'linux', isolation: 'container', isolation_level: 'auto', ...capabilities }, limits });
const values = (n) => choices(n).map((c) => c.value);

test('the console offers nothing below the owner’s level', () => {
  assert.deepEqual(values(node({ owner: { isolation: 'none' } })), ['none', 'auto', 'standard', 'strong']);
  assert.deepEqual(values(node({ owner: { isolation: 'auto' } })), ['auto', 'standard', 'strong']);
  assert.deepEqual(values(node({ owner: { isolation: 'strong' } })), ['strong']);
  // From a helper that has only the older switch.
  assert.deepEqual(values(node({ owner: { require_isolation: true } })), ['standard', 'strong']);
});

test('auto and none are one choice where there are no containers', () => {
  assert.deepEqual(choices(node({ os: 'darwin', owner: { isolation: 'none' } })).map((c) => c.label), ['None', 'Standard', 'Strong']);
  assert.deepEqual(choices(node({ os: 'darwin', owner: { isolation: 'auto' } })).map((c) => c.label), ['None', 'Standard', 'Strong']);
  assert.equal(meaning(node({ os: 'darwin' }), 'auto'), meaning(node({ os: 'darwin' }), 'none'));
});

test('the stricter level counts', () => {
  assert.equal(levelOf(node({ owner: { isolation: 'none' } })), 'none');
  assert.equal(levelOf(node({ owner: { isolation: 'none' } }, { isolation: 'strong' })), 'strong');
  assert.equal(levelOf(node({ owner: { isolation: 'standard' } }, { isolation: 'none' })), 'standard');
});

test('a warning is for what nobody chose', () => {
  assert.equal(isolationWarning(node({})), null);
  assert.equal(isolationWarning(node({ isolation: 'none', isolation_level: 'none', owner: { isolation: 'none' } })), null);
  assert.equal(isolationWarning(node({ isolation: 'none' })).refuses, false);
  assert.equal(isolationWarning(node({ isolation: 'none', jobs_refused: 'no podman' })).title, 'no podman');
  // Older helpers.
  assert.equal(isolationWarning(node({ isolation: 'none', isolation_level: '', owner: { require_isolation: true } })).refuses, true);
  assert.equal(refusal(node({ isolation_level: '', owner: { require_isolation: true } })), '');
});

test('what isolates the jobs is named', () => {
  assert.equal(current(node({ container_rt: 'podman 5.4.0' })), 'Podman 5.4.0 (Auto)');
  assert.equal(current(node({ container_rt: 'bubblewrap 0.13.1', isolation_level: 'standard' })), 'Bubblewrap 0.13.1 (Standard)');
  assert.equal(runtime(node({ container_rt: 'bubblewrap 0.13.1' })).name, 'bubblewrap');
  assert.equal(runtime(node({})), null);
});
