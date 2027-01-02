// What waits for the owner of a project before it is delivered
// (internal/approval): the card on Home, and whose work goes through without
// asking, in the project's settings.

import { h, mount as render } from '../core/dom.js';
import * as api from '../core/api.js';
import * as data from '../core/data.js';
import { me, shares } from '../core/me.js';
import { plural, shortCommit } from '../lib/format.js';
import { approvalTitle, approvalWords } from '../lib/approval.js';
import { projectRef } from '../ui/project-icon.js';
import { pictureChoice } from '../ui/attach.js';
import { button, busy, setting, timeEl, toast, toggle } from '../ui/kit.js';
import { diffStat } from '../ui/content.js';

const fileRow = (f) => h('li', null, h('code', null, f.path), f.binary ? h('span', { class: 'xs faint' }, 'binary') : diffStat(f.added, f.deleted));

/** The card of a request (core.Approval). Only its owner gets the two buttons. */
export function approvalCard(a) {
  const decide = (label, attrs, call, done) => {
    const b = button(label, { size: 'sm', ...attrs });
    b.addEventListener('click', () => busy(b, async () => { data.approvals.upsert(await call(a.id)); toast(done, { tone: 'ok' }); }));
    return b;
  };
  const mine = a.for === me.value?.id;
  const added = a.files.reduce((n, f) => n + f.added, 0);
  const deleted = a.files.reduce((n, f) => n + f.deleted, 0);
  const files = a.files.length + (a.more_files || 0);
  const commits = a.commits.length + (a.more_commits || 0);
  const words = approvalWords(a);
  return h('article', { class: 'card card-stripe need approval', dataset: { tone: 'attention', kind: 'approval' } },
    h('div', { class: 'need-top' }, h('span', { class: 'label' }, 'Waits for your approval'), h('span', { class: 'grow' }), h('span', { class: 'xs faint' }, timeEl(a.at))),
    h('div', { class: 'need-title' }, `${approvalTitle(a)} `, projectRef(a.project_id, { size: 20 })),
    words.map((w) => h('div', { class: 'approval-said' }, h('div', { class: 'small muted' }, h('b', null, w.name), ` ${w.how}`, w.at ? [' · ', timeEl(w.at)] : null), w.text ? h('blockquote', { class: 'guard-quote' }, w.text) : null)),
    (a.images || []).length ? pictureChoice({ id: a.id, images: a.images, load: (name) => api.approvals.image(a.id, name) }) : null,
    !(a.images || []).length && a.no_images ? h('p', { class: 'small muted' }, `No pictures: ${a.no_images}`) : null,
    h('ul', { class: 'approval-commits small' }, a.commits.slice(0, 6).map((c) => h('li', null, c.subject)), commits > 6 ? h('li', { class: 'faint' }, `and ${commits - 6} more`) : null),
    h('details', { class: 'approval-files small' }, h('summary', null, `${plural(files, 'file')} changed `, diffStat(added, deleted)),
      h('ul', null, a.files.map(fileRow), a.more_files ? h('li', { class: 'faint' }, `and ${a.more_files} more`) : null)),
    h('p', { class: 'xs faint' }, `Approving covers exactly ${plural(commits, 'commit')} up to `, h('code', null, shortCommit(a.commit)), '. Later changes are asked about anew, and what you refuse is never delivered.'),
    h('div', { class: 'need-actions' },
      mine ? [decide('Approve', { icon: 'check', kind: 'primary' }, api.approvals.approve, 'Approved. The session delivers it now.'), decide('Refuse', { kind: 'danger-quiet' }, api.approvals.refuse, 'Refused. It is not delivered.')] : null,
      button('Open session', { kind: 'ghost', size: 'sm', href: `/sessions/${a.session_id}` })));
}

/** Who owns the project and whose work goes through without asking; null while nobody else has a login. */
export function trustSetting(s, id) {
  const host = h('div');
  let now = null;
  const paint = () => {
    if (!now) return;
    const owner = data.users.get(now.owner);
    const mine = now.owner === me.value?.id;
    const people = data.users.value.filter((u) => u.id !== now.owner && (now.trusted.includes(u.id) || !(u.disabled || u.blocked)));
    const row = (u) => {
      const on = now.trusted.includes(u.id);
      if (!mine) return on ? setting(u.name, 'Their work goes through without asking.') : null;
      const sw = toggle(on, async (want, input) => {
        input.disabled = true;
        try {
          now = await api.projects.setTrusted(id, want ? [...now.trusted, u.id] : now.trusted.filter((x) => x !== u.id));
          toast(want ? `${u.name}’s work goes through without asking now.` : `${u.name}’s work waits for you again.`, { tone: 'ok' });
        } catch { /* said by the api; the switch goes back */ }
        paint();
      }, `Trust ${u.name}`);
      return setting(u.name, on ? 'Their work goes through without asking.' : 'Their work waits for your approval.', sw);
    };
    const rows = people.map(row).filter(Boolean);
    render(host,
      h('p', { class: 'small muted rule-lead' }, mine
        ? 'Work that anybody but you asked for or decided is delivered and deployed only after you approved it. People you trust here are left out of that. Each change asks for your passkey.'
        : `Work that anybody but ${owner?.name || 'the owner'} asked for or decided is delivered and deployed only after they approved it. Only they can change whom they trust.`),
      h('div', { class: 'card' }, rows.length ? rows : setting(mine ? 'Nobody else has a login here' : 'Nobody is trusted', '')));
  };
  const load = () => api.projects.trusted(id).then((v) => { now = v; paint(); }).catch((e) => render(host, h('p', { class: 'small muted' }, `Could not be loaded: ${e.message}`)));
  s.on(data.users, paint);
  s.on(shares, load);
  data.need('users').catch(() => {});
  load();
  return host;
}
