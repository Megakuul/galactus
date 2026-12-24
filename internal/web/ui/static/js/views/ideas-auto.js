// Ideas that start by themselves: the bar that says so, its settings, and
// the line and button on each idea.

import { h, icon, mount as render } from '../core/dom.js';
import * as api from '../core/api.js';
import * as data from '../core/data.js';
import { can } from '../core/me.js';
import { autoText, autoSummary, waitText } from '../lib/auto-ideas.js';
import { button, busy, toast, sheet, setting, field, toggle, select, slider } from '../ui/kit.js';

const of = (idea) => {
  const st = data.autoIdeas.value;
  if (idea.session_id || !st || !st.settings.enabled) return null;
  // The idea itself is newer than the last answer about it.
  if (idea.hold) return { state: 'held' };
  const a = st.ideas.find((x) => x.idea_id === idea.id);
  return a && a.state !== 'held' ? a : null;
};

/** The line under an idea; null when there is nothing to say. */
export function autoLine(idea) {
  const text = autoText(of(idea));
  return text ? h('span', null, ` · ${text}`) : null;
}

/** Changes whenever autoLine or holdButton would draw something else. */
export const autoSig = (idea) => `${autoText(of(idea))}|${Boolean(idea.hold)}|${Boolean(data.autoIdeas.value?.settings.enabled)}`;

export function holdButton(idea) {
  if (!data.autoIdeas.value?.settings.enabled) return null;
  const b = button(idea.hold ? 'Let it start' : 'Keep for later', { size: 'sm', kind: 'ghost' });
  b.addEventListener('click', () => busy(b, async () => { data.ideas.upsert(await api.ideas.hold(idea.id, !idea.hold)); }));
  return b;
}

function openSettings() {
  const v = { ...data.autoIdeas.value.settings };
  const waits = [0, 15, 60, 240, 720, 1440, 4320, 10080];
  if (!waits.includes(v.wait_minutes)) waits.push(v.wait_minutes);
  const wait = select(waits.sort((a, b) => a - b).map((m) => ({ value: String(m), label: m ? waitText(m) : 'Start at once' })), String(v.wait_minutes), { 'aria-label': 'Wait before starting' });
  wait.addEventListener('change', () => { v.wait_minutes = Number(wait.value); });
  const parallel = select([{ value: '0', label: 'As many as fit' }, ...Array.from({ length: 8 }, (_, i) => ({ value: String(i + 1), label: i ? `At most ${i + 1}` : 'One' }))], String(v.max_parallel), { 'aria-label': 'Ideas worked on at once' });
  parallel.addEventListener('change', () => { v.max_parallel = Number(parallel.value); });
  return sheet({ title: 'Start ideas automatically' }, (close) => {
    const save = button('Save', { kind: 'primary' });
    save.addEventListener('click', () => busy(save, async () => {
      data.autoIdeas.set(await api.ideas.setAuto(v));
      toast(v.enabled ? 'Ideas start by themselves.' : 'Ideas wait for you.', { tone: 'ok' });
      close();
    }));
    return {
      body: [
        setting('Start ideas by themselves', 'Those in a project, by priority and then oldest first, each in a session of its own that ends in a pull request or a question to you. This includes ideas that are already written down.', toggle(v.enabled, (on) => { v.enabled = on; }, 'Start ideas by themselves')),
        field('Wait first', wait, 'How long an idea rests after you wrote it down.'),
        field('At the same time', parallel, 'How many of these sessions work at once. One more starts beside others only while the allowance covers them all and your machines have room.'),
        h('div', { class: 'field' }, h('div', { class: 'setting-title' }, 'Keep free for you'),
          slider({ min: 0, max: 90, step: 5, value: v.reserve_percent, unit: '%', label: 'Keep free for you', onchange: (n) => { v.reserve_percent = n; } }),
          h('p', { class: 'field-hint' }, 'Nothing starts on an account with less than this left. The reserve shrinks towards each reset, of the short window and of the week, because what is left then is lost. A session that already runs is not stopped.')),
      ],
      foot: save,
    };
  });
}

/** The bar; keeps itself and data.autoIdeas current while the scope lives. */
export function autoIdeasBar(s) {
  const el = h('div', { class: 'idea-auto', hidden: true });
  const paint = () => {
    const st = data.autoIdeas.value;
    el.hidden = !st;
    if (!st) return;
    render(el, icon('hourglass'), h('span', { class: 'grow' }, autoSummary(st)), !can('settings.manage') ? null : button(st.settings.enabled ? 'Change' : 'Set up', { size: 'sm', kind: 'ghost', onclick: openSettings }));
  };
  s.on(data.autoIdeas, paint);
  paint();
  // Where an idea stands follows from ideas, sessions, usage and the clock.
  let timer = null;
  const soon = () => { if (!timer) timer = setTimeout(() => { timer = null; data.refresh('autoIdeas'); }, 1000); };
  for (const c of [data.ideas, data.sessions, data.accounts]) s.on(c, soon);
  const every = setInterval(soon, 60_000);
  s.add(() => { clearTimeout(timer); clearInterval(every); });
  data.need('autoIdeas').catch(() => {});
  return el;
}
