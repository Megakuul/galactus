// The side window of a session: questions asked of a copy of the
// conversation. The copy knows everything said so far and can read the
// working tree, but cannot change it; the session itself is neither
// interrupted nor told. Follow-ups stay in the copy, and closing the window
// throws the copy away.

import { h, icon } from '../../core/dom.js';
import * as api from '../../core/api.js';
import { markdown, setMarkdown } from '../../ui/content.js';
import { iconButton, autoGrow } from '../../ui/kit.js';

export function createAside(sessionID, { onClose } = {}) {
  let asideID = '';      // the copy at the server, once the first question got through
  let abort = null;      // set while an answer is being written
  let open = false;

  const thread = h('div', { class: 'aside-thread', role: 'log', aria: { label: 'Side questions', live: 'polite' } });
  const intro = h('div', { class: 'aside-intro' },
    h('p', null, 'Ask anything about what is going on here. The answer comes from a copy of this conversation as it stands when you ask first.'),
    h('ul', null,
      h('li', null, 'The agent keeps working and never sees these questions.'),
      h('li', null, 'The copy can read files but cannot change anything.'),
      h('li', null, 'Follow-up questions stay in the copy. Closing this window discards it.')),
    h('p', { class: 'faint' }, 'Answers use the session\'s account.'));
  const input = h('textarea', { class: 'aside-input', rows: '1', placeholder: 'Ask about this session…', aria: { label: 'Side question' }, enterkeyhint: 'send' });
  autoGrow(input, 140);
  const sendBtn = h('button', { class: 'icon-btn aside-send', type: 'button', title: 'Ask', aria: { label: 'Ask' } }, icon('send'));
  const stopBtn = h('button', { class: 'icon-btn aside-stop', type: 'button', title: 'Stop this answer', aria: { label: 'Stop this answer' }, hidden: true }, icon('stop'));
  const freshBtn = iconButton('refresh', 'Start over from the conversation as it is now', { small: true, onclick: () => reset(true) });
  const closeBtn = iconButton('x', 'Close and discard', { small: true, onclick: () => close() });
  const el = h('section', { class: 'aside-win', hidden: true, aria: { label: 'Side questions' } },
    h('header', { class: 'aside-head' },
      h('span', { class: 'aside-ic' }, icon('message')),
      h('div', { class: 'grow' }, h('div', { class: 'aside-title' }, 'Side questions'), h('div', { class: 'xs faint' }, 'Not part of the session')),
      freshBtn, closeBtn),
    thread,
    h('div', { class: 'aside-box' }, input, stopBtn, sendBtn));
  thread.append(intro);

  const busy = (on) => {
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
    thread.replaceChildren(intro);
    if (focus) input.focus();
  }

  async function ask() {
    const text = input.value.trim();
    if (!text || abort) return;
    input.value = '';
    input.dispatchEvent(new Event('input'));
    intro.remove();
    const step = h('div', { class: 'aside-step' }, h('span', { class: 'orbit is-live' }), h('span', null, asideID ? 'Thinking…' : 'Copying the conversation…'));
    const box = markdown('', { cls: 'md is-streaming' });
    const answer = h('div', { class: 'aside-a' }, box, step);
    thread.append(h('div', { class: 'aside-q' }, text), answer);
    toEnd();
    busy(true);
    const ctl = new AbortController();
    abort = ctl;
    let done = '';     // finished pieces of the answer
    let live = '';     // the piece being written
    let failed = '';
    const paint = () => { setMarkdown(box, done + (done && live ? '\n\n' : '') + live); toEnd(); };
    try {
      await api.sessions.aside(sessionID, text, asideID, (ev) => {
        if (ev.aside) asideID = ev.aside;
        if (ev.delta) { live += ev.delta; step.lastChild.textContent = 'Writing…'; paint(); }
        if (ev.text) { done += (done ? '\n\n' : '') + ev.text; live = ''; paint(); }
        if (ev.step) step.lastChild.textContent = ev.step;
        if (ev.error) failed = ev.error;
      }, { signal: ctl.signal });
    } catch (err) {
      if (err && err.name === 'AbortError') failed = done || live ? '' : 'Stopped.';
      else failed = (err && err.message) || 'The question could not be asked.';
    }
    if (abort === ctl) abort = null;
    box.classList.remove('is-streaming');
    step.remove();
    if (!done && live) { done = live; live = ''; paint(); }
    if (failed) answer.append(h('div', { class: 'aside-err' }, icon('alert-circle'), h('span', null, failed)));
    else if (!done) answer.append(h('div', { class: 'aside-err' }, icon('alert-circle'), h('span', null, 'No answer came back.')));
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
    dispose() { window.removeEventListener('pagehide', onHide); discard(); el.remove(); },
  };
}
