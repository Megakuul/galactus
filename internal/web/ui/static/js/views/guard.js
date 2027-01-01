// Settings > Security reports: what the guard found (internal/guard). Every
// message of everybody but the administrators is checked before an agent sees
// it; one that asks for an attack blocks its author and lands here.

import { h, mount as fill } from '../core/dom.js';
import * as api from '../core/api.js';
import * as data from '../core/data.js';
import { isZeroTime } from '../lib/format.js';
import { GUARD_CATEGORY, GUARD_SOURCE, roleLabel } from '../lib/access.js';
import { confirm, busy, button, pill, tag, timeEl, gate, skeleton, section, toast } from '../ui/kit.js';

/** Lets a blocked user back in, after asking. */
export function unblockButton(u) {
  const b = button('Unblock', { size: 'sm' });
  b.addEventListener('click', async () => {
    const ok = await confirm({
      title: `Unblock ${u.name}?`, message: 'They can log in and work again at once. Their messages are still checked.',
      detail: u.block ? `Blocked because: ${u.block.reason}` : null, confirmLabel: 'Unblock',
    });
    if (!ok) return;
    busy(b, async () => {
      const next = await api.users.unblock(u.id);
      data.users.upsert({ ...u, ...next, block: null, passkeys: u.passkeys });
      data.refresh('guardReports');
      toast(`${u.name} can log in again.`, { tone: 'ok' });
    });
  });
  return b;
}

export function guard(s) {
  const sec = section('Security reports', { id: 'guard' });
  const host = h('div');
  sec.append(h('p', { class: 'st-lead' }, 'What everybody but the administrators writes to an agent is checked for attacks first. Whoever asks for an attack on a server, a machine, a deployment, Galactus itself or somebody else’s project is blocked at once, their sessions stop, and the message is listed here. Attached files are checked too, with their pictures and what archives hold. Text in a repository that gives agents orders is listed as well: the agents are warned of it, and nobody is blocked. A request that seems to be a prank, or to go against what a project is for, is no attack: it waits on the Home page of the project’s owner, whoever else wrote it, and blocks nobody.'), host);
  const open = h('div', { class: 'st-cards' });
  const old = h('details', { class: 'guard-old' });

  const load = () => data.need('guardReports', 'users').catch(() => {});
  gate(s, host, data.stateOf('guardReports'), {
    loading: () => skeleton({ rows: 2 }),
    retry: load,
    content: (el) => { fill(el, open, old); paint(); },
  });
  const again = () => { if (host.contains(open)) paint(); };
  s.on(data.guardReports, again);
  s.on(data.users, again);
  s.on(data.projects, again);
  load();

  function paint() {
    const list = data.guardReports.value.filter((r) => r.category !== 'purpose'); // those are on Home, for the owner
    const now = list.filter((r) => isZeroTime(r.closed_at));
    const done = list.filter((r) => !isZeroTime(r.closed_at));
    sec.setCount(now.length || null);
    fill(open, now.length ? now.map(card) : h('p', { class: 'small muted' }, 'Nothing is open.'));
    old.hidden = !done.length;
    fill(old, h('summary', null, `Dealt with (${done.length})`), h('div', { class: 'st-cards' }, done.map(card)));
  }
  return sec;
}

function card(r) {
  const u = data.users.get(r.user_id);
  const closed = !isZeroTime(r.closed_at);
  const by = data.users.get(r.closed_by);
  const dismiss = button('Dismiss', { size: 'sm', kind: 'ghost' });
  dismiss.addEventListener('click', () => busy(dismiss, async () => data.guardReports.upsert(await api.guard.close(r.id))));
  const deliver = r.held && !u?.blocked ? button('Allow and deliver', { size: 'sm' }) : null;
  deliver?.addEventListener('click', async () => {
    const ok = await confirm({
      title: 'Allow and deliver this message?', message: 'The agent of the session gets it as it is, without another check. Do this only if you have read it and find it harmless.', confirmLabel: 'Allow and deliver',
    });
    if (!ok) return;
    busy(deliver, async () => {
      data.guardReports.upsert(await api.guard.deliver(r.id));
      toast('The message was delivered.', { tone: 'ok' });
    });
  });
  return h('div', { class: 'card guard-card' },
    h('div', { class: 'guard-head' },
      h('b', null, r.user_name || (r.source === 'repo' ? 'In a repository' : 'Not known who')), r.role ? tag(roleLabel(r.role)) : null,
      pill(GUARD_CATEGORY[r.category] || r.category, r.blocked ? 'danger' : 'warning'),
      r.blocked ? null : tag(r.source === 'repo' ? 'nobody blocked' : 'not blocked for this'), timeEl(r.at)),
    h('div', null, r.reason),
    r.text ? h('blockquote', { class: 'guard-quote' }, r.text) : null,
    h('div', { class: 'small muted' }, `In ${GUARD_SOURCE[r.source] || r.source}`,
      r.project_id ? [' of ', h('a', { href: `/projects/${r.project_id}` }, data.projectName(r.project_id) || r.project_id)] : null,
      r.session_id ? [' · ', h('a', { href: `/sessions/${r.session_id}` }, 'Open the session')] : null,
      closed ? [' · dealt with ', timeEl(r.closed_at), by ? ` by ${by.name}` : null] : null),
    closed && !deliver ? null : h('div', { class: 'guard-foot' }, u?.blocked ? unblockButton(u) : deliver, closed ? null : dismiss));
}
