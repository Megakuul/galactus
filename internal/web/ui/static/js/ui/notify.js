// Notifications: the in-app centre (recent events from the live stream),
// push subscription, and handing the per-kind switches to the service
// worker, which cannot read localStorage.

import { h, icon, mount } from '../core/dom.js';
import * as api from '../core/api.js';
import * as data from '../core/data.js';
import * as sse from '../core/sse.js';
import * as prefs from '../core/prefs.js';
import { vapidKey } from '../lib/b64url.js';
import { loginPath } from '../lib/usage.js';
import { clusterPath, lostText } from '../lib/cluster.js';
import { sheet, empty, timeEl, button } from './kit.js';

const PREFS_CACHE = 'galactus-prefs';
const PREFS_URL = '/__prefs/notify';

/** Stores the switches where the service worker can read them. */
export async function syncNotifyPrefs() {
  if (!('caches' in window)) return;
  try {
    const cache = await caches.open(PREFS_CACHE);
    await cache.put(PREFS_URL, new Response(JSON.stringify(prefs.notifyKinds.value), { headers: { 'Content-Type': 'application/json' } }));
  } catch { /* storage unavailable: the worker then shows every kind */ }
}
prefs.notifyKinds.subscribe(() => { syncNotifyPrefs(); });

export const pushSupported = () => 'serviceWorker' in navigator && 'PushManager' in window && 'Notification' in window;

/** 'unsupported' | 'denied' | 'off' | 'on' */
export async function pushState() {
  if (!pushSupported()) return 'unsupported';
  if (Notification.permission === 'denied') return 'denied';
  const reg = await navigator.serviceWorker.getRegistration();
  const sub = reg ? await reg.pushManager.getSubscription() : null;
  return sub ? 'on' : 'off';
}

export async function enablePush() {
  if (!pushSupported()) throw new Error('This browser does not support push notifications. On an iPhone, add Raincall to the home screen first.');
  const perm = await Notification.requestPermission();
  if (perm !== 'granted') throw new Error('Notifications are blocked for this site. Allow them in the browser settings.');
  const reg = await navigator.serviceWorker.ready;
  const { public_key: key } = await api.push.key();
  if (!key) throw new Error('The server has no push key configured.');
  const sub = await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: vapidKey(key) });
  await tellServer(sub);
  await syncNotifyPrefs();
}

/** `close`: the worker can take notifications off the screen. This page came
 *  from it if it controls the page, so it is as new as the page is. */
const tellServer = (sub) => api.push.subscribe({ ...sub.toJSON(), close: !!navigator.serviceWorker.controller });

/** Repeats this browser's subscription, so that the server knows what its
 *  worker can do since the last update. */
export async function syncPush() {
  try {
    if (await pushState() !== 'on') return;
    const reg = await navigator.serviceWorker.getRegistration();
    await tellServer(await reg.pushManager.getSubscription());
  } catch { /* the next start tries again */ }
}

/** Takes this device's system notifications off the screen whose matter is
 *  settled. The server does it by push too, but may not always. */
export async function closeSettled() {
  if (!('serviceWorker' in navigator)) return;
  try {
    const reg = await navigator.serviceWorker.getRegistration();
    if (!reg || !reg.getNotifications) return;
    for (const n of await reg.getNotifications()) {
      const cut = n.tag.indexOf('-');
      const how = cut > 0 ? data.matter(n.tag.slice(0, cut), n.tag.slice(cut + 1)) : 'unknown';
      // A push can be faster than the live stream: what is new, or came while
      // the stream was down, may only not have arrived here yet.
      const missing = how === 'gone' && sse.status.value === 'live' && Date.now() - n.timestamp > 10_000;
      if (how === 'over' || missing) n.close();
    }
  } catch { /* not supported here */ }
}

export async function disablePush() {
  const reg = await navigator.serviceWorker.getRegistration();
  const sub = reg ? await reg.pushManager.getSubscription() : null;
  if (!sub) return;
  await api.push.unsubscribe(sub.endpoint).catch(() => {});
  await sub.unsubscribe();
}

const KIND_ICON = { question: 'question', session: 'agents', pull_request: 'pr', deployment: 'rocket', account: 'key', guard: 'shield', approval: 'check' };

