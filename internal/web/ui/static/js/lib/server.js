// The machine Galactus itself runs on (GET /server), as text and numbers.

import { fmtBytes, isZeroTime, plural } from './format.js';

const USAGE = {
  sessions: ['Session homes', 'What agents installed for themselves, attached files and the files of their CLIs'],
  working_trees: ['Working trees', 'One clone of the project for each session'],
  caches: ['Project caches', 'The Nix store and the Go caches the sessions of a project share'],
  artifacts: ['Artifacts', 'Files the agents handed over'],
  repositories: ['Repositories', 'Every project’s Git history'],
  database: ['Database', 'Conversations, ideas and settings'],
  other: ['Everything else', 'Logs of jobs and account logins'],
};
export const usageName = (what) => (USAGE[what] || [what])[0];
export const usageHint = (what) => (USAGE[what] || ['', ''])[1];

/** What stands for a disk: its device, else where it is mounted. */
export const diskName = (d) => [d.device || d.mount || 'Disk', d.model].filter(Boolean).join(' · ');

export const diskPurpose = (d) => ({ system: 'System, database and sessions', storage: 'Sessions, working trees, caches and artifacts' }[d.use] || 'Not used');

/** Percent of a disk in use, -1 if it is not known. */
export const diskPercent = (d) => (d.use !== 'unused' && d.total_bytes ? ((d.total_bytes - d.free_bytes) / d.total_bytes) * 100 : -1);

/** The disks Galactus writes to, added up. */
export function diskTotal(disks) {
  const used = (disks || []).filter((d) => d.use !== 'unused');
  const total = used.reduce((n, d) => n + d.total_bytes, 0);
  const free = used.reduce((n, d) => n + d.free_bytes, 0);
  return { count: used.length, total, free, percent: total ? ((total - free) / total) * 100 : -1 };
}

/** The one state the server's card leads with. */
export function serverState(st) {
  // One full disk is trouble however empty the others are.
  const full = (st.disks || []).some((d) => d.use !== 'unused' && d.total_bytes && d.free_bytes / d.total_bytes < 0.1);
  if (full) return { text: 'Short of disk space', tone: 'warning' };
  if (st.memory_bytes && st.memory_used_bytes / st.memory_bytes > 0.92) return { text: 'Short of memory', tone: 'warning' };
  return { text: 'Running', tone: 'ok' };
}

export const memoryPercent = (st) => (st.memory_bytes ? (st.memory_used_bytes / st.memory_bytes) * 100 : -1);
export const bytesOf = (used, total) => `${fmtBytes(used)} of ${fmtBytes(total)}`;

export function sessionsText(st) {
  if (!st.sessions_open) return 'no sessions';
  return `${plural(st.sessions_open, 'session')}${st.sessions_working ? `, ${st.sessions_working} working` : ''}`;
}

/** "3 days" since a time, '' if it is not known. */
export function since(t, now = Date.now()) {
  if (!t || isZeroTime(t)) return '';
  const min = Math.max(0, Math.floor((now - new Date(t).getTime()) / 60000));
  if (min < 60) return plural(min, 'minute');
  if (min < 2880) return plural(Math.floor(min / 60), 'hour');
  return plural(Math.floor(min / 1440), 'day');
}
