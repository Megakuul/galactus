import { test } from 'node:test';
import assert from 'node:assert/strict';
import { filterSessions, startFilter, SESSION_FILTERS } from '../ui/static/js/lib/sessions.js';

const list = ['running', 'waiting', 'failed', 'limited', 'paused', 'idle', 'closed'].map((state) => ({ id: state, state, updated_at: 't1' }));
const ids = (filter, seen) => filterSessions(list, filter, seen).map((s) => s.id);

test('closed sessions are only shown when asked for', () => {
  assert.deepEqual(ids('active'), ['running', 'waiting', 'failed', 'limited', 'paused', 'idle']);
  assert.deepEqual(ids('needs'), ['waiting', 'failed', 'limited', 'idle']);
  assert.deepEqual(ids('needs', { idle: 't1' }), ['waiting', 'failed', 'limited']);
  assert.deepEqual(ids('closed'), ['closed']);
});

test('a list never starts with closed sessions, whatever was chosen before', () => {
  for (const saved of ['all', 'closed', 'active', undefined]) assert.equal(startFilter(saved), 'active');
  assert.equal(startFilter('needs'), 'needs');
  assert.ok(SESSION_FILTERS.some((f) => f.value === startFilter('all')));
});
