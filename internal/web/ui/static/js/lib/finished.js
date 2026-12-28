// Which ideas are fixed, and which sessions are finished with them. Pure.

/** Before anything is known. */
export const NOTHING_FINISHED = { sessions: new Set(), ideas: new Map(), stopped: new Map() };

/**
 * An idea is fixed once its work is on the default branch and no session has
 * anything left to do for it (they are closed or at rest), or once the user
 * said that it is done. A handoff continues the work in another session, so
 * the whole line counts.
 *
 * An idea whose sessions are all closed without that has stopped: it stays in
 * sight, or it would be forgotten. So does one with a pull request, because
 * nothing says here whether that was merged, unless another idea waits for it:
 * then the server asks GitHub (core.IdeaDoneMerged).
 * internal/inbox/after.go decides the same for the server: keep both alike.
 *
 * @param {{ideas, sessions, questions, deliveries, pullRequests}} d arrays; questions are the open ones
 * @param {boolean} [complete] false while some of it is not here yet: then no idea has stopped
 * @returns {{sessions: Set<string>, ideas: Map<string, 'shipped'|'done'|'closed'>, stopped: Map<string, 'stopped'|'pull-request'>}}
 *   'closed': its sessions ended before stopped ideas were told apart (core.IdeaDonePast)
 */
export function finishedWork({ ideas, sessions, questions, deliveries, pullRequests = [] }, complete = true) {
  const byID = new Map(sessions.map((s) => [s.id, s]));
  const next = new Map();
  for (const s of sessions) if (s.handoff_from) next.set(s.handoff_from, [...(next.get(s.handoff_from) || []), s.id]);
  const asking = new Set(questions.map((q) => q.session_id));
  const shipped = new Set(deliveries.map((d) => d.session_id));
  const proposed = new Set(pullRequests.map((p) => p.session_id));
  const atRest = (s) => s.state === 'idle' && !s.queued_messages && !asking.has(s.id);

  const out = { sessions: new Set(sessions.filter((s) => s.state === 'closed').map((s) => s.id)), ideas: new Map(), stopped: new Map() };
  for (const idea of ideas) {
    if (!idea.session_id) continue;
    const line = new Set([idea.session_id]);
    for (const id of line) for (const n of next.get(id) || []) line.add(n);
    const open = [...line].map((id) => byID.get(id)).filter((s) => s && s.state !== 'closed');
    if (([...line].some((id) => shipped.has(id)) && open.every(atRest)) || idea.done === 'merged') out.ideas.set(idea.id, 'shipped');
    else if (idea.done) out.ideas.set(idea.id, idea.done === 'past' ? 'closed' : 'done');
    else {
      if (!open.length && complete) out.stopped.set(idea.id, [...line].some((id) => proposed.has(id)) ? 'pull-request' : 'stopped');
      continue;
    }
    for (const s of open) if (atRest(s)) out.sessions.add(s.id);
  }
  return out;
}
