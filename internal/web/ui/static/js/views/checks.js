// Checks before a delivery: Settings > Checks writes them for all projects, the
// settings of a project show what became of them there.

import { h, mount as fill } from '../core/dom.js';
import * as api from '../core/api.js';
import { can } from '../core/me.js';
import { COMMON, SYSTEMS, projectState, whereText, withCheck } from '../lib/checks.js';
import { busy, button, confirm, errorBox, field, iconButton, note, pill, section, select, sheet, skeleton, toast } from '../ui/kit.js';

const row = (c, where, ...end) => h('div', { class: 'row' },
  h('div', { class: 'row-body' },
    h('div', { class: 'row-title' }, c.name),
    h('div', { class: 'row-sub is-full mono' }, c.run),
    where ? h('div', { class: 'row-sub is-full' }, where) : null),
  end);

export function checks(s) {
  const sec = section('Checks before delivery', { id: 'checks' });
  const body = h('div', { class: 'vstack gap-3' });
  sec.append(
    h('p', { class: 'st-lead' }, 'Commands that have to pass on one of your machines before a session delivers its work or deploys it, in every project they fit. They never run on the Galactus server. When one fails, nothing is delivered and the agent sees why; while no machine is on, the delivery waits.'),
    body);

  const paint = (v) => {
    if (!s.alive) return;
    const save = async (list, said) => {
      const next = await api.checks.set(list);
      toast(said, { tone: 'ok' });
      paint(next);
    };
    const edit = (c) => editCheck(c, (next) => save(withCheck(v.checks, c?.name && v.checks.includes(c) ? c.name : '', next), `${next.name.trim()} saved. It applies from the next delivery on.`));
    const remove = async (c) => {
      if (!await confirm({ title: `Remove ${c.name}?`, message: 'Work is delivered without it from now on.', confirmLabel: 'Remove', danger: true })) return;
      try { await save(v.checks.filter((x) => x !== c), `${c.name} removed.`); } catch (err) { toast(err.message, { tone: 'danger' }); }
    };
    const missing = COMMON.filter((c) => !v.in_force.some((x) => x.name === c.name));
    const own = (c) => v.checks.some((x) => x.name === c.name && x.run === c.run);
    const elsewhere = v.in_force.filter((c) => !own(c));
    fill(body,
      v.problem ? note(['Nothing can be delivered until this is repaired: ', v.problem], { tone: 'danger', icon: 'alert' }) : null,
      v.outdated ? note([v.repository, ': ', v.outdated], { tone: 'warning', icon: 'alert' }) : null,
      v.checks.length
        ? h('div', { class: 'list boxed' }, v.checks.map((c) => row(c, whereText(c),
          iconButton('edit', `Edit ${c.name}`, { onclick: () => edit(c) }), iconButton('trash', `Remove ${c.name}`, { onclick: () => remove(c) }))))
        : h('p', { class: 'muted' }, v.in_force.length ? 'None are written here.' : 'There are none. Work is delivered once another agent has checked it.'),
      elsewhere.length ? h('div', { class: 'list boxed' }, elsewhere.map((c) => row(c, whereText(c), pill(`From ${v.repository}`, 'muted')))) : null,
      h('div', { class: 'hstack wrap' },
        button('Add check', { icon: 'plus', kind: 'primary', onclick: () => edit(null) }),
        missing.map((c) => button(c.name, { icon: 'plus', kind: 'ghost', onclick: () => edit(c) }))),
      h('p', { class: 'small muted' }, 'A project changes what is different for it under "checks" in its own ', h('code', null, 'galactus.json'), ': another command, or false to switch one off. You are told when work that goes out does that. The settings of a project show what applies there. What you deliver or deploy by hand, here or on Discord, does not run them.'));
  };
  const load = async () => {
    fill(body, h('div', { class: 'list boxed' }, skeleton({ rows: 2 })));
    try { paint(await api.checks.get()); } catch (err) {
      if (s.alive) fill(body, api.isMissing(err) ? note('This server has no checks before a delivery.') : errorBox(err, load, 'The checks could not be loaded'));
    }
  };
  load();
  return sec;
}

function editCheck(c, save) {
  return sheet({ title: c ? `Check ${c.name}` : 'Add a check' }, (close) => {
    const input = (value, placeholder, o = {}) => h('input', { class: 'input', type: 'text', value: value || '', placeholder, autocomplete: 'off', autocapitalize: 'off', spellcheck: 'false', ...o });
    const name = input(c?.name, 'go-test', { autofocus: true });
    const run = input(c?.run, 'go test ./...', { class: 'input mono' });
    const when = input(c?.if, 'go.mod', { class: 'input mono' });
    const os = select(SYSTEMS.map(([value, label]) => ({ value, label })), c?.os || '', { 'aria-label': 'Runs on' });
    const err = h('div');
    const ok = h('button', { class: 'btn btn-primary', type: 'button', onclick: () => form.requestSubmit() }, 'Save');
    const form = h('form', { novalidate: true },
      field('Name', name), field('Command', run, 'Runs in the project\'s directory with its toolchain. It passes when it ends without an error.'),
      field('Only for projects with this file', when, 'Leave empty for every project.'), field('Runs on', os), err);
    form.addEventListener('submit', (e) => {
      e.preventDefault();
      busy(ok, async () => { await save({ name: name.value, run: run.value, if: when.value, os: os.value }); close(true); }, err);
    });
    return { body: form, foot: [button('Cancel', { kind: 'ghost', onclick: () => close() }), ok] };
  });
}

/** What has to pass in one project; read only, because it is in its code. */
export function projectChecks(s, id) {
  const body = h('div');
  const load = async () => {
    fill(body, h('div', { class: 'list boxed' }, skeleton({ rows: 1 })));
    try {
      const { checks: list } = await api.projects.checks(id);
      if (!s.alive) return;
      fill(body,
        list.length ? h('div', { class: 'list boxed' }, list.map((c) => { const st = projectState(c); return row(c, '', pill(st.text, st.tone)); }))
          : h('p', { class: 'muted' }, 'There are none.'),
        h('p', { class: 'small muted' }, 'Written ', can('settings.manage') ? h('a', { href: '/settings#checks' }, 'for all projects') : 'for all projects', ' or for this one under "checks" in its ', h('code', null, 'galactus.json'), '. To change something only here, ask a session for it.'));
    } catch (err) {
      if (s.alive) fill(body, api.isMissing(err) ? note('This server has no checks before a delivery.') : errorBox(err, load, 'The checks could not be loaded'));
    }
  };
  load();
  return body;
}
