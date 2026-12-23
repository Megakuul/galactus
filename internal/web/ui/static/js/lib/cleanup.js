// What the automatic closing of finished sessions says about itself, as text.

import { fmtClock, isZeroTime } from './format.js';
import { waitText } from './auto-ideas.js';

/** The choices for a wait, with the one in force among them. */
export function waitChoices(minutes) {
  const all = [0, 10, 60, 360, 1440, 4320, 10080, 43200];
  if (!all.includes(minutes)) all.push(minutes);
  return all.sort((a, b) => a - b).map((m) => ({ value: String(m), label: m ? waitText(m) : 'At once' }));
}

/** How long the files of closed sessions stay, with the time in force among the choices. */
export function dayChoices(days) {
  const all = [0, 1, 3, 7, 14, 30, 90];
  if (!all.includes(days)) all.push(days);
  return all.sort((a, b) => a - b).map((d) => ({ value: String(d), label: d ? `After ${d === 1 ? 'a day' : `${d} days`}` : 'At once' }));
}

/** One line on when an idle session closes: a core.CleanupSession, or null. */
export function cleanupText(c, now = Date.now()) {
  if (!c) return '';
  if (c.state === 'kept') return `Stays open: ${c.reason}`;
  if (c.state !== 'scheduled' || isZeroTime(c.at)) return '';
  return new Date(c.at).getTime() <= now ? 'Closes by itself in a moment, if its work is delivered' : `Closes by itself ${fmtClock(c.at, now)}, if its work is delivered`;
}

/** What stands in place of the message box in a closed session. */
export const closedText = (auto) => (auto
  ? 'This session was done and was closed automatically. Its branch and history are kept.'
  : 'This session is closed. Its branch and history are kept.');
