// The one client for docs/API.md (revisions 1 to 5). Every route the UI uses
// is a function here, so the contract with the server can be read in one
// place.
//
// Every failure becomes an ApiError whose message is what the user should
// read: the server's {"error": "..."} text when there is one, otherwise a
// description of what went wrong on the way.
//
// Routes answer 501 when their part of galactusd is not wired; `optional()`
// turns that (and 404/405) into a fallback value so the screen still works.
//
// A 403 with {"reauth_required": true} means the action needs a passkey
// confirmation made in the last few minutes: the handler registered with
// onReauth() runs the ceremony and the request is repeated once.
//
// Only routes that docs/API.md describes are called. What the UI derives
// instead of asking for: the queue and the changed files of a session come
// from its events; a node's jobs from the jobs of the open sessions.

import { play as sound } from '../ui/sound.js';

export const BASE = '/api/v1';

export class ApiError extends Error {
  constructor(message, status, extra) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    // A 503 for "no account available" carries when one frees up.
    this.until = extra && extra.until ? extra.until : null;
    this.reauth = !!(extra && extra.reauth_required);
    // Galactus is going down for a moment and has not done what was asked.
    this.restarting = !!(extra && extra.restarting);
    // A deployment that was refused because these secrets have no value.
    this.missingSecrets = (extra && extra.missing_secrets) || [];
  }
}

/** True when the server does not have the route, or it is switched off. */
export const isMissing = (err) => err instanceof ApiError && (err.status === 404 || err.status === 405 || err.status === 501);

let reauth = null;
/** Registers the function that gets a fresh passkey confirmation. */
export function onReauth(fn) { reauth = fn; }

async function errorFrom(res) {
  let msg = '';
  let extra = null;
  try {
    const text = await res.text();
    try {
      const j = JSON.parse(text);
      msg = j && (j.error || j.message);
      extra = j;
    } catch {
      msg = text.trim().slice(0, 300);
    }
  } catch { /* body unreadable */ }
  return new ApiError(msg || `${res.status} ${res.statusText || 'request failed'}`, res.status, extra);
}

// How long a request waits for a Galactus that restarts, and how often it asks.
const KEY = 'Idempotency-Key';
const PATIENCE = 90_000;
const LONG = 5_000;
const PAUSES = [300, 700, 1500, 2500];

/**
 * True when a request that failed may be sent again without doing anything
 * twice: Galactus said that it did nothing because it restarts, or nobody was
 * there and the request reads, sets or deletes, or has a key by which Galactus
 * knows it.
 */
export function repeatable(method, err, online = true, keyed = false) {
  if (!(err instanceof ApiError)) return false;
  if (err.restarting) return true;
  const same = method === 'GET' || method === 'HEAD' || method === 'PUT' || method === 'DELETE';
  return (same || keyed) && online && (err.status === 0 || err.status === 502 || err.status === 504);
}

/** A name for a request, so that one sent twice is done once. */
export const requestKey = () => Array.from(crypto.getRandomValues(new Uint8Array(12)), (b) => b.toString(16).padStart(2, '0')).join('');

/** Resolves after ms; rejects like fetch when signal aborts. */
export const pause = (ms, signal) => new Promise((resolve, reject) => {
  const stop = () => { clearTimeout(t); reject(new DOMException('Aborted', 'AbortError')); };
  if (signal && signal.aborted) { reject(new DOMException('Aborted', 'AbortError')); return; }
  const t = setTimeout(() => { if (signal) signal.removeEventListener('abort', stop); resolve(); }, ms);
  if (signal) signal.addEventListener('abort', stop, { once: true });
});

let acted = null;
/** Registers the function that hears of every request that changed something: its path and its body, if that is JSON. */
export function onAct(fn) { acted = fn; }

/** One request; a restart of Galactus only makes it take longer. */
async function send(method, path, init, opts) {
  const res = await sendPatiently(method, path, init, opts);
  if (acted && method !== 'GET' && method !== 'HEAD') acted(path, typeof init.body === 'string' ? JSON.parse(init.body) : {});
  return res;
}

async function sendPatiently(method, path, init, opts) {
  let lost = 0; // since when nobody answers
  let long = 0;
  for (let i = 0; ; i++) {
    const began = Date.now();
    try {
      return await sendOnce(method, path, init, opts);
    } catch (err) {
      // It was deleted the first time, and only the answer got lost.
      if (i && method === 'DELETE' && err.status === 404) return new Response(null, { status: 204 });
      const online = typeof navigator === 'undefined' || navigator.onLine !== false;
      // One that worked for a while and was cut off had arrived: the wait for
      // Galactus begins anew, but not for ever.
      if (!lost || (Date.now() - began > LONG && ++long < 3)) lost = Date.now();
      if (!repeatable(method, err, online, !!(init.headers && init.headers[KEY])) || Date.now() - lost > (opts.patience ?? PATIENCE)) throw opts.quiet ? err : heard(method, err);
      await pause(PAUSES[Math.min(i, PAUSES.length - 1)], opts.signal);
    }
  }
}

