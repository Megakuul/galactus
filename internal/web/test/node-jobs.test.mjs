import test from 'node:test';
import assert from 'node:assert/strict';
import { jobsView } from '../ui/static/js/lib/node-jobs.js';

const job = (id, state, minute) => ({ id, state, created_at: new Date(Date.UTC(2026, 0, 1, 0, minute)).toISOString() });
const ended = (n) => Array.from({ length: n }, (_, i) => job(`e${i}`, 'done', 10 + i));

test('a long-running job is counted and listed first behind many newer ended ones', () => {
  const v = jobsView([job('server', 'running', 0), ...ended(70)], 1);
  assert.equal(v.label, '1 active');
  assert.equal(v.rows[0].id, 'server');
  assert.equal(v.rows[1].id, 'e69');
  assert.equal(v.rows.length, 30);
});

test('no active job loses its row to the limit', () => {
  const many = Array.from({ length: 35 }, (_, i) => job(`a${i}`, 'queued', i));
  assert.equal(jobsView([...many, ...ended(5)]).rows.length, 35);
});

test('the number of ended jobs is not cut', () => {
  assert.equal(jobsView(ended(70)).label, '70 ended');
});

test('jobs the user cannot see still count, as on the card of the node', () => {
  const v = jobsView([], 2);
  assert.deepEqual([v.label, v.hidden, v.rows.length], ['2 active', 2, 0]);
  assert.equal(jobsView([]).label, 'none');
});
