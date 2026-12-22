import test from 'node:test';
import assert from 'node:assert/strict';
import { windowUsedUpAt, WINDOW_MS } from '../ui/static/js/lib/usage.js';

const now = Date.parse('2026-12-22T12:00:00Z');
const at = (min) => new Date(now + min * 60_000).toISOString();
// The window began two hours ago and has three to go.
const usage = (pct, more = {}) => ({ window_percent: pct, window_resets: at(180), updated_at: at(0), ...more });

test('a fast pace uses the window up before it resets', () => {
  assert.equal(windowUsedUpAt(usage(80), now).toISOString(), new Date(at(30)).toISOString());
});

test('no forecast when the window resets first or the pace is unknown', () => {
  assert.equal(windowUsedUpAt(usage(40), now), null);
  assert.equal(windowUsedUpAt(usage(-1), now), null);
  assert.equal(windowUsedUpAt(usage(100), now), null);
  assert.equal(windowUsedUpAt(usage(3), now), null);
  assert.equal(windowUsedUpAt(usage(80, { window_resets: '0001-01-01T00:00:00Z' }), now), null);
  assert.equal(windowUsedUpAt(usage(80, { window_resets: at(-1) }), now), null);
  assert.equal(windowUsedUpAt(usage(50, { window_resets: new Date(now + WINDOW_MS - 60_000).toISOString() }), now), null);
  assert.equal(windowUsedUpAt(null, now), null);
});

test('old numbers do not forecast a moment that has passed', () => {
  assert.equal(windowUsedUpAt(usage(90, { updated_at: at(-60) }), now), null);
});
