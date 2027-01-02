// "Go on your own": Galactus develops a project further by itself. One switch,
// what it is doing, how it understands the project, and its ideas.

import { h, icon, mount as render } from '../core/dom.js';
import * as api from '../core/api.js';
import * as data from '../core/data.js';
import { can, mayManage, mayUse } from '../core/me.js';
import { needGroups, needState, onwardState, onwardSummary, ownActions, ownBody, ownGroups, ownOutcome, OWN_STATE, PRESETS, presetMeans, presetTitle } from '../lib/onward.js';
import { autoText } from '../lib/auto-ideas.js';
import { markdown } from '../ui/content.js';
import { button, busy, choiceCards, confirm, empty, errorBox, field, note, pill, setting, sheet, skeleton, timeEl, toast, toastError, toggle } from '../ui/kit.js';

/** Asks why, which may stay empty; undefined when the user went back. */
function askWhy({ title, message, label }) {
  const why = h('textarea', { class: 'textarea', rows: 3, maxlength: 1500, placeholder: 'Why (optional)' });
  return sheet({ title }, (close) => ({
    body: [h('p', null, message), field('Why', why, 'Later rounds read it, so it can keep similar ideas away too.')],
    foot: button(label, { kind: 'primary', onclick: () => close({ why: why.value }) }),
  }));
}

