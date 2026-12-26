// Accounts: the pool of subscriptions agents run on. The screen answers one
// question first ("can I start more work now, and with which provider?") and
// then shows every account with its usage windows and actions.

import { h, icon, mount as fill, reconcile, isTouch } from '../core/dom.js';
import { scope, signal } from '../core/store.js';
import * as api from '../core/api.js';
import * as data from '../core/data.js';
import { can, me, mayManage, shares } from '../core/me.js';
import { openShare, ownerTag, summary } from '../ui/share.js';
import { agentLabel, agentShort, fmtClock, isZeroTime, plural, usageLimits } from '../lib/format.js';
import { support } from '../lib/features.js';
import { agentsCompared } from './agents-compared.js';
import { blockedUntil, canWork, loginPath, mainQuota, modelLimits, moveTerms, needsLogin, windowPlan, windowUsedUpAt } from '../lib/usage.js';
import {
  sheet, confirm, busy, button, iconButton, pill, tag, avatar, meter, countdown, timeEl, toggle, field, select,
  gate, skeleton, empty, note, section, pageHead, pullToRefresh, toast, toastError,
} from '../ui/kit.js';

const PROVIDER_HINT = {
  claude: 'A Claude subscription (Pro, Max or Ultra)',
  codex: 'A ChatGPT subscription with Codex',
  antigravity: 'A Google account with Antigravity',
};

// Whether a vendor trains on what an account sends is set in the account
// itself; no CLI has an option for it, so all Galactus can do is lead there.
const TRAINING = {
  claude: { url: 'https://claude.ai/settings/data-privacy-controls', where: 'In your Claude privacy settings, turn off the use of your chats and coding sessions to improve Claude.' },
  codex: { url: 'https://chatgpt.com/#settings/DataControls', where: 'In ChatGPT under Settings, Data controls, turn off "Improve the model for everyone".' },
  antigravity: { url: 'https://antigravity.google/docs/settings', where: 'In this account\'s Antigravity settings (/config in its CLI), turn off "Enable Telemetry". Some third-party models then stop being offered.' },
};
function trainingNote(provider, titled) {
  const t = TRAINING[provider];
  return t ? h('p', { class: 'ac-hint' }, titled ? h('b', null, 'Training on your data: ') : null, t.where, ' ', h('a', { href: t.url, target: '_blank', rel: 'noopener noreferrer' }, provider === 'antigravity' ? 'How' : 'Open the setting')) : null;
}

// What an account can keep free, in percent of every limit.
const HEADROOMS = [0, 5, 10, 15, 20, 25, 30, 40, 50, 60, 75, 90];

// The sizes offered for a plan, in multiples of the provider's smallest paid one.
const SIZES = [1, 2, 3, 5, 10, 20, 40];
const SMALLEST = { claude: 'Claude Pro', codex: 'ChatGPT Plus', antigravity: 'Google AI Pro' };

const future = (t) => !isZeroTime(t) && new Date(t).getTime() > Date.now();
const known = (p) => typeof p === 'number' && Number.isFinite(p) && p >= 0;

const limitedUntil = (a) => blockedUntil(a)?.until ?? null;

/** Whether the account's CLI was asked and had no login. */
const signedOut = (a) => !!a.info && !isZeroTime(a.info.checked_at) && a.info.logged_in === false;

/** 'disabled' | 'needslogin' | 'limited' | 'signedout' | 'unknown' | 'ready' */
function stateOfAccount(a) {
  if (a.disabled) return 'disabled';
  if (needsLogin(a)) return 'needslogin';
  if (limitedUntil(a)) return 'limited';
  if (signedOut(a)) return 'signedout';
  const u = a.usage || {};
  return known(u.window_percent) || known(u.weekly_percent) ? 'ready' : 'unknown';
}

/** What the check's toast says about usage, by the limits the plan has. */
const usedText = (u) => [
  known(u.window_percent) ? `${Math.round(u.window_percent)}% of the window used` : '',
  !known(u.window_percent) && known(u.weekly_percent) ? `${Math.round(u.weekly_percent)}% of the week used` : '',
].find(Boolean) || 'no usage numbers yet';

