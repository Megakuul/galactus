// What an account's usage numbers say about the rest of its window.

import { isZeroTime } from './format.js';

const future = (t, now) => !isZeroTime(t) && new Date(t).getTime() > now;

/**
 * When Galactus can use the account again, or null if it can now. A limit is
 * used up at 100 %, or earlier by what the account's owner keeps free
 * (`headroom`), and blocks work until its reset like a limit the provider
 * reported.
 * @returns {{until: string, headroom: boolean} | null} headroom: only what is
 *   kept free is in the way
 */
export function blockedUntil(a, now = Date.now()) {
  const u = a.usage || {};
  const latest = (full) => {
    const times = [];
    if (future(u.limited_until, now)) times.push(u.limited_until);
    if (Number.isFinite(u.window_percent) && u.window_percent >= full && future(u.window_resets, now)) times.push(u.window_resets);
    if (Number.isFinite(u.weekly_percent) && u.weekly_percent >= full && future(u.weekly_resets, now)) times.push(u.weekly_resets);
    return times.length ? times.reduce((m, t) => (new Date(t) > new Date(m) ? t : m)) : null;
  };
  const until = latest(100 - (a.headroom || 0));
  return until && { until, headroom: !latest(100) };
}

/** Whether an account in the pool gets no work until somebody logs it in. */
export const needsLogin = (a) => !!a && !a.disabled && !!a.needs_login;

/**
 * What a provider says about going on with another account at a limit, for
 * who presses the button; '' where its terms say nothing.
 */
export const moveTerms = (provider) => ({
  codex: 'OpenAI\'s terms forbid getting around usage limits, and moving may count as that.',
  antigravity: 'Google prohibits switching accounts automatically at a limit and has suspended accounts for it.',
})[provider] || '';

/** Says that an account a session could go on with is free, and what its provider says about moving. */
export const freeLine = (a) => (a.by_itself ? `The session goes on with ${a.label} by itself in a moment.` : [`${a.label} is free${a.left >= 0 ? `, ${Math.round(a.left)}% left` : ''}.`, moveTerms(a.provider)].filter(Boolean).join(' '));

/** Where an account is logged in. */
export const loginPath = (id) => `/accounts/${encodeURIComponent(id)}/login`;

/** Whether an account can be given work now. */
export function canWork(a, now = Date.now()) {
  return !a.disabled && !a.needs_login && !blockedUntil(a, now);
}

export const WINDOW_MS = 5 * 3600_000;

// Before this much of the window has passed, or this little is used, a pace
// says nothing.
const MIN_ELAPSED = 20 * 60_000;
const MIN_PERCENT = 5;

/**
 * When the 5-hour window is used up if work goes on at its average pace so
 * far, as a Date, or null: the pace is unknown, or the window resets first.
 */
export function windowUsedUpAt(usage, now = Date.now()) {
  const u = usage || {};
  const pct = u.window_percent;
  if (!Number.isFinite(pct) || pct < MIN_PERCENT || pct >= 100 || isZeroTime(u.window_resets) || isZeroTime(u.updated_at)) return null;
  const resets = new Date(u.window_resets).getTime();
  if (resets <= now) return null;
  const start = resets - WINDOW_MS;
  const elapsed = new Date(u.updated_at).getTime() - start;
  if (elapsed < MIN_ELAPSED) return null;
  const at = start + (elapsed * 100) / pct;
  return at > now && at < resets ? new Date(at) : null;
}
