import { test } from 'node:test';
import assert from 'node:assert/strict';
import { queueWait } from '../ui/static/js/lib/queue.js';
import { Timeline } from '../ui/static/js/lib/timeline.js';

const at = (min) => new Date(1e12 + min * 60e3).toISOString();
const ev = (seq, kind, data, min = seq) => ({ session_id: 's', seq, time: at(min), kind, data });
const wait = (state, tl) => queueWait(state, tl);

test('a queue says what it waits for', () => {
  assert.match(queueWait('paused').text, /resume/);
  assert.match(queueWait('running', { pausing: true }).text, /resume/);
  assert.match(queueWait('limited').text, /limit/);
  assert.match(queueWait('idle', { terminal: true }).text, /terminal/);
  for (const w of [queueWait('failed'), queueWait('failed', { login: true }), queueWait('waiting')]) {
    assert.equal(w.stuck, true);
    assert.doesNotMatch(w.text, /for the end of this turn/);
  }
  assert.deepEqual(queueWait('running'), { text: 'Queued for the end of this turn', since: null, stuck: false });
});

test('a running turn says since when, a silent one that it may hang', () => {
  const tl = new Timeline();
  tl.add([ev(1, 'user', { text: 'go', id: 'a' }), ev(2, 'state', { state: 'running', queued: { id: 'b', text: 'more' } })]);
  assert.equal(wait('running', tl).since, at(1));
  assert.equal(wait('running', tl).stuck, false);
  tl.add([ev(3, 'user', { text: 'hook feedback', synthetic: true })]);
  assert.equal(wait('running', tl).since, at(1), 'text of the CLI itself begins no turn');

  tl.add([ev(40, 'state', { state: 'running', detail: 'stalled: ...', stalled: true, silent_seconds: 1800 })]);
  assert.equal(wait('running', tl).stuck, true);
  assert.equal(wait('running', tl).since, at(10));
  tl.add([ev(41, 'state', { state: 'running', detail: 'output again', stalled: false })]);
  assert.equal(wait('running', tl).stuck, false);

  tl.add([ev(42, 'state', { state: 'running', stalled: true, silent_seconds: 60 }), ev(43, 'user', { text: 'more', id: 'b' })]);
  assert.equal(wait('running', tl).since, at(43), 'the next turn starts afresh');
});

test('an open terminal holds the queue until it is closed', () => {
  const tl = new Timeline();
  tl.add([ev(1, 'state', { state: 'idle', attached: true })]);
  assert.match(wait('idle', tl).text, /terminal/);
  tl.add([ev(2, 'state', { state: 'idle', attached: false })]);
  assert.doesNotMatch(wait('idle', tl).text, /terminal/);
});
