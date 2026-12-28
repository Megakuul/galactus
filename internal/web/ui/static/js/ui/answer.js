// An answer being written, for the small question windows (side questions of
// a session, the project chat). Both servers stream the same events:
// {delta}, {step}, {text}, {idea}, {error}, {done}.

import { h, icon } from '../core/dom.js';
import { markdown, setMarkdown } from './content.js';

/** What went wrong, under an answer. */
export const answerProblem = (text) => h('div', { class: 'aside-err' }, icon('alert-circle'), h('span', null, text));

/** A question as the user wrote it; files is an element with what was attached. */
export const questionBubble = (text, files = null) => h('div', { class: 'aside-q' }, text, files);

/** What an answer did with an idea: "Added to the ideas · high priority", "Changed · waits for “a”". */
export const ideaDid = (idea) => [idea.change ? 'Changed' : 'Added to the ideas', !idea.change && idea.priority ? `${idea.priority} priority` : '', idea.note || ''].filter(Boolean).join(' · ');

/** An idea the answer added to the project's ideas or changed there. */
const ideaNote = (idea, projectID) => h('a', { class: 'chat-idea', href: `/projects/${encodeURIComponent(projectID)}?tab=ideas` }, icon('bulb'),
  h('span', { class: 'grow' }, h('span', { class: 'chat-idea-head' }, ideaDid(idea)), h('span', { class: 'chat-idea-text clamp-3' }, idea.text)));

/** A finished answer; ideas are those it added or changed. */
export function answerDone(text, problem, ideas = [], projectID = '') {
  return h('div', { class: 'aside-a' }, text ? markdown(text, { cls: 'md' }) : null, ideas.map((i) => ideaNote(i, projectID)), problem ? answerProblem(problem) : null);
}

/**
 * @param {string} waiting what to say until the first event
 * @param {() => void} onpaint after every change of the text
 * @param {string} projectID whose ideas the answer may change
 */
export function answerView(waiting, onpaint, projectID = '') {
  const step = h('div', { class: 'aside-step' }, h('span', { class: 'orbit is-live' }), h('span', null, waiting));
  const box = markdown('', { cls: 'md is-streaming' });
  const el = h('div', { class: 'aside-a' }, box, step);
  let done = '';     // finished pieces of the answer
  let live = '';     // the piece being written
  let failed = '';
  let noted = false; // something was done with an idea
  const paint = () => { setMarkdown(box, done + (done && live ? '\n\n' : '') + live); onpaint(); };
  return {
    el,
    event(ev) {
      if (ev.delta) { live += ev.delta; step.lastChild.textContent = 'Writing…'; paint(); }
      if (ev.text) { done += (done ? '\n\n' : '') + ev.text; live = ''; paint(); }
      if (ev.step) step.lastChild.textContent = ev.step;
      if (ev.idea) { noted = true; el.insertBefore(ideaNote(ev.idea, projectID), step); onpaint(); }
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
      else if (!done && !noted) el.append(answerProblem('No answer came back.'));
      onpaint();
    },
  };
}
