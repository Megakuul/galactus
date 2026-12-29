// What the console says about the free space on the server's disk, as text.

import { fmtBytes } from './format.js';

/** The banner for a core.DiskStatus: {text, tone}, or null while there is room on every disk. */
export function diskBanner(d) {
  if (!d) return null;
  const short = [d, ...(d.further || [])].filter((x) => x.holds || x.level === 'low' || x.level === 'full');
  if (!short.length) return null;
  const held = (x) => (x.holds ? ' Sessions that write to it are held and continue by themselves when there is room.' : '');
  const text = (x) => {
    const left = `${fmtBytes(x.free_bytes)} of ${fmtBytes(x.total_bytes)} left`;
    if (x === d) return x.level === 'full' ? `The server's disk is nearly full: ${left}. No new session or idea starts until there is room.${held(x)}` : `The server's disk is filling up: ${left}.${held(x)}`;
    return x.level === 'full'
      ? `The server's disk ${x.name} is nearly full: ${left}. Nothing new is put there.${held(x)}`
      : `The server's disk ${x.name} is filling up: ${left}.${held(x)}`;
  };
  return { tone: short.some((x) => x.level === 'full') ? 'danger' : 'warning', text: short.map(text).join(' ') };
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
