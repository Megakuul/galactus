import { test } from 'node:test';
import assert from 'node:assert/strict';
import { commitURL, runningText, updateState, versionRev } from '../ui/static/js/lib/server-update.js';

const A = 'a'.repeat(40), B = 'b'.repeat(40);
const st = (update, version = '0.1.0-aaaaaaa') => ({ version, update });
const good = { current: { commit: A }, checked_at: '2026-12-24T10:00:00Z' };

test('the state of the update leads with what matters most', () => {
  const text = (u, v) => updateState(st(u, v)).text;
  assert.equal(text(undefined), 'Not automatic');
  assert.equal(text({}), 'Not looked yet');
  assert.equal(text(good), 'Up to date');
  assert.equal(text({ ...good, phase: 'checking' }), 'Up to date');
  assert.equal(text({ ...good, check_error: 'no network' }), 'Cannot look');
  assert.equal(text({ ...good, failed: { commit: B, step: 'build' } }), 'Update failed');
  assert.equal(text({ ...good, failed: { commit: B, step: 'health', stuck: true } }), 'Needs attention');
  assert.equal(text({ ...good, phase: 'building', target: { commit: B }, failed: { commit: A } }), 'Building');
  assert.equal(text({ ...good, phase: 'switching', target: { commit: B } }), 'Installing');
  assert.equal(text({ ...good, phase: 'reverting', target: { commit: B }, failed: { commit: B } }), 'Going back');
  assert.match(updateState(st({ ...good, phase: 'building', target: { commit: B } })).line, /^Building bbbbbbb\./);
});

test('what is installed but not running is not called up to date', () => {
  assert.equal(updateState(st(good, '0.1.0-ccccccc')).text, 'Not active');
  assert.equal(updateState(st(good, 'dev')).text, 'Up to date'); // cannot tell
});

test('versions and links', () => {
  assert.equal(versionRev('0.1.0-f17cd2a'), 'f17cd2a');
  assert.equal(versionRev('0.1.0-f17cd2a-dirty'), '');
  assert.equal(runningText({ version: '0.1.0-f17cd2a' }), 'Galactus f17cd2a');
  assert.equal(runningText({ version: 'dev' }), 'Galactus dev');
  assert.equal(commitURL({ commit: A, repository: 'https://github.com/o/r' }), `https://github.com/o/r/commit/${A}`);
  assert.equal(commitURL({ commit: 'sha256-x', repository: 'https://github.com/o/r' }), '');
  assert.equal(commitURL({ commit: A }), '');
});
