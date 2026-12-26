import { test } from 'node:test';
import assert from 'node:assert/strict';
import { compare, gapText, support } from '../ui/static/js/lib/features.js';

const c = {
  agents: ['claude', 'codex'],
  features: [
    { id: 'a', name: 'A', agents: { claude: { state: 'yes' }, codex: { state: 'yes' } } },
    { id: 'b', name: 'B', agents: { claude: { state: 'yes' }, codex: { state: 'no', reason: 'cli', why: 'It cannot.', instead: 'Do that.' } } },
  ],
};

test('a gap comes with its reason and the way around it', () => {
  assert.equal(gapText(support(c, 'codex', 'b')), 'It cannot. Do that.');
  assert.equal(gapText(support(c, 'claude', 'b')), '');
  // An older server says nothing, and a feature nobody knows is not missing.
  assert.equal(support(undefined, 'codex', 'b').state, 'yes');
  assert.equal(support(c, 'gemini', 'b').state, 'yes');
});

test('what differs is told apart from what all have', () => {
  const v = compare(c);
  assert.deepEqual(v.same, ['A']);
  assert.deepEqual(v.differ.map((f) => [f.id, f.gaps.map((g) => g.agent)]), [['b', ['codex']]]);
  assert.deepEqual(compare(undefined), { agents: [], differ: [], same: [] });
});
