// Which ideas have to be done before another one: choosing them, the line that
// says so, and the question before one is started early.

import { h, icon, mount as render } from '../core/dom.js';
import * as data from '../core/data.js';
import { button, confirm, menu } from '../ui/kit.js';
import { canWaitFor, ideaTitle, waitsFor, waitsText } from '../lib/after.js';

const waits = (idea) => waitsFor(idea, data.ideas.value, data.finished.value);

/** The line on an idea's row, null when it waits for nothing. */
export function waitsLine(idea) {
  const text = waitsText(waits(idea));
  return text ? h('div', { class: 'idea-waits' }, icon('link'), h('span', null, text)) : null;
}

/** Changes whenever waitsLine would say something else. */
export const waitsSig = (idea) => waitsText(waits(idea));

/** Asks before an idea starts ahead of those it waits for. Resolves to false when it is not to. */
export async function mayStartEarly(ideaID) {
  await data.need('ideas').catch(() => {});
  const idea = data.ideas.get(ideaID);
  if (!idea?.after?.length || idea.session_id) return true;
  await data.needFinished().catch(() => {});
  const list = waits(idea);
  if (!list.length) return true;
  return confirm({ title: 'Start before the others?', message: `${waitsText(list)}.`, detail: 'The session works from what is on the default branch now, without what those bring.', confirmLabel: 'Start anyway' });
}

/**
 * Chooses the ideas that come first. `button` goes into a bar, `el` shows the
 * choice. It has nothing to offer in a project without other ideas.
 */
export function afterPicker({ projectID = '', ideaID = '', ids = [], onchange = () => {} } = {}) {
  let chosen = [...ids];
  let project = projectID;
  const el = h('div', { class: 'chips idea-after', hidden: true });
  const options = () => canWaitFor(data.ideas.value, data.finished.value, project, ideaID).filter((i) => !chosen.includes(i.id));
  const add = button('Do first…', { kind: 'ghost', icon: 'link', title: 'Choose ideas that have to be done before this one', onclick: () => {
    const list = options();
    menu(add, list.length ? list.map((i) => ({ label: ideaTitle(i), hint: i.session_id ? 'started' : '', run: () => set([...chosen, i.id]) })) : [{ label: 'No other open idea in this project', disabled: true, run() {} }], { title: 'What has to be done first?' });
  } });
  const paint = () => {
    el.hidden = !chosen.length;
    render(el, h('span', { class: 'small muted' }, 'After'), chosen.map((id) => {
      const idea = data.ideas.get(id);
      const name = idea ? ideaTitle(idea) : 'an idea you do not see';
      return h('span', { class: 'chip' }, h('span', { class: 'truncate' }, name), h('button', { class: 'chip-x', type: 'button', aria: { label: `Do not wait for ${name}` }, onclick: () => set(chosen.filter((x) => x !== id)) }, icon('x')));
    }));
  };
  const set = (next) => { chosen = next; paint(); onchange(); };
  // Which ideas are done follows from all of these.
  data.needFinished().catch(() => {});
  paint();
  return {
    el, button: add, set,
    ids: () => [...chosen],
    /** Another project has other ideas. */
    project(id) { if (id !== project) { project = id; if (chosen.length) set([]); } },
  };
}
