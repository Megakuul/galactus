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

const KINDS = {
  sessions: ['Sessions', 'Attached files and what agents keep in their home'],
  caches: ['Caches', 'Nix stores, Go and other tool caches; made again when needed'],
  projects: ['Projects', 'Repositories and working trees'],
  logs: ['Logs', 'Output of jobs and deployments'],
  system: ['System and everything else', 'The operating system, the database, artifacts'],
};

/** The rows for core.DiskUsage: [{title, hint, size}], in the server's order. */
export function usageRows(u) {
  return ((u && u.kinds) || []).map((k) => {
    const [title, hint] = KINDS[k.kind] || [k.kind, ''];
    return { title, hint, size: fmtBytes(k.bytes) };
  });
}

/** What to say after the caches were cleaned. */
export function cleanedText(r) {
  const freed = r.freed_bytes > 0 ? `Freed ${fmtBytes(r.freed_bytes)}.` : 'There was nothing to delete.';
  if (!r.at_work) return freed;
  return `${freed} ${r.at_work === 1 ? 'One session is' : `${r.at_work} sessions are`} at work and kept theirs.`;
}
