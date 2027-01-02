// The app's shared, live picture of the server: one collection per kind of
// thing, loaded on first use, kept current by the event stream and refetched
// after the stream was down. Screens subscribe to the collections; nothing
// else talks to the stream for these topics.

import * as api from './api.js';
import * as sse from './sse.js';
import { signal, collection, computed } from './store.js';
import { pref, toastSuccess } from './prefs.js';
import * as seen from './seen.js';
import { fmtTime, isZeroTime } from '../lib/format.js';
import { loginPath } from '../lib/usage.js';
import { notInstalled } from '../lib/machine.js';
import { byPriority } from '../lib/priority.js';
import { finishedWork, NOTHING_FINISHED } from '../lib/finished.js';
import { byRole } from '../lib/access.js';
import { needsOf } from '../lib/overview.js';
import { lastUsed, projectOf, recentFirst } from '../lib/recent.js';
import { clusterPath, failedOver, restoreView, restoresEnded, lostServers, lostText, serverMatter } from '../lib/cluster.js';
import { isFor, nameFor, ownerFor, waitsFor, answerLabel } from '../lib/concerns.js';
import { me, can, isAdmin, mayUse, mayManage, shares, seesAll, shareInfo, forget } from './me.js';

const byName = (a, b) => String(a.name || '').localeCompare(String(b.name || ''));
const newest = (field) => (a, b) => String(b[field] || '').localeCompare(String(a[field] || ''));

export const meta = signal(null);
export const projects = collection((p) => p.id, byName);
export const sessions = collection((s) => s.id, newest('updated_at'));
export const questions = collection((q) => q.id, (a, b) => String(a.asked_at).localeCompare(String(b.asked_at)));
export const ideas = collection((i) => i.id, (a, b) => byPriority(a, b) || newest('created_at')(a, b));
/** Starting ideas automatically: {settings, working, ideas: [{idea_id, state, reason, at}]}. */
export const autoIdeas = signal(null);
/** Closing finished sessions: {settings, sessions: [{session_id, state, reason, at}]}. */
export const cleanup = signal(null);
export const followUps = signal(null);
/** Free space on the server's disk: {settings, level, free_bytes, total_bytes}. */
export const disk = signal(null);
export const accounts = collection((a) => a.id, (a, b) => String(a.provider + a.label).localeCompare(String(b.provider + b.label)));
export const nodes = collection((n) => n.id, (a, b) => Number(b.online) - Number(a.online) || byName(a, b));
/** The machine Galactus runs on (core.ServerStatus); null for everybody but administrators and maintainers. */
export const server = signal(null);
export const jobs = collection((j) => j.id, newest('created_at'));
export const pullRequests = collection((p) => p.pr.url, newest('opened_at'));
/** Work pushed onto default branches (core.Delivered). */
export const deliveries = collection((d) => `${d.project_id}/${d.commit}`, newest('delivered_at'));
export const deployments = collection((d) => d.id, newest('started_at'));
/** What is wrong in the background, as core.Trouble. */
export const trouble = collection((t) => t.id);
/** The clusters projects run in, each with its machines and services. */
export const clusters = collection((c) => c.id, byName);
/** Machines being installed, waiting for it, or done with it. */
export const installs = collection((m) => m.id, newest('started_at'));
export const keys = collection((k) => k.id, byName);
export const previews = collection((p) => p.id, newest('created_at'));
export const users = collection((u) => u.id, (a, b) => byRole(a, b) || byName(a, b));
/** What the guard reported (core.GuardReport), newest first: for administrators, and of the category
 *  `purpose` for the owner of the project and who wrote it. */
export const guardReports = collection((r) => r.id, newest('at'));
/** Work that waits for the owner of its project, or was decided (core.Approval), newest first. */
export const approvals = collection((a) => a.id, newest('at'));

// ---------------------------------------------------------------- loading

/** name -> {state: signal({status, error}), load(force)} */
const resources = {};

function resource(name, fetch, apply) {
  const state = signal({ status: 'idle', error: null });
  let pending = null;
  const load = (force = false) => {
    if (pending) return pending;
    if (state.value.status === 'ready' && !force) return Promise.resolve();
    if (state.value.status !== 'ready') state.set({ status: 'loading', error: null });
    pending = fetch().then((v) => {
      apply(v);
      state.set({ status: 'ready', error: null });
    }).catch((err) => {
      // A failed refresh keeps showing what we have.
      if (state.value.status !== 'ready') state.set({ status: 'error', error: err });
      throw err;
    }).finally(() => { pending = null; });
    return pending;
  };
  resources[name] = { state, load };
}

