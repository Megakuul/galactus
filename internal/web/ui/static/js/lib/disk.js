// What the console says about the free space on the server's disk, as text.

import { fmtBytes } from './format.js';

/** The banner for a core.DiskStatus: {text, tone}, or null while there is room. */
export function diskBanner(d) {
  if (!d || (d.level !== 'low' && d.level !== 'full')) return null;
  const left = `${fmtBytes(d.free_bytes)} of ${fmtBytes(d.total_bytes)} left`;
  return d.level === 'full'
    ? { tone: 'danger', text: `The server's disk is nearly full: ${left}. No new session or idea starts until there is room.` }
    : { tone: 'warning', text: `The server's disk is filling up: ${left}.` };
}

/** The choices for a limit in GB, with the one in force among them. */
export function gbChoices(gb) {
  const all = [0, 1, 2, 3, 4, 6, 10, 15, 20, 50, 100];
  if (!all.includes(gb)) all.push(gb);
  return all.sort((a, b) => a - b).map((n) => ({ value: String(n), label: n ? `${n} GB` : 'Never' }));
}