async function sendOnce(method, path, init, opts, retried = false) {
  let res;
  try {
    res = await fetch(BASE + path, { method, credentials: 'same-origin', signal: opts.signal, ...init });
  } catch (err) {
    if (err && err.name === 'AbortError') throw err;
    throw new ApiError(typeof navigator !== 'undefined' && navigator.onLine === false
      ? 'You are offline. The request was not sent.'
      : 'Could not reach the server. Check the connection and try again.', 0);
  }
  if (res.status === 401 && !opts.quiet401 && typeof window !== 'undefined') {
    window.dispatchEvent(new CustomEvent('galactus:unauthorized'));
  }
  if (!res.ok) {
    const err = await errorFrom(res);
    if (err.reauth && reauth && !retried && !opts.noReauth) {
      // Resolves once confirmed; rejects if the user backs out.
      await reauth();
      return sendOnce(method, path, init, opts, true);
    }
    throw err;
  }
  return res;
}

/**
 * The one place a failure is heard: a request that was meant to change
 * something and did not. Reading (GET) is silent, and so are an expired
 * login (401), a passkey confirmation that is still to come, and a route
 * this server does not have (callers fall back from those).
 */
function heard(method, err) {
  if (method !== 'GET' && method !== 'HEAD' && err.status !== 401 && !err.reauth && err.status !== 405 && err.status !== 501) sound('error');
  return err;
}
/** Passes a result on, playing `name` on the way. */
const sounding = (name) => (value) => { sound(name); return value; };

/**
 * @param {string} method
 * @param {string} path below /api/v1
 * @param {object} [body] JSON body
 * @param {{signal?: AbortSignal, quiet401?: boolean, quiet?: boolean, keepalive?: boolean}} [opts] quiet: a failure makes no sound
 */
export async function request(method, path, body, opts = {}) {
  const init = { headers: { Accept: 'application/json' } };
  if (body !== undefined) {
    init.headers['Content-Type'] = 'application/json';
    init.body = JSON.stringify(body);
  }
  if (opts.key) init.headers[KEY] = opts.key;
  if (opts.keepalive) init.keepalive = true; // goes out although the page goes
  const res = await send(method, path, init, opts);
  if (res.status === 204) return {};
  const ct = res.headers.get('Content-Type') || '';
  if (!ct.includes('json')) return {};
  return res.json();
}

const get = (p, o) => request('GET', p, undefined, o);
const post = (p, b, o) => request('POST', p, b === undefined ? {} : b, o);
/** A POST that creates something: sent again, it creates nothing new. */
const create = (p, b) => post(p, b, { key: requestKey() });
/** A POST that sets a state: a second one finds it set. */
const setting = create;
/** A POST that looks, checks or begins something: a second one does no harm. */
const again = (p, b, o) => post(p, b, { ...o, key: requestKey() });
/** A POST that Galactus does once and whose answer it remembers (api/once.go). */
const once = create;
const put = (p, b, o) => request('PUT', p, b, o);
const patch = (p, b, o) => request('PATCH', p, b, o);
const del = (p, o) => request('DELETE', p, undefined, o);
const e = encodeURIComponent;

/** Query string from an object, skipping empty values. */
export function qs(params) {
  const parts = [];
  for (const [k, v] of Object.entries(params || {})) {
    if (v === undefined || v === null || v === '' || v === false) continue;
    parts.push(`${e(k)}=${e(v === true ? '1' : v)}`);
  }
  return parts.length ? '?' + parts.join('&') : '';
}

const list = (p, o) => get(p, o).then((v) => (Array.isArray(v) ? v : []));

/**
 * For assumed routes: resolves to `fallback` when the server does not have
 * the route, so a screen built on it still renders.
 */
export function optional(promise, fallback) {
  return promise.catch((err) => { if (isMissing(err)) return fallback; throw err; });
}

/** Plain text body (logs, diffs). */
async function text(path, opts = {}) {
  const res = await send('GET', path, { headers: { Accept: 'text/plain' } }, opts);
  return res.text();
}

/**
 * Follows a text/plain stream, calling onChunk with each decoded piece.
 * Resolves when the stream ends; rejects with AbortError when aborted.
 */
async function follow(path, onChunk, opts = {}) {
  const res = await send('GET', path, { headers: { Accept: 'text/plain' } }, opts);
  if (!res.body) { onChunk(await res.text()); return; }
  const reader = res.body.getReader();
  const dec = new TextDecoder();
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    onChunk(dec.decode(value, { stream: true }));
  }
  const rest = dec.decode();
  if (rest) onChunk(rest);
}

/** Sends JSON and reads the answer as one JSON object per line. */
async function lines(method, path, body, onLine, opts = {}) {
  const res = await send(method, path, body === undefined ? { headers: { Accept: 'text/plain' } }
    : { headers: { 'Content-Type': 'application/json', Accept: 'text/plain' }, body: JSON.stringify(body) }, opts);
  let buf = '';
  const feed = (chunk) => {
    buf += chunk;
    for (let i = buf.indexOf('\n'); i >= 0; i = buf.indexOf('\n')) {
      const line = buf.slice(0, i).trim();
      buf = buf.slice(i + 1);
      if (!line) continue;
      try { onLine(JSON.parse(line)); } catch { /* a line that is not ours */ }
    }
  };
  if (!res.body) { feed(await res.text() + '\n'); return; }
  const reader = res.body.getReader();
  const dec = new TextDecoder();
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    feed(dec.decode(value, { stream: true }));
  }
  feed(dec.decode() + '\n');
}