resource('meta', api.meta, (v) => meta.set(v || {}));
resource('projects', api.projects.list, (v) => projects.replace(v));
resource('sessions', () => api.sessions.list(), (v) => sessions.replace(v));
resource('questions', () => api.questions.open(), (v) => questions.replace(v.filter(isOpen)));
resource('ideas', () => api.ideas.list(), (v) => ideas.replace(v));
resource('autoIdeas', () => api.ideas.auto(), (v) => autoIdeas.set(v || null));
resource('cleanup', () => api.sessions.cleanup(), (v) => cleanup.set(v || null));
resource('followUps', () => api.sessions.followUps(), (v) => followUps.set(v || null));
resource('disk', () => api.disk.status(), (v) => disk.set(v || null));
resource('accounts', api.accounts.list, (v) => accounts.replace(v));
resource('nodes', api.nodes.list, (v) => { nodes.replace(v); for (const n of v) recordLoad(n); });
resource('server', () => (can('instance.manage') ? api.server() : Promise.resolve(null)), (v) => server.set(v || null));
resource('pullRequests', () => api.pullRequests('', 1000), (v) => pullRequests.replace(v.filter((p) => p && p.pr && p.pr.url)));
resource('deliveries', () => api.deliveries('', 1000), (v) => deliveries.replace(v));
// Deployments belong to administrators and maintainers; for everybody else there are none.
const deploys = (fetch) => () => (can('instance.manage') ? fetch() : Promise.resolve([]));
resource('deployments', deploys(() => api.deploy.list({ limit: 100 })), (v) => deployments.replace(v));
resource('clusters', deploys(api.clusters.list), (v) => clusters.replace(v));
resource('trouble', deploys(api.trouble), (v) => trouble.replace(v));
resource('installs', deploys(() => api.machines.list().then((v) => v.installs || [])), (v) => installs.replace(v));
resource('keys', deploys(api.deploy.keys), (v) => keys.replace(v));
resource('previews', () => api.previews.list(), (v) => previews.replace(v));
resource('users', () => api.users.list(), (v) => users.replace(v));
resource('guardReports', () => api.guard.reports(), (v) => guardReports.replace(v));
resource('approvals', () => api.approvals.list(), (v) => approvals.replace(v));
resource('shares', () => api.shares.get(), (v) => { if (v) shares.set({ project: v.project || {}, account: v.account || {}, node: v.node || {} }); });

/** Loads the named collections (once). Rejects if any fails for the first time. */
export function need(...names) {
  return Promise.all(names.map((n) => resources[n].load()));
}

/** Refetches collections that were loaded before (or are named). */
export function refresh(...names) {
  const list = names.length ? names : Object.keys(resources).filter((n) => resources[n].state.value.status === 'ready');
  return Promise.allSettled(list.map((n) => resources[n].load(true)));
}

export const stateOf = (name) => resources[name].state;

/**
 * What is finished, as lib/finished.js says: lists hide it until asked. Needs
 * what needFinished loads; until all sessions are here no idea counts as
 * fixed, and until the deliveries and pull requests are none as stopped.
 */
export const finished = computed([sessions, ideas, questions, deliveries, pullRequests, ...['sessions', 'deliveries', 'pullRequests'].map(stateOf)], (s, i, q, d, prs, ...states) => {
  const [all, ...rest] = states.map((st) => st.status === 'ready');
  return s.length || i.length ? finishedWork({ sessions: s, ideas: all ? i : [], questions: q, deliveries: d, pullRequests: prs }, rest.every(Boolean)) : NOTHING_FINISHED;
});
/** The ideas of a project that wait: for a session, or for a word on why theirs stopped. */
export const waitingIdeas = (projectID) => ideas.value.filter((i) => i.project_id === projectID && (!i.session_id || finished.value.stopped.has(i.id)));
/** Loads what `finished` is made of. Without the deliveries only closed sessions are finished. */
export const needFinished = () => Promise.all([need('sessions', 'ideas', 'questions'), need('deliveries', 'pullRequests').catch(() => {})]);

/** Whom the login of an account concerns. */
const accountFor = (id) => ownerFor(shareInfo('account', id)?.owner, users.value);

/**
 * What waits for this user (lib/overview.js), for Home, its badge and the
 * inbox. What they may only look at is for somebody else to deal with.
 */
const allNeeds = computed([questions, accounts, sessions, deployments, clusters, trouble, followUps, stateOf('followUps'), deliveries, guardReports, approvals, seen.marks, shares, me, users], (q, a, s, d, c, t, f, fst, dl, g, ap, looked) => (
  needsOf({ questions: q, accounts: a, sessions: s, deployments: d, clusters: c, trouble: t, deliveries: dl, reports: g, approvals: ap,
    followUps: f ? f.sessions : fst.status === 'error' ? null : [] }, { seen: looked, ownerOf: accountFor, starterOf: (id) => ownerFor(id, users.value) })
    .filter((x) => !(x.login && mayManage('account', x.login)) && (x.kind === 'login' ? mayManage('account', x.account.id) : x.kind === 'server' || x.kind === 'trouble' ? can('instance.manage') : mayUse('project', x.projectID)))));
