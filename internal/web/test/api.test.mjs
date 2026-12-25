import { test } from 'node:test';
import assert from 'node:assert/strict';
import * as api from '../ui/static/js/core/api.js';

const json = (status, body) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });
const restarting = () => json(503, { error: 'Galactus is restarting', restarting: true });

/** Answers the requests with the given functions, one after the other. */
function server(...answers) {
  const asked = [];
  globalThis.fetch = async (url, init) => {
    asked.push({ url, method: init.method, key: init.headers && init.headers['Idempotency-Key'] });
    const next = answers.shift();
    if (!next) throw new Error('one request too many');
    return next();
  };
  return asked;
}
const gone = () => { throw new TypeError('Failed to fetch'); };

test('reading waits for Galactus', async () => {
  const asked = server(gone, () => json(502, {}), restarting, () => json(200, [{ id: 'p1' }]));
  assert.deepEqual(await api.projects.list(), [{ id: 'p1' }]);
  assert.equal(asked.length, 4);
});

test('creating is sent again under the same key', async () => {
  const asked = server(gone, () => json(200, { id: 'i1' }));
  assert.equal((await api.ideas.add('p1', 'an idea')).id, 'i1');
  assert.equal(asked.length, 2);
  assert.ok(asked[0].key && asked[0].key === asked[1].key);
});

test('an action without a key is only repeated when Galactus says it did nothing', async () => {
  const asked = server(restarting, gone);
  await assert.rejects(api.auth.loginFinish({}), (err) => err.status === 0);
  assert.equal(asked.length, 2);
  assert.ok(!asked[0].key);
});

test('what Galactus does once per key is sent again when the answer got lost', async () => {
  for (const act of [() => api.sessions.interrupt('s1'), () => api.sessions.close('s1'), () => api.sessions.ship('s1', 't', ''), () => api.sessions.handoff('s1', { model: 'x' }), () => api.jobs.cancel('j1'),
    () => api.accounts.check('a1'), () => api.machines.look({}), () => api.backups.test('state'), () => api.backups.run('state'), () => api.backups.tryRestore('pw'),
    () => api.clusters.setUpUpdates('m1'), () => api.projects.remove('p1', 'app'), () => api.invites.create('Ann', 'member'), () => api.disk.clean(), () => api.auth.logout()]) {
    const asked = server(gone, () => json(200, {}));
    await act();
    assert.equal(asked.length, 2);
    assert.ok(asked[0].key && asked[0].key === asked[1].key);
  }
});

test('deleting something that is gone by now has worked', async () => {
  server(gone, () => json(404, { error: 'not found' }));
  await api.sessions.unqueue('s1', 'm1');
  server(() => json(404, { error: 'not found' }));
  await assert.rejects(api.sessions.unqueue('s1', 'm1'), (err) => err.status === 404);
});

test('a request that worked for longer than the wait and was cut off is sent again', async () => {
  const real = Date.now;
  let now = 0;
  Date.now = () => now;
  try {
    const slow = () => { now += 100_000; throw new TypeError('Failed to fetch'); };
    const asked = server(slow, () => json(200, { ok: true }));
    await api.backups.tryRestore('pw');
    assert.equal(asked.length, 2);
    server(slow, slow, slow, slow, slow);
    await assert.rejects(api.backups.tryRestore('pw'), (err) => err.status === 0);
  } finally {
    Date.now = real;
  }
});
