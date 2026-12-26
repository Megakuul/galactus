// Settings > Rules: what every agent is told in every project.

import { h, mount as fill } from '../core/dom.js';
import * as api from '../core/api.js';
import { busy, button, confirm, errorBox, field, note, section, skeleton, toast } from '../ui/kit.js';

export function rules(s) {
  const sec = section('Rules for all projects', { id: 'rules' });
  const body = h('div', { class: 'vstack gap-3' });
  sec.append(
    h('p', { class: 'st-lead' }, 'What every agent follows in every project: style, conventions, what you never want. When a project\'s own instructions say something else, the project wins.'),
    body);

  const paint = (v) => {
    if (!s.alive) return;
    fill(body, text(v), repository(v));
  };
  const load = async () => {
    fill(body, h('div', { class: 'list boxed' }, skeleton({ rows: 2 })));
    try { paint(await api.rules.get()); } catch (err) {
      if (s.alive) fill(body, api.isMissing(err) ? note('This server has no rules in the console.') : errorBox(err, load, 'The rules could not be loaded'));
    }
  };
  load();
  return sec;
}

// The text is not painted anew when it was saved, so the cursor stays.
function text(v) {
  const input = h('textarea', { class: 'textarea', rows: 8, placeholder: 'British spelling in all texts.\nSmall commits.\nNo new dependency without asking me.' });
  input.value = v.text;
  const err = h('div');
  const save = h('button', { class: 'btn btn-primary', type: 'button', onclick: () => busy(save, async () => {
    const next = await api.rules.set({ text: input.value });
    toast(next.text ? 'Rules saved. Open sessions get them with their next message.' : 'There are no rules here any more.', { tone: 'ok' });
  }, err) }, 'Save');
  return h('div', { class: 'vstack gap-3' },
    field('Rules', input, 'Plain text or Markdown. New sessions have them from the start, open ones with their next message. Ask follows them too.'), err, h('div', { class: 'hstack' }, save));
}

function repository(v) {
  const more = h('p', { class: 'small muted' }, 'It can hold more than fits here: rules in ', h('code', null, 'DEFAULTS.md'), ' and other files, rules for one agent, starter files for new projects, audience profiles and checks. Sessions read it when they start.');
  const problem = v.problem ? note([v.repository, ': ', v.problem], { tone: 'warning', icon: 'alert' }) : null;
  if (v.repository_fixed) {
    return h('div', { class: 'vstack gap-3' }, h('p', null, 'Rules also come from ', h('span', { class: 'mono' }, v.repository), ', which is set in the server\'s configuration.'), problem, more);
  }
  const input = h('input', { class: 'input mono', type: 'text', value: v.repository, placeholder: 'owner/name', autocomplete: 'off', autocapitalize: 'off', spellcheck: 'false' });
  const err = h('div');
  const store = async (repo, said) => { const next = await api.rules.set({ repository: repo }); toast(said, { tone: 'ok' }); return next; };
  let next;
  const save = h('button', { class: 'btn', type: 'button', onclick: async () => {
    next = null;
    await busy(save, async () => { next = await store(input.value, input.value.trim() ? 'Galactus can read the repository and uses it now.' : 'No repository is used any more.'); }, err);
    if (next) replace(next);
  } }, 'Use this repository');
  const drop = v.repository ? button('Stop using it', { kind: 'ghost', onclick: async () => {
    if (!await confirm({ title: `Stop using ${v.repository}?`, message: 'Its rules, starter files, profiles and checks no longer apply. The repository itself stays as it is.', confirmLabel: 'Stop using it', danger: true })) return;
    try { replace(await store('', 'No repository is used any more.')); } catch (e) { toast(e.message, { tone: 'danger' }); }
  } }) : null;
  const el = h('div', { class: 'vstack gap-3' }, field('Repository with more rules (optional)', input), problem, err, h('div', { class: 'hstack wrap' }, save, drop), more);
  // Only this part, so that text typed above and not saved is kept.
  const replace = (x) => el.replaceWith(repository(x));
  return el;
}
