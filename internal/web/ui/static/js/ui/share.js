// Sharing a project, a model account or a node: who has access besides its
// owner and the administrators. Reached from the thing itself; only for
// its owner and the administrators.

import { h, icon, mount as fill } from '../core/dom.js';
import * as api from '../core/api.js';
import * as data from '../core/data.js';
import { can, isAdmin, me, mayShare, shareInfo, setShare, shares } from '../core/me.js';
import { EVERYONE, GRANTS, reachesAll, shareable, shareSummary, roleLabel } from '../lib/access.js';
import { sheet, select, setting, button, busy, note, toast, skeleton, errorBox } from './kit.js';

const TEXT = {
  project: { lead: 'Viewing shows its sessions with everything the agents say and run. Working in it also means starting and steering sessions, answering questions and shipping what they made.', warn: 'Whoever works in a project can have its sessions deploy to your clusters.' },
  account: { lead: 'Sessions of the people you choose may run on this subscription.', warn: 'This gives the subscription away in effect: its login is inside every session that runs on it, and an agent can be told to show it.' },
  node: { lead: 'Jobs of the sessions of the people you choose may run on this machine.', warn: 'Their agents run commands on it, in containers where the machine has them.' },
};

const NONE = { value: '', label: 'No access' };

/** A line saying who a thing is shared with and a button that changes it; null for those who may not. */
export function shareSetting(s, kind, id, name) {
  if (!me.value || !mayShare(kind, id)) return null;
  const hint = h('span');
  const row = setting('Shared with', hint, button('Share…', { size: 'sm', icon: 'user', onclick: () => openShare(kind, id, name()) }));
  const paint = () => { hint.textContent = summary(kind, id); };
  s.on(shares, paint);
  s.on(data.users, paint);
  data.need('users', 'shares').catch(() => {});
  paint();
  return row;
}

export const summary = (kind, id) => shareSummary(shareInfo(kind, id), data.users.value);

/** Whose a thing is, for those who do not own it: "Mira's"; '' when it is their own or the administrators'. */
export function ownerName(kind, id) {
  const info = shareInfo(kind, id);
  if (!info || !info.owner || !me.value || info.owner === me.value.id) return '';
  return data.users.get(info.owner)?.name || '';
}

export function openShare(kind, id, name) {
  return sheet({ title: `Share ${name}` }, (close) => {
    const host = h('div', { class: 'share' }, skeleton({ rows: 3 }));
    const err = h('div');
    const save = h('button', { class: 'btn btn-primary', type: 'button', disabled: true }, 'Save');
    const load = () => Promise.all([data.refresh('users'), data.refresh('shares')])
      .then(() => { if (!shareInfo(kind, id)) throw new Error('It is gone, or no longer yours to share.'); build(); })
      .catch((e) => fill(host, errorBox(e, load, 'Who has access could not be loaded')));

    function build() {
      const info = shareInfo(kind, id);
      const users = data.users.value;
      const grants = { ...(info.grants || {}) };
      let owner = info.owner;
      const people = h('div', { class: 'list boxed' });
      const row = (key, title, hint) => {
        const sel = select([NONE, ...GRANTS[kind]], grants[key] || '', { 'aria-label': `Access for ${title}` });
        sel.addEventListener('change', () => { if (sel.value) grants[key] = sel.value; else delete grants[key]; changed(); });
        return setting(title, hint, sel);
      };
      const paintPeople = () => {
        const list = shareable(users, { owner, grants });
        fill(people, row(EVERYONE, 'Everyone', 'Everybody with a login here, also those who join later'),
          list.map((u) => row(u.id, u.name, u.blocked ? 'Blocked' : u.disabled ? 'Disabled' : roleLabel(u.role))));
      };
      const changed = () => { save.disabled = false; };
      // A project is given away by its owner and nobody else: who owns it decides what it delivers.
      const project = kind === 'project';
      const ownerSel = (project ? owner === me.value.id : isAdmin()) ? select([...(project ? [] : [{ value: '', label: 'The administrators' }]), ...users.filter((u) => !u.disabled || u.id === owner).map((u) => ({ value: u.id, label: u.name }))], owner) : null;
      if (ownerSel) ownerSel.addEventListener('change', () => { owner = ownerSel.value; delete grants[owner]; paintPeople(); changed(); });
      paintPeople();
      fill(host,
        h('p', { class: 'small muted' }, TEXT[kind].lead), people,
        users.filter((u) => !reachesAll(u.role)).length ? null : h('p', { class: 'small muted' }, 'Nobody has a login here yet who does not have access anyway. ', can('users.manage') ? [h('a', { href: '/settings#users' }, 'Invite someone'), ' first.'] : null),
        ownerSel ? h('div', { class: 'list boxed' }, setting('Owner', project ? 'Approves what others want delivered. Once you hand it over, only the new owner can give it back.' : 'May change and share it, like the administrators.', ownerSel)) : h('p', { class: 'small muted' }, project && owner !== me.value.id ? `The administrators and the maintainers always have full access. Only ${users.find((u) => u.id === owner)?.name || 'the owner'} can hand it over to somebody else.` : 'You, the administrators and the maintainers always have full access.'),
        note(TEXT[kind].warn, { tone: 'warning', icon: 'shield' }));
      save.onclick = () => busy(save, async () => {
        const body = { grants };
        if (ownerSel && owner !== info.owner) body.owner = owner;
        setShare(kind, id, await api.shares.set(kind, id, body));
        toast(`${name}: ${summary(kind, id).toLowerCase()}.`, { tone: 'ok' });
        close(true);
      }, err);
    }
    load();
    return { body: [host, err], foot: [button('Cancel', { kind: 'ghost', onclick: () => close() }), save] };
  });
}

/** The tag of a thing that is somebody else's. */
export function ownerTag(kind, id) {
  const name = ownerName(kind, id);
  return name ? h('span', { class: 'tag', title: `Owned by ${name}` }, icon('user'), name) : null;
}
