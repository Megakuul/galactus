// What an account's usage numbers say about the rest of its window.

import { isZeroTime } from './format.js';
import { gapText } from './features.js';

const future = (t, now) => !isZeroTime(t) && new Date(t).getTime() > now;

/**
 * When Galactus can use the account again, or null if it can now. A limit is
 * used up at 100 %, or earlier by what the account's owner keeps free
 * (`headroom`), and blocks work until its reset like a limit the provider
 * reported.
 * @returns {{until: string, headroom: boolean} | null} headroom: only what is
 *   kept free is in the way
 */
export function blockedUntil(a, now = Date.now()) {
  const u = a.usage || {};
  const latest = (full) => {
    const times = [];
    if (future(u.limited_until, now)) times.push(u.limited_until);
    if (Number.isFinite(u.window_percent) && u.window_percent >= full && future(u.window_resets, now)) times.push(u.window_resets);
    if (Number.isFinite(u.weekly_percent) && u.weekly_percent >= full && future(u.weekly_resets, now)) times.push(u.weekly_resets);
    return times.length ? times.reduce((m, t) => (new Date(t) > new Date(m) ? t : m)) : null;
  };
  const until = latest(100 - (a.headroom || 0));
  return until && { until, headroom: !latest(100) };
}

// ------------------------------------------------- limits of single models

/** What a session's model is called: as it was given and as the CLI resolves it ('' is the CLI's own choice). */
function modelNames(a, model) {
  const id = String(model || '').trim().toLowerCase();
  const names = id && id !== 'default' ? [id] : [];
  for (const m of a.info?.models || []) {
    if (id ? String(m.id).toLowerCase() === id || (id === 'default' && m.default) : m.default) {
      for (const n of [m.id, m.resolved, m.name]) if (n && n !== 'default') names.push(n.toLowerCase());
    }
  }
  if (id.startsWith('opusplan')) names.push('sonnet');
  return names;
}

/** Whether a limit of single models counts for a session on `model` (core.Account.HasLimit). */
export function limitCovers(a, limit, model) {
  const names = modelNames(a, model);
  if (!names.length) return !limit.own;
  return names.some((n) => (limit.models || []).some((w) => w && n.includes(w)));
}

/**
 * The account as a session on `model` sees it: with the limits of that model
 * counted into its usage. The same rule as core.Account.For.
 */
export function accountFor(a, model) {
  const limits = a?.usage?.models || [];
  if (!limits.length) return a;
  const mine = limits.filter((l) => limitCovers(a, l, model));
  const u = { ...a.usage, models: [] };
  const own = mine.find((l) => l.own);
  if (own) for (const k of ['window_percent', 'window_resets', 'no_window', 'weekly_percent', 'weekly_resets', 'no_weekly', 'limited_until']) u[k] = own[k];
  const later = (x, y) => (isZeroTime(x) ? false : isZeroTime(y) || new Date(x) > new Date(y));
  for (const l of mine) {
    if (l.own) continue;
    for (const k of ['window', 'weekly']) {
      const [pct, resets, none] = [`${k}_percent`, `${k}_resets`, k === 'window' ? 'no_window' : 'no_weekly'];
      if (!(l[pct] >= 0)) continue;
      const [have, more] = [Math.min(u[pct] ?? -1, 100), Math.min(l[pct], 100)];
      if (u[none] || more > have || (more === have && later(l[resets], u[resets]))) { u[pct] = l[pct]; u[resets] = l[resets]; u[none] = false; }
    }
    if (later(l.limited_until, u.limited_until)) u.limited_until = l.limited_until;
  }
  return { ...a, usage: u };
}

/** The limits of single models to show: each with its numbers and until when it is used up, if it is. */
export function modelLimits(a, now = Date.now()) {
  return (a?.usage?.models || []).map((l) => ({ ...l, blocked: blockedUntil({ headroom: a.headroom, usage: l }, now) }));
}

/** What the account's own numbers are for: only Google's models where others have a quota of their own; else ''. */
export const mainQuota = (a) => (a?.provider === 'antigravity' && (a.usage?.models || []).some((l) => l.own) ? 'Gemini' : '');

