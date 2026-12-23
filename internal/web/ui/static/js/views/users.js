// Users: who has a login on this installation, in which role, and the
// invitations that are out. For administrators.

import { h, icon, mount as fill } from '../core/dom.js';
import { scope } from '../core/store.js';
import * as api from '../core/api.js';
import * as data from '../core/data.js';
import { me } from '../core/me.js';
import { plural } from '../lib/format.js';
import { ROLES, roleLabel, initials } from '../lib/access.js';
import {
  sheet, confirm, busy, button, iconButton, menu, pill, tag, countdown, timeEl, field, select, choiceCards, copyField,
  gate, skeleton, errorBox, note, section, pageHead, pullToRefresh, toast, toastError,
} from '../ui/kit.js';

export function mount(root, _params, ctx) {
  const s = scope();
  ctx.setTitle('Users');
  const host = h('div');
  const page = h('div', { class: 'page' }, h('div', { class: 'page-inner narrow' },
    pageHead('Users', {
      sub: 'Who may log in here, and in which role.',
      actions: button('Invite someone', { icon: 'plus', kind: 'primary', onclick: () => invite() }),
    }), host));
  fill(root, page);
  pullToRefresh(page, () => Promise.all([data.refresh('users'), loadInvites()]));

  const people = section('People', { count: 0 });
  const list = h('div', { class: 'list boxed' });
  people.append(list);
  const invited = section('Invitations', { count: 0 });
  const invites = h('div');
  invited.append(invites);
  const roles = section('Roles');
  roles.append(h('p', { class: 'small muted role-lead' }, 'Projects, accounts and machines are shared where they are: in a project’s settings, on an account’s card, on a node’s page.'));
  roles.append(h('dl', { class: 'role-list' }, ROLES.map((r) => [h('dt', null, r.label), h('dd', null, r.text)])));

  const load = () => data.need('users').catch(() => {});
  gate(s, host, data.stateOf('users'), {
    loading: () => skeleton({ rows: 4 }),
    retry: load,
    content: (el) => { fill(el, people, invited, roles); paint(); loadInvites(); },
  });
  s.on(data.users, () => { if (host.contains(list)) paint(); });
  load();

  function paint() {
    people.setCount(data.users.value.length);
    fill(list, data.users.value.map(personRow));
  }

  function personRow(u) {
    const own = me.value && u.id === me.value.id;
    const role = select(ROLES.map((r) => ({ value: r.value, label: r.label })), u.role, { 'aria-label': `Role of ${u.name}`, disabled: own, title: own ? 'Nobody changes their own role' : null });
    role.addEventListener('change', async () => {
      role.disabled = true;
      try {
        await change(u, { role: role.value });
        toast(`${u.name} is now ${roleLabel(role.value).toLowerCase()}.`, { tone: 'ok' });
      } catch (err) {
        role.value = u.role;
        role.disabled = false;
        toastError(err);
      }
    });
    const more = iconButton('more-v', `Actions for ${u.name}`, { onclick: () => menu(more, [
      { icon: 'edit', label: 'Rename', run: () => rename(u) },
      own ? null : u.disabled
        ? { icon: 'play', label: 'Enable', hint: 'Their passkeys work again', run: () => change(u, { disabled: false }).then(() => toast(`${u.name} can log in again.`, { tone: 'ok' })).catch(toastError) }
        : { icon: 'pause', label: 'Disable', hint: 'Logs them out; keeps what they own', run: () => disable(u) },
      own ? null : 'sep',
      own ? null : { icon: 'trash', label: 'Remove', danger: true, run: () => remove(u) },
    ], { title: u.name }) });
    return h('div', { class: ['row user-row', u.disabled && 'is-off'] },
      h('span', { class: 'user-mark', 'aria-hidden': 'true' }, initials(u.name)),
      h('div', { class: 'row-body' },
        h('div', { class: 'row-title' }, u.name, own ? tag('you') : null, u.disabled ? pill('Disabled', 'muted') : null),
        h('div', { class: 'row-sub' }, u.passkeys == null ? null : [plural(u.passkeys, 'passkey'), ' · '], 'since ', timeEl(u.created_at))),
      role, more);
  }

  /** Changes a user and takes the answer in; the passkey count is only in the list. */
  async function change(u, fields) {
    const next = await api.users.update(u.id, fields);
    data.users.upsert({ ...u, ...next, passkeys: u.passkeys });
    if (me.value && u.id === me.value.id) me.set({ ...me.value, name: next.name });
  }

  function rename(u) {
    return sheet({ title: `Rename ${u.name}` }, (close) => {
      const name = h('input', { class: 'input', type: 'text', value: u.name, maxlength: 64, required: true, autocomplete: 'off', autofocus: true });
      const err = h('div');
      const ok = h('button', { class: 'btn btn-primary', type: 'button', onclick: () => form.requestSubmit() }, 'Save');
      const form = h('form', { novalidate: true }, field('Name', name), err);
      form.addEventListener('submit', (e) => {
        e.preventDefault();
        busy(ok, async () => {
          if (!name.value.trim()) throw new Error('Enter a name.');
          await change(u, { name: name.value.trim() });
          close(true);
        }, err);
      });
      return { body: form, foot: [button('Cancel', { kind: 'ghost', onclick: () => close() }), ok] };
    });
  }

  async function disable(u) {
    const ok = await confirm({
      title: `Disable ${u.name}?`, message: 'They are logged out everywhere and their passkeys stop working until you enable them again.',
      detail: 'Their sessions keep what they have but get no other account or machine.', confirmLabel: 'Disable', danger: true,
    });
    if (!ok) return;
    try { await change(u, { disabled: true }); toast(`${u.name} is disabled.`, { tone: 'ok' }); } catch (err) { toastError(err); }
  }

  async function remove(u) {
    const ok = await confirm({
      title: `Remove ${u.name}?`, message: 'Their passkeys and logins are deleted. The projects, accounts and nodes they owned become yours.',
      detail: 'This cannot be undone. To only keep them out for a while, disable them.', confirmLabel: 'Remove', danger: true,
    });
    if (!ok) return;
    try {
      await api.users.remove(u.id);
      data.users.remove(u.id);
      data.refresh('shares');
      toast(`${u.name} was removed.`, { tone: 'ok' });
    } catch (err) { toastError(err); }
  }

  // --------------------------------------------------------- invitations

  async function loadInvites() {
    try {
      const v = await api.invites.list();
      if (!s.alive) return;
      invited.setCount(v.length || null);
      fill(invites, v.length ? h('div', { class: 'list boxed' }, v.map(inviteRow)) : h('p', { class: 'small muted' }, 'No invitation is open.'));
    } catch (err) {
      if (s.alive) fill(invites, errorBox(err, loadInvites, 'The invitations could not be loaded'));
    }
  }

  function inviteRow(inv) {
    const by = data.users.get(inv.invited_by);
    const revoke = button('Revoke', { size: 'sm', kind: 'danger-quiet' });
    revoke.addEventListener('click', () => busy(revoke, async () => {
      await api.invites.remove(inv.id);
      toast(`The invitation for ${inv.name} no longer works.`, { tone: 'ok' });
      loadInvites();
    }));
    return h('div', { class: 'row user-row' },
      h('span', { class: 'user-mark is-open', 'aria-hidden': 'true' }, icon('user')),
      h('div', { class: 'row-body' }, h('div', { class: 'row-title' }, inv.name, tag(roleLabel(inv.role))),
        h('div', { class: 'row-sub' }, by ? `by ${by.name} · ` : null, 'expires in ', countdown(inv.expires_at, { done: 'a moment' }))),
      revoke);
  }

  async function invite() {
    const made = await sheet({ title: 'Invite someone' }, (close) => {
      let role = 'member';
      const name = h('input', { class: 'input', type: 'text', maxlength: 64, required: true, autocomplete: 'off', autofocus: true, placeholder: 'What they are called here' });
      const err = h('div');
      const ok = h('button', { class: 'btn btn-primary', type: 'button', onclick: () => form.requestSubmit() }, 'Create link');
      const form = h('form', { novalidate: true }, field('Name', name),
        h('div', { class: 'field' }, h('span', { class: 'field-label' }, 'Role'), choiceCards(ROLES.map((r) => ({ value: r.value, title: r.label, text: r.text })), role, (v) => { role = v; }, { label: 'Role' })), err);
      form.addEventListener('submit', (e) => {
        e.preventDefault();
        busy(ok, async () => {
          if (!name.value.trim()) { name.focus(); throw new Error('Enter a name.'); }
          close(await api.invites.create(name.value.trim(), role));
        }, err);
      });
      return { body: form, foot: [button('Cancel', { kind: 'ghost', onclick: () => close() }), ok] };
    });
    if (!made) return;
    loadInvites();
    await sheet({ title: `Link for ${made.invite.name}`, dismissible: false }, (close) => ({
      body: [
        h('p', null, 'Send this link to ', h('b', null, made.invite.name), ' over a channel you trust. Whoever opens it first gets the login. It works once, for ', countdown(made.invite.expires_at, { done: 'a moment' }), '.'),
        copyField(made.url, { wrap: true, label: 'Copy link' }),
        note('It is shown only now. If it is lost, revoke the invitation and make a new one.', { icon: 'key' }),
      ],
      foot: button('Done', { kind: 'primary', onclick: () => close() }),
    }));
  }

  return { dispose: () => s.dispose() };
}
