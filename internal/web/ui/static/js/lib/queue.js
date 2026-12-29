// Why queued messages wait, for the line above them.

/**
 * @param {string} state the session's state
 * @param {{pausing?: boolean, terminal?: boolean, silentSince?: string|null, turnAt?: string|null, login?: boolean, room?: boolean, disk?: boolean}} o
 *   what the timeline and the account say; login: the account has lost its login
 * @returns {{text: string, since: string|null, stuck: boolean}} since: a time
 *   that belongs behind the text; stuck: it does not go on by itself
 */
export function queueWait(state, o = {}) {
  const wait = (text, since = null, stuck = false) => ({ text, since: since || null, stuck });
  if (state === 'paused' || o.pausing) return wait('Queued until you resume');
  if (state === 'limited') return wait('Queued until the limit lifts');
  if (o.terminal) return wait('Queued until the terminal is closed');
  if (state === 'failed') return o.login ? wait('Queued until the account is logged in again', null, true) : wait('Not delivered: the session stopped with an error. Send now tries again', null, true);
  if (state === 'waiting') return wait('Queued: the agent waits for your answer first, then finishes this turn', null, true);
  if (o.disk) return wait('Queued until the server\'s disk has room');
  if (o.room) return wait('Queued until the server has room for one more session at work');
  if (o.silentSince) return wait('Queued, but the agent may hang. Send now interrupts it. Last sign of life', o.silentSince, true);
  if (state === 'running') return wait(o.turnAt ? 'Queued for the end of this turn, which began' : 'Queued for the end of this turn', o.turnAt);
  return wait('Queued');
}
