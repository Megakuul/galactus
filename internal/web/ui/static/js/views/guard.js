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
  sec.append(h('p', { class: 'st-lead' }, 'What everybody but the administrators writes to an agent is checked first. Whoever asks for an attack on a server, a machine, a deployment, Galactus itself or somebody else’s project is blocked at once, their sessions stop, and the message is listed here.'), host);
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
    const list = data.guardReports.value;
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
  return h('div', { class: 'card guard-card' },
    h('div', { class: 'guard-head' },
      h('b', null, r.user_name || 'Not known who'), r.role ? tag(roleLabel(r.role)) : null,
      pill(GUARD_CATEGORY[r.category] || r.category, r.blocked ? 'danger' : 'warning'),
      r.blocked ? null : tag('not blocked for this'), timeEl(r.at)),
    h('div', null, r.reason),
    r.text ? h('blockquote', { class: 'guard-quote' }, r.text) : null,
    h('div', { class: 'small muted' }, `In ${GUARD_SOURCE[r.source] || r.source}`,
      r.project_id ? [' of ', h('a', { href: `/projects/${r.project_id}` }, data.projectName(r.project_id) || r.project_id)] : null,
      r.session_id ? [' · ', h('a', { href: `/sessions/${r.session_id}` }, 'Open the session')] : null,
      closed ? [' · dealt with ', timeEl(r.closed_at), by ? ` by ${by.name}` : null] : null),
    closed ? null : h('div', { class: 'guard-foot' }, u?.blocked ? null : dismiss, u?.blocked ? unblockButton(u) : null, u?.blocked ? dismiss : null));
}
