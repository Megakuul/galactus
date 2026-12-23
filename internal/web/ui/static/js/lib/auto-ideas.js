// What the automatic start of ideas says about itself, as text.

import { fmtClock, isZeroTime } from './format.js';

/** "30 minutes", "1 hour", "2 days" */
export function waitText(minutes) {
  const n = (v, unit) => `${v} ${unit}${v === 1 ? '' : 's'}`;
  if (!minutes) return 'at once';
  if (minutes % 1440 === 0) return n(minutes / 1440, 'day');
  if (minutes % 60 === 0) return n(minutes / 60, 'hour');
  return n(minutes, 'minute');
}

/** One line on where an idea stands: a core.AutoIdea, or null. */
export function autoText(a, now = Date.now()) {
  if (!a) return '';
  const at = a.at && !isZeroTime(a.at) ? fmtClock(a.at, now) : '';
  switch (a.state) {
    case 'held': return 'kept for later';
    case 'unsorted': return 'does not start by itself: needs a project';
    case 'resting': return `starts by itself after ${at}`;
    case 'capacity': return `${a.reason}${at ? `, probably from ${at}` : ''}`;
    case 'queued': return `starts by itself when the ones before it are done${a.reason ? `: ${a.reason}` : ''}`;
    case 'next': return 'starts by itself in a moment';
    case 'blocked': return `does not start by itself: ${a.reason}${at ? ` (next try ${at})` : ''}`;
  }
  return '';
}

/** The state of the whole thing, for the bar above the ideas. */
export function autoSummary(st) {
  if (!st) return '';
  const { enabled, wait_minutes: wait, reserve_percent: reserve } = st.settings;
  if (!enabled) return 'Ideas wait until you start them.';
  const when = wait ? `after ${waitText(wait)}` : 'at once';
  const working = st.working ? ` ${st.working} working now.` : '';
  return `Ideas in a project start by themselves ${when}, while an account has more than your ${reserve}% reserve left.${working}`;
}