const ofMine = (n) => isFor(n.for, me.value);
export const needs = computed([allNeeds], (all) => all.filter(ofMine));
/** What waits for somebody else, whom the user could stand in for. */
export const othersNeeds = computed([allNeeds], (all) => all.filter((n) => !ofMine(n)));
/** The name of whom something is for, '' when that is the user or everyone. */
export const forName = (who) => nameFor(who, me.value, users.value);
/** The name of whom a waiting session waits for, '' when that is the user or nobody. */
export const waitsForName = (s) => forName(waitsFor(s, questions.value, me.value));
/** Whether there is anybody a question could be passed on to. */
export const hasOthers = () => !!me.value && users.value.some((u) => u.id !== me.value.id && !u.disabled && !u.blocked);
/** Loads what `needs` is made of. */
export const needNeeds = () => Promise.all([need('projects', 'questions', 'accounts', 'sessions', 'deployments', 'clusters', 'trouble'), need('followUps', 'deliveries', 'users', 'shares', 'guardReports', 'approvals').catch(() => {})]);

// Whether a session that stopped goes on by itself is the server's to say. It
// is asked again when that may have changed.
const cannotGoOn = (s) => { const a = s && accounts.get(s.account_id); return !!a && (a.disabled || a.needs_login); };
let stuckTimer = null;
function recheckStuck() {
  if (stuckTimer || !followUps.value) return;
  stuckTimer = setTimeout(() => { stuckTimer = null; refresh('followUps'); }, 500);
}
let stuck = null;
needs.subscribe((list) => {
  const now = new Set(list.filter((n) => n.kind === 'failed' || n.kind === 'limited').map((n) => n.session.id));
  const before = stuck;
  if (!followUps.value) return;
  stuck = now;
  if (!before) return;
  for (const n of list) {
    if (!now.has(n.session?.id) || before.has(n.session.id) || n.kind === 'question') continue;
    const failed = n.kind === 'failed';
    notify({ id: `${failed ? 'fail' : 'limit'}:${n.session.id}:${n.session.updated_at}`, kind: 'session', title: failed ? 'Session failed' : 'Usage limit reached',
      body: [sessionTitle(n.session), n.reason].filter(Boolean).join(': '), url: `/sessions/${n.session.id}`, about: [n.session.id, n.session.updated_at], tone: failed ? 'danger' : 'warning' });
  }
});

/**
 * True once GET /overview has filled in what the home screen shows first.
 * The overview is a fast first answer (one request after hours away); the
 * full collections load behind it and take over as they arrive.
 */
export const overviewLoaded = signal(false);

export async function loadOverview() {
  const o = await api.overview();
  if (!o) return false;
  // Complete lists replace; partial ones are merged so that nothing the
  // full load already brought is lost.
  if (!o.errors || !o.errors.questions) { questions.replace((o.questions || []).filter(isOpen)); resources.questions.state.set({ status: 'ready', error: null }); }
  if (!o.errors || !o.errors.accounts) { accounts.replace(o.accounts || []); resources.accounts.state.set({ status: 'ready', error: null }); }
  if (o.follow_ups) { followUps.set(o.follow_ups); resources.followUps.state.set({ status: 'ready', error: null }); }
  if (resources.sessions.state.value.status !== 'ready') for (const s of o.sessions || []) sessions.upsert(s);
  if (resources.pullRequests.state.value.status !== 'ready') for (const p of o.pull_requests || []) if (p && p.pr && p.pr.url) pullRequests.upsert(p);
  if (resources.deployments.state.value.status !== 'ready') for (const d of [...((o.deployments && o.deployments.running) || []), ...((o.deployments && o.deployments.recent) || [])]) deployments.upsert(d);
  overviewLoaded.set(true);
  return true;
}

/** Forgets everything (logout). */
export function clear() {
  answers.clear();
  for (const c of [projects, sessions, questions, ideas, accounts, nodes, jobs, pullRequests, deliveries, clusters, trouble, deployments, installs, keys, previews, users, guardReports, approvals]) c.replace([]);
  forget();
  overviewLoaded.set(false);
  for (const r of Object.values(resources)) r.state.set({ status: 'idle', error: null });
  meta.set(null);
  autoIdeas.set(null);
  cleanup.set(null);
  followUps.set(null);
  stuck = null;
  server.set(null);
  disk.set(null);
}

/**
 * Fills `jobs` with the jobs of every open session. The API lists jobs per
 * session only, so this is how a node's job list is put together.
 */
export async function loadOpenJobs() {
  await need('sessions');
  const open = sessions.value.filter((s) => s.state !== 'closed').slice(0, 40);
  const lists = await Promise.allSettled(open.map((s) => api.sessions.jobs(s.id)));
  for (const r of lists) if (r.status === 'fulfilled') for (const j of r.value) jobs.upsert(j);
}

// Something new came into view (created here, shared, enrolled): its level
// is only in the shares. An administrator has every level anyway.
let sharesTimer = null;
for (const [kind, c] of [['project', projects], ['account', accounts], ['node', nodes]]) {
  c.subscribe((list) => {
    if (seesAll() || sharesTimer || resources.shares.state.value.status !== 'ready' || list.every((x) => shares.value[kind][x.id])) return;
    sharesTimer = setTimeout(() => { sharesTimer = null; resources.shares.load(true).catch(() => {}); }, 300);
  });
}

// ----------------------------------------------------- answering questions

/** question id -> {question, text, confirmed}: the answers given while the app is open, and those of the sessions looked at. */
const answers = new Map();

