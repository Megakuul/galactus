// The passkey confirmation the server asks for before actions that cannot
// be undone or that change who can log in. api.js calls this when a request
// is refused with "reauth_required" and repeats the request afterwards.

import { h, icon } from '../core/dom.js';
import { confirmPresence } from '../core/auth.js';
import { sheet, busy } from './kit.js';

let pending = null;

/** Resolves once confirmed; rejects when the user backs out. */
export function requestReauth() {
  // Several refused requests at once share one confirmation.
  if (pending) return pending;
  pending = sheet({ title: 'Confirm it is you' }, (close) => {
    const err = h('div');
    // The ceremony starts from this button so that it has the user gesture
    // browsers require for a passkey prompt.
    const ok = h('button', { class: 'btn btn-primary', type: 'button', autofocus: true }, icon('fingerprint'), 'Confirm with passkey');
    ok.addEventListener('click', () => busy(ok, async () => { await confirmPresence(); close(true); }, err));
    return {
      body: [
        h('p', null, 'This action needs a fresh confirmation with one of your passkeys.'),
        h('p', { class: 'muted small' }, 'Galactus asks again for things that cannot be undone or that change who can log in, even while you are logged in. The confirmation is good for a few minutes.'),
        err,
      ],
      foot: [h('button', { class: 'btn btn-ghost', type: 'button', onclick: () => close(false) }, 'Cancel'), ok],
    };
  }).then((confirmed) => {
    pending = null;
    if (!confirmed) throw new Error('Not confirmed: the action was not carried out.');
  }, (err) => { pending = null; throw err; });
  return pending;
}
