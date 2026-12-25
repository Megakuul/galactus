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
 * "Needs you" means the same as on Home: a finished turn does not.
 * @param {Set<string>} finished IDs of the finished sessions
 */
export function filterSessions(list, filter, finished) {
  if (filter === 'finished') return list.filter((s) => finished.has(s.id));
  if (filter === 'needs') return list.filter((s) => ['waiting', 'failed', 'limited'].includes(s.state));
  return list.filter((s) => !finished.has(s.id));
}