const isOpen = (q) => !q.answered && !answers.has(q.id);

/** The answer to a question that is no longer open, as far as it is known: {question, text}; of several, the one asked closest to `near`. */
export function answerTo(match, near = Date.now()) {
  const off = (a) => Math.abs(new Date(a.question.asked_at || 0).getTime() - near);
  return [...answers.values()].reverse().filter((a) => match(a.question)).sort((a, b) => off(a) - off(b))[0] || null;
}
/** Takes in questions that were answered before the page was open. */
export function rememberAnswers(list) {
  for (const q of list) if (q.answered && !answers.get(q.id)?.confirmed) answers.set(q.id, { question: q, text: q.answer, confirmed: true });
}
/** The heading of an answer: who gave it, as far as that is known. */
export const answeredBy = (q) => answerLabel(q.answered_by, me.value, users.value);

/**
 * Answers a question. It counts as answered at once, everywhere in the app;
 * should the server not take the answer, the question opens again and the
 * returned promise rejects.
 */
export async function answerQuestion(q, text) {
  if (answers.has(q.id)) return;
  const given = { question: { ...q, answered_by: me.value?.id || '' }, text, confirmed: false };
  answers.set(q.id, given);
  questions.remove(q.id);
  try {
    await api.questions.answer(q.id, text);
    given.confirmed = true;
  } catch (err) {
    // The event may have arrived although the response did not.
    if (given.confirmed) return;
    if (answers.get(q.id) === given) {
      answers.delete(q.id);
      // Gone or answered by somebody else: nothing is left to answer.
      if (err.status !== 404 && err.status !== 409) questions.upsert(q);
    }
    throw err;
  }
}

/**
 * Hands a question to somebody else, or to the user when they take it over. It
 * is theirs at once; should the server refuse, it is as before and the
 * returned promise rejects.
 */
export async function passQuestion(q, to, note = '') {
  const passed = { ...q, for: to, passed_by: me.value?.id || '', pass_note: note };
  questions.upsert(passed);
  try {
    const now = await api.questions.pass(q.id, to, note);
    if (questions.has(q.id)) questions.upsert(now);
  } catch (err) {
    if (questions.get(q.id) === passed) questions.upsert(q);
    throw err;
  }
}

// ---------------------------------------------------------------- lookups

/** Project ID -> when this user last had to do with it (lib/recent.js). Only the owner writes on Discord. */
export const used = computed([projects, sessions, ideas, seen.marks, me], (p, s, i, marks, user) => lastUsed({ projects: p, sessions: s, ideas: i }, marks, [...(user ? [user.id] : []), ...(isAdmin() ? [''] : [])]));
/** Loads what `used` is made of, as far as it can be had. */
export const needUsed = () => Promise.all([need('projects', 'sessions', 'ideas').catch(() => {}), seen.ready()]);
// Whatever they do in a project, from whichever screen, is using it.
api.onAct((path, body) => seen.markProject(projectOf(path, body, {
  sessions: (id) => sessions.get(id), ideas: (id) => ideas.get(id), questions: (id) => questions.get(id) || answers.get(id)?.question,
  deployments: (id) => deployments.get(id), jobs: (id) => jobs.get(id), previews: (id) => previews.get(id),
})));
/** The projects that are not archived, the one used last first: for every list to go to or choose from. */
export const recentProjects = () => recentFirst(projects.value.filter((p) => !p.archived), used.value);
/** Those of them the user may start sessions in and give ideas to. */
export const workable = () => recentProjects().filter((p) => mayUse('project', p.id));
/** False for someone who can only look: there is nothing "New session" could lead to. */
export const mayStart = () => can('projects.create') || workable().length > 0;
/** Whether there is a place for an idea of the user's: a project, or the unsorted ones. */
export const mayNote = () => seesAll() || workable().length > 0;

export const projectName = (id) => (id ? projects.get(id)?.name || 'Unknown project' : 'No project');
export const nodeName = (id) => nodes.get(id)?.name || (id ? String(id).slice(-6) : '');
export const clusterName = (id) => clusters.get(id)?.name || (id ? String(id).slice(-6) : '');
export const accountLabel = (id) => accounts.get(id)?.label || '';
export const sessionTitle = (s) => (s && (s.title || `Session ${String(s.id).slice(-6)}`)) || 'Session';

/** The providers the UI offers, from /meta. */
export function providers() {
  const p = meta.value && Array.isArray(meta.value.providers) ? meta.value.providers : null;
  return p && p.length ? p : ['claude', 'codex', 'antigravity'];
}

/**
 * The audience profiles a project can be written for, from /meta in display
 * order. Empty on a server that does not have the setting.
 */
export function audiences() {
  const a = meta.value && meta.value.audiences;
  return Array.isArray(a) ? a.filter((p) => p && p.id) : [];
}

/** The values of Project.ai_traces the server takes; empty when it has no such setting. */
export function traceModes() {
  const t = meta.value && meta.value.ai_traces;
  return Array.isArray(t) ? t.filter((v) => typeof v === 'string' && v) : [];
}

