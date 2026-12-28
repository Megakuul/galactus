// Ideas that have to wait for others (core.Idea.After). Pure.

/** The first line of an idea, shortened. */
export function ideaTitle(idea, max = 60) {
  const line = [...idea.text.trim().split('\n')[0].trim()];
  return line.length > max ? `${line.slice(0, max - 1).join('').trim()}…` : line.join('');
}

const how = (idea, finished) => {
  if (!idea.session_id) return idea.hold ? 'kept for later' : 'not started';
  return { stopped: 'stopped, not finished', 'pull-request': 'pull request not known to be merged' }[finished.stopped.get(idea.id)] || 'being worked on';
};

/**
 * What an idea still waits for: [{id, idea, title, how}]. Nothing once it was
 * started. idea is null for one the user does not see.
 * @param {Array} ideas all of them
 * @param {{ideas: Map, stopped: Map}} finished see finishedWork
 */
export function waitsFor(idea, ideas, finished) {
  if (idea.session_id || !idea.after?.length) return [];
  const byID = new Map(ideas.map((i) => [i.id, i]));
  return idea.after.filter((id) => !finished.ideas.has(id)).map((id) => {
    const first = byID.get(id) || null;
    return first ? { id, idea: first, title: `“${ideaTitle(first)}”`, how: how(first, finished) } : { id, idea: null, title: 'an idea you do not see', how: '' };
  });
}

/** "Waits for “a” (not started) and “b” (being worked on)"; '' for nothing. */
export function waitsText(waits) {
  return waits.length ? `Waits for ${waits.map((w) => w.title + (w.how ? ` (${w.how})` : '')).join(' and ')}` : '';
}

/**
 * The ideas one can be told to wait for: those of its project that are not
 * done and do not wait for it themselves, directly or through others.
 * @param {string} [id] of the idea; '' for a new one
 */
export function canWaitFor(ideas, finished, projectID, id = '') {
  const behind = new Set(id ? [id] : []);
  for (let size = -1; size !== behind.size;) {
    size = behind.size;
    for (const i of ideas) if (i.after?.some((a) => behind.has(a))) behind.add(i.id);
  }
  return ideas.filter((i) => i.project_id === projectID && !finished.ideas.has(i.id) && !behind.has(i.id));
}

/** The ideas that lose something they wait for when this one is removed. */
export const waitingOn = (id, ideas) => ideas.filter((i) => !i.session_id && i.after?.includes(id));
