// Moving a session to another model, subscription or agent (R2.4, R2.5):
// says what will happen before it happens, and lands in the new session.

import { h, icon } from '../../core/dom.js';
import * as api from '../../core/api.js';
import * as data from '../../core/data.js';
import { agentLabel, isZeroTime } from '../../lib/format.js';
import { accountFor, blockedUntil, loginPath, needsLogin } from '../../lib/usage.js';
import { allowsAccount } from '../../lib/project.js';
import { mayManage } from '../../core/me.js';
import { sheet, busy, toast, avatar, pill, countdown, note, empty, button, field, select } from '../../ui/kit.js';

/** Whether an account can take work on `model` now, and why not. */
export function accountState(acct, model = null, now = Date.now()) {
  const a = model === null ? acct : accountFor(acct, model);
  const u = a.usage || {};
  // The model alone is in the way, not the account.
  if (a !== acct && blockedUntil(a, now) && !blockedUntil(acct, now) && !a.disabled && !needsLogin(a)) return { usable: false, label: 'Model used up', tone: 'warning', until: blockedUntil(a, now).until };
  if (a.disabled) return { usable: false, label: 'Disabled', tone: 'muted' };
  if (needsLogin(a)) return { usable: false, login: true, label: 'Needs login', tone: 'danger' };
  if (!isZeroTime(u.limited_until) && new Date(u.limited_until).getTime() > now) return { usable: false, label: 'Limited', tone: 'warning', until: u.limited_until };
  const block = blockedUntil(a, now);
  if (block?.headroom) return { usable: false, label: 'Rest is kept free', tone: 'warning', until: block.until };
  if (u.window_percent >= 100) return { usable: false, label: 'Window used up', tone: 'warning', until: u.window_resets };
  if (block) return { usable: false, label: 'Week used up', tone: 'warning', until: block.until };
  return { usable: true, label: u.window_percent >= 0 ? `${Math.round(100 - u.window_percent)}% left` : 'Usage unknown', tone: u.window_percent >= 80 ? 'warning' : 'ok' };
}

/** The way to the login of an account, for who may use it; else null. */
export const loginButton = (a) => (mayManage('account', a.id) ? button('Log in', { size: 'sm', icon: 'terminal', href: loginPath(a.id) }) : null);

/**
 * A list of accounts to choose one from, with what is left on each.
 * @param {Array} accounts
 * @param {{value?: string, auto?: string, model?: string|null, onchange: (id: string) => void}} opts
 *   auto: label of an extra first option with the value ''.
 *   model: the model the work is for, null for none in particular.
 */
export function accountPicker(accounts, { value = '', auto, model = null, onchange }) {
  const el = h('div', { class: 'pick', role: 'radiogroup', aria: { label: 'Account' } });
  const opts = [];
  const add = (id, content, disabled) => {
    const b = h('button', { class: 'pick-item', type: 'button', role: 'radio', disabled, dataset: { value: id } }, content, h('span', { class: 'pick-check' }, icon('check')));
    b.addEventListener('click', () => { el.set(id); onchange(id); });
    opts.push(b);
    el.append(b);
  };
  if (auto) add('', [h('span', { class: 'pick-ic' }, icon('bolt')), h('div', { class: 'grow' }, h('div', { class: 'pick-title' }, 'Automatic'), h('div', { class: 'pick-sub' }, auto))], false);
  for (const a of accounts) {
    const st = accountState(a, model);
    if (st.login) {
      // Nothing to choose until somebody has logged in; the way there is here.
      el.append(h('div', { class: 'pick-item' }, avatar(a.provider, { small: true }),
        h('div', { class: 'grow' }, h('div', { class: 'pick-title truncate' }, a.label || a.id), h('div', { class: 'pick-sub' }, agentLabel(a.provider))),
        pill(st.label, st.tone, { dot: false }), loginButton(a)));
      continue;
    }
    add(a.id, [avatar(a.provider, { small: true }),
      h('div', { class: 'grow' }, h('div', { class: 'pick-title truncate' }, a.label || a.id), h('div', { class: 'pick-sub' }, agentLabel(a.provider), a.usage && a.usage.active_sessions ? ` · ${a.usage.active_sessions} active` : '')),
      st.until && !st.usable ? h('span', { class: 'xs muted' }, 'free in ', countdown(st.until)) : null,
      pill(st.label, st.tone, { dot: false })], a.disabled);
  }
  el.set = (v) => {
    el.value = v;
    for (const b of opts) b.setAttribute('aria-checked', String(b.dataset.value === v));
  };
  el.set(value);
  return el;
}

/**
 * Continues a session on another model, account or agent. The session's own
 * account is offered too, for changing only the model.
 */