/** What a need says in a list, whether this browser saw it arrive or not. */
export function waiting(n) {
  const s = n.session;
  const about = s ? data.sessionTitle(s) : n.projectID ? data.projectName(n.projectID) : '';
  switch (n.kind) {
    case 'question': return { kind: 'question', tone: 'attention', title: 'Question from an agent', body: n.question.text, url: n.question.session_id ? `/sessions/${n.question.session_id}` : `/projects/${n.question.project_id}`, time: n.question.asked_at };
    case 'login': return { kind: 'account', tone: 'danger', title: 'Account needs a login', body: n.account.label, url: loginPath(n.account.id) };
    case 'held': return { kind: 'guard', tone: 'attention', title: `${n.report.user_name || 'Somebody'} asks for something that does not seem to fit`, body: [about, n.report.text].filter(Boolean).join(': '), url: n.report.session_id ? `/sessions/${n.report.session_id}` : '/#needs', time: n.report.at };
    case 'approval': return { kind: 'approval', tone: 'attention', title: 'Work waits for approval', body: [about, n.approval.title].filter(Boolean).join(': '), url: '/#needs', time: n.approval.at };
    case 'server': return { kind: 'deployment', tone: 'danger', title: `Server ${n.machine.name} is gone`, body: lostText(n.services, data.projectName), url: clusterPath(n.cluster.id), time: n.machine.last_seen };
    case 'trouble': return { kind: 'deployment', tone: 'danger', title: n.trouble.title, body: n.trouble.text, url: n.trouble.url, time: n.trouble.since };
    case 'deploy-failed': return { kind: 'deployment', tone: 'danger', title: 'Deployment failed', body: `${about} → ${data.clusterName(n.deployment.cluster_id)}`, url: `/deploy/deployments/${n.deployment.id}`, time: n.deployment.ended_at };
    default: return { kind: 'session', tone: n.kind === 'failed' ? 'danger' : 'warning', title: { failed: 'Session failed', stuck: 'Session stuck' }[n.kind] || 'Usage limit reached', body: [about, n.reason].filter(Boolean).join(': '), url: `/sessions/${s.id}`, time: s.updated_at };
  }
}

// The key of a need (lib/overview.js) by the first part of a notification's ID.
const NEED = { q: 'q', fail: 's', limit: 's', login: 'a', dep: 'd', server: 'm', trouble: 't', guard: 'g', approval: 'p' };
const needKey = (n) => { const [first, id] = String(n.id).split(':'); return NEED[first] ? `${NEED[first]}:${id}` : ''; };

/** The notification centre: what waits for the user, then what else happened
 *  recently, newest first. What gets settled while it is open leaves it. */
export function openNotifications() {
  let stop = () => {};
  return sheet({ title: 'Notifications', side: true, focus: false, onClose: () => { stop(); data.markAllRead(); } }, () => {
    const body = h('div');
    const clear = h('button', { class: 'btn btn-ghost btn-sm', type: 'button', onclick: (e) => { data.markAllRead(); data.notifications.set([]); e.target.closest('dialog').close(); } }, 'Clear');
    const row = (n) => h('a', { class: 'row', href: n.url || '/' },
      h('span', { class: 'note-ic', dataset: { tone: n.tone || '' } }, icon(KIND_ICON[n.kind] || 'bell')),
      h('div', { class: 'row-body' },
        h('div', { class: 'row-title' }, n.title),
        n.body ? h('div', { class: 'row-sub' }, n.body) : null),
      h('div', { class: 'row-trail' }, n.time ? h('span', { class: 'row-meta' }, timeEl(n.time)) : null, n.read ? null : h('span', { class: 'unread-dot', title: 'New' })));
    const draw = () => {
      const needs = data.needs.value;
      const open = new Map(needs.map((n) => [n.key, n]));
      const unread = new Set(data.notifications.value.filter((n) => !n.read).map(needKey));
      const list = data.notifications.value.filter((n) => !open.has(needKey(n)));
      clear.hidden = !list.length;
      mount(body, needs.length || list.length ? [
        needs.length ? [h('h3', { class: 'label notify-group' }, 'Needs you'), h('div', { class: 'list notify-list' }, needs.map((n) => row({ ...waiting(n), read: !unread.has(n.key) })))] : null,
        list.length ? [needs.length ? h('h3', { class: 'label notify-group' }, 'Recent') : null, h('div', { class: 'list notify-list' }, list.map(row))] : null]
        : empty('bell', 'Nothing to report', 'Questions, lost logins, lost servers and failures that need you are here until they are settled. Turn on push in your profile to get them when it is closed.',
          button('Notification settings', { href: '/profile#notifications', size: 'sm' }), { compact: false }));
    };
    draw();
    const stops = [data.notifications, data.needs, data.projects, data.clusters].map((c) => c.subscribe(draw));
    stop = () => { for (const f of stops) f(); };
    return { body, headActions: clear };
  });
}
