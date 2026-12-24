import { test } from 'node:test';
import assert from 'node:assert/strict';
import { deck, clearOf } from '../ui/static/js/lib/deck.js';

test('deck: closed, the newest covers the others and two look out', () => {
  const d = deck([34, 60, 34, 34, 34], false);
  assert.deepEqual(d[0], { y: 0, scale: 1, fade: 1, covered: false });
  assert.deepEqual(d.map((p) => p.covered), [false, true, true, true, true]);
  assert.deepEqual(d.map((p) => p.fade), [1, 1, 1, 0, 0]);
  assert.ok(d[1].y > 0 && d[2].y > d[1].y && d[3].y === d[2].y);
  assert.ok(d[1].scale < 1 && d[2].scale < d[1].scale);
});

test('deck: open, they lie one after the other at full size', () => {
  const d = deck([34, 60, 34, 34], true);
  assert.deepEqual(d.map((p) => p.y), [0, 42, 110, 152]);
  assert.ok(d.every((p) => p.scale === 1 && p.fade === 1 && !p.covered));
  assert.deepEqual(deck([], true), []);
});

const view = { width: 1280, height: 800 };
const box = (left, top, right, bottom) => ({ left, top, right, bottom });

test('clearOf: the corner when nothing is there', () => {
  assert.deepEqual(clearOf(view, [], []), { right: 24, bottom: 24 });
});

test('clearOf: above a bar in the corner, not above one elsewhere', () => {
  assert.equal(clearOf(view, [], [box(1206, 726, 1256, 776)]).bottom, 82);
  assert.equal(clearOf(view, [], [box(80, 700, 800, 800)]).bottom, 24, 'left of the stack');
  assert.equal(clearOf(view, [], [box(400, 450, 1000, 520)]).bottom, 24, 'the foot of a dialog in the middle');
});

test('clearOf: beside a window, if there is room', () => {
  const chat = box(784, 64, 1264, 784);
  assert.equal(clearOf(view, [chat], []).right, 504);
  assert.equal(clearOf(view, [chat], [box(1206, 726, 1256, 776)]).bottom, 24);
  assert.equal(clearOf({ width: 800, height: 800 }, [box(304, 64, 784, 784)], []).right, 24);
});
