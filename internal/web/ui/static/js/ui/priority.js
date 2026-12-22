// The flag that shows and changes the priority of something that waits.

import { h, icon } from '../core/dom.js';
import { menu, toastError } from './kit.js';
import { PRIORITIES, priorityLabel } from '../lib/priority.js';

/** set(priority) stores the choice and returns a promise. */
export function priorityFlag(value, set) {
  const label = `Priority: ${priorityLabel(value).toLowerCase()}`;
  const b = h('button', { class: `prio-flag${value ? ` is-${value}` : ''}`, type: 'button', title: label, aria: { label } }, icon('flag'));
  b.addEventListener('click', () => menu(b, PRIORITIES.map((p) => ({
    icon: p.value === (value || '') ? 'check' : 'flag', label: p.label, hint: p.hint,
    run: async () => { try { await set(p.value); } catch (err) { toastError(err); } },
  })), { title: 'Priority' }));
  return b;
}