async function blob(path, opts = {}) {
  const res = await send('GET', path, {}, opts);
  return res.blob();
}

/** WebSocket URL for an API path, on the page's own origin. */
export function wsURL(path) {
  const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
  return `${proto}//${location.host}${BASE}${path}`;
}

export const auth = {
  state: () => get('/auth/state', { quiet401: true }),
  /** What an invitation is for: {name, role, expires_at}; 404 when it is not valid any more. */
  invite: (token) => again('/auth/invite', { invite: token }, { quiet401: true }),
  registerBegin: (body) => again('/auth/register/begin', body, { quiet401: true }),
  registerFinish: (cred) => post('/auth/register/finish', cred, { quiet401: true }),
  loginBegin: () => again('/auth/login/begin', {}, { quiet401: true }),
  loginFinish: (cred) => post('/auth/login/finish', cred, { quiet401: true }),
  reauthBegin: () => again('/auth/reauth/begin', {}, { noReauth: true }),
  reauthFinish: (cred) => post('/auth/reauth/finish', cred, { noReauth: true }),
  logout: () => again('/auth/logout', {}, { quiet401: true }),
  passkeys: () => list('/auth/passkeys'),
  removePasskey: (id) => del(`/auth/passkeys/${e(id)}`),
};

export const meta = () => get('/meta');

export const users = {
  /** [{id, name, role, disabled, blocked, block, created_at, passkeys}]; block and the count of passkeys only for administrators. */
  list: (o) => optional(list('/users', o), []),
  /** {name?, role?, disabled?}; asks for a passkey confirmation. */
  update: (id, fields) => patch(`/users/${e(id)}`, fields),
  remove: (id) => del(`/users/${e(id)}`),
  /** Lets a user back in whom the guard blocked; asks for a passkey confirmation. */
  unblock: (id) => setting(`/users/${e(id)}/unblock`),
  /** A one-time link to a new passkey for a user who lost theirs: {invite, token, url}; asks for a passkey confirmation. */
  passkeyLink: (id) => again(`/users/${e(id)}/passkey-link`),
};

/** Work of others that waits for the owner of a project (core.Approval). Only the owner decides. */
export const approvals = {
  list: (o) => optional(list('/approvals', o), []),
  approve: (id) => once(`/approvals/${e(id)}/approve`),
  refuse: (id) => once(`/approvals/${e(id)}/refuse`),
  image: (id, name, o) => blob(`/approvals/${e(id)}/images/${e(name)}`, o),
};

/** What the guard reported: attacks, for administrators, and requests that wait for the owner of a project. */
export const guard = {
  reports: (o) => optional(list('/guard/reports', o), []),
  close: (id) => once(`/guard/reports/${e(id)}/close`),
  /** Lets through what was held back; asks for a passkey confirmation, except the owner of a project. */
  deliver: (id) => once(`/guard/reports/${e(id)}/deliver`),
};

export const invites = {
  list: (o) => list('/invites', o),
  /** {invite, token, url}; the link is not stored and cannot be read again. */
  create: (name, role) => again('/invites', { name, role }),
  remove: (id) => del(`/invites/${e(id)}`),
};

/** Who owns and may use what: {project: {id: {owner, level, grants}}, account, node}. */
export const shares = {
  get: (o) => optional(get('/shares', o), null),
  /** {grants?, owner?}; grants replaces the whole map of user ID or "*" to "read" or "use". */
  set: (kind, id, body) => put(`/shares/${kind}/${e(id)}`, body),
};

/** One call for the home screen; null when the server does not have it. */
export const overview = (o) => optional(get('/overview', o), null);

