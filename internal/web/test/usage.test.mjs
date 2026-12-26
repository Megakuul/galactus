import test from 'node:test';
import assert from 'node:assert/strict';
import { blockedUntil, canWork, freeLine, loginPath, moveTerms, needsLogin, windowPlan, windowUsedUpAt, WINDOW_MS } from '../ui/static/js/lib/usage.js';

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

test('what the owner keeps free blocks an account before its limit does', () => {
  const acct = (headroom, u) => ({ headroom, usage: { weekly_percent: 10, weekly_resets: at(5000), ...u } });
  assert.equal(blockedUntil(acct(0, usage(85)), now), null);
  assert.equal(blockedUntil(acct(10, usage(85)), now), null);
  assert.deepEqual(blockedUntil(acct(20, usage(85)), now), { until: at(180), headroom: true });
  assert.deepEqual(blockedUntil(acct(20, usage(100)), now), { until: at(180), headroom: false });
  assert.deepEqual(blockedUntil(acct(20, usage(85, { weekly_percent: 80 })), now), { until: at(5000), headroom: true });
  assert.equal(blockedUntil(acct(20, usage(85, { window_resets: at(-1) })), now), null);
  assert.equal(blockedUntil(acct(20, usage(-1)), now), null);
});

test('an account that needs a login gets no work', () => {
  assert.equal(canWork({ usage: {} }, now), true);
  assert.equal(canWork({ needs_login: true, usage: {} }, now), false);
  assert.equal(canWork({ usage: { limited_until: at(10) } }, now), false);
  assert.equal(canWork({ usage: { limited_until: at(-10) } }, now), true);
  assert.equal(needsLogin({ needs_login: true }), true);
  // Nobody waits for one that was taken out of the pool.
  assert.equal(needsLogin({ needs_login: true, disabled: true }), false);
  assert.equal(needsLogin(undefined), false);
  assert.equal(loginPath('a/b'), '/accounts/a%2Fb/login');
});

test('the card says how the windows are planned and what it costs', () => {
  const zero = '0001-01-01T00:00:00Z';
  const acc = (provider, u = {}, more = {}) => ({ provider, keep_window: true, usage: { window_percent: 1, window_resets: zero, ...u }, ...more });
  assert.equal(windowPlan(acc('claude', { no_window: true }), now).offer, false);
  assert.match(windowPlan(acc('claude', { no_window: true }), now).text, /no 5-hour limit/);
  assert.equal(windowPlan(acc('antigravity'), now).offer, false);
  const gap = { state: 'no', reason: 'terms', why: 'Google does not support it.', instead: 'Claude has it.' };
  assert.match(windowPlan(acc('antigravity'), now, gap).text, /windows here\. Google does not support it\. Claude has it\.$/);
  assert.match(windowPlan(acc('claude'), now).text, /600 tokens/);
  assert.match(windowPlan(acc('codex'), now).text, /11,000 tokens.*OpenAI’s terms/);
  assert.doesNotMatch(windowPlan(acc('claude'), now).text, /OpenAI/);
  assert.equal(windowPlan(acc('codex'), now).status, null);
  assert.equal(windowPlan(acc('codex', { window_resets: at(240), window_started: at(-60) }), now).status.kind, 'started');
  // The user's own turn began this one.
  assert.equal(windowPlan(acc('codex', { window_resets: at(240), window_started: at(-600) }), now).status, null);
  assert.equal(windowPlan(acc('codex', { window_resets: at(-1), window_next: at(90) }), now).status.kind, 'held');
  assert.equal(windowPlan(acc('codex', { window_problem: 'no' }), now).status.text, 'no');
  assert.equal(windowPlan(acc('codex', { window_problem: 'no' }, { keep_window: false }), now).status, null);
});

test('a free account is named with what is left, and with the terms where they matter', () => {
  assert.equal(freeLine({ label: 'Work', provider: 'claude', left: 73 }), 'Work is free, 73% left.');
  assert.match(freeLine({ label: 'Work', provider: 'codex', left: -1 }), /^Work is free\. OpenAI/);
  assert.equal(freeLine({ label: 'Work', provider: 'claude', left: 73, by_itself: true }), 'The session goes on with Work by itself in a moment.');
  assert.equal(moveTerms('claude'), '');
  assert.match(moveTerms('codex'), /OpenAI/);
  assert.match(moveTerms('antigravity'), /Google/);
});
