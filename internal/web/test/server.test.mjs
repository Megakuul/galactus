import { test } from 'node:test';
import assert from 'node:assert/strict';
import { diskPercent, diskTotal, loadTexts, serverState, sessionsText, since } from '../ui/static/js/lib/server.js';

const disk = (use, total, free) => ({ use, total_bytes: total, free_bytes: free });

test('only disks in use count', () => {
  const disks = [disk('system', 100, 20), disk('storage', 300, 280), disk('unused', 1000, 0)];
  assert.deepEqual(diskTotal(disks), { count: 2, total: 400, free: 300, percent: 25 });
  assert.equal(diskPercent(disks[0]), 80);
  assert.equal(diskPercent(disks[2]), -1);
  assert.equal(diskTotal([]).percent, -1);
});

test('one full disk is enough to say so', () => {
  const st = { memory_bytes: 100, memory_used_bytes: 50, disks: [disk('system', 100, 5), disk('storage', 1000, 900)] };
  assert.equal(serverState(st).text, 'Short of disk space');
  st.disks[0].free_bytes = 50;
  assert.equal(serverState(st).tone, 'ok');
  st.memory_used_bytes = 95;
  assert.equal(serverState(st).text, 'Short of memory');
  assert.equal(serverState({ disks: [disk('unused', 100, 0)] }).tone, 'ok');
});

test('sessions and times as text', () => {
  assert.equal(sessionsText({ sessions_open: 0 }), 'no sessions');
  assert.equal(sessionsText({ sessions_open: 1, sessions_working: 0 }), '1 session');
  assert.equal(sessionsText({ sessions_open: 4, sessions_working: 2 }), '4 sessions, 2 working');
  const now = Date.parse('2026-12-23T12:00:00Z');
  assert.equal(since('2026-12-23T11:59:00Z', now), '1 minute');
  assert.equal(since('2026-12-22T11:00:00Z', now), '25 hours');
  assert.equal(since('2026-12-20T11:00:00Z', now), '3 days');
  assert.equal(since('0001-01-01T00:00:00Z', now), '');
});

test('what the server carries', () => {
  const l = { carries: 1, working: 1, waiting: 2, session_bytes: 400 << 20, measured: false, days: 7, most: 1, heavy: 0, stopped: 0, jobs: 1, programs: [] };
  assert.equal(sessionsText({ sessions_open: 4, sessions_working: 3, session_load: l }), '4 sessions, 1 working, 2 waiting for room');
  let t = loadTexts(l);
  assert.equal(t.carries, '1 session can work at once right now');
  assert.match(t.need, /assumed/);
  assert.equal(t.heavy, 'In the last 7 days no heavy work ran here, and 1 job on machines.');
  t = loadTexts({ ...l, measured: true, heavy: 1, stopped: 2, programs: [{ name: 'go test', count: 1 }] });
  assert.match(t.heavy, /here once instead.*2 commands were stopped/);
  assert.deepEqual(t.programs, ['go test ×1']);
});