export const projects = {
  list: (o) => list('/projects', o),
  get: (id, o) => get(`/projects/${e(id)}`, o),
  create: (body) => once('/projects', body),
  archive: (id) => del(`/projects/${e(id)}`),
  /** What has to pass before a delivery: {checks: [{name, run, if, os, from, off, applies}]}. */
  checks: (id, o) => get(`/projects/${e(id)}/checks`, o),
  /** Deletes it here for good; `slug` is its short name again. Needs a fresh passkey confirmation. Resolves to {offline_nodes}. */
  remove: (id, slug) => once(`/projects/${e(id)}/delete`, { confirm: slug }),
  /** Whose work goes through without the owner's approval: {owner, trusted: [user IDs], others}. */
  trusted: (id, o) => get(`/projects/${e(id)}/trusted`, o),
  /** For the owner alone; asks for a passkey confirmation. */
  setTrusted: (id, trusted) => put(`/projects/${e(id)}/trusted`, { trusted }),
  memory: (id, o) => get(`/projects/${e(id)}/memory`, o),
  // The image as a Blob, to show from a blob: URL; an <img src> is refused.
  // `version` is the project's `icon`: it only keeps the HTTP cache apart.
  icon: (id, version, o) => blob(`/projects/${e(id)}/icon` + qs({ v: version }), o),
  /** Any subset of {name, default_agent, account_id, ai_traces, audience, auto_push}; resolves to the project. */
  update: (id, fields) => patch(`/projects/${e(id)}`, fields),
  /** Links the project to another GitHub repository ("owner/name"); needs a fresh passkey confirmation. */
  setRepository: (id, repo) => put(`/projects/${e(id)}/repository`, { github_repo: repo }),
  /** Creates it on GitHub, private and empty, and links the project to it; needs a fresh passkey confirmation. */
  createRepository: (id, repo) => put(`/projects/${e(id)}/repository`, { github_repo: repo, create: true }),
  /** The states its default branch was in, newest first: [{commit, subject, author, at}]. `before` continues after that commit. */
  states: (id, { before, limit } = {}, o) => get(`/projects/${e(id)}/states` + qs({ before, limit }), o),
  /** What going back to a state would do: {to, tip, undone, count, files, pull_request}. */
  lookBack: (id, commit, o) => get(`/projects/${e(id)}/states/${e(commit)}`, o),
  /** Brings its files back as a new commit; `tip` is that of lookBack, 409 if the branch moved since. Resolves to the delivery. */
  goBack: (id, commit, tip) => once(`/projects/${e(id)}/go-back`, { commit, tip }),
  /** What the file of a project would have, and what stays behind. */
  exportLook: (id, o) => get(`/projects/${e(id)}/export/look`, o),
  /** For an <a href download>. */
  exportURL: (id) => `${BASE}/projects/${e(id)}/export`,
  /** Makes a project from such a file: {project, ideas, questions, notes}. */
  import: async (file, { name, link, start, accounts = [] }) => {
    const res = await send('POST', `/projects/import${qs({ name, link: link ? 1 : '', start: start ? 1 : '', accounts: accounts.join(',') })}`,
      { body: file, headers: { [KEY]: requestKey(), Accept: 'application/json', 'Content-Type': 'application/octet-stream' } }, {});
    return res.json();
  },
  /** The profile the project's sessions work with: {profile, instructions}. */
  audience: (id, o) => get(`/projects/${e(id)}/audience`, o),
  /** The user's chat about the project: {messages: [{role, text, time, error?, agent?, commit?, files?: [{name, size}], ideas?: [{id, text, priority, change?, note?}]}], busy}. */
  chat: (id, o) => get(`/projects/${e(id)}/chat`, o),
  /** Asks in the chat; question is a name for it, under which it can be sent again without being asked twice; files as upload().run() of core/upload.js names them. onEvent gets {step}, {delta}, {text}, {idea}, and last {done} or {error}. Aborting does not stop the answer. */
  askChat: (id, question, textBody, files, onEvent, o) => lines('POST', `/projects/${e(id)}/chat`, { id: question, text: textBody, files }, onEvent, o),
  /** A file attached to a question, as a Blob. */
  chatFile: (id, name, o) => blob(`/projects/${e(id)}/chat/files/${e(name)}`, o),
  /** The answer being written, from its start, as askChat reports it. */
  followChat: (id, onEvent, o) => lines('GET', `/projects/${e(id)}/chat/answer`, undefined, onEvent, o),
  stopChat: (id) => del(`/projects/${e(id)}/chat/answer`),
  clearChat: (id) => del(`/projects/${e(id)}/chat`),
  /** Has a session check everything ever asked for in the project: {session, started}; not started when one is still at it. */
  /** Has a session write the memory files the project lacks: {session, started}, as resync; 409 when it has them all. */
  writeMemory: (id) => setting(`/projects/${e(id)}/memory`),
  resync: (id) => setting(`/projects/${e(id)}/resync`),
};

/** "Go on your own" of a project; every call resolves to where it stands (core.Onward with auto_start and waits). */
const own = (id, idea, what) => (why = '') => post(`/projects/${e(id)}/onward/ideas/${e(idea)}/${what}`, what === 'allow' ? undefined : { why });
export const onward = {
  get: (id, o) => get(`/projects/${e(id)}/onward`, o),
  /** change: {enabled?, preset?, wish?}; what is missing stays. */
  set: (id, change) => put(`/projects/${e(id)}/onward`, change),
  /** An entry of the list of what is needed: {text?, dropped?}; without `need` it is added. */
  need: (id, need, change) => (need ? put(`/projects/${e(id)}/onward/needs/${e(need)}`, change) : post(`/projects/${e(id)}/onward/needs`, change)),
  direction: (id, textBody) => put(`/projects/${e(id)}/onward/direction`, { text: textBody }),
  look: (id) => post(`/projects/${e(id)}/onward/look`),
  refuse: (id, idea, why) => own(id, idea, 'refuse')(why),
  undo: (id, idea, why) => own(id, idea, 'undo')(why),
  allow: (id, idea) => own(id, idea, 'allow')(),
};

/** An audience profile with the instructions agents are given for it: {profile, instructions}. */
export const audiences = {
  get: (id, o) => get(`/audiences/${e(id)}`, o),
};