/** Asks the account's CLI for plan, models and usage, and says what came of it. */
async function checkAccount(a, { quiet = false } = {}) {
  const next = await api.accounts.check(a.id);
  data.accounts.upsert(next);
  if (quiet) return next;
  const info = next.info || {};
  const n = (info.models || []).length;
  if (info.logged_in === false) toast({ title: `${next.label || 'Account'} is not logged in`, body: 'Log in once through its CLI; plan, models and usage are read right after.' }, { tone: 'warning' });
  else if (info.error) toast({ title: `${next.label || 'Account'} could not be read`, body: info.error }, { tone: 'danger' });
  else toast({ title: `${next.label || 'Account'} checked`, body: [info.plan, n ? plural(n, 'model') : '', usedText(next.usage || {})].filter(Boolean).join(' · ') }, { tone: 'ok' });
  return next;
}

/** Percent Galactus may still use of the tighter of the two windows; null if unknown. */
function headroom(a) {
  const u = a.usage || {};
  const used = [u.window_percent, u.weekly_percent].filter(known);
  return used.length ? Math.max(0, 100 - (a.headroom || 0) - Math.max(...used)) : null;
}

function poolOf(provider, all) {
  const list = all.filter((a) => a.provider === provider);
  const usable = list.filter((a) => canWork(a));
  const rooms = usable.map(headroom).filter((v) => v != null);
  const waits = list.filter((a) => !a.disabled && !a.needs_login).map(limitedUntil).filter(Boolean);
  return {
    provider,
    total: list.length,
    usable: usable.length,
    disabled: list.filter((a) => a.disabled).length,
    logins: list.filter(needsLogin).length,
    best: rooms.length ? Math.max(...rooms) : null,
    sessions: list.reduce((n, a) => n + ((a.usage && a.usage.active_sessions) || 0), 0),
    nextFree: waits.length ? waits.reduce((m, t) => (new Date(t) < new Date(m) ? t : m)) : null,
  };
}

const listNames = (names) => (names.length < 2 ? names.join('') : `${names.slice(0, -1).join(', ')} and ${names[names.length - 1]}`);

