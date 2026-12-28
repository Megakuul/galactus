import { test } from 'node:test';
import assert from 'node:assert/strict';
import { finishedWork } from '../ui/static/js/lib/finished.js';

const idea = { id: 'i', session_id: 'a' };
const run = (sessions, { shipped = [], asking = [], ideas = [idea], prs = [], complete } = {}) => {
  const session = (id) => ({ session_id: id });
  const f = finishedWork({ ideas, sessions, questions: asking.map(session), deliveries: shipped.map(session), pullRequests: prs.map(session) }, complete);
  assert.ok(!(f.ideas.has('i') && f.stopped.has('i')));
  return [f.ideas.get('i') || f.stopped.get('i') || '', [...f.sessions].sort().join()];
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

test('an idea whose sessions ended without a delivery has stopped', () => {
  assert.deepEqual(run([s('a', 'closed')]), ['stopped', 'a']);
  assert.deepEqual(run([s('a', 'closed')], { shipped: ['a'] }), ['shipped', 'a']);
  assert.deepEqual(run([]), ['stopped', ''], 'its session was deleted');
  assert.deepEqual(run([s('a', 'closed')], { prs: ['a'] }), ['pull-request', 'a'], 'nobody knows whether it was merged');
  assert.deepEqual(run([s('a', 'closed')], { complete: false }), ['', 'a'], 'the deliveries are not here yet');
});

test('the user can say that an idea is done, delivered or not', () => {
  const ideas = [{ ...idea, done: 'user' }];
  assert.deepEqual(run([s('a', 'closed')], { ideas }), ['done', 'a']);
  assert.deepEqual(run([s('a', 'idle')], { ideas }), ['done', 'a'], 'it only wanted an answer');
  assert.deepEqual(run([s('a', 'running')], { ideas }), ['done', '']);
  assert.deepEqual(run([s('a', 'closed')], { ideas: [{ ...idea, done: 'merged' }], prs: ['a'] }), ['shipped', 'a']);
  assert.deepEqual(run([s('a', 'closed')], { ideas: [{ ...idea, done: 'past' }] }), ['closed', 'a']);
  assert.deepEqual(run([s('a', 'closed')], { ideas: [{ ...idea, done: 'past' }], shipped: ['a'] }), ['shipped', 'a']);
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