/**
 * The GitHub token, the owner of new repositories and the commit identity:
 * {github: {token_set, token_source, login, owner, checked_at, error, accounts}, git: {name, email}}.
 * Tokens and keys are only ever sent, never returned.
 */
/** What every agent is told in every project: {text, repository, repository_fixed, max_bytes, problem}. */
export const rules = {
  get: (o) => get('/settings/rules', o),
  set: (changes) => put('/settings/rules', changes),
};

/** Checks before a delivery, for all projects: {checks, in_force, repository, problem}. */
export const checks = {
  get: (o) => get('/settings/checks', o),
  set: (list) => put('/settings/checks', { checks: list }),
};

export const integrations = {
  get: (o) => get('/settings/integrations', o),
  /** {token?, owner?}; token '' removes it. Asks for a passkey confirmation. */
  setGitHub: (body) => put('/settings/integrations/github', body),
  setGit: (body) => put('/settings/integrations/git', body),
  /** Further tokens, each for the repositories of some owners: {token, owners}. */
  addAccount: (body) => once('/settings/integrations/github/accounts', body),
  /** A GitHub App, used where it is installed: {app_id, private_key}. */
  addApp: (body) => once('/settings/integrations/github/accounts', body),
  /** {private_key?}; without one GitHub is only asked where the app is installed now. */
  setApp: (id, body = {}) => put(`/settings/integrations/github/accounts/${e(id)}`, body),
  /** {owners, token?}; without a token the current one stays. */
  setAccount: (id, body) => put(`/settings/integrations/github/accounts/${e(id)}`, body),
  removeAccount: (id) => del(`/settings/integrations/github/accounts/${e(id)}`),
};

/**
 * The backups of the installation: {backups: [core.BackupSetting]}. Passwords
 * and keys are only ever sent; a new password comes back once, as `password`.
 */
export const backups = {
  get: (o) => get('/settings/backups', o),
  /** {enabled, repository, schedule, password?, new_password?, env?}. Asks for a passkey confirmation, like remove and confirm. */
  set: (kind, body) => put(`/settings/backups/${e(kind)}`, body),
  remove: (kind) => del(`/settings/backups/${e(kind)}`),
  /** The recovery password of the backup of Galactus itself is kept elsewhere. */
  confirm: () => setting('/settings/backups/state/confirm'),
  /** {ok, message}, also when the storage does not answer. */
  test: (kind) => again(`/settings/backups/${e(kind)}/test`),
  run: (kind) => once(`/settings/backups/${e(kind)}/run`),
  /** Begins to read the newest backup of Galactus itself; `trial` in the settings says how it goes. */
  tryRestore: (password) => again('/settings/backups/state/try', password ? { password } : {}),
};

/**
 * Who the commits made on my request name, and whether they are signed:
 * {name, email, sign, public_key, default: {name, email}}.
 */
export const myGit = {
  get: (o) => get('/me/git', o),
  /** {name, email, sign}; name and email empty: the installation's identity. */
  set: (body) => put('/me/git', body),
  newKey: () => once('/me/git/key'),
  removeKey: () => del('/me/git/key'),
};

/** What I have seen, on any device: {marks: {name: time}}, see core/seen.js. */
export const seen = {
  get: (o) => get('/me/seen', o),
  add: (marks, o) => put('/me/seen', { marks }, { quiet: true, ...o }),
};