export function onwardPanel(panel, project, s) {
  const work = mayUse('project', project.id);
  const manage = mayManage('project', project.id);
  const id = project.id;
  let o = null;
  let sig = '';

  const show = (v) => { o = v; paint(); };
  const run = (btn, f) => busy(btn, async () => { show(await f()); });

  async function flip(on, input) {
    const change = { enabled: on };
    if (on) {
      if (!o.preset) {
        const preset = await choosePreset();
        if (!preset) { input.checked = false; return; }
        change.preset = preset;
      }
      const preset = change.preset || o.preset;
      if (preset === 'build' && !o.wish) {
        change.wish = await askWish('Next');
        if (!change.wish) { input.checked = false; return; }
      }
      const ok = await confirm({
        title: `Let ${project.name} go on by itself?`,
        message: [h('b', null, `${presetTitle(preset)}. `), presetMeans(preset)],
        detail: 'It works only with allowance and machines you have to spare, after your own sessions and ideas. Each change is delivered separately, so you can have a single one undone.',
        confirmLabel: 'Switch on',
      });
      if (!ok) { input.checked = false; return; }
    }
    input.disabled = true;
    try { show(await api.onward.set(id, change)); } catch (err) { toastError(err); input.checked = !on; load(); } finally { input.disabled = false; }
  }

  const choosePreset = () => sheet({ title: 'How should it go on?' }, (close) => ({ body: choiceCards(PRESETS, '', close, { label: 'How it goes on' }) }));

  /** Asks for the wish; '' or undefined when the user went back. */
  function askWish(label) {
    const text = h('textarea', { class: 'textarea', rows: 5, maxlength: 2000, autofocus: true, placeholder: 'Something so my flatmates and I can split costs' });
    text.value = o.wish;
    return sheet({ title: 'What do you want?' }, (close) => {
      const ok = button(label, { kind: 'primary', onclick: () => {
        if (text.value.trim()) { close(text.value.trim()); return; }
        text.focus();
        toast('Write in a few words what you want.');
      } });
      return { body: field('In a few words', text, 'It works out the rest and lists it here, so you can correct what it got wrong.'), foot: ok };
    });
  }

  /** From the next round on; what is being built is finished. */
  async function setPreset(value, cards) {
    const change = { preset: value };
    if (value === 'build') {
      change.wish = await askWish(o.enabled ? 'Build it' : 'Save');
      if (!change.wish) { cards.set(o.preset); return; }
    }
    try {
      show(await api.onward.set(id, change));
      if (o.enabled) toast(`${presetTitle(value)}: from the next round on. What is planned or being built is finished first.`, { tone: 'ok' });
    } catch (err) { toastError(err); cards.set(o.preset); }
  }

  async function changeWish() {
    const wish = await askWish('Save');
    if (!wish || wish === o.wish) return;
    try { show(await api.onward.set(id, { wish })); toast('The next round goes by it.', { tone: 'ok' }); } catch (err) { toastError(err); }
  }

  function editNeed(n) {
    const text = h('textarea', { class: 'textarea', rows: 3, maxlength: 300, autofocus: true });
    text.value = n?.text || '';
    sheet({ title: n ? 'Correct it' : 'What is missing on the list?' }, (close) => {
      const save = button('Save', { kind: 'primary', onclick: () => busy(save, async () => { show(await api.onward.need(id, n?.id, { text: text.value })); close(); }) });
      return { body: field('One thing it should be able to do', text, 'What you write here stands. It is built, and tried before the project counts as finished.'), foot: save };
    });
  }

  function needRow(n) {
    const [label, tone] = needState(n, o.ideas);
    const acts = h('div', { class: 'idea-row-actions' });
    if (work && !n.dropped) acts.append(button('Correct', { size: 'sm', kind: 'ghost', icon: 'edit', onclick: () => editNeed(n) }));
    if (work) {
      const b = button(n.dropped ? 'Put back' : 'Not needed', { size: 'sm', kind: 'ghost', icon: n.dropped ? 'refresh' : 'x' });
      b.addEventListener('click', () => run(b, () => api.onward.need(id, n.id, { dropped: !n.dropped })));
      acts.append(b);
    }
    return h('div', { class: 'idea-row' }, h('div', { class: 'grow' },
      h('div', { class: 'own-title' }, h('span', null, n.text), pill(label, tone, { dot: false }), n.assumed && !n.dropped ? pill('Assumed', 'warning', { dot: false }) : null),
      n.seen && n.seen !== 'new' ? h('div', { class: 'small muted own-found' }, n.seen) : null), acts);
  }

  function wishSections() {
    if (o.preset !== 'build') return [];
    const { list, gone, works } = needGroups(o.needs);
    return [
      section('What you want', manage ? button('Change', { size: 'sm', kind: 'ghost', icon: 'edit', onclick: changeWish }) : null, h('div', { class: 'card own-found' }, o.wish)),
      section(list.length ? `What it takes: ${works} of ${list.length} work` : 'What it takes', work ? button('Add', { size: 'sm', kind: 'ghost', icon: 'plus', onclick: () => editNeed(null) }) : null,
        list.length ? h('p', { class: 'small muted' }, 'It is finished when all of this works. “Assumed” is what you did not say: correct it if it is wrong.') : h('p', { class: 'small muted' }, 'The first round works out here what a finished version has to do.'),
        list.length ? h('div', { class: 'list boxed idea-list' }, list.map(needRow)) : null,
        gone.length ? h('details', { class: 'own-more' }, h('summary', { class: 'small' }, `${gone.length} not needed`), h('div', { class: 'list boxed idea-list' }, gone.map(needRow))) : null),
    ];
  }

  function editDirection() {
    const text = h('textarea', { class: 'textarea', rows: 14, maxlength: 6000 });
    text.value = o.direction.text;
    sheet({ title: 'How it understands the project' }, (close) => {
      const save = button('Save', { kind: 'primary', onclick: () => busy(save, async () => { show(await api.onward.direction(id, text.value)); close(); toast('The next round goes by it.', { tone: 'ok' }); }) });
      return { body: field('What you want, what it should become, and what is out of scope', text, 'Every later round and every idea it builds goes by this text.'), foot: save };
    });
  }

  const actions = {
    refuse: (i) => ['Not wanted', 'x', async () => {
      const at = i.state === 'working' || i.state === 'asking' ? ' Its session is stopped.' : i.state === 'pull-request' ? ' Its pull request stays open on GitHub: close it there.' : '';
      return askWhy({ title: `Do without “${i.title}”?`, message: `It is not built and not proposed again.${at}`, label: 'Not wanted' });
    }],
    undo: (i) => ['Undo', 'history', () => askWhy({ title: `Undo “${i.title}”?`, message: 'A session takes this one change back and leaves everything else as it is. It is not proposed again.', label: 'Undo it' })],
    keep: () => ['Keep it', 'check', async () => ({})],
    allow: () => ['Allow again', 'refresh', async () => ({})],
  };

  function ideaRow(i) {
    const [label, tone] = OWN_STATE[i.state] || [i.state, 'muted'];
    const start = i.state === 'planned' ? autoText((data.autoIdeas.value?.ideas || []).find((a) => a.idea_id === i.id)) : '';
    const foot = h('div', { class: 'idea-row-actions' });
    const session = i.undo_session || i.session_id;
    if (session) foot.append(button(i.undo_session ? 'Session that is to undo it' : 'Open session', { size: 'sm', kind: 'ghost', href: `/sessions/${session}` }));
    for (const what of work ? ownActions(i.state) : []) {
      const [text, ic, ask] = actions[what](i);
      const b = button(text, { size: 'sm', kind: 'ghost', icon: ic });
      b.addEventListener('click', async () => { const why = await ask(); if (why) run(b, () => api.onward[what === 'keep' ? 'allow' : what](id, i.id, why.why)); });
      foot.append(b);
    }
    const body = ownBody(i), outcome = ownOutcome(i);
    return h('div', { class: 'idea-row' },
      h('div', { class: 'grow' },
        h('div', { class: 'own-title' }, h('b', null, i.title), pill(label, tone, { dot: false })),
        h('div', { class: 'small' }, 'Because: ', i.reason),
        outcome ? h('div', { class: 'small own-found' }, outcome) : null,
        i.why ? h('div', { class: 'small muted' }, 'You: ', i.why) : null,
        body ? h('details', { class: 'small own-more' }, h('summary', null, 'What exactly'), h('div', { class: 'idea-row-text' }, body)) : null,
        h('div', { class: 'xs faint' }, `Round ${i.round} · `, timeEl(i.at), start ? ` · ${start}` : null)),
      foot);
  }

  function roundRow(r) {
    return h('div', { class: 'idea-row' }, h('div', { class: 'grow' },
      h('div', { class: 'xs faint' }, `Round ${r.n} · `, timeEl(r.began)),
      r.finished ? h('div', { class: 'small' }, h('b', null, 'Finished: '), r.finished) : null,
      r.found ? h('div', { class: 'small own-found' }, r.found) : null,
      r.failed ? h('div', { class: 'small muted' }, 'It ended without a result.') : !r.found && !r.finished ? h('div', { class: 'small muted' }, 'At work, or stopped before it had a result.') : null),
    r.session_id ? h('div', { class: 'idea-row-actions' }, button('Open session', { size: 'sm', kind: 'ghost', href: `/sessions/${r.session_id}` })) : null);
  }

  const section = (title, sub, ...kids) => h('section', { class: 'section' }, h('div', { class: 'section-head' }, h('h2', { class: 'section-title' }, title), sub), ...kids);

  function paint() {
    if (!o) return;
    // Only what changed is drawn: a list may be open or being read.
    const next = JSON.stringify([o, data.autoIdeas.value?.ideas.filter((a) => a.project_id === id)]);
    if (next === sig) return;
    sig = next;
    const st = onwardState(o);
    const sum = onwardSummary(o);
    const again = work && o.enabled && ['finished', 'later', 'stuck'].includes(o.state) ? button(o.state === 'stuck' ? 'Try again' : 'Look again', { size: 'sm', icon: 'refresh' }) : null;
    again?.addEventListener('click', () => run(again, () => api.onward.look(id)));
    const sw = toggle(o.enabled, flip, 'Go on your own');
    sw.input.disabled = !manage;
    const cards = choiceCards(PRESETS, o.preset, (v) => setPreset(v, cards), { label: 'How it goes on' });
    if (!manage) for (const b of cards.querySelectorAll('button')) b.disabled = true;
    const last = o.rounds[0];
    const edit = work ? button(o.direction.text ? 'Correct it' : 'Write it yourself', { size: 'sm', kind: 'ghost', icon: 'edit', onclick: editDirection }) : null;
    render(panel,
      h('div', { class: 'card own-card' },
        setting('Go on your own', 'Galactus develops the project further by itself: it uses it, decides what comes next, builds it and looks at the result. You write no requirements.', sw),
        cards,
        h('div', { class: 'own-state', dataset: { tone: st.tone } }, icon(st.tone === 'warning' ? 'alert' : 'agents'), h('span', { class: 'grow' }, st.text, sum ? h('span', { class: 'muted' }, ` So far: ${sum}.`) : null), again,
          st.needsAuto && can('settings.manage') ? button('To the switch', { size: 'sm', href: `/projects/${id}?tab=ideas` }) : null),
        o.enabled && o.state === 'finished' ? note([h('b', null, 'Finished, because: '), o.reason], { icon: 'check' }) : null),
      wishSections(),
      o.enabled || o.direction.text ? section('How it understands the project', edit,
        o.direction.text ? h('div', { class: 'card' }, markdown(o.direction.text, { cls: 'md' }), h('p', { class: 'xs faint' }, o.direction.by_user ? 'Corrected by you, ' : 'Written by Galactus, ', timeEl(o.direction.at)))
          : h('p', { class: 'small muted' }, 'The first round writes it down here. You can correct it at any time.')) : null,
      ownGroups(o.ideas).map((g) => section(g.title, null, h('div', { class: 'list boxed idea-list' }, g.ideas.map(ideaRow)))),
      o.rounds.length ? section('What it found', null, h('div', { class: 'list boxed idea-list' }, roundRow(last)),
        o.rounds.length > 1 ? h('details', { class: 'own-more' }, h('summary', { class: 'small' }, `${o.rounds.length - 1} earlier`), h('div', { class: 'list boxed idea-list' }, o.rounds.slice(1).map(roundRow))) : null)
        : o.enabled || o.ideas.length ? null : empty('bulb', 'Nothing yet', 'Once it is on, you see here what it plans, what it did and why.', null, { compact: true }));
  }

  const load = () => api.onward.get(id, { signal: s.abort() }).then(show).catch((err) => {
    if (err.name !== 'AbortError' && !o) render(panel, errorBox(err, load, 'This could not be loaded'));
  });
  render(panel, skeleton({ rows: 4 }));
  load();
  data.need('autoIdeas').then(paint).catch(() => {});
  let timer = null;
  const soon = () => { if (!timer) timer = setTimeout(() => { timer = null; load(); }, 1000); };
  for (const c of [data.ideas, data.sessions, data.questions]) s.on(c, soon);
  s.on(data.autoIdeas, paint);
  const every = setInterval(() => { data.refresh('autoIdeas'); soon(); }, 60_000);
  s.add(() => { clearTimeout(timer); clearInterval(every); });
}
