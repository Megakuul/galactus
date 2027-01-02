// What the console says about the free space on the server's disk, as text.

import { fmtBytes, plural } from './format.js';

/** The banner for a core.DiskStatus: {text, tone}, or null while there is room on every disk. */
export function diskBanner(d) {
  if (!d) return null;
  const short = [d, ...(d.further || [])].filter((x) => x.holds || x.level === 'low' || x.level === 'full');
  if (!short.length) return null;
  const said = new Set();
  const held = (x) => (x.holds ? ' Sessions that write to it are held and continue by themselves when there is room.' : '');
  const text = (x) => {
    const left = `${fmtBytes(x.free_bytes)} of ${fmtBytes(x.total_bytes)} left`;
    if (x === d) return x.level === 'full' ? `The server's disk is nearly full: ${left}. No new session or idea starts until there is room.${held(x)}` : `The server's disk is filling up: ${left}.${held(x)}`;
    return x.level === 'full'
      ? `The server's disk ${x.name} is nearly full: ${left}. Nothing new is put there.${held(x)}`
      : `The server's disk ${x.name} is filling up: ${left}.${held(x)}`;
  };
  return { tone: short.some((x) => x.level === 'full') ? 'danger' : 'warning', text: short.map((x) => {
    const doing = x.doing && !said.has(x.doing) ? ` ${x.doing}` : '';
    said.add(x.doing);
    return text(x) + doing;
  }).join(' ') };
}

/** The choices for a limit in GB, with the one in force among them. */
export function gbChoices(gb) {
  const all = [0, 1, 2, 3, 4, 6, 10, 15, 20, 50, 100];
  if (!all.includes(gb)) all.push(gb);
  return all.sort((a, b) => a - b).map((n) => ({ value: String(n), label: n ? `${n} GB` : 'Never' }));
}