export const sessions = {
  list: (project, o) => list('/sessions' + qs({ project }), o),
  get: (id, o) => get(`/sessions/${e(id)}`, o),
  start: (body) => create('/sessions', body).then(sounding('signature')),
  /** Newest n events before `before` (omit for the latest), ascending. */
  tail: (id, n, before, o) => list(`/sessions/${e(id)}/events` + qs({ tail: n, before }), o),
  after: (id, seq, limit, o) => list(`/sessions/${e(id)}/events` + qs({ after: String(seq), limit }), o),
  /** now: deliver into the running turn (interrupting it) instead of queueing. */
  send: (id, textBody, now = false) => create(`/sessions/${e(id)}/messages`, now ? { text: textBody, now: true } : { text: textBody }),
  /** Removes a queued message; its ID comes from the "queued" state event. */
  /** priority: 'high', '' (normal) or 'low'. */
  prioritize: (id, messageID, priority) => put(`/sessions/${e(id)}/queue/${e(messageID)}`, { priority }),
  unqueue: (id, messageID) => del(`/sessions/${e(id)}/queue/${e(messageID)}`),
  interrupt: (id) => once(`/sessions/${e(id)}/interrupt`),
  /** Answers when the pause is under way; the state becomes "paused" once the agent wrote its status. */
  pause: (id) => setting(`/sessions/${e(id)}/pause`),
  resume: (id) => setting(`/sessions/${e(id)}/resume`),
  /** Whether the session continues by itself after a usage limit: {on}. */
  autoResume: (id, o) => get(`/sessions/${e(id)}/auto-resume`, o),
  setAutoResume: (id, on) => put(`/sessions/${e(id)}/auto-resume`, { on }),
  /**
   * Asks a side question of a copy of the conversation and calls onEvent for
   * each piece of the answer ({aside}, {delta}, {step}, {text}, {error},
   * {done}). aside is '' for a new copy, else the ID an earlier call gave.
   * Aborting the signal stops the answer.
   */
  aside: (id, textBody, aside, files, onEvent, o) => lines('POST', `/sessions/${e(id)}/asides`, { text: textBody, ...(aside ? { aside } : {}), ...(files.length ? { files } : {}) }, onEvent, o),
  closeAside: (id, aside, o = {}) => (o.keepalive
    ? fetch(`${BASE}/sessions/${e(id)}/asides/${e(aside)}`, { method: 'DELETE', credentials: 'same-origin', keepalive: true }).then(() => null)
    : del(`/sessions/${e(id)}/asides/${e(aside)}`, o)),
  close: (id) => once(`/sessions/${e(id)}/close`),
  /** Closing finished sessions: {settings, sessions: [{session_id, project_id, state, reason, at}]}. */
  cleanup: (o) => get('/sessions/cleanup', o),
  /** Any of the settings; the others stay. */
  setCleanup: (settings) => put('/sessions/cleanup', settings),
  /** Checking sessions at rest: {settings, sessions: [{session_id, project_id, state, reason, at}]}. */
  followUps: (o) => get('/sessions/follow-ups', o),
  setFollowUps: (settings) => put('/sessions/follow-ups', settings),
  remove: (id) => del(`/sessions/${e(id)}`),
  /** The account a session at a limit could go on with: {account: {id, label, provider, left} | null}. */
  freeAccount: (id, o) => get(`/sessions/${e(id)}/free-account`, o),
  /** Goes on with another account in the same session, which keeps its conversation and queue. */
  move: (id, accountID) => create(`/sessions/${e(id)}/move`, { account_id: accountID }),
  /** target: {account_id, model, effort}; an empty model keeps the current one. */
  handoff: (id, target) => create(`/sessions/${e(id)}/handoff`, target),
  /**
   * Delivers the session's commits as its project is set up: {mode, commit,
   * branch, url?, unchanged?}, and for a pull request {pr, number, title}.
   * 409 when the default branch has moved.
   */
  ship: (id, title, body) => once(`/sessions/${e(id)}/ship`, { title, body }),
  jobs: (id, o) => list(`/sessions/${e(id)}/jobs`, o),
  /** {branch, default_branch, ahead, behind, uncommitted, unpushed, last_commit_subject, last_commit_time} */
  checkout: (id, o) => optional(get(`/sessions/${e(id)}/checkout`, o), null),
  /** Fetches the default branch into the checkout: {default_branch, fetched, new_commits, message}. */
  sync: (id) => once(`/sessions/${e(id)}/sync`),
  /** [{name, size, sha256, created_at, session_id, project_id}] */
  artifacts: (id, o) => optional(list(`/sessions/${e(id)}/artifacts`, o), []),
  /** May be used as an <a href download> target. */
  artifactURL: (id, name) => `${BASE}/sessions/${e(id)}/artifacts/${e(name)}`,
  terminalURL: (id, cols, rows) => wsURL(`/sessions/${e(id)}/terminal?cols=${cols}&rows=${rows}`),
  /** Hands an upload (core/upload.js) to the session: {path, name}. path is where the agent finds it. */
  takeUpload: (id, ref) => once(`/sessions/${e(id)}/files/${e(ref)}`),
};

/** What is wrong in the background: [{id, kind: 'service'|'backup'|'update'|'disk', severe, quiet, title, text, url, since}]; administrators and maintainers only. */
export const trouble = (o) => optional(list('/trouble', o), []);

export const disk = {
  /** Free space on the server: {settings: {warn_gb, stop_gb}, level: 'ok'|'low'|'full'|'unknown', free_bytes, total_bytes, doing, further}. */
  status: (o) => optional(get('/disk', o), null),
  /** Any of the settings; the others stay. */
  configure: (settings) => put('/disk', settings),
  /** What uses the disks: {kinds: [{kind, bytes}], disks: [core.DiskShare], work: [core.DiskWork], measured_at, measuring}. refresh measures again. */
  usage: (refresh) => get('/disk/usage' + qs({ refresh: refresh ? 1 : '' })),
  /** Deletes the caches nobody uses: {freed_bytes, at_work}. */
  clean: () => again('/disk/clean'),
  /** Moves a session, or with an empty session_id a whole project, to a disk: {project_id, session_id, to}. This and the next answer with the work under way. */
  move: (m) => again('/disk/move', m),
  /** Deletes the caches and the files of closed sessions on a disk. */
  free: (id) => again('/disk/free', { disk: id }),
  /** What removing the files of a session gives and takes: {state, bytes, lost}. */
  files: (session) => get(`/disk/sessions/${e(session)}`),
  /** discard: also work that is nowhere else. */
  remove: (session, discard) => again(`/disk/sessions/${e(session)}/remove`, { discard }),
  /** What each way to make room in a session frees: a core.SessionRoom. */
  room: (session) => get(`/disk/sessions/${e(session)}/room`),
  /** action: 'clean' | 'assets' | 'pack' | 'start'. {freed_bytes}; packing and starting go on afterwards. */
  makeRoom: (session, action) => again(`/disk/sessions/${e(session)}/room`, { action }),
};

