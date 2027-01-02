import test from 'node:test';
import assert from 'node:assert/strict';
import { allot } from '../ui/static/js/lib/frogs.js';

const faces = Array.from({ length: 34 }, (_, i) => `f${i}`);
const sess = (i, state = 'idle') => ({ id: `s${i}`, state, created_at: new Date(1e12 + i * 1e6).toISOString() });

test('open sessions are different frogs, and keep them when others come and go', () => {
  const open = Array.from({ length: 34 }, (_, i) => sess(i));
  const first = allot(faces, {}, open);
  assert.equal(new Set(Object.values(first)).size, 34);
  const later = [...open.slice(20), ...Array.from({ length: 20 }, (_, i) => sess(40 + i))];
  const second = allot(faces, first, later);
  for (const s of open.slice(20)) assert.equal(second[s.id], first[s.id]);
  assert.equal(new Set(Object.values(second)).size, 34);
  assert.equal(Object.keys(allot(faces, {}, Array.from({ length: 50 }, (_, i) => sess(i)))).length, 50);
});
