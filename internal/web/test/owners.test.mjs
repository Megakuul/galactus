import test from 'node:test';
import assert from 'node:assert/strict';
import { ownerList } from '../ui/static/js/lib/owners.js';

test('owners of a token as people type them', () => {
  assert.deepEqual(ownerList(' acme, Ada ;acme  ACME '), ['acme', 'Ada']);
  assert.deepEqual(ownerList('https://github.com/acme/rocket @ada github.com/x'), ['acme', 'ada', 'x']);
  assert.deepEqual(ownerList(''), []);
  assert.deepEqual(ownerList(undefined), []);
});