export const questions = {
  open: (project, o) => list('/questions' + qs({ project }), o),
  /** All a session asked, answered ones too. */
  ofSession: (session, o) => list('/questions' + qs({ session }), o),
  answer: (id, answer) => create(`/questions/${e(id)}/answer`, { answer }).then(sounding('answer')),
  /** Hands it to another user ('*' for everyone who may answer) -> Question. */
  pass: (id, to, note = '') => create(`/questions/${e(id)}/pass`, { to, note }),
  /** Who could answer it. */
  people: (id) => list(`/questions/${e(id)}/people`),
};

/** A picture of a question; the server sends plain bytes. */
export const questionImage = (id, name, o) => blob(`/questions/${e(id)}/images/${e(name)}`, o);

export const ideas = {
  list: (project, unassigned, o) => list('/ideas' + qs({ project, unassigned }), o),
  /** files: as upload().run() of core/upload.js names them. */
  add: (projectID, textBody, files = [], after = []) => create('/ideas', { project_id: projectID || '', text: textBody, files, after }),
  /** Replaces text and files, until a session was started for it. files: all it has from now on. */
  edit: (id, textBody, files, after) => put(`/ideas/${e(id)}`, { text: textBody, files, after }),
  remove: (id) => del(`/ideas/${e(id)}`),
  /** Says that an editor is open (every few minutes) or closed: until then the idea does not start by itself. */
  editing: (id, editing) => setting(`/ideas/${e(id)}/editing`, { editing }),
  /** A file attached to the idea, as a Blob. */
  file: (id, name, o) => blob(`/ideas/${e(id)}/files/${e(name)}`, o),
  /** body: the choices of a session; prompt and files replace the idea's own; early starts it before those it waits for. */
  start: (id, body) => create(`/ideas/${e(id)}/start`, body).then(sounding('signature')),
  prioritize: (id, priority) => put(`/ideas/${e(id)}/priority`, { priority }),
  move: (id, projectID) => setting(`/ideas/${e(id)}/move`, { project_id: projectID || '' }),
  hold: (id, hold) => setting(`/ideas/${e(id)}/hold`, { hold }),
  /** Marks an idea that was started as done, or takes that back. */
  done: (id, done) => setting(`/ideas/${e(id)}/done`, { done }),
  auto: (o) => get('/ideas/auto', o),
  setAuto: (settings) => put('/ideas/auto', settings),
};

export const pullRequests = (project, limit, o) => list('/pull-requests' + qs({ project, limit }), o);
/** The pushes onto default branches: [{project_id, session_id, mode, commit, branch, title, url, delivered_at}]. */
export const deliveries = (project, limit, o) => optional(list('/deliveries' + qs({ project, limit }), o), []);

export const accounts = {
  list: (o) => list('/accounts', o),
  /** {claude: bool}: whether sessions move by themselves when a limit lasts longer than 5 hours. */
  atLimit: (o) => get('/accounts/at-limit', o),
  setAtLimit: (part) => put('/accounts/at-limit', part),
  add: (provider, label) => once('/accounts', { provider, label }),
  remove: (id) => del(`/accounts/${e(id)}`),
  setDisabled: (id, disabled) => setting(`/accounts/${e(id)}/disabled`, { disabled }),
  /** The percentage of every usage limit that Galactus leaves to the owner. */
  setHeadroom: (id, percent) => setting(`/accounts/${e(id)}/headroom`, { percent }),
  /** The size of the plan in multiples of the smallest paid one; 0 takes it from the plan. */
  setSize: (id, size) => setting(`/accounts/${e(id)}/size`, { size }),
  /** Starts each next 5-hour window right after the last one ended. */
  setKeepWindow: (id, on) => setting(`/accounts/${e(id)}/keep-window`, { on }),
  loginURL: (id, cols, rows) => wsURL(`/accounts/${e(id)}/login?cols=${cols}&rows=${rows}`),
  /** Asks the account's CLI for its plan, models and usage now; resolves to the account. */
  check: (id) => again(`/accounts/${e(id)}/check`),
};

/** [{agent, models, plans, cli_version, checked_at}]: what each provider offers. */
export const agents = { list: (o) => list('/agents', o) };

export const nodes = {
  list: (o) => list('/nodes', o),
  get: (id, o) => get(`/nodes/${e(id)}`, o),
  remove: (id) => del(`/nodes/${e(id)}`),
  rename: (id, name) => put(`/nodes/${e(id)}/name`, { name }),
  setLimits: (id, limits) => put(`/nodes/${e(id)}/limits`, limits),
  enrolToken: (ttlMinutes) => again('/nodes/enrol-token', { ttl_minutes: ttlMinutes }),
  // Must be fetched and shown from a blob: URL; an <img src> is refused.
  screenshot: (id, o) => blob(`/nodes/${e(id)}/screenshot`, o),
  /** A live screen of the machine itself: a preview to open with previews.openURL. */
  openScreen: (id) => once(`/nodes/${e(id)}/screen`),
};

