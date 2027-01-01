// What this person has seen, on any of their devices. A mark is a name and
// the time up to which it was seen: a session by its ID, `d:ID` a failed
// deployment that was put aside, `n:ID` a notification, `p:ID` when they last
// had to do with a project, `visit` when Galactus was last in front of them.
// The server keeps the latest of each and tells the other devices; this browser
// keeps a copy, and what it could not send yet.

import * as api from './api.js';
import * as sse from './sse.js';
import { signal } from './store.js';
import { pref } from './prefs.js';
import { usedMark } from '../lib/recent.js';

const MIN = 60_000;
/** Untouched for this long, a screen has nobody in front of it. */
export const NOBODY = 5 * MIN;
/** Away for this long, one comes back to what happened meanwhile. */
export const AWAY = 30 * MIN;
const CHUNK = 300; // marks in one request: a page that goes may send 64 KiB

const ms = (v) => Date.parse(v) || 0;

export const marks = pref('seen', {});
/** Marks the server does not have yet; null before the first login with this. */
const unsent = pref('seen.unsent', null);
/** Whose they are: people may share a browser. */
const whose = pref('seen.of', null);

/** When the last visit ended, for "While you were away" (epoch ms, 0: never). */
export const since = signal(0);

let user = null; // logged in: their ID, '' on a server without users
let sending = false;
let timer = null;

/** Whether `name` was seen, or what happened to it at `at`. */
export function has(name, at) {
  const m = marks.value[name];
  return m !== undefined && (!at || ms(m) >= ms(at));
}

function merge(add) {
  const news = Object.entries(add || {}).filter(([k, v]) => ms(v) > ms(marks.value[k]));
  if (news.length) marks.set({ ...marks.value, ...Object.fromEntries(news) });
  return news;
}

/** Marks as seen; tells the server a moment later. */
export function mark(name, at = new Date().toISOString()) {
  if (has(name, at)) return;
  const news = Object.fromEntries(merge({ [name]: at }));
  unsent.set({ ...unsent.value, ...news });
  if (!timer) timer = setTimeout(() => { timer = null; send(); }, 300);
}

/** A session's output, as far as it is now; only when somebody looks. */
export function markSession(s) {
  if (s && present()) mark(s.id, s.updated_at);
}

/** They did something in a project: lists of projects begin with it. */
export function markProject(id) {
  if (id && present()) mark(usedMark(id));
}

// A page that is reloaded, or that the browser had put away, comes back to what
// was open before. Nobody opened that now.
let kept = typeof document !== 'undefined' && typeof location !== 'undefined'
  && (document.wasDiscarded || !['navigate', undefined].includes(globalThis.performance?.getEntriesByType?.('navigation')[0]?.type)) ? location.pathname : '';
/** They opened a project or a session of it; not for a screen they only come back to. */
export function markOpened(projectID) {
  const back = kept && kept === location.pathname;
  kept = '';
  if (back) return;
  if (present()) { markProject(projectID); return; }
  // In a tab behind this one: when they turn to it.
  const stop = onBack(() => { stop(); markProject(projectID); });
}

/** @param {boolean} [leaving] the page may be gone before an answer comes */
async function send(leaving = false) {
  if (user === null || (sending && !leaving)) return;
  const part = Object.entries(unsent.value || {}).slice(0, CHUNK);
  if (!part.length) return;
  const by = user;
  if (!leaving) sending = true;
  let ok = false;
  try {
    await api.seen.add(Object.fromEntries(part), { keepalive: leaving, patience: 0 });
    ok = true;
  } catch { /* they stay for the next time */ } finally { if (!leaving) sending = false; }
  if (!ok || by !== user) return;
  const rest = { ...unsent.value };
  for (const [k, v] of part) if (rest[k] === v) delete rest[k];
  unsent.set(rest);
  if (Object.keys(rest).length) send();
}

/** Takes over what the server has; it may have dropped what is long gone. */
async function load() {
  const by = user;
  const before = marks.value;
  let got;
  try { got = await api.seen.get(); } catch { return false; }
  if (by !== user || !got.marks) return false;
  const mine = { ...unsent.value };
  for (const [k, v] of Object.entries(marks.value)) if (before[k] !== v) mine[k] = v;
  const all = { ...got.marks };
  for (const [k, v] of Object.entries(mine)) if (ms(v) > ms(all[k])) all[k] = v;
  marks.set(all);
  send();
  return true;
}

// ------------------------------------------------- who is in front, since when

