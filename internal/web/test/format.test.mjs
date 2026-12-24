import { test } from 'node:test';
import assert from 'node:assert/strict';
import { fmtBytes, fmtBytesOf, fmtRelative, isZeroTime, fmtPercent, debounce, fmtDuration, usageLimits } from '../ui/static/js/lib/format.js';

test('bytes', () => {
  assert.equal(fmtBytes(0), '0 B');
  assert.equal(fmtBytes(1536), '1.5 KiB');
  assert.equal(fmtBytes(32 * 1024 ** 3), '32 GiB');
  assert.equal(fmtBytes(250 * 1024 ** 2), '250 MiB');
  assert.equal(fmtBytes(undefined), '–');
});

test('zero time from Go', () => {
  assert.equal(isZeroTime('0001-01-01T00:00:00Z'), true);
  assert.equal(isZeroTime(''), true);
  assert.equal(isZeroTime('2026-12-21T10:00:00Z'), false);
  assert.equal(fmtRelative('0001-01-01T00:00:00Z'), 'never');
});

test('relative time', () => {
  const now = Date.parse('2026-12-21T12:00:00Z');
  assert.equal(fmtRelative('2026-12-21T11:59:50Z', now), 'just now');
  assert.equal(fmtRelative('2026-12-21T11:55:00Z', now), '5 min ago');
  assert.equal(fmtRelative('2026-12-21T15:00:00Z', now), 'in 3 h');
  assert.equal(fmtRelative('2026-12-19T12:00:00Z', now), '2 d ago');
});

test('percent and duration', () => {
  assert.equal(fmtPercent(-1), 'unknown');
  assert.equal(fmtPercent(42.4), '42%');
  assert.equal(fmtDuration(0.25), '250 ms');
  assert.equal(fmtDuration(75), '1 min 15 s');
});

test('debounce flush and cancel', async () => {
  const calls = [];
  const d = debounce((x) => calls.push(x), 20);
  d(1); d(2);
  assert.equal(d.pending(), true);
  d.flush();
  assert.deepEqual(calls, [2]);
  d(3);
  d.cancel();
  await new Promise((r) => setTimeout(r, 40));
  assert.deepEqual(calls, [2]);
  d(4);
  await new Promise((r) => setTimeout(r, 40));
  assert.deepEqual(calls, [2, 4]);
});

test('only the limits a plan has are shown', () => {
  assert.deepEqual(usageLimits({ window_percent: 37, weekly_percent: 42 }), { window: true, week: true });
  assert.deepEqual(usageLimits({ window_percent: 37, weekly_percent: -1, no_weekly: true }), { window: true, week: false });
  assert.deepEqual(usageLimits({ window_percent: -1, weekly_percent: 61, no_window: true }), { window: false, week: true });
  // Not reported (yet) next to a known one; nothing known at all.
  assert.deepEqual(usageLimits({ window_percent: 37, weekly_percent: -1 }), { window: true, week: false });
  assert.deepEqual(usageLimits({ window_percent: -1, weekly_percent: -1 }), { window: true, week: true });
  assert.deepEqual(usageLimits(undefined), { window: true, week: true });
});

test('fmtBytesOf names one unit, that of the total', () => {
  const M = 1024 ** 2;
  const G = 1024 ** 3;
  assert.equal(fmtBytesOf(980 * M, 3.7 * G), '1 / 3.7 GiB');
  assert.equal(fmtBytesOf(700 * M, 3.7 * G, { sep: ' of ' }), '0.7 of 3.7 GiB');
  assert.equal(fmtBytesOf(200 * M, 512 * M), '200 / 512 MiB');
  assert.equal(fmtBytesOf(55.3 * G, 125.6 * G, { digits: 0 }), '55.3 / 126 GiB');
  assert.equal(fmtBytesOf(0, 8 * G), '0 / 8 GiB');
  assert.equal(fmtBytesOf(10 * M, 8 * G), '<0.1 / 8 GiB');
  assert.equal(fmtBytesOf(undefined, 8 * G), '– / 8 GiB');
});
