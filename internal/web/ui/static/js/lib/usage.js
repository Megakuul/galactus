// What an account's usage numbers say about the rest of its window.

import { isZeroTime } from './format.js';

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
