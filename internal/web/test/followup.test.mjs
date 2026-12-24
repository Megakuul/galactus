import test from 'node:test';
import assert from 'node:assert/strict';
import { followUpText } from '../ui/static/js/lib/followup.js';
import { Timeline } from '../ui/static/js/lib/timeline.js';

test('one line on what happens next', () => {
  const now = Date.parse('2026-12-24T10:00:00Z');
  assert.equal(followUpText(null), '');
  assert.equal(followUpText({ state: 'done', reason: 'you left it as it is' }, now), 'You left it as it is');
  assert.equal(followUpText({ state: 'off', reason: 'x' }, now), 'Nothing happens by itself: x');
  assert.equal(followUpText({ state: 'scheduled', reason: 'it gets your answer' }, now), 'It gets your answer, in a moment');
  assert.match(followUpText({ state: 'scheduled', reason: 'it checks', at: '2026-12-24T10:05:00Z' }, now), /^It checks, .*\d/);
});

test('what Galactus tells a session is no message of the user', () => {
  const tl = new Timeline();
  tl.add([{ seq: 1, kind: 'user', time: '2026-12-24T10:00:00Z', data: { text: 'The user answered:\n\nyes', auto: true, follow_up: true } }]);
  assert.equal(tl.items[0].type, 'system');
  assert.equal(tl.turns.length, 0);
});
