// Which sessions a list shows. Finished ones (closed, or done with their
// idea: lib/finished.js) are hidden everywhere until they are asked for. Pure.

export const SESSION_FILTERS = [
  { value: 'active', label: 'Active' },
  { value: 'needs', label: 'Needs you' },
  { value: 'finished', label: 'Finished' },
];

/** The filter a list starts with. Looking at finished sessions is never remembered. */
export const startFilter = (saved) => (saved === 'needs' ? 'needs' : 'active');

/**
 * @param {Set<string>} finished IDs of the finished sessions
 * @param {Record<string,string>} seen sessionID -> updated_at last looked at
 * "Needs you" has a finished session too while its last answer is unread.
 */
export function filterSessions(list, filter, finished, seen = {}) {
  if (filter === 'finished') return list.filter((s) => finished.has(s.id));
  if (filter === 'needs') return list.filter((s) => ['waiting', 'failed', 'limited'].includes(s.state) || (s.state === 'idle' && seen[s.id] !== s.updated_at));
  return list.filter((s) => !finished.has(s.id));
}
