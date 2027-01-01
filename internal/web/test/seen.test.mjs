import { test, mock } from 'node:test';
import assert from 'node:assert/strict';

// A browser from before the server kept what was seen.
const T0 = Date.parse('2026-12-26T12:00:00Z');
const iso = (min) => new Date(T0 + min * 60_000).toISOString();
const store = (m) => ({ getItem: (k) => m.get(k) ?? null, setItem: (k, v) => m.set(k, String(v)), removeItem: (k) => m.delete(k) });
const local = new Map([['galactus.seen', JSON.stringify({ s1: iso(-60) })], ['galactus.lastVisit', String(T0 - 30 * 60_000)]]);
const tab = new Map();
const events = new Map();
const listen = (t, fn) => events.set(t, [...(events.get(t) || []), fn]);
const fire = (t, e = {}) => { for (const fn of events.get(t) || []) fn(e); };
const doc = { hidden: false, visibilityState: 'visible', addEventListener: listen };
for (const [k, value] of Object.entries({ localStorage: store(local), sessionStorage: store(tab), document: doc, window: { addEventListener: listen, dispatchEvent() {} } })) {
  Object.defineProperty(globalThis, k, { configurable: true, value });
}
// The server: the latest time of each mark, per person.
let person = 'ada';
let down = false;
const server = { ada: { visit: iso(-10), s2: iso(-20) }, bob: { s9: iso(-1) } };
const sent = [];
globalThis.fetch = async (url, init) => {
  if (down) throw new TypeError('offline');
  const mine = server[person];
  if (init.method === 'PUT') {
    const { marks } = JSON.parse(init.body);
    sent.push({ marks, keepalive: !!init.keepalive });
    for (const [k, v] of Object.entries(marks)) if (!mine[k] || v > mine[k]) mine[k] = v;
  }
  return new Response(JSON.stringify(init.method === 'PUT' ? {} : { marks: mine }), { headers: { 'Content-Type': 'application/json' } });
};
mock.timers.enable({ apis: ['Date', 'setTimeout', 'setInterval'], now: T0 });
const seen = await import('../ui/static/js/core/seen.js');
const data = await import('../ui/static/js/core/data.js');
const api = await import('../ui/static/js/core/api.js');
const settle = async () => { for (let i = 0; i < 8; i++) { await new Promise((r) => { setImmediate(r); }); } };
const pass = async (min) => { mock.timers.tick(min * 60_000); await settle(); };
const move = (x) => fire('pointermove', { type: 'pointermove', screenX: x, screenY: 0 });

test('what the browser knew goes to the server, and the rest comes from there', async () => {
  assert.equal(seen.enter('ada'), false);
  assert.equal(seen.since.value, T0 - 30 * 60_000);
  await settle();
  assert.equal(server.ada.s1, iso(-60));
  assert.ok(seen.has('s2', iso(-20)));
  assert.ok(!seen.has('s2', iso(-19)));
  // The last visit was on another device.
  assert.equal(seen.since.value, T0 - 10 * 60_000);
  assert.equal(local.has('galactus.lastVisit'), false);
  await pass(0.1);
  assert.equal(sent.length, 1, 'once');
});

test('a page nobody has touched yet is no visit', async () => {
  await pass(5);
  await pass(0.1);
  assert.equal(server.ada.visit, iso(-10));
});

test('nobody in front: nothing counts as seen until somebody is back', async () => {
  const s = { id: 's3', updated_at: iso(1) };
  await pass(10);
  seen.markSession(s);
  assert.ok(!seen.has('s3'));
  move(1); // the first place is only learnt
  move(1); // and the page moving under the pointer is nobody
  assert.ok(!seen.present());
  let back = 0;
  const stop = seen.onBack(() => { back++; seen.markSession(s); });
  move(2);
  stop();
  assert.equal(back, 1);
  assert.ok(seen.has('s3', s.updated_at));
  await pass(0.1);
  assert.equal(server.ada.s3, s.updated_at);
});

test('marks made offline arrive with the next chance', async () => {
  down = true;
  seen.mark('d:1');
  await pass(0.1);
  await pass(0.1);
  assert.equal(server.ada['d:1'], undefined);
  assert.ok(JSON.parse(local.get('galactus.seen.unsent'))['d:1']);
  down = false;
  seen.mark('d:2');
  await pass(0.1);
  assert.ok(server.ada['d:1'] && server.ada['d:2']);
  assert.deepEqual(JSON.parse(local.get('galactus.seen.unsent')), {});
});

test('after hours away the digest starts at the last visit on any device', async () => {
  doc.hidden = true;
  fire('visibilitychange');
  await settle();
  assert.equal(sent.at(-1).keepalive, true);
  await pass(120);
  const phone = new Date(Date.now() - 30 * 60_000).toISOString();
  server.ada.visit = phone;
  doc.hidden = false;
  fire('visibilitychange');
  await settle();
  assert.equal(seen.since.value, Date.parse(phone));
  assert.equal(Number(tab.get('galactus.since')), Date.parse(phone));
});

test('a screen that is only left alone tells when it was left', async () => {
  move(3);
  const left = Date.now();
  await pass(5);
  await pass(0.1); // and sent a moment later
  assert.equal(server.ada.visit, new Date(left).toISOString());
});

test('a tab the browser put away starts at the last visit, a reload does not', async () => {
  move(4);
  await pass(5);
  const start = seen.since.value;
  const again = async () => { seen.leave(); seen.enter('ada'); await settle(); };
  await pass(10);
  await again();
  assert.equal(seen.since.value, start, 'reloaded');
  await pass(300);
  const phone = new Date(Date.now() - 3600_000).toISOString();
  server.ada.visit = phone;
  await again();
  assert.equal(seen.since.value, Date.parse(phone));
});

