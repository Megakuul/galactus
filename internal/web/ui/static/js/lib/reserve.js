// What a machine always keeps for its own system, however much is granted:
// the rule of internal/proto/reserve.go.

const GiB = 1024 ** 3;

/** {cores, memory} no job gets on a machine with this many threads and bytes. */
export function reserveOf(threads, memory) {
  return {
    cores: Math.min(Math.max(threads / 16, 1), threads / 4),
    memory: Math.floor(Math.min(Math.max(memory / 10, GiB), 4 * GiB, memory / 4)),
  };
}

/** What the agents may use: half the machine where no limit is set. */
export function grantedOf(limits, threads, memory) {
  const l = limits || {};
  const keep = reserveOf(threads, memory);
  const cap = (set, total, kept) => (set > 0 ? (total > 0 ? Math.min(set, total - kept) : set) : total / 2);
  return { cores: cap(l.cores, threads, keep.cores), memory: cap(l.memory_bytes, memory, keep.memory) };
}

/** What to say about a machine that is short of something, and what to do. */
export const shortCare = (what) => what === 'disk space'
  ? 'Short of disk space: no jobs start here. The helper removes what Galactus itself no longer needs; if this stays, free some space on the machine'
  : `Short of ${what}: no new jobs start here until some is free`;

/** What the machine has too little of for another job, '' if nothing. */
export function shortOf(node) {
  const load = node.load || {};
  const caps = node.capabilities || {};
  if (load.disk_low) return 'disk space';
  const avail = load.memory_available_bytes || 0;
  return avail > 0 && avail <= reserveOf((caps.cpu || {}).threads || 0, caps.memory_bytes || 0).memory ? 'memory' : '';
}
