// Notifications: the in-app centre (recent events from the live stream),
// push subscription, and handing the per-kind switches to the service
// worker, which cannot read localStorage.

import { h, icon } from '../core/dom.js';
import * as api from '../core/api.js';
import * as data from '../core/data.js';
import * as prefs from '../core/prefs.js';
import { vapidKey } from '../lib/b64url.js';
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
  if (!pushSupported()) throw new Error('This browser does not support push notifications. On an iPhone, add Galactus to the home screen first.');
  const perm = await Notification.requestPermission();
  if (perm !== 'granted') throw new Error('Notifications are blocked for this site. Allow them in the browser settings.');
  const reg = await navigator.serviceWorker.ready;
  const { public_key: key } = await api.push.key();
  if (!key) throw new Error('The server has no push key configured.');
  const sub = await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: vapidKey(key) });
  await api.push.subscribe(sub.toJSON());
  await syncNotifyPrefs();
}

export async function disablePush() {
  const reg = await navigator.serviceWorker.getRegistration();
  const sub = reg ? await reg.pushManager.getSubscription() : null;
  if (!sub) return;
  await api.push.unsubscribe(sub.endpoint).catch(() => {});
  await sub.unsubscribe();
}

const KIND_ICON = { question: 'question', session: 'agents', pull_request: 'pr', deployment: 'rocket', account: 'key', guard: 'shield' };

/** The notification centre: what happened recently, newest first. */
export function openNotifications() {
  return sheet({ title: 'Notifications', side: true, focus: false, onClose: () => data.markAllRead() }, () => {
    const list = data.notifications.value;
    if (!list.length) {
      return empty('bell', 'Nothing to report', 'Questions, finished turns, pull requests, deployments and lost logins show up here while Galactus is open. Turn on push in your profile to get them when it is closed.',
        button('Notification settings', { href: '/profile#notifications', size: 'sm' }), { compact: false });
    }
    const rows = list.map((n) => h('a', { class: 'row', href: n.url || '/' },
      h('span', { class: 'note-ic', dataset: { tone: n.tone || '' } }, icon(KIND_ICON[n.kind] || 'bell')),
      h('div', { class: 'row-body' },
        h('div', { class: 'row-title' }, n.title),
        n.body ? h('div', { class: 'row-sub' }, n.body) : null),
      h('div', { class: 'row-trail' }, h('span', { class: 'row-meta' }, timeEl(n.time)), n.read ? null : h('span', { class: 'unread-dot', title: 'New' }))));
    return {
      body: h('div', { class: 'list notify-list' }, rows),
      headActions: h('button', { class: 'btn btn-ghost btn-sm', type: 'button', onclick: (e) => { data.notifications.set([]); e.target.closest('dialog').close(); } }, 'Clear'),
    };
  });
}
