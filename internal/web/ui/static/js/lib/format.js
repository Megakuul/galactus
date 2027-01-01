// Formatting helpers shared by the views. Pure.

const GO_ZERO = /^0001-01-01/;

/** True for a missing timestamp or Go's zero time.Time. */
/**
 * Which usage limits to show for an account. A limit the plan does not have is
 * left out, and so is one nothing is known about while the other is known.
 */
export function usageLimits(u) {
  const known = (p) => typeof p === 'number' && Number.isFinite(p) && p >= 0;
  const { window_percent: win, weekly_percent: week, no_window: noWin, no_weekly: noWeek } = u || {};
  return { window: !noWin && (known(win) || !known(week)), week: !noWeek && (known(week) || !known(win)) };
}

export function isZeroTime(t) {
  return !t || (typeof t === 'string' && GO_ZERO.test(t)) || Number.isNaN(new Date(t).getTime());
}

const BYTE_UNITS = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB'];

export function fmtBytes(n, digits = 1) {
  if (n == null || !Number.isFinite(n)) return '–';
  const units = BYTE_UNITS;
  let i = 0;
  let v = n;
  while (v >= 1024 && i < units.length - 1) { v /= 1024; i++; }
  const d = i === 0 || v >= 100 ? 0 : digits;
  return `${v.toFixed(d).replace(/\.0+$/, '')} ${units[i]}`;
}

/**
 * "0.9 / 3.7 GiB": a part of a total, both in the unit of the total, which is
 * named once. Short enough for a meter in a narrow card.
 */
export function fmtBytesOf(used, total, { digits = 1, sep = ' / ' } = {}) {
  const whole = fmtBytes(total, digits);
  if (used == null || !Number.isFinite(used) || !total) return `–${sep}${whole}`;
  const v = used / 1024 ** BYTE_UNITS.indexOf(whole.split(' ')[1]);
  const part = v > 0 && v < 0.05 ? '<0.1' : v.toFixed(v >= 100 ? 0 : 1).replace(/\.0$/, '');
  return `${part}${sep}${whole}`;
}

export const GiB = 1024 ** 3;

/** "3 min ago", "in 2 h", "just now". */
export function fmtRelative(t, now = Date.now()) {
  if (isZeroTime(t)) return 'never';
  const ms = new Date(t).getTime() - now;
  const abs = Math.abs(ms);
  const fut = ms > 0;
  if (abs < 45_000) return fut ? 'in a moment' : 'just now';
  const steps = [
    [60_000, 'min', 60],
    [3_600_000, 'h', 24],
    [86_400_000, 'd', 30],
  ];
  for (const [unit, label, max] of steps) {
    const v = Math.round(abs / unit);
    if (v < max) return fut ? `in ${v} ${label}` : `${v} ${label} ago`;
  }
  const d = new Date(t);
  return d.toLocaleDateString(undefined, { year: 'numeric', month: 'short', day: 'numeric' });
}

export function fmtTime(t) {
  if (isZeroTime(t)) return '';
  return new Date(t).toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' });
}

export function fmtDuration(sec) {
  if (sec == null || !Number.isFinite(sec)) return '';
  if (sec < 1) return `${Math.round(sec * 1000)} ms`;
  if (sec < 60) return `${sec.toFixed(sec < 10 ? 1 : 0)} s`;
  const m = Math.floor(sec / 60);
  if (m < 60) return `${m} min ${Math.round(sec % 60)} s`;
  return `${Math.floor(m / 60)} h ${m % 60} min`;
}

export function fmtPercent(p) {
  if (p == null || p < 0 || !Number.isFinite(p)) return 'unknown';
  return `${Math.round(p)}%`;
}

export function fmtCores(c) {
  if (!c) return '0';
  return Number.isInteger(c) ? String(c) : c.toFixed(1);
}

export function clamp(v, lo, hi) {
  return Math.min(hi, Math.max(lo, v));
}

/**
 * Debounces fn. The returned function has flush() (run a pending call now)
 * and cancel().
 */
export function debounce(fn, ms) {
  let timer = null;
  let args = null;
  const run = () => {
    timer = null;
    const a = args;
    args = null;
    fn(...a);
  };
  const d = (...a) => {
    args = a;
    if (timer) clearTimeout(timer);
    timer = setTimeout(run, ms);
  };
  d.flush = () => { if (timer) { clearTimeout(timer); run(); } };
  d.cancel = () => { if (timer) clearTimeout(timer); timer = null; args = null; };
  d.pending = () => timer !== null;
  return d;
}

export const AGENTS = [
  { id: 'claude', label: 'Claude Code', short: 'Claude' },
  { id: 'codex', label: 'Codex', short: 'Codex' },
  { id: 'antigravity', label: 'Antigravity', short: 'Antigravity' },
  { id: 'gemini', label: 'Gemini CLI', short: 'Gemini' },
];

