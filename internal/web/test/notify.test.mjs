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

test('a notification goes when its matter is settled', async () => {
  data.notifications.set([]);
  const now = '2026-12-25T10:00:00Z';
  const later = '2026-12-25T11:00:00Z';
  const failed = { id: 's1', state: 'failed' };
  const old = { id: 'd1', project_id: 'p', cluster_id: 'c', state: 'failed', started_at: now };
  data.questions.upsert({ id: 'q1' });
  data.questions.upsert({ id: 'q2' });
  data.sessions.upsert(failed);
  data.accounts.upsert({ id: 'a1', needs_login: true });
  data.guardReports.upsert({ id: 'g1' });
  data.deployments.upsert(old);
  const all = ['q:q1', 'q:q2', `fail:s1:${now}`, `login:a1:1`, 'guard:g1', 'dep:d1:failed', 'other'];
  for (const id of all) data.notify({ id, kind: 'x', title: id, tone: 'danger' });
  await settled();
  assert.deepEqual(ids().toReversed(), all);

  // Not known here, and not loaded either: that says nothing.
  assert.equal(data.matter('question', 'nowhere'), 'unknown');
  data.questions.remove('q1');
  data.stateOf('questions').set({ status: 'ready', error: null });
  await settled();
  assert.deepEqual(ids().toReversed(), all.slice(1));
  assert.equal(data.matter('question', 'q1'), 'gone');

  // Any other change of the session leaves it.
  data.sessions.upsert({ ...failed, title: 'renamed' });
  data.deployments.upsert({ ...old, id: 'd0', state: 'live', started_at: '2026-12-25T09:00:00Z' });
  await settled();
  assert.ok(ids().includes(`fail:s1:${now}`) && ids().includes('dep:d1:failed'));

  data.sessions.upsert({ ...failed, state: 'running' });
  data.accounts.upsert({ id: 'a1', needs_login: false });
  data.guardReports.upsert({ id: 'g1', closed_at: later });
  data.deployments.upsert({ ...old, id: 'd2', state: 'live', started_at: later });
  await settled();
  assert.deepEqual(ids().toReversed(), ['q:q2', 'other']);

  globalThis.fetch = async () => new Response('{}', { status: 200, headers: { 'Content-Type': 'application/json' } });
  // Answered in this browser: at once, before the server has it.
  const answered = data.answerQuestion({ id: 'q2' }, 'yes').catch(() => {});
  assert.equal(data.matter('question', 'q2'), 'over');
  await settled();
  assert.deepEqual(ids(), ['other']);
  await answered;
});

test('a server that is gone is told once, and goes when it is back', async () => {
  data.notifications.set([]);
  const told = [];
  data.onNotify((n) => told.push(n.id));
  const view = (m, waiting) => [{ id: 'c1', name: 'main', machines: [{ id: 'm1', name: 'node-3', ...m }], services: [{ id: 'v', name: 'db', project_id: 'p', machine_id: 'm1', waiting }] }];
  const gone = view({ gone: true }, true);
  data.clusters.replace(view({ reachable: true }, false));
  data.stateOf('clusters').set({ status: 'ready', error: null });

  data.takeClusters(view({ gone: true }, false));
  assert.deepEqual(told, [], 'its services move by themselves');
  data.takeClusters(gone);
  data.takeClusters(gone);
  assert.deepEqual(told, ['server:m1']);
  await settled();
  assert.ok(data.needs.value.some((n) => n.key === 'm:m1'));

  // Galactus restarted: the silence counts anew.
  data.takeClusters(view({}, false));
  await settled();
  assert.deepEqual(ids(), ['server:m1']);
  data.takeClusters(gone);
  assert.deepEqual(told, ['server:m1']);

  data.takeClusters(view({ reachable: true }, false));
  await settled();
  assert.deepEqual(ids(), []);
  assert.equal(data.matter('server', 'm1'), 'over');
  assert.equal(data.matter('server', 'removed'), 'gone');
});

test('a session that stopped is told only when it cannot go on without the user', async () => {
  data.notifications.set([]);
  const told = [];
  data.onNotify((n) => told.push(n.id));
  const s = { id: 'st1', title: 'Add login', project_id: '', state: 'failed', updated_at: '2026-12-26T10:00:00Z' };
  const follow = (needs_user) => data.followUps.set({ settings: {}, sessions: [{ session_id: 'st1', state: needs_user ? 'off' : 'scheduled', reason: 'its account is disabled', needs_user }] });
  follow(false);
  data.sessions.upsert(s);
  await settled();
  assert.ok(!data.needs.value.some((n) => n.key === 's:st1'));
  assert.deepEqual(told, []);
  follow(true);
  await settled();
  assert.ok(data.needs.value.some((n) => n.key === 's:st1'));
  follow(true);
  await settled();
  assert.deepEqual(told, [`fail:st1:${s.updated_at}`]);
  assert.match(data.notifications.value[0].body, /its account is disabled/);
  data.sessions.upsert({ ...s, state: 'running' });
  await settled();
  assert.deepEqual(ids(), []);
});

test('trouble in the background is told once, again when it gets worse, and goes when it is over', async () => {
  data.notifications.set([]);
  const told = [];
  data.onNotify((n) => told.push(`${n.id} ${n.title}`));
  const failing = { id: 'service/v1', kind: 'service', title: 'Shop: web keeps failing', text: 'Its log says why.', url: '/deploy?cluster=c1', since: '2026-12-26T10:00:00Z' };
  const low = { id: 'disk/main', kind: 'disk', title: 'The server\'s disk is nearly full', text: '5 GB', url: '/nodes/@server#disks', since: '2026-12-26T10:00:00Z' };
  data.trouble.replace([]);
  data.stateOf('trouble').set({ status: 'ready', error: null });
  data.takeTrouble([failing, low]);
  data.takeTrouble([failing, low]);
  assert.deepEqual(told, ['trouble:service/v1 Shop: web keeps failing', 'trouble:disk/main The server\'s disk is nearly full']);
  await settled();
  assert.deepEqual(ids().sort(), ['trouble:disk/main', 'trouble:service/v1']);
  assert.equal(data.matter('trouble', 'service/v1'), 'open');

  data.takeTrouble([{ ...low, severe: true, title: 'The server\'s disk is full' }]);
  await settled();
  assert.equal(told.at(-1), 'trouble:disk/main The server\'s disk is full');
  assert.deepEqual([...new Set(ids())], ['trouble:disk/main'], 'the service works again');
  data.takeTrouble([]);
  await settled();
  assert.deepEqual(ids(), []);
  const n = told.length;
  data.takeTrouble([{ ...low, quiet: true }]);
  assert.equal(told.length, n, 'back within a day');
  await settled();
  assert.ok(data.needs.value.some((x) => x.key === 't:disk/main'), 'but Home shows it');
});
