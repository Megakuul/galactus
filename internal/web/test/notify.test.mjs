import { test } from 'node:test';
import assert from 'node:assert/strict';

// What an older version left in the browser: a success and a failure.
const stored = new Map([['galactus.notifications', JSON.stringify([
  { id: 'old-ok', kind: 'session', title: 'Turn finished', tone: 'ok', read: false },
  { id: 'old-bad', kind: 'session', title: 'Session failed', tone: 'danger', read: false },
])]]);
Object.defineProperty(globalThis, 'localStorage', { configurable: true, value: {
  getItem: (k) => stored.get(k) ?? null, setItem: (k, v) => stored.set(k, v), removeItem: (k) => stored.delete(k),
} });
const data = await import('../ui/static/js/core/data.js');
const prefs = await import('../ui/static/js/core/prefs.js');

const ids = () => data.notifications.value.map((n) => n.id);
const settled = () => new Promise((done) => { setTimeout(done, 0); });

test('what worked is no notification, unless it is switched on', async () => {
  assert.deepEqual(ids(), ['old-bad']);
  const told = [];
  data.onNotify((n) => told.push(n.id));

  data.notify({ id: 'turn', kind: 'session', title: 'Turn finished', tone: 'ok' });
  for (const tone of ['danger', 'warning', 'attention', 'info']) data.notify({ id: tone, kind: 'session', title: tone, tone });
  assert.deepEqual(told, ['danger', 'warning', 'attention', 'info']);
  assert.deepEqual(ids(), ['info', 'attention', 'warning', 'danger', 'old-bad']);

  prefs.toastSuccess.set(true);
  await settled();
  data.notify({ id: 'turn', kind: 'session', title: 'Turn finished', tone: 'ok' });
  assert.equal(told.at(-1), 'turn');
  assert.equal(ids()[0], 'turn');

  prefs.toastSuccess.set(false);
  await settled();
  assert.ok(!ids().includes('turn'));
});
