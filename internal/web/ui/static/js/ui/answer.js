// An answer being written, for the small question windows (side questions of
// a session, the project chat). Both servers stream the same events:
// {delta}, {step}, {text}, {error}, {done}.

import { h, icon } from '../core/dom.js';
import { markdown, setMarkdown } from './content.js';

/** What went wrong, under an answer. */
export const answerProblem = (text) => h('div', { class: 'aside-err' }, icon('alert-circle'), h('span', null, text));

/** A question as the user wrote it. */
export const questionBubble = (text) => h('div', { class: 'aside-q' }, text);

/** A finished answer. */
export function answerDone(text, problem) {
  return h('div', { class: 'aside-a' }, text ? markdown(text, { cls: 'md' }) : null, problem ? answerProblem(problem) : null);
}

/**
 * @param {string} waiting what to say until the first event
 * @param {() => void} onpaint after every change of the text
 */
export function answerView(waiting, onpaint) {
  const step = h('div', { class: 'aside-step' }, h('span', { class: 'orbit is-live' }), h('span', null, waiting));
  const box = markdown('', { cls: 'md is-streaming' });
  const el = h('div', { class: 'aside-a' }, box, step);
  let done = '';     // finished pieces of the answer
  let live = '';     // the piece being written
  let failed = '';
  const paint = () => { setMarkdown(box, done + (done && live ? '\n\n' : '') + live); onpaint(); };
  return {
    el,
    event(ev) {
      if (ev.delta) { live += ev.delta; step.lastChild.textContent = 'Writing…'; paint(); }
      if (ev.text) { done += (done ? '\n\n' : '') + ev.text; live = ''; paint(); }
      if (ev.step) step.lastChild.textContent = ev.step;
      if (ev.error) failed = ev.error;
    },
    /** Ends the answer; err is what the request failed with, if it did. */
    finish(err, fallback) {
      if (err && err.name === 'AbortError') failed = done || live ? '' : 'Stopped.';
      else if (err) failed = err.message || fallback;
      box.classList.remove('is-streaming');
      step.remove();
      if (live) { done += (done ? '\n\n' : '') + live; live = ''; paint(); }
      if (failed) el.append(answerProblem(failed));
      else if (!done) el.append(answerProblem('No answer came back.'));
      onpaint();
    },
  };
}
