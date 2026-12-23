import test from 'node:test';
import assert from 'node:assert/strict';
import { newAppURL, ownerList } from '../ui/static/js/lib/owners.js';

test('owners of a token as people type them', () => {
  assert.deepEqual(ownerList(' acme, Ada ;acme  ACME '), ['acme', 'Ada']);
  assert.deepEqual(ownerList('https://github.com/acme/rocket @ada github.com/x'), ['acme', 'ada', 'x']);
  assert.deepEqual(ownerList(''), []);
  assert.deepEqual(ownerList(undefined), []);
});

test('the form for a new GitHub App', () => {
  const own = new URL(newAppURL(''));
  assert.equal(own.origin + own.pathname, 'https://github.com/settings/apps/new');
  assert.equal(own.searchParams.get('contents'), 'write');
  assert.equal(own.searchParams.get('pull_requests'), 'write');
  assert.equal(own.searchParams.get('webhook_active'), 'false');
  assert.equal(new URL(newAppURL('a/b')).pathname, '/organizations/a%2Fb/settings/apps/new');
});
