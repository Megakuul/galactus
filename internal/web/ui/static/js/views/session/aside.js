// The side window of a session: questions asked of a copy of the
// conversation or, where the agent's CLI cannot make one, of a new
// conversation that reads Galactus's record of the session. Either can read
// the working tree, but cannot change it; the session itself is neither
// interrupted nor told. Follow-ups stay in the window, and closing it throws
// all of it away.

import { h, icon } from '../../core/dom.js';
import * as api from '../../core/api.js';
import { answerView, questionBubble } from '../../ui/answer.js';
import { askUntilAnswered } from '../../lib/chat.js';
import * as ambience from '../../ui/ambience.js';
import { iconButton, autoGrow } from '../../ui/kit.js';
import { attachments, dropZone, sentFiles, settleFiles } from '../../ui/attach.js';

/**
 * @param {string} sessionID
 * @param {{copies?: () => boolean, onClose?: () => void}} opts
 *   copies: whether the session's CLI can copy its conversation
 */
export function createAside(sessionID, { copies = () => true, onClose } = {}) {
  let asideID = '';      // the copy at the server, once the first question got through
  let abort = null;      // set while an answer is being written
  let open = false;

  const thread = h('div', { class: 'aside-thread', role: 'log', aria: { label: 'Side questions', live: 'polite' } });
  const intro = () => h('div', { class: 'aside-intro' },
    h('p', null, copies()
      ? 'Ask anything about what is going on here. The answer comes from a copy of this conversation as it stands when you ask first.'
      : 'Ask anything about what is going on here. This agent\'s CLI cannot copy a conversation, so a new one answers. It reads everything that was said and done here so far.'),
    h('ul', null,
      h('li', null, 'The agent keeps working and never sees these questions.'),
      h('li', null, 'It can read files but cannot change anything.'),
      h('li', null, 'Follow-up questions stay in this window. Closing it discards them.')),
    h('p', { class: 'faint' }, 'Answers use the session\'s account.'));
  const input = h('textarea', { class: 'aside-input', rows: '1', placeholder: 'Ask about this session…', aria: { label: 'Side question' }, enterkeyhint: 'send' });
  autoGrow(input, 140);
  const files = attachments({ small: true, onchange: () => { sendBtn.disabled = files.pending(); } });
  files.pasteFrom(input);
  const sendBtn = h('button', { class: 'icon-btn aside-send', type: 'button', title: 'Ask', aria: { label: 'Ask' } }, icon('send'));
  const stopBtn = h('button', { class: 'icon-btn aside-stop', type: 'button', title: 'Stop this answer', aria: { label: 'Stop this answer' }, hidden: true }, icon('stop'));
  const freshBtn = iconButton('refresh', 'Start over from the session as it is now', { small: true, onclick: () => reset(true) });
  const closeBtn = iconButton('x', 'Close and discard', { small: true, onclick: () => close() });
  const el = h('section', { class: 'aside-win', hidden: true, aria: { label: 'Side questions' } },
    h('header', { class: 'aside-head' },
      h('span', { class: 'aside-ic' }, icon('message')),
      h('div', { class: 'grow' }, h('div', { class: 'aside-title' }, 'Side questions'), h('div', { class: 'xs faint' }, 'Not part of the session')),
      freshBtn, closeBtn),
    thread,
    files.el,
    h('div', { class: 'aside-box' }, files.button, files.input, input, stopBtn, sendBtn));
  dropZone(el, files.add);
  thread.append(intro());

  const busy = (on) => {
    ambience.working('aside', on);
    sendBtn.hidden = on;
    stopBtn.hidden = !on;
    freshBtn.disabled = on;
  };
  const toEnd = () => { thread.scrollTop = thread.scrollHeight; };

  // Forgets the copy at the server. Best effort: the session also drops its
  // copies when it ends.
  function discard() {
    if (abort) abort.abort();
    const id = asideID;
    asideID = '';
    if (id) api.sessions.closeAside(sessionID, id).catch(() => {});
  }

  function reset(focus) {
    discard();
    thread.replaceChildren(intro());
    if (focus) input.focus();
  }

  async function ask() {
    const text = input.value.trim();
    if (!text && !abort) { input.focus(); return; }
    if (abort || files.pending()) return;
    const sent = files.take();
    input.value = '';
    input.dispatchEvent(new Event('input'));
    thread.querySelector('.aside-intro')?.remove();
    const view = () => answerView(asideID ? 'Thinking…' : copies() ? 'Copying the conversation…' : 'Reading the session…', toEnd);
    let answer = view();
    thread.append(questionBubble(text, sentFiles(sent)), answer.el);
    toEnd();
    busy(true);
    const ctl = new AbortController();
    abort = ctl;
    let failure = null;
    try {
      // The first question makes the copy, so only a later one has it.
      const copy = asideID;
      await askUntilAnswered((onEvent) => api.sessions.aside(sessionID, text, copy, sent.map((f) => f.ref), onEvent, { signal: ctl.signal }), (ev) => {
        if (ev.aside) asideID = ev.aside;
        answer.event(ev);
      }, {
        pause: (ms) => api.pause(ms, ctl.signal),
        restart: () => { const next = view(); answer.el.replaceWith(next.el); answer = next; },
      });
    } catch (err) { failure = err; }
    if (abort === ctl) abort = null;
    if (failure && failure.status && !input.value) {
      // Refused: nothing was asked, so the question goes back to the box.
      files.put(sent);
      input.value = text;
      input.dispatchEvent(new Event('input'));
    } else settleFiles(sent);
    answer.finish(failure, 'The question could not be asked.');
    busy(false);
    toEnd();
    if (open) input.focus();
  }

  input.addEventListener('keydown', (e) => {
    if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) { e.preventDefault(); ask(); }
    else if (e.key === 'Escape') { e.stopPropagation(); if (!input.value) close(); }
  });
  sendBtn.addEventListener('click', ask);
  stopBtn.addEventListener('click', () => abort && abort.abort());

  function show() {
    open = true;
    el.hidden = false;
    input.focus();
  }

  function close() {
    if (!open) return;
    open = false;
    el.hidden = true;
    reset(false);
    files.clear();
    if (onClose) onClose();
  }

  // Leaving the page must not leave the copy behind.
  const onHide = () => { if (asideID) api.sessions.closeAside(sessionID, asideID, { keepalive: true }).catch(() => {}); };
  window.addEventListener('pagehide', onHide);

  return {
    el,
    isOpen: () => open,
    toggle: () => (open ? close() : show()),
    open: show,
    close,
    dispose() { window.removeEventListener('pagehide', onHide); discard(); files.clear(); el.remove(); },
  };
}