const KINDS = {
  sessions: ['Sessions', 'Attached files, old events and what agents keep in their home'],
  caches: ['Caches', 'Nix stores, Go and other tool caches; made again when needed'],
  projects: ['Projects', 'Repositories and working trees'],
  database: ['Database', 'Projects, settings and what sessions said lately; older events are in files of their sessions'],
  logs: ['Logs', 'Output of jobs and deployments'],
  system: ['System and everything else', 'The operating system, artifacts'],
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

/** What is cleaned by itself, from core.DiskUsage: [{title, text}]. Empty on a server that does not say it. */
export const limitRows = (u) => ((u && u.limits) || []).map((l) => ({ title: l.name, text: l.limit.charAt(0).toUpperCase() + l.limit.slice(1) }));

/** The server's own Nix store (core.StoreCleanup): {rule, last, at, failed}, null where there is none. */
export function storeText(st) {
  if (!st) return null;
  const rule = st.below_bytes ? `Programs and builds nothing uses are deleted when less than ${fmtBytes(st.below_bytes)} is free` : 'Programs and builds nothing uses are deleted when space gets short';
  if (st.running) return { rule, last: 'Being cleaned now', at: null, failed: false };
  if (!st.at) return { rule, last: 'Not needed yet', at: null, failed: false };
  if (st.error) return { rule, last: `The last try failed: ${st.error}`, at: st.at, failed: true };
  return { rule, last: st.freed_bytes > 0 ? `Last time it freed ${fmtBytes(st.freed_bytes)}` : 'Last time there was nothing to delete', at: st.at, failed: false };
}

/** What a disk is called: the server names the first one "Main disk". */
export const diskTitle = (d) => (d.id === 'main' ? 'Main disk' : d.name || 'Disk');

const STATES = { running: 'at work', idle: 'open', waiting: 'has a question', limited: 'waits for its account', paused: 'paused', failed: 'failed', closed: 'closed' };

/** What stands below a session: its state, and what takes the space. */
export const sessionParts = (x) => [STATES[x.state] || x.state, x.tree_bytes > 0 ? `checkout ${fmtBytes(x.tree_bytes)}` : '', x.saved_bytes > 0 ? `saved states ${fmtBytes(x.saved_bytes)}` : '', x.cache_bytes > 0 ? `caches ${fmtBytes(x.cache_bytes)}` : ''].filter(Boolean).join(' · ');

/** What stands beside a project: its sessions and what they share. */
export function projectParts(p) {
  const n = p.sessions.length;
  return [n ? plural(n, 'session') : '', p.repo_bytes ? `repository ${fmtBytes(p.repo_bytes)}` : '', p.cache_bytes ? `shared caches ${fmtBytes(p.cache_bytes)}` : '', p.chat_bytes ? `chat ${fmtBytes(p.chat_bytes)}` : ''].filter(Boolean).join(' · ');
}

/** What belongs to no project, like usageRows. */
export const othersRows = (d) => usageRows({ kinds: d.others }).map((r, i) => (d.others[i].kind === 'system' && d.id !== 'main' ? { ...r, hint: 'Not made by Galactus' } : r));

/** How much a move of a session or project to another disk brings there. */
function elsewhere(disks, what, to) {
  let n = 0;
  for (const d of disks) {
    if (d.id === to.id) continue;
    for (const p of d.projects) {
      if (what.session_id) n += p.sessions.filter((x) => x.session_id === what.session_id).reduce((a, x) => a + x.bytes, 0);
      else if (p.project_id === what.project_id) n += p.bytes;
    }
  }
  return n;
}

/** The disks something can go to: [{disk, bytes, fits, hint}]. */
export function moveChoices(disks, what) {
  return disks.map((disk) => ({ disk, bytes: elsewhere(disks, what, disk) })).filter((c) => c.bytes > 0).map((c) => {
    const fits = c.disk.free_bytes > c.bytes;
    return { ...c, fits, hint: fits ? `${fmtBytes(c.bytes)}, ${fmtBytes(c.disk.free_bytes)} free there` : `Too little room: ${fmtBytes(c.disk.free_bytes)} free, ${fmtBytes(c.bytes)} needed` };
  });
}

/** What a move gives and takes. */
export function moveText(what, to) {
  const gives = `Frees about ${fmtBytes(what.bytes)} where it is now. Nothing is lost.`;
  if (what.session_id) return `${gives} ${what.state === 'running' ? 'The session is at work and goes on: its files are copied now, and it changes over between two turns.' : 'The session can be used all the time.'}`;
  return `${gives} All of the project goes to ${diskTitle(to)}: its repository, sessions and caches. Its sessions go on; each at work changes over between two turns.`;
}

/** What "Free space now" gives and takes on a disk. */
export function freeText(d) {
  const all = d.cache_bytes + d.finished_bytes;
  return {
    message: all ? `Frees up to ${fmtBytes(all)}: ${fmtBytes(d.cache_bytes)} of caches and ${fmtBytes(d.finished_bytes)} of files of closed sessions.` : 'Nothing is known on it that could be deleted without a loss. Galactus measures again and deletes what it finds.',
    detail: 'Caches are made again when they are needed, so the next builds take longer. Sessions at work go on and give their old caches back after their turn. Closed sessions keep their conversation, branch and artifacts, and those with work that is nowhere else keep their files too.',
  };
}

/** What removing the files of a session gives and takes, for a core.DiskFiles. */
export function lossText(f) {
  return {
    gives: `Frees about ${fmtBytes(f.bytes)}: its working tree, attached files and caches.${f.state && f.state !== 'closed' ? ' The session is open and is closed first; what it does now is stopped.' : ''}`,
    keeps: 'Its conversation, what it delivered and its artifacts stay. If you write to it later it starts with a fresh working tree.',
    lost: f.lost ? `This session has work that is nowhere else: ${f.lost}. It would be lost for good.` : '',
  };
}

/** The ways to make room in a session, for a core.SessionRoom: [{action, label, hint, frees, disabled}]. */
export function roomChoices(r) {
  if (r.pack === 'packing' || r.pack === 'unpacking') return [];
  const start = { action: 'start', label: 'Start it again', hint: `Puts back ${fmtBytes(r.pack_bytes)} and continues exactly where it was. It can take some minutes.`, frees: 0, disabled: false };
  if (r.pack === 'packed') return [start];
  if (r.pack === 'partly') return [{ action: 'pack', label: 'Go on packing', hint: 'Packing was interrupted. What is packed so far is safe.', frees: 0, disabled: false }, start];
  const out = [
    { action: 'clean', label: 'Delete caches and temporary files', hint: 'They are made again when they are needed, so the next build takes longer.', frees: r.clean_bytes, disabled: !r.clean_bytes },
    { action: 'assets', label: 'Delete generated assets', hint: 'Pictures, sounds and models that Git ignores. The session has to make them again, which can cost quota.', frees: r.asset_bytes, disabled: !r.asset_bytes },
  ];
  if (r.state !== 'closed') out.push({ action: 'pack', label: 'Pack and stop', hint: `The agent stops, and its files go into an archive of about ${fmtBytes(r.archive_bytes)} on the emptiest disk, build outputs too. Only the caches of its tools are deleted; they are made again. You can start it again later exactly where it was.`, frees: Math.max(0, r.pack_bytes - r.archive_bytes), disabled: !r.pack_bytes });
  return out;
}

/** What is said about packing in the same place: {text, tone}, or null. */
export function packNote(r) {
  if (r.pack_error) return { text: `The last attempt ended: ${r.pack_error}`, tone: 'danger' };
  if (r.pack === 'packing') return { text: 'It is being packed. You can close this window.', tone: 'info' };
  if (r.pack === 'unpacking') return { text: 'Its files are being put back. You can close this window.', tone: 'info' };
  return r.shared ? { text: 'Another session works in the same files, so only what belongs to this one alone can go.', tone: 'info' } : null;
}

export const workActive = (w) => w.state === 'waiting' || w.state === 'running';

/** A core.DiskWork as text: {title, state, tone, text, fraction}; fraction is null without a progress. */
export function workText(w) {
  const about = w.session_id || w.project_id ? w.title : w.from || w.title;
  const title = { move: `Moving ${about}`, free: `Freeing space on ${about}`, remove: `Removing the files of ${about}` }[w.kind] || about;
  const where = w.kind === 'move' && w.to ? `${w.from} to ${w.to}` : '';
  const by = w.auto ? 'by itself' : '';
  const done = w.state === 'done';
  const sized = w.bytes > 0 && w.kind === 'move';
  const amount = done ? (w.freed_bytes ? `Freed ${fmtBytes(w.freed_bytes)}` : w.kind === 'move' || w.detail ? '' : 'There was nothing to delete')
    : sized && w.state === 'running' ? `${fmtBytes(w.done_bytes)} of ${fmtBytes(w.bytes)}` : '';
  return {
    title,
    state: { waiting: 'Waits', running: 'Running', done: 'Done', failed: 'Failed' }[w.state] || w.state,
    tone: { running: 'accent', done: 'ok', failed: 'danger' }[w.state],
    text: [[amount, where, by].filter(Boolean).join(' · '), w.detail].filter(Boolean).join('. '),
    fraction: w.state === 'running' ? (sized ? Math.min(1, w.done_bytes / w.bytes) : undefined) : null,
  };
}
