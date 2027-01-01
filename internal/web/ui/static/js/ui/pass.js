// Whose a question is, and handing it to somebody else: on Home, in the
// session and in its side panel.

import { h, icon, mount } from '../core/dom.js';
import * as api from '../core/api.js';
import * as data from '../core/data.js';
import { me, mayUse } from '../core/me.js';
import { EVERYONE, initials, roleLabel } from '../lib/access.js';
import { isFor, passTo } from '../lib/concerns.js';
import { button, busy, errorBox, sheet, skeleton, toast, toastError } from './kit.js';

const userName = (id) => data.users.get(id)?.name || 'Somebody';

/** Changes when passNote or passButton would look different. */
export const passSig = (q) => [q.for, q.passed_by, q.pass_note, data.forName(q.for), q.passed_by && userName(q.passed_by), data.hasOthers()].join('|');

/** Says whom a question is for and what was said when it was passed on; null when it simply is the user's. */
export function passNote(q) {
  const name = data.forName(q.for);
  const by = q.passed_by && q.passed_by !== q.for ? (q.passed_by === me.value?.id ? 'you' : userName(q.passed_by)) : '';
  if (!name && !by) return null;
  const line = name ? [h('b', null, `For ${name}`), by ? `, passed on by ${by}` : null]
    : q.for === EVERYONE ? [h('b', null, by === 'you' ? 'You asked' : `${by} asks`), ' whoever knows'] : [h('b', null, by), ' passed this to you'];
  return h('div', { class: 'pass-note' },
    h('span', { class: 'user-mark', 'aria-hidden': 'true' }, name || by !== 'you' ? initials(name || by) : icon('user')),
    h('div', { class: 'grow' }, h('div', { class: 'small' }, line), q.pass_note ? h('div', { class: 'pass-said' }, q.pass_note) : null));
}

/** Passes the user's question on, or takes over somebody else's; null where there is nobody else. */
export function passButton(q) {
  if (!data.hasOthers() || !mayUse('project', q.project_id)) return null;
  if (isFor(q.for, me.value)) return button('Pass on', { size: 'sm', kind: 'ghost', icon: 'handoff', onclick: () => openPass(data.questions.get(q.id) || q) });
  return button('Take over', { size: 'sm', onclick: () => takeOver(data.questions.get(q.id) || q) });
}

/** Both in one row, for cards that have no place of their own for them. It keeps up by paint(q). */
export function passRow(q) {
  const el = h('div', { class: 'pass-row' });
  el.paint = (now) => {
    const sig = passSig(now);
    if (el.dataset.sig === sig) return;
    el.dataset.sig = sig;
    el.classList.toggle('is-theirs', !isFor(now.for, me.value));
    mount(el, passNote(now) || h('span', { class: 'grow' }), passButton(now));
    el.hidden = el.children.length < 2 && !el.querySelector('.pass-note');
  };
  el.paint(q);
  return el;
}

export function takeOver(q) {
  return data.passQuestion(q, me.value.id).then(() => toast('The question is yours now.', { tone: 'ok' }), toastError);
}

/** Who should answer? One press on a name sends it, with a word if there is one. */
export function openPass(q) {
  return sheet({ title: 'Pass the question on', focus: false }, (close) => {
    const said = h('textarea', { class: 'textarea', rows: 2, maxlength: 500, placeholder: 'A word with it, if you like: why them?', aria: { label: 'A word with it' } });
    const err = h('div');
    const host = h('div', { class: 'list boxed' }, skeleton({ rows: 2 }));
    const send = (row, to, name) => busy(row, async () => {
      await data.passQuestion(q, to, said.value.trim());
      close();
      toast(to === EVERYONE ? 'Everyone who can answer was asked.' : `Passed on to ${name}.`, { tone: 'info', action: { label: 'Undo', run: () => { const now = data.questions.get(q.id); if (now) takeOver(now); } } });
    }, err);
    const person = (to, name, hint, mark) => {
      const row = h('button', { class: 'row pass-person', type: 'button' }, h('span', { class: 'user-mark', 'aria-hidden': 'true' }, mark), h('div', { class: 'row-body' }, h('div', { class: 'row-title' }, name), h('div', { class: 'row-sub' }, hint)), icon('chevron-right'));
      row.addEventListener('click', () => send(row, to, name));
      return row;
    };
    const load = () => api.questions.people(q.id).then((people) => {
      const list = passTo(people, q).filter((u) => u.id !== me.value?.id);
      mount(host, list.map((u) => person(u.id, u.name, roleLabel(u.role), initials(u.name))),
        list.length > 1 || (list.length && q.for !== EVERYONE) ? person(EVERYONE, 'Whoever knows', 'Ask everyone, first answer counts', icon('accounts')) : null,
        list.length ? null : h('p', { class: 'small muted pass-nobody' }, 'Nobody else can answer questions of this project. Share it with somebody first, in its settings.'));
    }).catch((e) => mount(host, errorBox(e, load)));
    load();
    return h('div', { class: 'pass' }, h('blockquote', { class: 'pass-question clamp-3' }, q.text), said, host, err,
      h('p', { class: 'xs faint' }, 'It leaves your list, and they are notified. You can take it back until it is answered.'));
  });
}
