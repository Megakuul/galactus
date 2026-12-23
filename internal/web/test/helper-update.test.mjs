import test from 'node:test';
import assert from 'node:assert/strict';
import { updateCare, updateLine } from '../ui/static/js/lib/helper-update.js';

const node = (update, load) => ({ capabilities: { update }, load });

test('an older helper says nothing about updates', () => {
  assert.equal(updateLine({}), '');
  assert.equal(updateCare({}), null);
});

test('automatic updates', () => {
  assert.equal(updateLine(node({ mode: 'auto' })), 'Automatic, up to date');
  assert.match(updateLine(node({ mode: 'auto', available: 'v2', waiting: true })), /v2 waits for the running jobs/);
  assert.match(updateLine(node({ mode: 'auto', available: 'v2', waiting: true }, { updating: true })), /Changing to v2/);
  assert.match(updateLine(node({ mode: 'auto', error: 'bad signature' })), /failed: bad signature/);
  assert.equal(updateCare(node({ mode: 'auto', available: 'v2', waiting: true })), null);
});

test('a version that was taken back is worth a look', () => {
  assert.match(updateCare(node({ mode: 'auto', reverted: 'v3' })).text, /v3 did not work here/);
});

test('NixOS is told, not updated', () => {
  assert.match(updateLine(node({ mode: 'nixos', available: 'v2' })), /NixOS configuration/);
  assert.match(updateCare(node({ mode: 'nixos', available: 'v2' })).text, /v2 is available/);
  assert.equal(updateCare(node({ mode: 'nixos-timer', available: 'v2' })), null);
  assert.equal(updateCare(node({ mode: 'off' })), null);
});
