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
 * @param {Set<string>} needy IDs of those that need the user: the same as on Home (lib/overview.js, needing)
 */
export function filterSessions(list, filter, finished, needy) {
  if (filter === 'finished') return list.filter((s) => finished.has(s.id));
  if (filter === 'needs') return list.filter((s) => needy.has(s.id));
  return list.filter((s) => !finished.has(s.id));
}