export const agentLabel = (id) => (AGENTS.find((a) => a.id === id) || { label: id || 'Default agent' }).label;
export const agentShort = (id) => (AGENTS.find((a) => a.id === id) || { short: id || 'Agent' }).short;

export const STATE_LABEL = {
  idle: 'Idle',
  running: 'Working',
  waiting: 'Needs you',
  limited: 'Limited',
  paused: 'Paused',
  failed: 'Failed',
  closed: 'Closed',
  queued: 'Queued',
  syncing: 'Syncing',
  preparing: 'Preparing',
  done: 'Done',
  canceled: 'Canceled',
  pending: 'Pending',
  backing_up: 'Backing up',
  building: 'Building',
  activating: 'Activating',
  live: 'Live',
  rolled_back: 'Rolled back',
};

/** Label and tone of a session: one that waits for room on the server is not at work. `who`: the name of somebody else it waits for. */
export const sessionLabel = (s, who = '') => (who ? `Waits for ${who}` : s.packed ? 'Packed' : s.waits_for_room && s.state === 'running' ? (s.waits_for_disk ? 'Waits for disk space' : 'Waits for room') : STATE_LABEL[s.state] || s.state);
export const sessionTone = (s, who = '') => (who ? 'muted' : s.waits_for_room && s.state === 'running' ? 'warning' : stateTone(s.state));
export const atWork = (s) => s.state === 'running' && !s.waits_for_room;

/** Tone (a status colour name) for any session, job or deployment state. */
export function stateTone(state) {
  switch (state) {
    case 'running': case 'syncing': case 'preparing': case 'building': case 'activating': case 'backing_up': return 'live';
    case 'waiting': return 'attention';
    case 'limited': case 'queued': case 'pending': case 'rolled_back': return 'warning';
    case 'failed': return 'danger';
    case 'done': case 'live': return 'ok';
    default: return 'muted';
  }
}

/** "1h 50m", "4m 05s", "12s": a countdown to a time, '' when it has passed. */
export function fmtCountdown(t, now = Date.now()) {
  if (isZeroTime(t)) return '';
  let s = Math.round((new Date(t).getTime() - now) / 1000);
  if (s <= 0) return '';
  const d = Math.floor(s / 86400); s -= d * 86400;
  const h = Math.floor(s / 3600); s -= h * 3600;
  const m = Math.floor(s / 60); s -= m * 60;
  if (d) return `${d}d ${h}h`;
  if (h) return `${h}h ${String(m).padStart(2, '0')}m`;
  if (m) return `${m}m ${String(s).padStart(2, '0')}s`;
  return `${s}s`;
}

/** "14:05" today, "Mon 14:05" this week, "21 Dec 14:05" otherwise. */
export function fmtClock(t, now = Date.now()) {
  if (isZeroTime(t)) return '';
  const d = new Date(t);
  const time = d.toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' });
  const n = new Date(now);
  if (d.toDateString() === n.toDateString()) return time;
  if (Math.abs(now - d.getTime()) < 6 * 86_400_000) return `${d.toLocaleDateString(undefined, { weekday: 'short' })} ${time}`;
  return `${d.toLocaleDateString(undefined, { day: 'numeric', month: 'short' })} ${time}`;
}

/** 1234 -> "1.2k", 2500000 -> "2.5M". */
export function fmtCount(n) {
  if (n == null || !Number.isFinite(n)) return '–';
  if (n < 1000) return String(Math.round(n));
  if (n < 1e6) return (n / 1e3).toFixed(n < 1e4 ? 1 : 0).replace(/\.0$/, '') + 'k';
  return (n / 1e6).toFixed(n < 1e7 ? 1 : 0).replace(/\.0$/, '') + 'M';
}

export const plural = (n, one, many = one + 's') => `${n} ${n === 1 ? one : many}`;

/** An error of the server, which starts in lower case, as a sentence of its own. */
export const sentence = (s) => { const t = String(s || '').trim(); return t && t[0].toUpperCase() + t.slice(1); };

export const shortID = (id) => String(id || '').slice(-6);

/** Short commit hash. */
export const shortCommit = (c) => String(c || '').slice(0, 8);

/** Seconds between two timestamps, or null. */
export function secondsBetween(a, b) {
  if (isZeroTime(a) || isZeroTime(b)) return null;
  return (new Date(b).getTime() - new Date(a).getTime()) / 1000;
}

export function throttle(fn, ms) {
  let last = 0;
  let timer = null;
  let args = null;
  const run = () => { timer = null; last = Date.now(); fn(...args); };
  return (...a) => {
    args = a;
    if (timer) return;
    const wait = Math.max(0, last + ms - Date.now());
    timer = setTimeout(run, wait);
  };
}