const inFront = typeof document === 'undefined' || !document.hidden;
/** The last sign of somebody here; 0 before the first. */
let touched = 0;
// A page that opens in front was most likely opened by somebody, who may read
// it without a touch. A browser that brings back its tabs is nobody, so this
// alone is no visit, and one that loads in the background is not even that.
const opened = inFront ? Date.now() : 0;
const lately = () => Date.now() - Math.max(touched, opened) < NOBODY;
const backSubs = new Set();

/** Whether somebody is in front of this device: a laptop that was left open
 *  must not count as reading what comes in. */
export const present = () => !(typeof document !== 'undefined' && document.hidden) && lately();

/** Called when somebody is in front of it again. */
export function onBack(fn) {
  backSubs.add(fn);
  return () => backSubs.delete(fn);
}

// Both outlive a reload, and also a tab the browser put away for hours.
const SINCE = 'galactus.since';
const HERE = 'galactus.here'; // the last touch of this tab
function setSince(v) {
  since.set(v);
  try { sessionStorage.setItem(SINCE, String(v)); } catch { /* private mode */ }
}

let hidden = !inFront;
function touch() {
  const was = touched;
  touched = Date.now();
  const gap = touched - (was || opened);
  const back = hidden || gap >= NOBODY;
  hidden = false;
  if (!back || user === null) return;
  for (const fn of [...backSubs]) fn();
  if (gap < AWAY) return;
  // Before anything here is marked as a visit: the last one, here or elsewhere.
  if (was) visited(was);
  setSince(ms(marks.value.visit));
  const by = user;
  load().then((ok) => { if (ok && by === user) setSince(ms(marks.value.visit)); });
}

// A pointer that lies still "moves" when the page changes under it, and new
// output scrolls by itself: neither is somebody.
let spot = '';
function input(e) {
  if (e.type === 'pointermove') {
    const at = `${e.screenX},${e.screenY}`;
    const still = !spot || spot === at;
    spot = at;
    if (still) return;
  }
  touch();
}

/** The visit lasts until the last touch. */
function visited(at = touched) {
  try { sessionStorage.setItem(HERE, String(at)); } catch { /* private mode */ }
  mark('visit', new Date(at).toISOString());
}

function goodbye() {
  if (user === null) return;
  // Hiding and closing come together; the second changes nothing.
  if (!hidden && lately()) touched = Date.now();
  if (touched) visited();
  send(true);
}

// A screen that is just left alone is neither hidden nor closed, so the other
// devices hear of the visit while it lasts.
if (typeof document !== 'undefined') setInterval(() => { if (user !== null && !hidden && touched) visited(); }, NOBODY);

if (typeof document !== 'undefined' && typeof window !== 'undefined' && document.addEventListener) {
  for (const t of ['pointerdown', 'pointermove', 'keydown', 'wheel', 'touchstart']) window.addEventListener(t, input, { passive: true, capture: true });
  document.addEventListener('visibilitychange', () => {
    if (!document.hidden) { touch(); return; }
    goodbye();
    hidden = true;
  });
  window.addEventListener('pagehide', goodbye);
}

// ------------------------------------------------------------ login and out

let loading = Promise.resolve();
/** Resolves once the marks of the other devices are here, or cannot be had. */
export const ready = () => loading;

/** `id` logged in. True when the browser was somebody else's before. */
export function enter(id) {
  const other = whose.value !== null && whose.value !== id;
  if (other) {
    marks.set({});
    unsent.set({});
    try { sessionStorage.removeItem(HERE); } catch { /* private mode */ }
  } else if (unsent.value === null) {
    // From before the server kept them: all that this browser knows.
    const visit = pref('lastVisit', 0);
    if (visit.value > 0) merge({ visit: new Date(visit.value).toISOString() });
    visit.set(null);
    unsent.set({ ...marks.value });
  }
  whose.set(id);
  user = id;
  // Only a reload within the same visit goes on with its start.
  let start = 0;
  try {
    if (Date.now() - Number(sessionStorage.getItem(HERE)) < AWAY) start = Number(sessionStorage.getItem(SINCE)) || 0;
  } catch { /* private mode */ }
  setSince(start || ms(marks.value.visit));
  loading = load();
  loading.then((ok) => { if (ok && !start && user === id) setSince(ms(marks.value.visit)); });
  return other;
}

export function leave() {
  user = null;
}

sse.on('seen', (v) => merge(v.marks));
sse.on('reconnect', () => { if (user !== null) load(); });