/** The values of Project.delivery the server takes; empty when it has no such setting. */
export function deliveryModes() {
  const t = meta.value && meta.value.delivery;
  return Array.isArray(t) ? t.filter((v) => typeof v === 'string' && v) : [];
}

/**
 * The models a provider offers, as the accounts' CLIs listed them
 * (account.info.models): [{id, name, resolved, description, efforts,
 * default_effort, default, legacy, features}]. With accountID only that
 * account's list; otherwise the union over the provider's accounts, the one
 * checked last first, accounts in the pool before disabled ones. Empty until
 * an account of the provider has been checked.
 */
export function modelCatalog(provider, accountID = '') {
  const list = accounts.value.filter((a) => a.provider === provider && a.info && Array.isArray(a.info.models) && a.info.models.length);
  const one = accountID && list.find((a) => a.id === accountID);
  const from = one ? [one] : [...list].sort((a, b) => Number(!!a.disabled) - Number(!!b.disabled) || String(b.info.checked_at).localeCompare(String(a.info.checked_at)));
  const seen = new Set();
  const out = [];
  for (const a of from) for (const m of a.info.models) if (m && m.id && !seen.has(m.id)) { seen.add(m.id); out.push(m); }
  return out;
}

/** The efforts `modelID` of a provider takes; for '' those of the CLI's default model. */
export function modelEfforts(provider, modelID = '', accountID = '') {
  const cat = modelCatalog(provider, accountID);
  const m = cat.find((x) => x.id === modelID) || (!modelID && (cat.find((x) => x.default) || cat[0])) || null;
  if (m) return m.efforts || [];
  // A model typed by hand: offer what any model of the provider takes.
  return [...new Set(cat.flatMap((x) => x.efforts || []))];
}

/** "Fable 5.2" for "claude-fable-5-2"; the ID itself when the CLI never listed it. */
export function modelName(provider, modelID) {
  if (!modelID) return '';
  const m = modelCatalog(provider).find((x) => x.id === modelID);
  return (m && m.name) || modelID;
}

export const modelHints = (provider) => modelCatalog(provider).filter((m) => !m.legacy && !m.default).map((m) => m.id);
export const effortHints = (provider) => modelEfforts(provider);

// -------------------------------------------------------- node load history

const HISTORY = 90; // points per node, about three minutes at one per 2 s
const history = new Map();
/** Bumped whenever any node's history grows; sparklines redraw on it. */
export const loadTick = signal(0);

// Which questions are open also depends on their sessions: the server leaves
// out those of a closed session and of a blocked user. It is asked again when
// that may have changed.
let questionsTimer = null;
function recheckQuestions() {
  if (questionsTimer || resources.questions.state.value.status !== 'ready') return;
  questionsTimer = setTimeout(() => { questionsTimer = null; refresh('questions'); }, 300);
}
let usersOff = null;
users.subscribe((list) => {
  const off = list.filter((u) => u.blocked || u.disabled).map((u) => u.id).sort().join();
  if (usersOff !== null && off !== usersOff) recheckQuestions();
  usersOff = off;
});

function recordLoad(n) {
  if (!n || !n.load) return;
  let h = history.get(n.id);
  if (!h) { h = []; history.set(n.id, h); }
  const t = isZeroTime(n.load.time) ? Date.now() : new Date(n.load.time).getTime();
  if (h.length && h[h.length - 1].t >= t) return;
  const mem = n.capabilities && n.capabilities.memory_bytes ? (n.load.memory_used_bytes / n.capabilities.memory_bytes) * 100 : 0;
  const gpu = Array.isArray(n.load.gpus) && n.load.gpus.length ? Math.max(...n.load.gpus.map((g) => g.util_percent || 0)) : null;
  h.push({ t, cpu: n.online ? n.load.cpu_percent || 0 : 0, mem: n.online ? mem : 0, gpu, jobs: n.load.running_jobs || 0 });
  if (h.length > HISTORY) h.splice(0, h.length - HISTORY);
  loadTick.set(loadTick.value + 1);
}

export const loadHistory = (id) => history.get(id) || [];

// ----------------------------------------------------- notification centre

/**
 * Recent things worth knowing, newest first: {id, kind, title, body, url, time,
 * read, at, about}. `at`: when it happened, where the same thing may happen
 * again under the same ID. `about`: [mark, time], what the user has seen
 * elsewhere when they know of it already (core/seen.js).
 */
export const notifications = pref('notifications', []);

// Every loss of a login has an ID of its own on each device.
const noteMark = (n) => 'n:' + String(n.id).replace(/^(login:.*):\d+$/, '$1');
const wasRead = (n) => (n.about ? seen.has(...n.about) : false) || seen.has(noteMark(n), n.at || (String(n.id).startsWith('login:') ? n.time : undefined));

// Read on another device, or its session was looked at.
seen.marks.subscribe(() => {
  if (notifications.value.some((n) => !n.read && wasRead(n))) notifications.set(notifications.value.map((n) => (n.read || !wasRead(n) ? n : { ...n, read: true })));
});

/** What worked (tone `ok`) is no notification, unless the user wants it
 *  (Profile > Notifications): not listed, not counted, not heard. Home shows
 *  what agents finished. */