export function mount(root, _params, ctx) {
  const s = scope();
  ctx.setTitle('Accounts');

  const head = pageHead('Accounts', {
    actions: [
      iconButton('refresh', 'Check every account now', { cls: 'ac-refresh', onclick: (e) => refresh(e.currentTarget) }),
      can('accounts.add') ? button('Add account', { icon: 'plus', kind: 'primary', onclick: () => addAccount(ctx) }) : null,
    ],
  });
  const body = h('div');
  const page = h('div', { class: 'page' }, h('div', { class: 'page-inner ac-page' }, head, body));
  fill(root, page);
  if (isTouch()) pullToRefresh(page, () => data.refresh('accounts'));

  // Asks every CLI again rather than only reading what the server holds.
  async function refresh(btn) {
    btn.disabled = true;
    btn.classList.add('is-busy');
    const all = data.accounts.value.filter((a) => !a.disabled);
    const results = await Promise.allSettled(all.map((a) => checkAccount(a, { quiet: true })));
    const [res] = await data.refresh('accounts');
    btn.disabled = false;
    btn.classList.remove('is-busy');
    const failed = results.find((r) => r.status === 'rejected');
    if (res.status === 'rejected') toastError(res.reason);
    else if (failed && !api.isMissing(failed.reason)) toastError(failed.reason);
    else if (all.length) toast(`${plural(all.length, 'account')} checked.`, { tone: 'ok' });
  }

  const moves = signal(null); // {provider: whether its sessions move by themselves}
  api.accounts.atLimit().then((v) => moves.set(v || null), () => {});
  const load = () => data.need('accounts').catch(() => {});
  gate(s, body, data.stateOf('accounts'), {
    loading: () => h('div', { class: 'ac-loading' }, skeleton({ cards: 3 }), skeleton({ rows: 3 })),
    retry: load,
    content: (host) => {
      const overview = h('div', { class: 'ac-pool' });
      const groups = h('div', { class: 'ac-groups' });
      const none = !can('accounts.add') ? empty('accounts', 'No account is shared with you', 'Sessions run on a model account. Ask an administrator to share one with you.') : empty('accounts', 'No accounts yet',
        'Galactus runs agents on your own subscriptions, not on API keys. Add one, log in once through its CLI, and new sessions go to the account with the most usage left.',
        button('Add account', { icon: 'plus', kind: 'primary', onclick: () => addAccount(ctx) }));
      const verdict = h('p', { class: 'ac-verdict', role: 'status' });
      let said = '';
      const say = (key, tone, ic, ...text) => {
        if (key === said) return;
        said = key;
        verdict.dataset.tone = tone;
        fill(verdict, icon(ic), h('span', null, text));
      };
      const top = h('div', { class: 'ac-overview' }, verdict, overview);
      const compared = h('div');
      fill(host, top, groups, none, compared);
      let comparison = null;

      const draw = () => {
        const all = data.accounts.value;
        // Providers on offer first, then any other the server still holds.
        const offered = data.providers();
        const order = [...offered, ...new Set(all.map((a) => a.provider).filter((p) => !offered.includes(p)))];
        const pools = order.map((p) => poolOf(p, all));

        const ready = pools.filter((p) => p.usable > 0);
        const waits = pools.map((p) => p.nextFree).filter(Boolean);
        const names = listNames(ready.map((p) => agentShort(p.provider)));
        const soonest = waits.length ? waits.reduce((m, t) => (new Date(t) < new Date(m) ? t : m)) : null;
        if (ready.length) say(`ok|${names}`, 'ok', 'circle-check', 'Ready for more work with ', h('strong', null, names), '.');
        else if (soonest) say(`wait|${soonest}`, 'warning', 'hourglass', 'Nothing can take work right now. The next account frees up in ', countdown(soonest, { done: 'a moment' }), '.');
        else if (pools.some((p) => p.logins)) say('login', 'warning', 'key', 'Nothing can take work right now: log in to an account below.');
        else say('off', 'muted', 'pause', 'Nothing can take work right now: every account is disabled.');
        top.hidden = !all.length;

        reconcile(overview, pools, (p) => p.provider, poolTile, (el, p) => el.update(p));
        const present = order.filter((p) => all.some((a) => a.provider === p));
        const of = (p) => all.filter((a) => a.provider === p);
        reconcile(groups, present, (p) => p, (p) => providerGroup(p, of(p)), (el, p) => el.update(of(p)));
        none.hidden = all.length > 0;
        const next = data.meta.value?.agent_features;
        if (next && JSON.stringify(next) !== comparison) {
          comparison = JSON.stringify(next);
          fill(compared, agentsCompared(next));
        }
        groups.hidden = !all.length;
      };
      s.watch([data.accounts, data.meta, shares, data.users, moves], draw);
      // Limits lapse without any event from the server.
      s.timer(draw, 15_000);
    },
  });
  load();
  data.need('users', 'shares').catch(() => {});

  function poolTile(p0) {
    const title = h('div', { class: 'ac-tile-name truncate' }, agentLabel(p0.provider));
    const state = h('span');
    const figure = h('div', { class: 'ac-figure num' });
    const facts = h('div', { class: 'ac-facts' });
    const room = meter('Best headroom', { thin: true });
    const add = button('Add', { icon: 'plus', size: 'sm', onclick: () => addAccount(ctx, p0.provider) });
    const el = h('div', { class: 'ac-tile' },
      h('div', { class: 'ac-tile-head' }, avatar(p0.provider), h('div', { class: 'grow' }, title, figure), state, add),
      room, facts);
    let nextKey = null;
    el.update = (p) => {
      const tone = !p.total ? 'muted' : p.usable ? 'ok' : p.nextFree || p.logins ? 'warning' : 'muted';
      const text = !p.total ? 'No account' : p.usable ? 'Ready' : p.nextFree ? 'Limited' : p.logins ? 'Needs login' : 'Disabled';
      fill(state, pill(text, tone));
      el.dataset.state = !p.total ? 'none' : p.usable ? 'ready' : 'blocked';
      add.hidden = p.total > 0 || !can('accounts.add');
      state.hidden = !p.total;
      fill(figure, p.total ? [h('b', null, String(p.usable)), ` of ${p.total} usable now`] : 'Not set up');
      room.hidden = !p.total;
      // Headroom is what is left, so little of it is the bad end.
      room.update(p.usable ? (p.best ?? -1) : 0, {
        valueText: !p.usable ? 'none' : p.best == null ? 'unknown' : `${Math.round(p.best)}% left`,
        tone: !p.usable ? 'muted' : p.best == null ? 'muted' : p.best <= 10 ? 'danger' : p.best <= 30 ? 'warning' : 'ok',
      });
      const key = `${p.total}|${p.sessions}|${p.nextFree}|${p.disabled}|${p.logins}`;
      if (key === nextKey) return;
      nextKey = key;
      fill(facts, !p.total
        ? h('span', null, PROVIDER_HINT[p.provider] ? `${PROVIDER_HINT[p.provider]} can join the pool.` : 'No account in the pool.')
        : [
          h('a', { class: 'ac-fact', href: '/sessions' }, icon('agents'), plural(p.sessions, 'active session')),
          p.nextFree ? h('span', { class: 'ac-fact' }, icon('hourglass'), h('span', null, 'Next frees in ', countdown(p.nextFree, { done: 'a moment' }))) : null,
          p.logins ? h('span', { class: 'ac-fact' }, icon('key'), `${p.logins} ${p.logins === 1 ? 'needs' : 'need'} a login`) : null,
          p.disabled ? h('span', { class: 'ac-fact' }, icon('pause'), `${p.disabled} disabled`) : null,
        ]);
    };
    el.update(p0);
    return el;
  }

  // What a session does at a usage limit, per provider.
  function paintAtLimit(host, provider) {
    const set = moves.value;
    const key = JSON.stringify([set, can('settings.manage')]);
    if (host.dataset.key === key) return;
    host.dataset.key = key;
    if (!set) { host.replaceChildren(); return; }
    if (!(provider in set)) {
      fill(host, 'At a usage limit a session waits. If another account has room, a button in it moves it there; it never moves by itself. ', moveTerms(provider));
      return;
    }
    const text = 'Go on with another account when a limit lasts longer than 5 hours';
    fill(host, can('settings.manage') ? h('label', { class: 'panel-auto' }, toggle(set[provider], async (on) => {
      try { moves.set(await api.accounts.setAtLimit({ [provider]: on })); } catch (err) { delete host.dataset.key; paintAtLimit(host, provider); toastError(err); }
    }, text), h('span', null, text)) : h('span', null, text, set[provider] ? ': on. ' : ': off. '),
    h('span', null, 'Otherwise a session waits and offers a button to move it.'));
  }

  function providerGroup(provider, list0) {
    const sec = section(agentLabel(provider), { count: 0 });
    sec.classList.add('ac-group');
    sec.querySelector('.section-head').prepend(avatar(provider, { small: true }));
    const grid = h('div', { class: 'grid wide-cards' });
    const atLimit = h('div', { class: 'ac-at-limit small muted' });
    sec.append(grid, atLimit);
    sec.update = (list) => {
      sec.setCount(list.length);
      // With one account there is nowhere to go.
      atLimit.hidden = list.length < 2;
      if (!atLimit.hidden) paintAtLimit(atLimit, provider);
      reconcile(grid, list, (a) => a.id, accountCard, (el, a) => el.update(a));
    };
    sec.update(list0);
    return sec;
  }

  function accountCard(a0) {
    let cur = a0;
    const title = h('h3', { class: 'card-title truncate' });
    const state = h('span', { class: 'ac-state' });
    const tags = h('div', { class: 'ac-tags' });
    const win = meter('5-hour window');
    const week = meter('Week');
    const winReset = h('div', { class: 'ac-reset' });
    const weekReset = h('div', { class: 'ac-reset' });
    const pace = h('div', { class: 'ac-reset' });
    const winBox = h('div', null, win, winReset, pace);
    const weekBox = h('div', null, week, weekReset);
    const modelBox = h('div', { class: 'ac-meters ac-models' });
    const hint = h('p', { class: 'ac-hint' });
    const sessions = h('a', { class: 'ac-fact', href: '/sessions' });
    const updated = h('span', { class: 'ac-fact' });
    const sw = toggle(!a0.disabled, async (on, input) => {
      const id = cur.id;
      // Optimistic: the switch and the pool overview move at once.
      data.accounts.patch(id, { disabled: !on });
      input.disabled = true;
      try {
        await api.accounts.setDisabled(id, !on);
      } catch (err) {
        data.accounts.patch(id, { disabled: on });
        toastError(err);
      } finally {
        input.disabled = false;
      }
    }, 'Use this account for new sessions');
    const keep = toggle(!!a0.keep_window, async (on, input) => {
      const id = cur.id;
      data.accounts.patch(id, { keep_window: on });
      input.disabled = true;
      try {
        await api.accounts.setKeepWindow(id, on);
      } catch (err) {
        data.accounts.patch(id, { keep_window: !on });
        toastError(err);
      } finally {
        input.disabled = false;
      }
    }, 'Keep the 5-hour window running');
    const freeSel = select(HEADROOMS.map((n) => ({ value: String(n), label: n ? `${n} %` : 'Nothing' })), String(a0.headroom || 0), { aria: { label: 'Keep free for me' } });
    freeSel.addEventListener('change', async () => {
      const id = cur.id;
      const before = cur.headroom || 0;
      const percent = Number(freeSel.value);
      data.accounts.patch(id, { headroom: percent });
      freeSel.disabled = true;
      try {
        await api.accounts.setHeadroom(id, percent);
      } catch (err) {
        data.accounts.patch(id, { headroom: before });
        freeSel.value = String(before);
        toastError(err);
      } finally {
        freeSel.disabled = false;
      }
    });
    const sizeSel = select([{ value: '0', label: 'From the plan' }, ...SIZES.map((n) => ({ value: String(n), label: `${n}×` }))], String(a0.size_set || 0), { aria: { label: 'Plan size' } });
    sizeSel.addEventListener('change', async () => {
      const id = cur.id;
      sizeSel.disabled = true;
      try {
        // The new size comes back with the account's event.
        await api.accounts.setSize(id, Number(sizeSel.value));
        data.accounts.patch(id, { size_set: Number(sizeSel.value) });
        await data.refresh('accounts');
      } catch (err) {
        sizeSel.value = String(cur.size_set || 0);
        toastError(err);
      } finally {
        sizeSel.disabled = false;
      }
    });
    const smallest = SMALLEST[a0.provider] || 'the smallest paid plan';
    const sizeNote = h('small');
    const sizeRow = h('label', { class: 'ac-keep' }, h('span', { class: 'grow' }, 'Plan size', sizeNote), sizeSel);
    const sizeHint = h('p', { class: 'ac-hint' });
    const pictures = h('p', { class: 'ac-hint' });
    const freeRow = h('label', { class: 'ac-keep' }, h('span', { class: 'grow' }, 'Keep free for me',
      h('small', null, 'Galactus stops at this much left of every limit, as if it were used up, and goes on after the reset.')), freeSel);
    const keepText = h('small');
    const keepState = h('small');
    const keepRow = h('label', { class: 'ac-keep' }, keep, h('span', null, 'Keep the 5-hour window running', keepText, keepState));
    // Where there is nothing to switch, the card says why.
    const keepNote = h('p', { class: 'ac-hint' });
    const models = h('details', { class: 'ac-models' });
    const check = button('Check now', { icon: 'refresh', size: 'sm', title: 'Ask the CLI for plan, models and usage', onclick: () => busy(check, () => checkAccount(cur)).catch(() => {}) });
    const login = button('Log in', { icon: 'terminal', size: 'sm', href: loginPath(a0.id) });
    const remove = iconButton('trash', 'Remove account', { onclick: () => removeAccount(cur) });
    const share = button('Share…', { icon: 'user', size: 'sm', onclick: () => openShare('account', cur.id, cur.label || 'this account') });
    const pool = h('label', { class: 'ac-enable' }, sw, h('span', null, 'In the pool'));
    const training = TRAINING[a0.provider] ? h('details', { class: 'ac-models' }, h('summary', null, icon('chevron-right', { cls: 'twist' }), h('span', null, 'Training on your data')), trainingNote(a0.provider)) : null;
    const shared = h('span', { class: 'ac-fact' });
    const el = h('article', { class: 'card ac-card' },
      h('div', { class: 'card-head' }, h('div', { class: 'grow' }, title, tags), state),
      h('div', { class: 'ac-meters' }, winBox, weekBox),
      modelBox,
      hint,
      models,
      pictures,
      sizeHint,
      sizeRow,
      freeRow,
      keepRow,
      keepNote,
      training,
      h('div', { class: 'ac-facts' }, sessions, updated, shared),
      h('div', { class: 'ac-actions' },
        pool, h('span', { class: 'grow' }), check, login, share, remove));

    const resetLine = (host, t, key) => {
      if (host.dataset.t === key) return;
      host.dataset.t = key;
      fill(host, isZeroTime(t) ? 'Reset time unknown' : future(t) ? ['Resets in ', countdown(t, { done: 'a moment' })] : ['Reset ', timeEl(t)]);
    };

    let shown = '';
    el.update = (a) => {
      cur = a;
      const u = a.usage || {};
      const st = stateOfAccount(a);
      const block = blockedUntil(a);
      const until = block?.until;
      title.textContent = a.label || 'Unnamed account';
      // Switching, logging in, sharing and removing are its owner's.
      const manage = mayManage('account', a.id);
      for (const x of [pool, login, share, remove, sizeRow, freeRow, training]) if (x) x.hidden = !manage;
      const said = manage && me.value ? summary('account', a.id) : '';
      shared.hidden = !said;
      if (shared.dataset.t !== said) { shared.dataset.t = said; fill(shared, icon('user'), said); }
      el.dataset.state = st;
      const key = `${st}|${until || ''}|${block?.headroom}`;
      if (key !== shown) {
        shown = key;
        fill(state,
          st === 'disabled' ? pill('Disabled', 'muted')
            : st === 'needslogin' ? pill('Needs login', 'danger')
            : st === 'limited' ? h('span', { class: 'pill', dataset: { tone: 'warning' } }, h('span', null, mainQuota(a) ? `${mainQuota(a)} ` : null, block.headroom ? 'Kept free · ' : mainQuota(a) ? 'limited · ' : 'Limited · ', countdown(until, { done: 'ending' })))
              : st === 'signedout' ? pill('Not logged in', 'warning')
                : st === 'unknown' ? pill('Usage unknown', 'muted')
                  : pill('Ready', 'ok'));
      }
      login.classList.toggle('btn-primary', st === 'needslogin' || st === 'signedout');
      const info = a.info || {};
      const list = Array.isArray(info.models) ? info.models : [];
      fill(tags, info.plan ? tag(info.plan, { icon: 'accounts', title: 'Plan, as the CLI names it' }) : null,
        info.cli_version ? tag(`CLI ${info.cli_version}`, { icon: 'terminal', title: 'Version of the agent CLI' }) : null);
      const whose = ownerTag('account', a.id);
      if (whose) tags.append(whose);
      tags.hidden = !tags.firstChild;
      const sig = `${info.checked_at}|${list.length}`;
      if (models.dataset.sig !== sig) {
        models.dataset.sig = sig;
        models.hidden = !list.length;
        const current = list.filter((m) => !m.legacy && !m.default);
        fill(models,
          h('summary', null, icon('chevron-right', { cls: 'twist' }), h('span', null, plural(list.filter((m) => !m.default).length, 'model'), current.length ? `: ${current.slice(0, 3).map((m) => m.name || m.id).join(', ')}${current.length > 3 ? ', …' : ''}` : '')),
          h('ul', { class: 'ac-model-list' }, list.map((m) => h('li', null,
            h('div', null, h('b', null, m.name || m.id), m.default ? tag('CLI default') : null, m.legacy ? tag('earlier') : null),
            h('div', { class: 'xs muted' }, h('span', { class: 'mono' }, m.id), m.resolved ? [' → ', h('span', { class: 'mono' }, m.resolved)] : null,
              m.efforts && m.efforts.length ? ` · effort ${m.efforts.join(', ')}` : '', m.features && m.features.length ? ` · ${m.features.join(', ')}` : '')))));
      }
      const has = usageLimits(u);
      winBox.hidden = !has.window;
      weekBox.hidden = !has.week;
      win.update(u.window_percent);
      week.update(u.weekly_percent);
      resetLine(winReset, u.window_resets, `${u.window_resets}|${future(u.window_resets)}`);
      resetLine(weekReset, u.weekly_resets, `${u.weekly_resets}|${future(u.weekly_resets)}`);
      const limits = modelLimits(a);
      const sigModels = JSON.stringify([limits, limits.map((l) => [future(l.window_resets), future(l.weekly_resets)])]);
      if (modelBox.dataset.sig !== sigModels) {
        modelBox.dataset.sig = sigModels;
        modelBox.hidden = !limits.length;
        fill(modelBox, limits.flatMap((l) => {
          const has = usageLimits(l);
          const row = (name, pct, resets) => {
            const m = meter(name);
            m.update(pct, l.blocked && !l.blocked.headroom && !known(pct) ? { valueText: 'used up', tone: 'danger' } : {});
            const host = h('div', { class: 'ac-reset' });
            const t = l.blocked && !future(resets) ? l.blocked.until : resets;
            resetLine(host, t, `${t}|${future(t)}`);
            return h('div', null, m, host);
          };
          return [has.window && l.own ? row(`${l.name}, 5-hour window`, l.window_percent, l.window_resets) : null, has.week ? row(`${l.name}, week`, l.weekly_percent, l.weekly_resets) : null].filter(Boolean);
        }));
      }
      const out = st === 'ready' ? windowUsedUpAt(u) : null;
      pace.hidden = !out;
      if (out) pace.textContent = `At this pace used up at ${fmtClock(out)}`;
      hint.hidden = st !== 'unknown' && st !== 'signedout' && st !== 'needslogin' && !info.error;
      hint.textContent = st === 'needslogin' ? `This account has no working login and gets no work until ${manage ? 'you log in' : 'its owner logs in'} again.`
        : st === 'signedout' ? 'The CLI has no login for this account. Log in once; plan, models and usage are read right after.'
        : info.error ? `The last check told nothing: ${info.error}`
          : isZeroTime(info.checked_at) ? 'Nothing has been read from this account yet. Log in once, or choose Check now.'
            : 'The CLI reported no usage numbers for this plan yet.';
      const n = u.active_sessions || 0;
      fill(sessions, icon('agents'), plural(n, 'active session'));
      if (updated.dataset.t !== String(u.updated_at)) {
        updated.dataset.t = String(u.updated_at);
        fill(updated, icon('clock'), isZeroTime(u.updated_at) ? 'Usage never read' : h('span', null, 'Usage read ', timeEl(u.updated_at)));
      }
      if (sw.input.checked === !!a.disabled && !sw.input.disabled) sw.input.checked = !a.disabled;
      const size = String(a.size_set || 0);
      if (!sizeSel.disabled && sizeSel.value !== size) {
        if (![...sizeSel.options].some((o) => o.value === size)) sizeSel.append(h('option', { value: size }, `${size}×`));
        sizeSel.value = size;
      }
      pictures.hidden = !future(u.pictures_until);
      const again = pictures.hidden ? '' : new Date(u.pictures_until).toLocaleString([], { dateStyle: 'medium', timeStyle: 'short' });
      pictures.textContent = u.pictures_guess
        ? `${a.provider === 'codex' ? 'OpenAI' : 'Google'} refused to make more pictures on this account and named no reset time. Worth another try after ${again}. Other work goes on.`
        : `No pictures left on this account until ${again}. Other work goes on.`;
      sizeNote.textContent = `${a.size ? `Counts as ${a.size < 1 && !a.size_set ? 'less than' : `${a.size}×`} ${smallest}.` : `In multiples of ${smallest}.`} New work goes to the account with the most left: size times what is free.`;
      sizeHint.hidden = !!a.size || a.disabled;
      sizeHint.textContent = `${info.plan ? `The size of the plan "${info.plan}" is not known` : 'The CLI does not say which plan this is'}, so it counts as the smallest, ${smallest}. ${manage ? 'Set its size below' : 'Its owner can set its size'}, or larger plans are preferred to it.`;
      const free = String(a.headroom || 0);
      if (!freeSel.disabled && freeSel.value !== free) {
        // Set through the API to something the list does not offer.
        if (![...freeSel.options].some((o) => o.value === free)) freeSel.append(h('option', { value: free }, `${free} %`));
        freeSel.value = free;
      }
      const windows = windowPlan(a, Date.now(), support(data.meta.value?.agent_features, a.provider, 'windows'));
      keepRow.hidden = !manage || !windows.offer;
      keepNote.hidden = !manage || windows.offer || !windows.text;
      keepNote.textContent = windows.text;
      keepText.textContent = windows.text;
      const ws = windows.status;
      keepState.hidden = !ws;
      keepState.textContent = !ws ? ''
        : ws.kind === 'started' ? `Galactus started the current window at ${fmtClock(ws.at)}.`
          : ws.kind === 'held' ? `The next window starts at ${fmtClock(ws.at)}, so that it does not reset together with another account's.`
            : ws.text;
      if (keep.input.checked !== !!a.keep_window && !keep.input.disabled) keep.input.checked = !!a.keep_window;
    };
    el.update(a0);
    return el;
  }

  async function removeAccount(a) {
    const n = (a.usage && a.usage.active_sessions) || 0;
    const ok = await confirm({
      title: `Remove ${a.label || 'this account'}?`,
      message: `The ${agentLabel(a.provider)} account leaves the pool and its stored login is deleted. The subscription itself is not touched.`,
      detail: n ? note(`${plural(n, 'session is', 'sessions are')} running on this account right now and will lose it. Hand them off to another account first, or disable the account and wait.`, { tone: 'warning', icon: 'alert' }) : null,
      confirmLabel: 'Remove account',
      danger: true,
    });
    if (!ok) return;
    try {
      await api.accounts.remove(a.id);
      data.accounts.remove(a.id);
      toast(`${a.label || 'Account'} removed`, { tone: 'ok' });
    } catch (err) {
      toastError(err);
    }
  }

  return { dispose: () => s.dispose() };
}

