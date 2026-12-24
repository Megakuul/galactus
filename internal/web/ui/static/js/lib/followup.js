// What the check of sessions at rest says about itself, as text.

import { fmtClock, isZeroTime } from './format.js';

const upper = (s) => (s ? s[0].toUpperCase() + s.slice(1) : '');

/** One line on what happens next with a session at rest: a core.FollowUp, or null. */
export function followUpText(f, now = Date.now()) {
  if (!f) return '';
  if (f.state === 'off') return `Nothing happens by itself: ${f.reason}`;
  if (f.state !== 'scheduled') return upper(f.reason);
  const later = !isZeroTime(f.at) && new Date(f.at).getTime() > now;
  return `${upper(f.reason)}, ${later ? fmtClock(f.at, now) : 'in a moment'}`;
}
