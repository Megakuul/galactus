import { test } from 'node:test';
import assert from 'node:assert/strict';
import { needing } from '../ui/static/js/lib/overview.js';
import { filterSessions, startFilter, SESSION_FILTERS } from '../ui/static/js/lib/sessions.js';

const list = ['running', 'waiting', 'failed', 'limited', 'paused', 'idle', 'closed'].map((state) => ({ id: state, state, updated_at: 't1' }));
const ids = (filter, finished = ['closed']) => filterSessions(list, filter, new Set(finished), new Set(['waiting', 'failed'])).map((s) => s.id);

test('finished sessions are only shown when asked for', () => {
  assert.deepEqual(ids('active'), ['running', 'waiting', 'failed', 'limited', 'paused', 'idle']);
  assert.deepEqual(ids('active', ['closed', 'idle']), ['running', 'waiting', 'failed', 'limited', 'paused']);
  assert.deepEqual(ids('finished', ['closed', 'idle']), ['idle', 'closed']);
});

test('what needs the user is the same as on Home', () => {
  assert.deepEqual(ids('needs'), ['waiting', 'failed']);
  assert.deepEqual([...needing([{ kind: 'question', question: { session_id: 'a' }, session: null }, { kind: 'failed', session: { id: 'b' } }, { kind: 'login', account: {} }])], ['a', 'b']);
});

test('a list never starts with finished sessions, whatever was chosen before', () => {
  for (const saved of ['all', 'closed', 'finished', 'active', undefined]) assert.equal(startFilter(saved), 'active');
  assert.equal(startFilter('needs'), 'needs');
  assert.ok(SESSION_FILTERS.some((f) => f.value === startFilter('all')));
});
