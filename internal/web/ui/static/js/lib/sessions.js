// Which sessions a list shows. Closed ones are hidden everywhere until they
// are asked for. Pure.

export const isOpen = (s) => s.state !== 'closed';

export const SESSION_FILTERS = [
  { value: 'active', label: 'Active' },
  { value: 'needs', label: 'Needs you' },
  { value: 'closed', label: 'Closed' },
];

/** The filter a list starts with. Looking at closed sessions is never remembered. */
export const startFilter = (saved) => (saved === 'needs' ? 'needs' : 'active');

/** @param {Record<string,string>} seen sessionID -> updated_at last looked at */
export function filterSessions(list, filter, seen = {}) {
  if (filter === 'closed') return list.filter((s) => !isOpen(s));
  if (filter === 'needs') return list.filter((s) => ['waiting', 'failed', 'limited'].includes(s.state) || (s.state === 'idle' && seen[s.id] !== s.updated_at));
  return list.filter(isOpen);
}
