import { test } from 'node:test';
import assert from 'node:assert/strict';
import { finishedWork } from '../ui/static/js/lib/finished.js';

const idea = { id: 'i', session_id: 'a' };
const run = (sessions, { shipped = [], asking = [], ideas = [idea] } = {}) => {
  const f = finishedWork({ ideas, sessions, questions: asking.map((id) => ({ session_id: id })), deliveries: shipped.map((id) => ({ session_id: id })) });
  return [f.ideas.get('i') || '', [...f.sessions].sort().join()];
};
const s = (id, state, more) => ({ id, state, ...more });

test('an idea nobody started is never fixed', () => {
  assert.deepEqual(run([s('a', 'closed')], { ideas: [{ id: 'i', session_id: '' }] }), ['', 'a']);
});

test('shipped work finishes the idea and its session once the session rests', () => {
  assert.deepEqual(run([s('a', 'idle')], { shipped: ['a'] }), ['shipped', 'a']);
  for (const state of ['running', 'waiting', 'limited', 'paused', 'failed']) assert.deepEqual(run([s('a', state)], { shipped: ['a'] }), ['', '']);
  assert.deepEqual(run([s('a', 'idle')]), ['', '']);
  assert.deepEqual(run([s('a', 'idle')], { shipped: ['a'], asking: ['a'] }), ['', '']);
  assert.deepEqual(run([s('a', 'idle', { queued_messages: 1 })], { shipped: ['a'] }), ['', '']);
});

test('a closed or deleted session finishes its idea', () => {
  assert.deepEqual(run([s('a', 'closed')]), ['closed', 'a']);
  assert.deepEqual(run([s('a', 'closed')], { shipped: ['a'] }), ['shipped', 'a']);
  assert.deepEqual(run([]), ['closed', '']);
});

test('work that was handed off counts where it continues', () => {
  const b = (state) => s('b', state, { handoff_from: 'a' });
  assert.deepEqual(run([s('a', 'closed'), b('running')], { shipped: ['a'] }), ['', 'a']);
  assert.deepEqual(run([s('a', 'closed'), b('idle')], { shipped: ['b'] }), ['shipped', 'a,b']);
  assert.deepEqual(run([b('running')]), ['', '']);
});

test('a session without an idea is finished only when closed', () => {
  assert.deepEqual(run([s('x', 'idle')], { shipped: ['x'], ideas: [] }), ['', '']);
});
