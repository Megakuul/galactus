// Which ideas are fixed, and which sessions are finished with them. Pure.

/** Finished sessions and fixed ideas (id -> 'shipped' | 'closed') before anything is known. */
export const NOTHING_FINISHED = { sessions: new Set(), ideas: new Map() };

/**
 * An idea is fixed once no session has anything left to do for it: they are
 * all closed, or its work is on the default branch and they are at rest. A
 * handoff continues the work in another session, so the whole line counts.
 * A pull request is not enough while its session is open: it may still need
 * changes.
 *
 * @param {{ideas, sessions, questions, deliveries}} d arrays; questions are the open ones
 */
export function finishedWork({ ideas, sessions, questions, deliveries }) {
  const byID = new Map(sessions.map((s) => [s.id, s]));
  const next = new Map();
  for (const s of sessions) if (s.handoff_from) next.set(s.handoff_from, [...(next.get(s.handoff_from) || []), s.id]);
  const asking = new Set(questions.map((q) => q.session_id));
  const shipped = new Set(deliveries.map((d) => d.session_id));
  const atRest = (s) => s.state === 'idle' && !s.queued_messages && !asking.has(s.id);

  const out = { sessions: new Set(sessions.filter((s) => s.state === 'closed').map((s) => s.id)), ideas: new Map() };
  for (const idea of ideas) {
    if (!idea.session_id) continue;
    const line = new Set([idea.session_id]);
    for (const id of line) for (const n of next.get(id) || []) line.add(n);
    const open = [...line].map((id) => byID.get(id)).filter((s) => s && s.state !== 'closed');
    const delivered = [...line].some((id) => shipped.has(id));
    if (open.length && !(delivered && open.every(atRest))) continue;
    out.ideas.set(idea.id, delivered ? 'shipped' : 'closed');
    for (const s of open) out.sessions.add(s.id);
  }
  return out;
}