test('the project they had to do with last is first, whatever agents do elsewhere', async () => {
  const at = (min) => new Date(Date.now() + min * 60_000).toISOString();
  const names = async () => { await settle(); return data.recentProjects().map((p) => p.id).join(' '); };
  data.projects.replace([['alt', -900], ['busy', -800], ['chat', -700], ['gone', -1], ['new', -30]].map(([id, min]) => ({ id, name: id, created_at: at(min), archived: id === 'gone' })));
  const busy = { id: 'sb', project_id: 'busy', updated_at: at(-400) };
  data.sessions.replace([busy, { id: 'sa', project_id: 'alt', updated_at: at(-300) }]);
  data.ideas.replace([{ id: 'i1', project_id: 'chat', created_at: at(-20), source: 'discord', user_id: '' }, { id: 'i2', project_id: 'alt', created_at: at(-5), source: 'galactus', user_id: '' }, { id: 'i3', project_id: 'alt', created_at: at(-5), source: 'web', user_id: 'bob' }]);
  assert.equal(await names(), 'chat new busy alt');
  // From before projects had marks: the session they looked at tells.
  seen.mark('sa', at(-10));
  assert.equal(await names(), 'alt chat new busy');
  data.sessions.upsert({ ...busy, updated_at: at(0) });
  assert.equal(await names(), 'alt chat new busy', 'an agent worked');
  move(5);
  // An old session, opened now. What its agent does in front of them is not theirs.
  seen.markOpened('busy');
  assert.equal(await names(), 'busy alt chat new');
  await pass(1);
  seen.markProject('alt');
  await pass(1);
  const now = at(0);
  seen.markSession({ ...busy, updated_at: now });
  assert.ok(seen.has('sb', now));
  assert.equal(await names(), 'alt busy chat new');
  await pass(1);
  await data.answerQuestion({ id: 'q1', project_id: 'new' }, 'yes');
  assert.equal(await names(), 'new alt busy chat');
  await pass(1);
  await api.sessions.send('sa', 'Try again.');
  assert.equal(await names(), 'alt new busy chat');
  await pass(1);
  await api.ideas.editing('i1', true);
  await api.disk.move({ project_id: 'busy', session_id: '', to: 'd' });
  assert.equal(await names(), 'alt new busy chat', 'nothing they did in a project');
  move(6);
  await api.ideas.move('i9', 'chat');
  assert.equal(await names(), 'chat alt new busy');
  await pass(1);
  await api.deploy.rollback('busy', 'c');
  assert.equal(await names(), 'busy chat alt new');
  await pass(0.1);
  assert.ok(server.ada['p:busy'] && server.ada['p:new'], 'for the other devices');
  for (const c of [data.projects, data.sessions, data.ideas]) c.replace([]);
});

test('a notification read elsewhere, and is not announced', async () => {
  const told = [];
  data.onNotify((n) => told.push(n.id));
  const note = (id, more) => data.notify({ id, kind: 'x', title: id, tone: 'danger', ...more });
  const read = (id) => data.notifications.value.find((n) => n.id === id).read;
  note('guard:1');
  note(`fail:s7:${iso(0)}`, { about: ['s7', iso(0)] });
  note('login:a:111');
  seen.marks.set({ ...seen.marks.value, 'n:guard:1': new Date().toISOString(), s7: iso(5), 'n:login:a': new Date().toISOString() });
  await settle();
  assert.ok(read('guard:1') && read(`fail:s7:${iso(0)}`) && read('login:a:111'));
  assert.equal(told.length, 3);
  note(`limit:s7:${iso(1)}`, { about: ['s7', iso(1)] });
  assert.equal(told.length, 3);
  // The same again is news.
  await pass(1);
  note('login:a:222');
  note(`fail:s7:${iso(9)}`, { about: ['s7', iso(9)] });
  assert.equal(told.length, 5);
  data.markAllRead();
  await pass(0.1);
  assert.ok(server.ada['n:login:a'] && server.ada[`n:fail:s7:${iso(9)}`]);
});

test('another person at the same browser starts with their own', async () => {
  seen.leave();
  person = 'bob';
  assert.equal(seen.enter('bob'), true);
  await settle();
  assert.deepEqual(seen.marks.value, { s9: iso(-1) });
  await pass(0.1);
  assert.deepEqual(server.bob, { s9: iso(-1) });
});

test('a tab that loads in the background is no visit until somebody opens it', async () => {
  seen.leave();
  person = 'ada';
  const noon = new Date(Date.now() - 6 * 3600_000).toISOString();
  server.ada.visit = noon;
  tab.clear();
  events.clear();
  doc.hidden = true;
  const page = await import('../ui/static/js/core/seen.js?background');
  page.marks.set({ visit: iso(-600) }); // its copy is as old as its last use
  page.enter('ada');
  await settle();
  assert.equal(page.since.value, Date.parse(noon));
  await pass(60);
  fire('pagehide');
  await settle();
  assert.equal(server.ada.visit, noon, 'closed unseen');
  doc.hidden = false;
  fire('visibilitychange');
  await settle();
  assert.equal(page.since.value, Date.parse(noon));
  assert.equal(server.ada.visit, noon);
  await pass(5);
  await pass(0.1);
  assert.ok(server.ada.visit > noon);
  page.leave();
});
