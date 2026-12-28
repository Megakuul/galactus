// Changing and removing an idea no agent has started on yet.

import { h } from '../core/dom.js';
import * as api from '../core/api.js';
import * as data from '../core/data.js';
import { button, iconButton, busy, toast, sheet, confirm, autoGrow, submitOnCtrlEnter } from '../ui/kit.js';
import { attachments, dropZone, ideaFiles, settleFiles } from '../ui/attach.js';
import { editFailed, ideaChanged } from '../lib/auto-ideas.js';
import { waitingOn } from '../lib/after.js';
import { afterPicker, waitsSig } from './idea-after.js';

/** The server keeps an idea from starting by itself for 10 minutes after it last heard of the editor. */
const STILL_OPEN_MS = 2 * 60_000;

/** The buttons on the row of an idea that waits. */
export function ideaButtons(idea) {
  const edit = iconButton('edit', 'Edit idea', { small: true, onclick: () => busy(edit, () => editIdea(idea)) });
  const drop = iconButton('trash', 'Remove idea', { small: true, onclick: () => busy(drop, () => removeIdea(idea)) });
  return [edit, drop];
}

/** What of an idea its row shows besides its place, for the keys of a list. */
export const ideaSig = (idea) => JSON.stringify([idea.text, (idea.files || []).map((f) => f.name), idea.after || [], waitsSig(idea)]);

async function removeIdea(idea) {
  const files = (idea.files || []).length;
  const behind = waitingOn(idea.id, data.ideas.value).length;
  const ok = await confirm({
    title: 'Remove this idea?', message: h('span', { class: 'idea-row-text clamp-3' }, idea.text),
    detail: `It is deleted for good${files ? ', with what is attached to it' : ''}. No agent has started on it.${behind ? ` ${behind === 1 ? 'One idea waits' : `${behind} ideas wait`} for it and will not any more.` : ''}`, confirmLabel: 'Remove', danger: true,
  });
  if (!ok) return;
  try {
    await api.ideas.remove(idea.id);
  } catch (err) {
    if (err.status !== 404) throw err.status === 409 ? new Error('An agent has started on this idea meanwhile. Stop its session instead.') : err;
  }
  data.ideas.remove(idea.id);
  toast('Idea removed.', { tone: 'ok' });
}

async function editIdea(idea) {
  // First, so that it does not start under the user's hands.
  try {
    await api.ideas.editing(idea.id, true);
  } catch (err) {
    data.refresh('ideas');
    throw new Error(editFailed(err, true));
  }
  let draft = null;
  const saved = await (async () => {
    for (;;) {
      const done = await editor(idea, draft, (d) => { draft = d; });
      if (done || !draft) return done;
      if (await confirm({ title: 'Discard your changes?', message: 'The idea stays as it was.', confirmLabel: 'Discard', cancelLabel: 'Keep editing', danger: true })) {
        settleFiles(draft.files.filter((f) => !f.ref.startsWith('idea:')));
        return false;
      }
    }
  })();
  api.ideas.editing(idea.id, false).then(() => data.refresh('autoIdeas')).catch(() => { /* it lapses by itself */ });
  if (saved) toast('Idea changed.', { tone: 'ok' });
}

/** Resolves to true once it is saved. onLeft gets what was typed when the window closes without that, null when nothing was changed. */
function editor(idea, draft, onLeft) {
  const text = h('textarea', { class: 'textarea idea-text', rows: 4, autofocus: true, aria: { label: 'Idea' } });
  text.value = draft ? draft.text : idea.text;
  autoGrow(text, 420);
  const err = h('div');
  const save = h('button', { class: 'btn btn-primary', type: 'submit', disabled: true }, 'Save');
  const files = attachments({ small: true, onchange: () => ready() });
  const after = afterPicker({ projectID: idea.project_id, ideaID: idea.id, ids: draft ? draft.after : idea.after, onchange: () => ready() });
  const changed = () => ideaChanged(idea, text.value, files.refs(), after.ids());
  const ready = () => { save.disabled = !text.value.trim() || files.pending() || !changed(); };
  files.pasteFrom(text);
  files.put(draft ? draft.files : ideaFiles(idea));
  text.addEventListener('input', ready);
  submitOnCtrlEnter(text);

  const failed = (e) => {
    const id = data.ideas.get(idea.id)?.session_id;
    err.replaceChildren(h('p', { class: 'inline-error', role: 'alert' }, editFailed(e)), ...(e.status === 409 && id ? [button('Open session', { size: 'sm', href: `/sessions/${id}`, external: true })] : []));
  };
  const still = () => { if (!document.hidden) api.ideas.editing(idea.id, true).catch((e) => { if (e.status === 409 || e.status === 404) failed(e); }); };
  const timer = setInterval(still, STILL_OPEN_MS);
  document.addEventListener('visibilitychange', still);

  let done = false;
  return sheet({
    title: 'Edit idea',
    onClose: () => {
      clearInterval(timer);
      document.removeEventListener('visibilitychange', still);
      if (done) files.clear();
      else onLeft(changed() ? { text: text.value, files: files.take(), after: after.ids() } : null);
    },
  }, (close) => {
    const form = h('form', { class: 'idea-form' }, text, files.el, after.el,
      h('div', { class: 'idea-bar' }, files.button, files.input, after.button, h('span', { class: 'grow' }), button('Cancel', { kind: 'ghost', onclick: () => close() }), save), err);
    form.addEventListener('submit', (e) => {
      e.preventDefault();
      if (save.disabled) return;
      busy(save, async () => {
        err.replaceChildren();
        try {
          data.ideas.upsert(await api.ideas.edit(idea.id, text.value.trim(), files.refs(), after.ids()));
        } catch (e2) {
          if (e2.status === 409) await data.refresh('ideas').catch(() => {});
          failed(e2);
          return;
        }
        done = true;
        close(true);
      });
    });
    dropZone(form, files.add);
    ready();
    return form;
  });
}