export function notify(n) {
  if (n.tone === 'ok' && !toastSuccess.value) return;
  const entry = { id: n.id || `${n.kind}:${Date.now()}`, read: false, time: new Date().toISOString(), ...n };
  entry.read = entry.read || wasRead(entry);
  const rest = notifications.value.filter((x) => x.id !== entry.id);
  notifications.set([entry, ...rest].slice(0, 60));
  if (!entry.read) for (const fn of notifySubs) fn(entry);
}

// Those listed before the switch was off, or by an older version.
toastSuccess.subscribe((on) => {
  if (!on && notifications.value.some((n) => n.tone === 'ok')) notifications.set(notifications.value.filter((n) => n.tone !== 'ok'));
}, { immediate: true });

const notifySubs = new Set();
/** Called for each new notification (to show a toast). */
export function onNotify(fn) {
  notifySubs.add(fn);
  return () => notifySubs.delete(fn);
}

// The matter of a notification by the first part of its ID, or of its push tag.
const ABOUT = { q: 'question', fail: 'failed', limit: 'limited', login: 'login', dep: 'deployment', guard: 'guard', approval: 'approval', machine: 'machine', server: 'server', trouble: 'trouble' };

/**
 * How the matter of a notification stands: 'open' (still worth telling),
 * 'over', 'gone' (not among what was loaded, so removed or settled elsewhere)
 * or 'unknown'. `what` is a value of ABOUT or 'session', the push tag for
 * both failed and limited.
 */
export function matter(what, id) {
  const state = (from, name, open) => {
    const x = from.get(id);
    if (x) return open(x) ? 'open' : 'over';
    return stateOf(name).value.status === 'ready' ? 'gone' : 'unknown';
  };
  switch (what) {
    case 'question': return answers.has(id) ? 'over' : state(questions, 'questions', (q) => isFor(q.for, me.value));
    case 'failed':
    case 'limited': return state(sessions, 'sessions', (s) => s.state === what);
    case 'session': return state(sessions, 'sessions', (s) => s.state === 'failed' || s.state === 'limited');
    case 'login': return state(accounts, 'accounts', (a) => a.needs_login);
    case 'guard': return state(guardReports, 'guardReports', (r) => isZeroTime(r.closed_at));
    case 'approval': return state(approvals, 'approvals', (a) => !a.decision);
    case 'machine': return state(installs, 'installs', (m) => notInstalled(m));
    case 'trouble': return state(trouble, 'trouble', () => true);
    case 'server': {
      const how = serverMatter(clusters.value, id);
      return how === 'gone' && stateOf('clusters').value.status !== 'ready' ? 'unknown' : how;
    }
    case 'deployment': {
      // A failure stands until a later one got through. Old ones are not in the list.
      const d = deployments.get(id);
      if (!d) return 'unknown';
      return deployments.value.some((x) => x.id !== id && x.project_id === d.project_id && x.cluster_id === d.cluster_id
        && (x.state === 'live' || x.state === 'rolled_back') && new Date(x.started_at) > new Date(d.started_at)) ? 'over' : 'open';
    }
    default: return 'unknown';
  }
}

/** Everything `matter` looks at. */
export const matters = [questions, sessions, accounts, guardReports, approvals, installs, deployments, clusters, trouble,
  ...['questions', 'sessions', 'accounts', 'guardReports', 'approvals', 'installs', 'clusters', 'trouble'].map(stateOf)];

// A notification goes by itself as soon as its matter is settled, wherever
// that happened. What worked (tone `ok`) is about nothing that could be.
function dropSettled() {
  const left = notifications.value.filter((n) => {
    const [first, id] = String(n.id).split(':');
    return n.tone === 'ok' || !ABOUT[first] || !['over', 'gone'].includes(matter(ABOUT[first], id));
  });
  if (left.length !== notifications.value.length) notifications.set(left);
}
for (const m of matters) m.subscribe(dropSettled);

export function markAllRead() {
  for (const n of notifications.value) if (!n.read) seen.mark(noteMark(n));
  if (notifications.value.some((n) => !n.read)) notifications.set(notifications.value.map((n) => ({ ...n, read: true })));
}

export function markRead(id) {
  const n = notifications.value.find((x) => x.id === id && !x.read);
  if (n) seen.mark(noteMark(n));
  if (n) notifications.set(notifications.value.map((n) => (n.id === id ? { ...n, read: true } : n)));
}

// ----------------------------------------------------------- live updates

const loaded = (name) => resources[name].state.value.status === 'ready';

