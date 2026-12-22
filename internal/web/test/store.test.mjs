import { test } from 'node:test';
import assert from 'node:assert/strict';
import { signal, collection, computed, scope } from '../ui/static/js/core/store.js';

const tick = () => new Promise((r) => setTimeout(r, 0));

test('signal batches notifications', async () => {
  const s = signal(1);
  const seen = [];
  s.subscribe((v) => seen.push(v));
  s.set(2); s.set(3); s.set(3);
  assert.deepEqual(seen, []);
  await tick();
  assert.deepEqual(seen, [3]);
  s.update((v) => v + 1);
  await tick();
  assert.deepEqual(seen, [3, 4]);
});

test('collection upsert, patch, remove, sort', async () => {
  const c = collection((x) => x.id, (a, b) => a.n - b.n);
  c.replace([{ id: 'a', n: 2 }, { id: 'b', n: 1 }]);
  assert.deepEqual(c.value.map((x) => x.id), ['b', 'a']);
  c.upsert({ id: 'c', n: 0 });
  c.patch('a', { n: -1 });
  c.remove('b');
  assert.deepEqual(c.value.map((x) => x.id), ['a', 'c']);
  assert.equal(c.get('a').n, -1);
  assert.equal(c.has('b'), false);
  let calls = 0;
  await tick();
  c.subscribe(() => calls++);
  c.remove('nope');
  await tick();
  assert.equal(calls, 0);
});

test('computed and scope cleanup', async () => {
  const a = signal(1);
  const b = signal(2);
  const sum = computed([a, b], (x, y) => x + y);
  a.set(5);
  await tick();
  assert.equal(sum.value, 7);
  const sc = scope();
  const seen = [];
  sc.watch([a], (v) => seen.push(v));
  let cleaned = 0;
  sc.add(() => cleaned++);
  const child = sc.child();
  child.add(() => cleaned++);
  sc.dispose();
  a.set(9);
  await tick();
  assert.deepEqual(seen, [5]);
  assert.equal(cleaned, 2);
  assert.equal(sc.alive, false);
  sc.add(() => cleaned++);
  assert.equal(cleaned, 3, 'cleanup added after dispose runs at once');
});
