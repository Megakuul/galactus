// One shared Server-Sent Events connection to /api/v1/events for the whole
// app. Modules subscribe to topics; when the connection comes back after an
// outage every subscriber of 'reconnect' is told to refetch, because the
// stream is not resumable and whatever happened meanwhile was not delivered.

import { EVENTS_URL } from './api.js';
import { signal } from './store.js';

export const TOPICS = [
  'session.event', 'session.state', 'session.delta', 'question', 'idea', 'idea.removed', 'node', 'job', 'account',
  'pull_request', 'delivery', 'project', 'deployment', 'preview', 'clusters', 'machines', 'disk', 'trouble', 'node.removed', 'account.removed', 'project.removed', 'account.login', 'models3d.login', 'guard', 'seen',
];
// Topics docs/API.md does not list; a server that rejects unknown topics in
// ?topics= never sees them because the stream is opened unfiltered.
const EXTRA_TOPICS = ['artifact', 'preview.removed'];

const subs = new Map(); // topic -> Set<fn>
/** 'connecting' | 'live' | 'offline' */
export const status = signal('offline');

let es = null;
let wasLive = false;
let retry = 0;
let retryTimer = null;
let wanted = false;

function dispatch(topic, data) {
  const set = subs.get(topic);
  if (!set) return;
  for (const fn of [...set]) {
    try { fn(data); } catch (err) { console.error('live handler', topic, err); }
  }
}

function open() {
  clearTimeout(retryTimer);
  if (es) es.close();
  status.set('connecting');
  es = new EventSource(EVENTS_URL, { withCredentials: true });
  es.onopen = () => {
    retry = 0;
    status.set('live');
    if (wasLive) dispatch('reconnect', null);
    wasLive = true;
  };
  es.onerror = () => {
    // EventSource retries by itself after network errors (readyState
    // CONNECTING) but gives up on HTTP errors (CLOSED); then we retry with
    // backoff, which also covers a server restart.
    if (!es || es.readyState === EventSource.CLOSED) {
      status.set('offline');
      es = null;
      if (wanted) schedule();
    } else {
      status.set('connecting');
    }
  };
  for (const t of [...TOPICS, ...EXTRA_TOPICS]) {
    es.addEventListener(t, (msg) => {
      let data;
      try { data = JSON.parse(msg.data); } catch { return; }
      dispatch(t, data);
    });
  }
}

function schedule() {
  // A restart is over within a minute or two: until then ask often.
  const delay = Math.min(retry < 40 ? 3000 : 30_000, 1000 * 2 ** retry) * (0.75 + Math.random() * 0.5);
  retry++;
  retryTimer = setTimeout(() => { if (wanted) open(); }, delay);
}

export function start() {
  wanted = true;
  if (!es) open();
}

export function stop() {
  wanted = false;
  clearTimeout(retryTimer);
  if (es) es.close();
  es = null;
  wasLive = false;
  status.set('offline');
}

/**
 * Subscribes fn to a topic ('reconnect' fires after the stream came back).
 * Returns an unsubscribe function.
 */
export function on(topic, fn) {
  if (!subs.has(topic)) subs.set(topic, new Set());
  subs.get(topic).add(fn);
  return () => subs.get(topic)?.delete(fn);
}

// A phone that slept for an hour has a dead connection that may look open;
// reopen when the page becomes visible again or the network returns.
if (typeof document !== 'undefined') {
  let hiddenAt = 0;
  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'hidden') { hiddenAt = Date.now(); return; }
    if (!wanted) return;
    if (!es || es.readyState === EventSource.CLOSED || Date.now() - hiddenAt > 30_000) open();
  });
  window.addEventListener('online', () => { if (wanted) open(); });
  // A page kept in the back/forward cache would otherwise hold its stream
  // open; over HTTP/1.1 a few of those exhaust the six connections per host
  // and stall every later request.
  window.addEventListener('pagehide', () => {
    clearTimeout(retryTimer);
    if (es) { es.close(); es = null; }
  });
  window.addEventListener('pageshow', (e) => { if (e.persisted && wanted) open(); });
}
