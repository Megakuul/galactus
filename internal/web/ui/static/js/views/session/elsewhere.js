// A session that waits at a usage limit while another account has room: which
// one, and the button that moves the session there (R2.4).

import * as api from '../../core/api.js';
import * as data from '../../core/data.js';
import { signal } from '../../core/store.js';
import { mayUse } from '../../core/me.js';
import { moveTerms } from '../../lib/usage.js';
import { button, busy } from '../../ui/kit.js';

/** Session ID -> the account it could go on with. The server chooses it. */
export const free = signal({});
const asked = new Map(); // session ID -> what the answer was for

const keep = (id, a) => {
  if (!a && !free.value[id]) return;
  const { [id]: _, ...rest } = free.value;
  free.set(a ? { ...rest, [id]: a } : rest);
};

/** Asks for the free account of a session where the answer may have changed. */
export function lookForFree(s) {
  if (s.state !== 'limited' || !mayUse('project', s.project_id)) {
    if (asked.delete(s.id)) keep(s.id, null);
    return;
  }
  const project = data.projects.get(s.project_id);
  const key = JSON.stringify([s.account_id, s.limited_until, s.queued_messages, project && [project.account_id, project.isolated, project.accounts],
    data.accounts.value.filter((a) => a.provider === s.agent).map((a) => [a.id, a.label, a.disabled, a.needs_login, a.headroom, a.size_set,
      a.usage && [a.usage.window_percent, a.usage.weekly_percent, a.usage.limited_until, a.usage.working_sessions, a.usage.models]])]);
  if (asked.get(s.id) === key) return;
  asked.set(s.id, key);
  api.sessions.freeAccount(s.id).then((v) => v && v.account, () => null).then((a) => {
    if (asked.get(s.id) === key) keep(s.id, a);
  });
}

/** The one button that moves the session to a. */
export function moveButton(s, a) {
  const b = button(`Move to ${a.label}`, {
    size: 'sm', kind: 'primary', title: ['The session goes on there at once, with its conversation and its queue.', moveTerms(a.provider)].filter(Boolean).join(' '),
    onclick: () => busy(b, async () => {
      try {
        data.sessions.upsert(await api.sessions.move(s.id, a.id));
      } catch (err) {
        asked.delete(s.id); // the account may be full by now
        lookForFree(data.sessions.get(s.id) || s);
        throw err;
      }
    }).catch(() => {}),
  });
  return b;
}
