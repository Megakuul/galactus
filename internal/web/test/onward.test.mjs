import { test } from 'node:test';
import assert from 'node:assert/strict';
import { onwardState, onwardSummary, ownAction, ownBody, ownGroups, OWN_STATE } from '../ui/static/js/lib/onward.js';

const base = { enabled: true, auto_start: true, ideas: [], rounds: [] };

test('every state says what happens next, and what stands in the way', () => {
  for (const state of ['looking', 'building', 'answers', 'later', 'finished', 'stuck', 'due']) {
    const st = onwardState({ ...base, state, reason: 'a reason', at: '2026-12-31T12:30:00Z' });
    assert.ok(st.text && !/undefined|null/.test(st.text), `${state}: ${st.text}`);
  }
  assert.match(onwardState({ enabled: false }).text, /off/i);
  // Switched on, but the server starts nothing: never silent about it.
  assert.equal(onwardState({ ...base, auto_start: false, state: 'due' }).needsAuto, true);
  assert.match(onwardState({ ...base, state: 'due', waits: { state: 'blocked', reason: 'no codex account is signed in' } }).text, /cannot start: no codex account/);
  assert.match(onwardState({ ...base, state: 'due', waits: { state: 'queued', reason: 'your own ideas go first' } }).text, /your own ideas go first/);
});

test('every idea is in one group, with what can be done about it', () => {
  const ideas = Object.keys(OWN_STATE).map((state) => ({ state }));
  assert.equal(ownGroups(ideas).flatMap((g) => g.ideas).length, ideas.length);
  assert.deepEqual(['planned', 'working', 'done', 'refused', 'undone', 'moved'].map(ownAction), ['refuse', 'refuse', 'undo', 'allow', 'allow', '']);
  assert.equal(onwardSummary({ ideas: [{ state: 'done' }, { state: 'planned' }], rounds: [{}] }), '1 delivered, 1 planned, 1 round');
  assert.equal(ownBody({ title: 'A', text: 'A\n\nB' }), 'B');
});
