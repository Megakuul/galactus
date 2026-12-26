// The machine Galactus itself runs on (GET /server), as text and numbers.

import { fmtBytes, isZeroTime, plural } from './format.js';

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

export function sessionsText(st) {
  if (!st.sessions_open) return 'no sessions';
  const l = st.session_load;
  return [plural(st.sessions_open, 'session'), l ? l.working && `${l.working} working` : st.sessions_working && `${st.sessions_working} working`, l && l.waiting && `${l.waiting} waiting for room`].filter(Boolean).join(', ');
}

/** What the server carries, and what agents ran on it that belongs on a machine, as sentences. */
export function loadTexts(l) {
  const times = (n) => (n === 1 ? 'once' : `${n} times`);
  const carries = `${plural(l.carries, 'session')} can work at once right now`;
  const need = l.measured ? `one takes ${fmtBytes(l.session_bytes)}, as measured` : `one is assumed to take ${fmtBytes(l.session_bytes)} until a few turns have been measured`;
  const heavy = l.heavy
    ? `In the last ${l.days} days agents ran heavy work here ${times(l.heavy)} instead of on a machine, and ${plural(l.jobs, 'job')} on machines.`
    : `In the last ${l.days} days no heavy work ran here, and ${plural(l.jobs, 'job')} on machines.`;
  const stopped = l.stopped ? ` ${l.stopped === 1 ? 'One command was' : `${l.stopped} commands were`} stopped before the server ran out of memory.` : '';
  return { carries, need, most: l.most, heavy: heavy + stopped, programs: (l.programs || []).map((p) => `${p.name} ×${p.count}`) };
}

/** "3 days" since a time, '' if it is not known. */
export function since(t, now = Date.now()) {
  if (!t || isZeroTime(t)) return '';
  const min = Math.max(0, Math.floor((now - new Date(t).getTime()) / 60000));
  if (min < 60) return plural(min, 'minute');
  if (min < 2880) return plural(Math.floor(min / 60), 'hour');
  return plural(Math.floor(min / 1440), 'day');
}