/** Whether an account in the pool gets no work until somebody logs it in. */
export const needsLogin = (a) => !!a && !a.disabled && !!a.needs_login;

/**
 * What a provider says about going on with another account at a limit, for
 * who presses the button; '' where its terms say nothing.
 */
export const moveTerms = (provider) => ({
  codex: 'OpenAI\'s terms forbid getting around usage limits, and moving may count as that.',
  antigravity: 'Google prohibits switching accounts automatically at a limit and has suspended accounts for it.',
})[provider] || '';

/** Says that an account a session could go on with is free, and what its provider says about moving. */
export const freeLine = (a) => (a.by_itself ? `The session goes on with ${a.label} by itself in a moment.` : [`${a.label} is free${a.left >= 0 ? `, ${Math.round(a.left)}% left` : ''}.`, moveTerms(a.provider)].filter(Boolean).join(' '));

/** Where an account is logged in. */
export const loginPath = (id) => `/accounts/${encodeURIComponent(id)}/login`;

/** Whether an account can be given work now, if `model` is given on that model, else on any. */
export function canWork(a, now = Date.now(), model = null) {
  if (a.disabled || a.needs_login) return false;
  if (model !== null) return !blockedUntil(accountFor(a, model), now);
  return !blockedUntil(a, now) || modelLimits(a, now).some((l) => l.own && !l.blocked);
}

export const WINDOW_MS = 5 * 3600_000;

// Before this much of the window has passed, or this little is used, a pace
// says nothing.
const MIN_ELAPSED = 20 * 60_000;
const MIN_PERCENT = 5;

/**
 * When the 5-hour window is used up if work goes on at its average pace so
 * far, as a Date, or null: the pace is unknown, or the window resets first.
 */
export function windowUsedUpAt(usage, now = Date.now()) {
  const u = usage || {};
  const pct = u.window_percent;
  if (!Number.isFinite(pct) || pct < MIN_PERCENT || pct >= 100 || isZeroTime(u.window_resets) || isZeroTime(u.updated_at)) return null;
  const resets = new Date(u.window_resets).getTime();
  if (resets <= now) return null;
  const start = resets - WINDOW_MS;
  const elapsed = new Date(u.updated_at).getTime() - start;
  if (elapsed < MIN_ELAPSED) return null;
  const at = start + (elapsed * 100) / pct;
  return at > now && at < resets ? new Date(at) : null;
}

// What the starting of windows costs, per provider that allows it.
const WINDOW_COST = {
  claude: 'about 600 tokens of Haiku',
  codex: 'about 11,000 tokens of the smallest model, mostly Codex’s own instructions',
};

/**
 * What an account's card says about the planning of its 5-hour windows:
 * whether there is a switch (support: how far its agent has the feature), what it does and costs, and how it stands.
 */
export function windowPlan(account, now = Date.now(), support = { state: 'yes' }) {
  const a = account || {};
  const u = a.usage || {};
  if (u.no_window) return { offer: false, text: 'This plan has no 5-hour limit, so there are no windows to plan.', status: null };
  if (support.state === 'no') return { offer: false, text: `Galactus does not start 5-hour windows here. ${gapText(support)}`, status: null };
  const cost = WINDOW_COST[a.provider];
  if (!cost) return { offer: false, text: '', status: null };
  const text = `Starts the next window when the last one ends, so the reset comes sooner when you need it. With several accounts the resets are spread. Costs one tiny request up to five times a day (${cost}), which counts towards the plan.${a.provider === 'codex' ? ' OpenAI’s terms do not mention starting a window early; they forbid circumventing rate limits.' : ''}`;
  const at = (t) => (isZeroTime(t) ? 0 : new Date(t).getTime());
  let status = null;
  if (a.keep_window && !a.disabled) {
    const resets = at(u.window_resets);
    const started = at(u.window_started);
    if (resets > now && started && Math.abs(started + WINDOW_MS - resets) < 65 * 60_000) status = { kind: 'started', at: new Date(started) };
    else if (resets <= now && at(u.window_next) > now) status = { kind: 'held', at: new Date(u.window_next) };
    else if (resets <= now && u.window_problem) status = { kind: 'problem', text: u.window_problem };
  }
  return { offer: true, text, status };
}
