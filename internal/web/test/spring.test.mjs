import { test } from 'node:test';
import assert from 'node:assert/strict';
import { spring, advance } from '../ui/static/js/lib/spring.js';

const run = (s, dt, max = 5) => {
  let t = 0;
  let peak = -Infinity;
  while (t < max) {
    const more = advance(s, dt);
    t += dt;
    peak = Math.max(peak, s.value);
    if (!more) break;
  }
  return { t, peak };
};

test('spring: overshoots a little, then rests on its target', () => {
  const s = spring(0, 1);
  const { t, peak } = run(s, 1 / 60);
  assert.ok(peak > 1.05 && peak < 1.2, `peak ${peak}`);
  assert.ok(t < 1, `took ${t}s`);
  assert.deepEqual(s, { value: 1, target: 1, velocity: 0 });
});

test('spring: the frame rate does not change the movement', () => {
  const at = (fps) => { const s = spring(0, 100); for (let i = 0; i < fps / 10; i++) advance(s, 1 / fps); return s.value; };
  assert.ok(Math.abs(at(30) - at(120)) < 0.5);
  const slow = spring(0, 100);
  run(slow, 1 / 20);
  assert.equal(slow.value, 100);
});

test('spring: a new target keeps the speed', () => {
  const s = spring(0, 100);
  for (let i = 0; i < 5; i++) advance(s, 1 / 60);
  const { value, velocity } = s;
  s.target = 0;
  advance(s, 1 / 240);
  assert.ok(velocity > 0 && s.value > value);
  run(s, 1 / 60);
  assert.equal(s.value, 0);
});