/** The machine Galactus runs on: core.ServerStatus; administrators only. */
export const server = (o) => get('/server', o);

/** Installing whole machines as nodes; administrators only. */
export const machines = {
  list: (o) => get('/machines', o),
  look: (login) => again('/machines/look', login),
  install: (req) => once('/machines', req),
  remove: (id) => del(`/machines/${e(id)}`),
  followLogs: (id, onChunk, o) => follow(`/machines/${e(id)}/logs?follow=1`, onChunk, o),
};

export const jobs = {
  get: (id, o) => get(`/jobs/${e(id)}`, o),
  cancel: (id) => once(`/jobs/${e(id)}/cancel`),
  logs: (id, o) => text(`/jobs/${e(id)}/logs`, o),
  followLogs: (id, onChunk, o) => follow(`/jobs/${e(id)}/logs?follow=1`, onChunk, o),
};

export const previews = {
  list: (session, o) => list('/previews' + qs({ session }), o),
  remove: (id) => del(`/previews/${e(id)}`),
  /** A top-level navigation target, never fetched. */
  openURL: (id) => `${BASE}/previews/${e(id)}/open`,
};


export const deploy = {
  keys: (o) => list('/deploy/keys', o),
  generateKey: (name) => once('/deploy/keys', { name }),
  importKey: (name, privateKey) => once('/deploy/keys/import', { name, private_key: privateKey }),
  removeKey: (id) => del(`/deploy/keys/${e(id)}`),
  list: (filter, o) => list('/deployments' + qs(filter), o),
  start: (req) => create('/deployments', req),
  get: (id, o) => get(`/deployments/${e(id)}`, o),
  logs: (id, o) => text(`/deployments/${e(id)}/logs`, o),
  followLogs: (id, onChunk, o) => follow(`/deployments/${e(id)}/logs?follow=1`, onChunk, o),
  cancel: (id) => once(`/deployments/${e(id)}/cancel`),
  rollback: (projectID, clusterID) => create('/deployments/rollback', { project_id: projectID, cluster_id: clusterID }),
  backups: (projectID, clusterID, o) => get('/backups' + qs({ project: projectID, cluster: clusterID }), o),
  backupNow: (projectID, clusterID) => create('/backups', { project_id: projectID, cluster_id: clusterID }),
};

/** The clusters projects run in; administrators only. */
export const clusters = {
  list: (o) => list('/clusters', o),
  create: (name) => once('/clusters', { name }),
  rename: (id, name) => put(`/clusters/${e(id)}`, { name }),
  setDomain: (id, domain) => put(`/clusters/${e(id)}/domain`, { domain }),
  remove: (id) => del(`/clusters/${e(id)}`),
  dns: (id, o) => get(`/clusters/${e(id)}/dns`, o),
  audit: (id, limit, o) => list(`/clusters/${e(id)}/audit` + qs({ limit }), o),
  join: (id, req) => once(`/clusters/${e(id)}/machines`, req),
  drain: (machineID, on) => setting(`/clusters/machines/${e(machineID)}/drain`, { drain: on }),
  setSecrets: (id, projectID, values) => put(`/clusters/${e(id)}/projects/${e(projectID)}/secrets`, { values }),
  deleteSecret: (id, projectID, name) => del(`/clusters/${e(id)}/projects/${e(projectID)}/secrets/${e(name)}`),
  setUpUpdates: (machineID) => once(`/clusters/machines/${e(machineID)}/updates`),
  removeMachine: (machineID) => del(`/clusters/machines/${e(machineID)}`),
  move: (serviceID, req) => create(`/clusters/services/${e(serviceID)}/move`, req),
  setFailover: (serviceID, choice) => put(`/clusters/services/${e(serviceID)}/failover`, choice),
  /** An API token of the user's DNS provider; an empty provider takes it back. */
  setDNS: (id, provider, token) => put(`/clusters/${e(id)}/dns`, { provider, token }),
  publish: (serviceID, on) => setting(`/clusters/services/${e(serviceID)}/publish`, { public: on }),
  /** Looks at a domain from outside; it can take most of a minute. */
  check: (serviceID, domain, o) => again(`/clusters/services/${e(serviceID)}/check`, { domain }, o),
  reissue: (serviceID, domain) => once(`/clusters/services/${e(serviceID)}/certificate`, { domain }),
  removeService: (serviceID) => del(`/clusters/services/${e(serviceID)}`),
  deleteLeftover: (serviceID) => del(`/clusters/leftovers/${e(serviceID)}`),
  logs: (serviceID, lines, o) => text(`/clusters/services/${e(serviceID)}/logs` + qs({ lines }), o),
  snapshots: (serviceID, o) => list(`/clusters/services/${e(serviceID)}/snapshots`, o),
  restore: (serviceID, snapshotID) => create(`/clusters/services/${e(serviceID)}/restore`, { snapshot_id: snapshotID }),
};

export const push = {
  key: () => get('/push/key'),
  subscribe: (sub) => setting('/push/subscribe', sub),
  unsubscribe: (endpoint) => setting('/push/unsubscribe', { endpoint }),
};

export const EVENTS_URL = BASE + '/events';
