import { test } from 'node:test';
import assert from 'node:assert/strict';
import { cleanupText, dayChoices, waitChoices, closedText } from '../ui/static/js/lib/cleanup.js';
import { Timeline } from '../ui/static/js/lib/timeline.js';

test('an idle session says when it closes or what keeps it', () => {
  const now = Date.parse('2026-12-23T12:00:00Z');
  assert.equal(cleanupText(null), '');
  assert.equal(cleanupText({ state: 'kept', reason: 'a job runs' }, now), 'Stays open: a job runs');
  assert.match(cleanupText({ state: 'scheduled', at: '2026-12-24T12:00:00Z' }, now), /^Closes by itself .+, if its work is delivered$/);
  assert.match(cleanupText({ state: 'scheduled', at: '2026-12-23T11:00:00Z' }, now), /in a moment/);
});

test('a wait that is not among the choices is added in its place', () => {
  assert.deepEqual(waitChoices(120).map((c) => c.value), ['0', '10', '60', '120', '360', '1440', '4320', '10080', '43200']);
  assert.equal(waitChoices(10).length, 8);
  assert.deepEqual(dayChoices(5).slice(2, 5).map((c) => c.label), ['After 3 days', 'After 5 days', 'After 7 days']);
});

test('the timeline knows that a session was closed automatically', () => {
  const tl = new Timeline();
  tl.add([{ seq: 1, kind: 'state', time: '2026-12-23T12:00:00Z', data: { state: 'closed', detail: 'closed automatically: done', auto_closed: true } }]);
  assert.equal(tl.state.auto, true);
  assert.equal(tl.items.at(-1).auto, true);
  assert.notEqual(closedText(true), closedText(false));
});
