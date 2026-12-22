// Moving a session to another subscription or agent (requirement R2.4/R2.5):
// says what will happen before it happens, and lands in the new session.

import { h, icon } from '../../core/dom.js';
import * as api from '../../core/api.js';
import * as data from '../../core/data.js';
import { agentLabel, isZeroTime } from '../../lib/format.js';
import { sheet, busy, toast, avatar, pill, countdown, note, empty, button } from '../../ui/kit.js';

/** Whether an account can take work now, and why not. */
export function accountState(a, now = Date.now()) {
  const u = a.usage || {};
  if (a.disabled) return { usable: false, label: 'Disabled', tone: 'muted' };
  if (!isZeroTime(u.limited_until) && new Date(u.limited_until).getTime() > now) return { usable: false, label: 'Limited', tone: 'warning', until: u.limited_until };
  if (u.window_percent >= 100) return { usable: false, label: 'Window used up', tone: 'warning', until: u.window_resets };
  return { usable: true, label: u.window_percent >= 0 ? `${Math.round(100 - u.window_percent)}% left` : 'Usage unknown', tone: u.window_percent >= 80 ? 'warning' : 'ok' };
}

/**
 * A list of accounts to choose one from, with what is left on each.
 * @param {Array} accounts
 * @param {{value?: string, auto?: string, onchange: (id: string) => void}} opts
 *   auto: label of an extra first option with the value ''.
 */
export function accountPicker(accounts, { value = '', auto, onchange }) {
  const el = h('div', { class: 'pick', role: 'radiogroup', aria: { label: 'Account' } });
  const opts = [];
  const add = (id, content, disabled) => {
    const b = h('button', { class: 'pick-item', type: 'button', role: 'radio', disabled, dataset: { value: id } }, content, h('span', { class: 'pick-check' }, icon('check')));
    b.addEventListener('click', () => { el.set(id); onchange(id); });
    opts.push(b);
    el.append(b);
  };
  if (auto) add('', [h('span', { class: 'pick-ic' }, icon('bolt')), h('div', { class: 'grow' }, h('div', { class: 'pick-title' }, 'Automatic'), h('div', { class: 'pick-sub' }, auto))], false);
  for (const a of accounts) {
    const st = accountState(a);
    add(a.id, [avatar(a.provider, { small: true }),
      h('div', { class: 'grow' }, h('div', { class: 'pick-title truncate' }, a.label || a.id), h('div', { class: 'pick-sub' }, agentLabel(a.provider), a.usage && a.usage.active_sessions ? ` · ${a.usage.active_sessions} active` : '')),
      st.until && !st.usable ? h('span', { class: 'xs muted' }, 'free in ', countdown(st.until)) : null,
      pill(st.label, st.tone, { dot: false })], a.disabled);
  }
  el.set = (v) => {
    el.value = v;
    for (const b of opts) b.setAttribute('aria-checked', String(b.dataset.value === v));
  };
  el.set(value);
  return el;
}

export function openHandoff(session, ctx) {
  data.need('accounts').catch(() => {});
  return sheet({ title: 'Hand off this session', size: 'wide' }, (close) => {
    const others = data.accounts.value.filter((a) => a.id !== session.account_id);
    if (!others.length) {
      return { body: empty('accounts', 'No other account', 'A hand-off moves the work to another subscription. Add one first.', button('Accounts', { href: '/accounts', kind: 'primary' }), { compact: true }) };
    }
    let chosen = (others.find((a) => accountState(a).usable) || others[0]).id;
    const err = h('div');
    const ok = h('button', { class: 'btn btn-primary', type: 'button' }, icon('handoff'), 'Hand off');
    const warn = h('div');
    const paint = () => {
      const a = data.accounts.get(chosen);
      const st = a ? accountState(a) : null;
      warn.replaceChildren(...(a && !st.usable ? [note(`${a.label} cannot take work right now (${st.label.toLowerCase()}). The new session would wait.`, { tone: 'warning', icon: 'alert' })] : []));
    };
    ok.addEventListener('click', () => busy(ok, async () => {
      const next = await api.sessions.handoff(session.id, chosen);
      data.sessions.upsert(next);
      close();
      toast({ title: 'Handed off', body: `Continues as “${data.sessionTitle(next)}” on ${agentLabel(next.agent)}.` }, { tone: 'ok' });
      ctx.navigate(`/sessions/${next.id}`);
    }, err));
    const picker = accountPicker(others, { value: chosen, onchange: (id) => { chosen = id; paint(); } });
    paint();
    return {
      body: [
        h('ol', { class: 'steps' },
          h('li', null, h('b', null, 'Memory is brought up to date.'), ' The current agent is asked to write what it knows into the project memory (IDEA, REQUIREMENTS, STATUS, DECISIONS).'),
          h('li', null, h('b', null, 'This session is closed.'), ' Its conversation stays readable.'),
          h('li', null, h('b', null, 'A new session starts on the account you pick,'), ' on the same branch and working tree. It rebuilds its context from the memory files and the repository, not from this transcript, and you are taken there.')),
        h('div', { class: 'label pick-label' }, 'Continue on'),
        picker, warn, err,
      ],
      foot: [h('button', { class: 'btn btn-ghost', type: 'button', onclick: () => close() }, 'Cancel'), ok],
    };
  });
}