export function openHandoff(session, ctx) {
  data.need('accounts').catch(() => {});
  return sheet({ title: 'Switch model or account', size: 'wide' }, (close) => {
    const project = data.projects.get(session.project_id);
    const accounts = data.accounts.value.filter((a) => a.id === session.account_id || allowsAccount(project, a.id));
    if (!accounts.length) {
      return { body: empty('accounts', 'No account', 'The work can only move to a registered subscription.', button('Accounts', { href: '/accounts', kind: 'primary' }), { compact: true }) };
    }
    const own = accounts.find((a) => a.id === session.account_id);
    const others = accounts.filter((a) => a !== own);
    const free = (a) => a && accountState(a, a.provider === session.agent ? session.model || '' : '').usable;
    // Staying is the default while the account can work; at its limit the
    // point of coming here is to leave it.
    let chosen = (free(own) ? own : others.find(free) || own || others[0]).id;
    let model = '';
    let effort = '';
    const err = h('div');
    const warn = h('div');
    const modelHost = h('div', { class: 'handoff-model' });
    const ok = h('button', { class: 'btn btn-primary', type: 'button' }, icon('handoff'), 'Switch');

    const target = () => data.accounts.get(chosen);
    const sameAgent = () => target()?.provider === session.agent;
    const unchanged = () => chosen === session.account_id && model === (session.model || '') && effort === (session.effort || '');

    const paintState = () => {
      const a = target();
      const st = a ? accountState(a, model || (sameAgent() ? session.model : '') || '') : null;
      ok.disabled = !a || unchanged();
      ok.title = unchanged() ? 'Pick another model, effort or account first' : '';
      warn.replaceChildren(...(a && !st.usable ? [note(`${a.label} cannot take work right now (${st.label.toLowerCase()}). The new session would wait.`, { tone: 'warning', icon: 'alert' })] : []));
    };
    const paintModel = () => {
      const a = target();
      if (!a) return;
      const cat = data.modelCatalog(a.provider, a.id);
      // The CLI's own default is named by what it stands for, so that it can
      // be told from "keep the model".
      const opts = [];
      for (const m of cat) {
        const value = (m.default && m.resolved) || m.id;
        if (m.default && m.resolved && cat.some((x) => !x.default && (x.id === m.resolved || x.resolved === m.resolved))) continue;
        if (!opts.some((o) => o.value === value)) opts.push({ value, label: m.name && m.name !== value ? `${m.name} (${value})` : value });
      }
      if (model && !opts.some((o) => o.value === model)) opts.unshift({ value: model, label: model });
      // An empty model would mean "keep it" to the server on the same agent.
      if (!sameAgent() || !session.model) opts.unshift({ value: '', label: sameAgent() ? 'As now (default)' : 'Default' });
      const picked = cat.find((m) => m.default && m.resolved === model);
      const efforts = data.modelEfforts(a.provider, picked ? picked.id : model, a.id);
      if (effort && !efforts.includes(effort)) effort = '';
      const modelSel = select(opts, model);
      modelSel.addEventListener('change', () => { model = modelSel.value; paintModel(); paintState(); });
      const parts = [field('Model', modelSel, cat.length ? null : 'The models of this account have not been read from its CLI yet. Open Accounts and choose Check now.')];
      if (efforts.length) {
        const keeps = sameAgent() && model === (session.model || '') && session.effort;
        const effortSel = select([...(keeps ? [] : [{ value: '', label: 'Default' }]), ...efforts], effort);
        effortSel.addEventListener('change', () => { effort = effortSel.value; paintState(); });
        parts.push(field('Effort', effortSel));
      }
      modelHost.replaceChildren(...parts);
    };
    const choose = (id) => {
      chosen = id;
      // Model names mean nothing to another agent.
      model = sameAgent() ? session.model || '' : '';
      effort = sameAgent() ? session.effort || '' : '';
      paintModel();
      paintState();
    };

    ok.addEventListener('click', () => busy(ok, async () => {
      const next = await api.sessions.handoff(session.id, { account_id: chosen, model, effort });
      data.sessions.upsert(next);
      close();
      toast({ title: 'Switched', body: `“${data.sessionTitle(next)}” continues on ${next.model ? data.modelName(next.agent, next.model) : agentLabel(next.agent)}.` }, { tone: 'ok' });
      ctx.navigate(`/sessions/${next.id}`);
    }, err));
    const picker = accountPicker(own ? [own, ...others] : others, { value: chosen, model: session.model || '', onchange: choose });
    choose(chosen);
    const queued = session.queued_messages || 0;
    return {
      body: [
        h('ol', { class: 'steps' },
          h('li', null, h('b', null, 'The agent stops and writes its context to disk.'), ' A running turn is interrupted. The agent writes a handover and updates the project memory; at a usage limit Galactus\'s own record of the conversation takes its place.'),
          h('li', null, h('b', null, 'A new session takes over,'), ' on the same branch and working tree, with ', queued ? h('b', null, queued === 1 ? 'the queued message' : `all ${queued} queued messages`) : 'everything still queued', ' and the attached files. This one is closed and stays readable.'),
          h('li', null, h('b', null, 'It continues where this one stopped,'), ' then works through the queue. This can take a few minutes; it goes on if you close this window.')),
        h('div', { class: 'label pick-label' }, 'Continue on'),
        picker, modelHost, warn, err,
      ],
      foot: [h('button', { class: 'btn btn-ghost', type: 'button', onclick: () => close() }, 'Cancel'), ok],
    };
  });
}
