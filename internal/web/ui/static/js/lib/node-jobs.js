// What a node's page says about its jobs: the closed line, and which rows
// stand in the opened list.

const ACTIVE = new Set(['queued', 'syncing', 'preparing', 'running']);
const ROWS = 30;

export const isActive = (job) => ACTIVE.has(job.state);

/**
 * `jobs` are those the page knows; `running` is what the node itself reports,
 * which includes jobs of sessions that are closed or not shared with the user.
 * Every active job gets a row, first; ended ones fill up to `limit`, newest first.
 */
export function jobsView(jobs, running = 0, limit = ROWS) {
  const sorted = [...jobs].sort((a, b) => String(b.created_at).localeCompare(String(a.created_at)));
  const active = sorted.filter(isActive);
  const ended = sorted.filter((j) => !isActive(j));
  const count = Math.max(active.length, running);
  return {
    rows: [...active, ...ended.slice(0, Math.max(0, limit - active.length))],
    label: count ? `${count} active` : ended.length ? `${ended.length} ended` : 'none',
    hidden: count - active.length,
  };
}
