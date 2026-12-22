// The priority of what waits (queued messages, ideas): 'high', '' (normal)
// or 'low', as core.Priority. Among equals the order they came in stays.

export const PRIORITIES = [
  { value: 'high', label: 'High', hint: 'Goes first' },
  { value: '', label: 'Normal' },
  { value: 'low', label: 'Low', hint: 'Goes last' },
];
export const rank = (p) => (p === 'high' ? 1 : p === 'low' ? -1 : 0);
/** Comparison for Array.sort (which is stable): higher priority first. */
export const byPriority = (a, b) => rank(b.priority) - rank(a.priority);
export const priorityLabel = (p) => (PRIORITIES.find((x) => x.value === (p || '')) || PRIORITIES[1]).label;
