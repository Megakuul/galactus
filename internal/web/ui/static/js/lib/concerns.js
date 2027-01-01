// Whom something concerns: a question is addressed to one person, a session
// concerns who asked for its work, an account its owner. The server works it
// out (docs/API.md, "Whom it concerns"); everybody else finds it under what
// waits for others and is not told. Pure.

import { EVERYONE } from './access.js';

/** Whether what is for `who` is for this user. Without users it always is. */
export const isFor = (who, me) => !who || who === EVERYONE || !me || who === me.id;

/** The name of whom it is for; '' when that is the user, everyone, or nobody known. */
export const nameFor = (who, me, users) => (isFor(who, me) ? '' : users.find((u) => u.id === who)?.name || 'somebody else');

/** Whom a session that stopped for an answer waits for: who has its question, the user first. '' for one that waits for nobody. */
export function waitsFor(session, questions, me) {
  if (session.state !== 'waiting') return '';
  const open = questions.filter((q) => q.session_id === session.id && !q.answered);
  if (!open.length) return session.for || '';
  return (open.find((q) => isFor(q.for, me)) || open[0]).for || '';
}

/** The owner of an account as whom its login concerns: nobody in particular when they cannot log in. */
export function ownerFor(owner, users) {
  const u = owner && users.find((x) => x.id === owner);
  return u && !u.disabled && !u.blocked ? owner : EVERYONE;
}

/** "Anna answered". Without a name nobody is claimed to have: it came from Discord, or from before names were kept. */
export function answerLabel(who, me, users) {
  if (!me || who === me.id) return 'You answered';
  return who ? `${users.find((u) => u.id === who)?.name || 'Somebody else'} answered` : 'Answer';
}

/** "2 for Anna, 1 for Ben": what waits for others, whoever has most first. */
export function othersText(needs, users) {
  const n = new Map();
  for (const x of needs) n.set(x.for, (n.get(x.for) || 0) + 1);
  return [...n].map(([id, count]) => ({ name: nameFor(id, { id: '' }, users), count }))
    .sort((a, b) => b.count - a.count || a.name.localeCompare(b.name))
    .map((x) => `${x.count} for ${x.name}`).join(', ');
}

/** Who a question can be passed on to: whoever could answer it, but for the one who has it. */
export const passTo = (people, q) => people.filter((u) => u.id !== q.for);