/** Asks for provider and label, creates the account, then offers the login. */
async function addAccount(ctx, preset) {
  const offered = data.providers();
  const created = await sheet({ title: 'Add account' }, (close) => {
    let provider = offered.includes(preset) ? preset : offered[0];
    const choices = offered.map((p) => {
      const b = h('button', { class: 'ac-choice', type: 'button', role: 'radio', dataset: { value: p } },
        avatar(p), h('span', { class: 'grow' }, h('span', { class: 'ac-choice-name' }, agentLabel(p)), h('small', null, PROVIDER_HINT[p] || 'A subscription for this agent')),
        icon('circle-check', { cls: 'ac-choice-mark' }));
      b.addEventListener('click', () => pick(p));
      return b;
    });
    const pick = (p) => {
      provider = p;
      for (const b of choices) {
        const on = b.dataset.value === p;
        b.setAttribute('aria-checked', String(on));
        b.tabIndex = on ? 0 : -1;
      }
    };
    const group = h('div', { class: 'ac-choices', role: 'radiogroup', aria: { label: 'Provider' } }, choices);
    group.addEventListener('keydown', (e) => {
      const step = e.key === 'ArrowDown' || e.key === 'ArrowRight' ? 1 : e.key === 'ArrowUp' || e.key === 'ArrowLeft' ? -1 : 0;
      if (!step) return;
      e.preventDefault();
      const next = choices[(offered.indexOf(provider) + step + choices.length) % choices.length];
      next.click();
      next.focus();
    });
    pick(provider);

    const name = h('input', { class: 'input', type: 'text', placeholder: 'Personal Max', maxlength: 60, autocomplete: 'off', enterkeyhint: 'done' });
    const err = h('div');
    const submit = h('button', { class: 'btn btn-primary', type: 'button', onclick: () => form.requestSubmit() }, 'Add account');
    const form = h('form', { class: 'ac-form', novalidate: true },
      h('div', { class: 'field' }, h('span', { class: 'field-label' }, 'Provider'), group),
      field('Label', name, 'A name you will recognise in the pool, for example the plan or whose subscription it is.'),
      note('Accounts are subscriptions, not API keys. After adding one you log in once, in a terminal that runs the CLI\'s own login.'),
      err);
    form.addEventListener('submit', (e) => {
      e.preventDefault();
      const text = name.value.trim();
      if (!text) { fill(err, h('p', { class: 'inline-error', role: 'alert' }, 'Give the account a label.')); name.focus(); return; }
      busy(submit, async () => {
        const acct = await api.accounts.add(provider, text);
        // That it is mine is only in the shares.
        await data.refresh('shares');
        data.accounts.upsert(acct);
        close(acct);
      }, err);
    });
    return { body: form, foot: [h('button', { class: 'btn btn-ghost', type: 'button', onclick: () => close() }, 'Cancel'), submit] };
  });
  if (!created || !created.id) return;

  const go = await sheet({ title: `${created.label} added` }, (close) => ({
    body: [
      h('div', { class: 'ac-added' }, avatar(created.provider), h('div', { class: 'grow' },
        h('div', { class: 'ac-choice-name' }, created.label), h('div', { class: 'muted small' }, agentLabel(created.provider))), pill('Not logged in', 'warning')),
      h('p', { class: 'muted' }, `One step is left: log in. Galactus opens a terminal running the ${agentShort(created.provider)} CLI's own login; follow its steps (usually a link to open and a code to paste back). Its plan, models and usage are read from the CLI as soon as the login is done.`),
      trainingNote(created.provider, true),
    ],
    foot: [
      h('button', { class: 'btn btn-ghost', type: 'button', onclick: () => close(false) }, 'Later'),
      h('button', { class: 'btn btn-primary', type: 'button', onclick: () => close(true) }, icon('terminal'), 'Log in now'),
    ],
  }));
  if (go) ctx.navigate(`/accounts/${encodeURIComponent(created.id)}/login`);
}