sse.on('session.state', (s) => {
  const prev = sessions.get(s.id);
  sessions.upsert(s);
  // Closed, stopped for a blocked user, or continued by another session.
  if (prev ? prev.state !== s.state && (s.state === 'closed' || questions.value.some((q) => q.session_id === s.id)) : s.handoff_from) recheckQuestions();
  if (!prev || prev.state === s.state) return;
  if ([s.state, prev.state].some((x) => x === 'failed' || x === 'limited') || (s.state === 'idle' && cannotGoOn(s))) recheckStuck();
  const title = sessionTitle(s);
  const url = `/sessions/${s.id}`;
  if (s.state === 'idle' && prev.state === 'running') notify({ id: `turn:${s.id}:${s.updated_at}`, kind: 'session', title: 'Turn finished', body: title, url, tone: 'ok' });
  else if (s.state === 'paused' && prev.state === 'running') notify({ id: `pause:${s.id}:${s.updated_at}`, kind: 'session', title: 'Session paused', body: title, url, tone: 'ok' });
});
sse.on('question', (q) => {
  if (q.answered) {
    answers.set(q.id, Object.assign(answers.get(q.id) || {}, { question: q, text: q.answer, confirmed: true }));
    questions.remove(q.id);
    if (cannotGoOn(sessions.get(q.session_id))) recheckStuck(); // the answer does not reach it
    return;
  }
  if (!isOpen(q)) return;
  const was = questions.get(q.id);
  questions.upsert(q);
  // News for whom it is for: when it is asked, and when somebody passes it on.
  if (!loaded('questions') || !isFor(q.for, me.value) || (q.passed_by && q.passed_by === me.value?.id)) return;
  if (was && was.for === q.for) return;
  const by = q.passed_by && users.get(q.passed_by)?.name;
  notify({ id: `q:${q.id}`, kind: 'question', title: q.passed_by ? `${by || 'Somebody'} passed you a question` : 'Question from an agent', body: q.pass_note ? `“${q.pass_note}” ${q.text}` : q.text,
    url: q.session_id ? `/sessions/${q.session_id}` : `/projects/${q.project_id}`, about: q.passed_by ? undefined : [q.session_id, q.asked_at], tone: 'attention' });
});
sse.on('idea', (i) => ideas.upsert(i));
sse.on('idea.removed', (id) => ideas.remove(id));
sse.on('node', (n) => { nodes.upsert(n); recordLoad(n); });
sse.on('node.removed', (id) => nodes.remove(id));
sse.on('job', (j) => jobs.upsert(j));
sse.on('account', (a) => {
  const prev = accounts.get(a.id);
  accounts.upsert(a);
  if (!prev || prev.disabled !== a.disabled || prev.needs_login !== a.needs_login) recheckStuck();
});
sse.on('account.login', (a) => {
  if (!isFor(accountFor(a.id), me.value)) return;
  notify({ id: `login:${a.id}:${Date.now()}`, kind: 'account', title: 'Account needs a login', body: `${a.label || a.provider} has lost its login and gets no work until you log in again.`, url: loginPath(a.id), tone: 'danger' });
});
sse.on('guard', (r) => {
  const fresh = !guardReports.has(r.id) && isZeroTime(r.closed_at);
  guardReports.upsert(r);
  recheckQuestions();
  if (stateOf('users').value.status === 'ready') refresh('users');
  if (r.category === 'purpose') {
    if (fresh && isFor(r.for, me.value)) notify({ id: `guard:${r.id}`, kind: 'guard', title: `${r.user_name || 'Somebody'}’s request in ${projectName(r.project_id) || 'a project'} waits for you`, body: r.text, url: '/#needs', tone: 'attention' });
    if (r.decision && r.user_id === me.value?.id) {
      const ok = r.decision === 'allowed';
      notify({ id: `held:${r.id}`, kind: 'guard', title: !ok ? 'The owner refused your request' : r.then?.again ? 'The owner agreed: send it again' : 'The owner let your request through', body: r.text, url: r.session_id ? `/sessions/${r.session_id}` : `/projects/${r.project_id}`, tone: ok ? 'ok' : 'attention' });
    }
    return;
  }
  if (fresh) notify({ id: `guard:${r.id}`, kind: 'guard', title: r.blocked ? `${r.user_name || 'Somebody'} was blocked` : 'The guard has a report', body: r.reason, url: '/settings#guard', tone: 'danger' });
});
sse.on('approval', (a) => {
  const fresh = !a.decision && !approvals.has(a.id);
  approvals.upsert(a);
  if (fresh && a.for && isFor(a.for, me.value)) notify({ id: `approval:${a.id}`, kind: 'approval', title: 'Work waits for your approval', body: `${projectName(a.project_id) || 'A project'}: ${a.title}`, url: '/#needs', tone: 'attention' });
});
sse.on('account.removed', (id) => accounts.remove(id));
sse.on('pull_request', (p) => {
  if (!p || !p.pr || !p.pr.url) return;
  const fresh = !pullRequests.has(p.pr.url);
  pullRequests.upsert(p);
  if (fresh) notify({ id: `pr:${p.pr.url}`, kind: 'pull_request', title: `Pull request #${p.pr.number} opened`, body: p.pr.title, url: p.session_id ? `/sessions/${p.session_id}` : `/projects/${p.project_id}`, tone: 'ok' });
});
// Work pushed onto a default branch. It shares the notification switch of
// pull requests: both say that finished work arrived.
sse.on('delivery', (d) => {
  if (!d || !d.commit) return;
  deliveries.upsert(d);
  notify({ id: `delivery:${d.commit}`, kind: 'pull_request', title: `Shipped ${String(d.commit).slice(0, 10)} to ${d.branch || 'the default branch'}`, body: d.title, url: d.session_id ? `/sessions/${d.session_id}` : `/projects/${d.project_id}`, tone: 'ok' });
});
// `icon` is derived by the API. An event goes without it when the icon is
// still being looked for; the value from the last answer is kept then.
sse.on('project', (p) => projects.upsert(p.icon === undefined ? { ...p, icon: projects.get(p.id)?.icon || '' } : p));
sse.on('project.removed', (id) => {
  projects.remove(id);
  for (const c of [sessions, questions, ideas, deployments, jobs, previews]) for (const x of c.value) if (x.project_id === id) c.remove(x.id);
});
sse.on('deployment', (d) => {
  const prev = deployments.get(d.id);
  deployments.upsert(d);
  if (prev && prev.state === d.state) return;
  const by = sessions.get(d.session_id || deliveries.value.find((x) => x.commit === d.commit)?.session_id);
  if (d.state !== 'live' && !isFor(by?.for, me.value)) return;
  if (d.state === 'live' || d.state === 'failed' || d.state === 'rolled_back') {
    const what = d.state === 'live' ? 'Deployment is live' : d.state === 'failed' ? 'Deployment failed' : 'Deployment rolled back';
    notify({ id: `dep:${d.id}:${d.state}`, kind: 'deployment', title: what, body: `${projectName(d.project_id)} → ${clusterName(d.cluster_id)}`, url: `/deployments/${d.id}`, about: [`d:${d.id}`], tone: d.state === 'live' ? 'ok' : d.state === 'failed' ? 'danger' : 'warning' });
  }
});
sse.on('disk', (v) => disk.set(v));
/** Takes in the clusters; a server that got lost since the last time is told once. */
export function takeClusters(list) {
  const known = new Set(lostServers(clusters.value).map((l) => l.machine.id));
  const fresh = loaded('clusters') ? lostServers(list).filter((l) => !known.has(l.machine.id) && !notifications.value.some((n) => n.id === `server:${l.machine.id}`)) : [];
  const moved = loaded('clusters') ? failedOver(clusters.value, list) : [];
  const restored = loaded('clusters') ? restoresEnded(clusters.value, list) : [];
  clusters.replace(list);
  for (const v of moved) {
    notify({ id: `restored:${v.id}:${v.restored.at}`, kind: 'deployment', title: `${projectName(v.project_id)}: ${v.name} runs from ${v.restored.copy ? 'a copy' : 'a backup'}`, body: `Its server ${v.restored.machine} was lost. It has the data of ${fmtTime(v.restored.backup)}; what was written there since is lost.`, url: clusterPath(v.cluster_id), tone: 'warning' });
  }
  for (const v of restored) {
    const r = restoreView(v);
    notify({ id: `restore:${v.id}:${v.restore.started_at}`, kind: 'deployment', title: r.back ? `${v.name} is restored, but was not seen working` : r.failed ? `${v.name} was not restored` : `${v.name} is restored`, body: r.text, url: clusterPath(v.cluster_id), tone: r.tone });
  }
  for (const l of fresh) {
    notify({ id: `server:${l.machine.id}`, kind: 'deployment', title: `Server ${l.machine.name} is gone`, body: `It does not answer. ${lostText(l.services, projectName)}`, url: clusterPath(l.cluster.id), at: l.machine.last_seen, tone: 'danger' });
  }
}
sse.on('clusters', takeClusters);
/** Takes in what is wrong; each is told once, and again when it became worse. Quiet ones were told within a day. */
export function takeTrouble(list) {
  const known = new Map(trouble.value.map((t) => [t.id, t]));
  const fresh = loaded('trouble') ? list.filter((t) => { const k = known.get(t.id); return !t.quiet && (!k || k.quiet || (t.severe && !k.severe)); }) : [];
  trouble.replace(list);
  // Worse than when it was read is news again.
  for (const t of fresh) notify({ id: `trouble:${t.id}`, at: t.severe && known.has(t.id) ? new Date().toISOString() : t.since, kind: 'deployment', title: t.title, body: t.text, url: t.url, tone: 'danger' });
}
sse.on('trouble', takeTrouble);
sse.on('machines', (list) => {
  for (const m of list) {
    const prev = installs.get(m.id);
    if (!prev || prev.state === m.state || (m.state !== 'installed' && !notInstalled(m))) continue;
    const failed = notInstalled(m);
    notify({ id: `machine:${m.id}`, at: new Date().toISOString(), kind: 'deployment', title: m.state === 'interrupted' ? `The installation of ${m.name} was interrupted` : failed ? `${m.name} was not installed` : `${m.name} is installed`, body: failed ? m.error : m.host, url: m.role === 'cluster' ? '/deploy' : '/nodes', tone: failed ? 'danger' : 'ok' });
  }
  installs.replace(list);
});
sse.on('preview', (p) => previews.upsert(p));
sse.on('preview.removed', (id) => previews.remove(id));
sse.on('reconnect', () => { refresh(); });
