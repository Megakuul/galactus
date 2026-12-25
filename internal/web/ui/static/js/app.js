// Entry point: login gate, routing, the navigation chrome, global keyboard
// shortcuts, and the service worker (app shell cache, push, update prompt).
//
// A view module exports mount(root, params, ctx) and returns
// {update?(params), dispose()}. When a navigation stays within the same view
// (another session in the session list), update() is called instead of
// rebuilding the screen.

import { h, mount, icon, isPhone } from './core/dom.js';
import * as api from './core/api.js';
import * as sse from './core/sse.js';
import * as data from './core/data.js';
import * as prefs from './core/prefs.js';
import { me, can, seesAll, shares } from './core/me.js';
import { inviteToken } from './lib/access.js';
import { movedTo } from './lib/settings.js';
import { backupBanner } from './lib/backups.js';
import { diskBanner } from './lib/disk.js';
import { scope } from './core/store.js';
import { toast, menu, errorBox, empty } from './ui/kit.js';
import { openPalette } from './ui/palette.js';
import { openShortcuts, bindShortcuts } from './ui/shortcuts.js';
import { openNotifications, syncNotifyPrefs, syncPush, closeSettled } from './ui/notify.js';
import { openChat, toggleChat, disposeChat } from './ui/chat.js';
import { requestReauth } from './ui/reauth.js';
import * as presence from './ui/presence.js';
import * as sound from './ui/sound.js';
import * as ambience from './ui/ambience.js';

api.onReauth(requestReauth);

const view = (load) => ({ load });
// Shared by a list and what opens beside it, so that the list keeps its
// filter, its text and its place.
const SESSIONS = view(() => import('./views/sessions.js'));
const FLEET = view(() => import('./views/nodes.js'));
const ROUTES = [
  { re: /^\/$/, nav: 'home', view: view(() => import('./views/home.js')) },
  { re: /^\/login$/, nav: '', view: view(() => import('./views/login.js')), open: true, scene: 'door' },
  { re: /^\/sessions$/, nav: 'sessions', view: SESSIONS },
  { re: /^\/sessions\/([^/]+)$/, nav: 'sessions', view: SESSIONS, params: ['id'], immersive: true, scene: 'work' },
  { re: /^\/sessions\/([^/]+)\/terminal$/, nav: 'sessions', view: view(() => import('./views/terminal.js')), params: ['id'], args: { kind: 'session' }, immersive: true, scene: 'work' },
  { re: /^\/projects$/, nav: 'projects', view: view(() => import('./views/projects.js')) },
  { re: /^\/projects\/([^/]+)$/, nav: 'projects', view: view(() => import('./views/project.js')), params: ['id'] },
  { re: /^\/nodes$/, nav: 'nodes', view: FLEET },
  { re: /^\/nodes\/([^/]+)$/, nav: 'nodes', view: FLEET, params: ['id'] },
  { re: /^\/deploy$/, nav: 'deploy', needs: 'instance.manage', view: view(() => import('./views/deploy.js')) },
  { re: /^\/deploy\/(targets|deployments)\/([^/]+)$/, nav: 'deploy', needs: 'instance.manage', view: view(() => import('./views/deploy.js')), params: ['kind', 'id'] },
  // Push notifications for deployments link here (docs/API.md).
  { re: /^\/(deployments)\/([^/]+)$/, nav: 'deploy', needs: 'instance.manage', view: view(() => import('./views/deploy.js')), params: ['kind', 'id'] },
  { re: /^\/accounts$/, nav: 'accounts', view: view(() => import('./views/accounts.js')) },
  { re: /^\/accounts\/([^/]+)\/login$/, nav: 'accounts', view: view(() => import('./views/terminal.js')), params: ['id'], args: { kind: 'login' }, immersive: true, scene: 'work' },
  { re: /^\/profile$/, nav: 'profile', view: view(() => import('./views/profile.js')) },
  // Where the service for 3D models sends the user back to after a login.
  { re: /^\/settings\/3d-login$/, nav: 'settings', needs: 'settings.manage', view: view(() => import('./views/models3d-login.js')) },
  { re: /^\/settings$/, nav: 'settings', needs: 'settings.manage', view: view(() => import('./views/settings.js')) },
];

const NAV = [
  { id: 'home', href: '/', label: 'Home', icon: 'home', key: 'h' },
  { id: 'sessions', href: '/sessions', label: 'Agents', icon: 'agents', key: 's' },
  { id: 'projects', href: '/projects', label: 'Projects', icon: 'projects', key: 'p' },
  { id: 'nodes', href: '/nodes', label: 'Fleet', icon: 'fleet', key: 'f' },
  { id: 'deploy', href: '/deploy', label: 'Deploy', icon: 'rocket', key: 'd', more: true, needs: 'instance.manage' },
  { id: 'accounts', href: '/accounts', label: 'Accounts', icon: 'accounts', key: 'a', more: true },
  { id: 'profile', href: '/profile', label: 'Profile', icon: 'user', key: 'm', more: true, foot: true },
  { id: 'settings', href: '/settings', label: 'Settings', icon: 'settings', key: ',', more: true, foot: true, needs: 'settings.manage' },
];

/** The screens this user has. */
const nav = () => NAV.filter((n) => !n.needs || can(n.needs));

const appEl = document.getElementById('app');
const stage = document.getElementById('stage');
const viewEl = document.getElementById('view');
let current = null; // {route, handle, key}
let navToken = 0;
let authed = false;
let chrome = null;

// ------------------------------------------------------------------ theme

function applyTheme() {
  const t = prefs.theme.value;
  const dark = t === 'dark' || (t === 'system' && matchMedia('(prefers-color-scheme: dark)').matches);
  document.documentElement.dataset.theme = dark ? 'dark' : 'light';
  document.documentElement.dataset.density = prefs.density.value;
  const meta = document.querySelector('meta[name="theme-color"]');
  if (meta) meta.content = dark ? '#08090d' : '#eef1f6';
}
prefs.theme.subscribe(applyTheme);
prefs.density.subscribe(applyTheme);
matchMedia('(prefers-color-scheme: dark)').addEventListener('change', applyTheme);
applyTheme();

// ----------------------------------------------------------------- chrome

function buildChrome() {
  const s = scope();
  const badge = () => h('span', { class: 'nav-badge', hidden: true });
  const link = (n) => {
    const b = n.id === 'home' ? badge() : null;
    const a = h('a', { href: n.href, dataset: { nav: n.id }, title: n.label }, icon(n.icon), h('span', null, n.label), b);
    return a;
  };
  const conn = h('span', { class: 'conn', role: 'status' }, h('span', { class: 'conn-text' }));
  const bell = h('button', { type: 'button', title: 'Notifications (N)', onclick: () => openNotifications() }, icon('bell'), h('span', null, 'Inbox'), badge());
  // The project chat floats over the screen, in the corner its window opens in.
  const askBtn = h('button', { class: 'ask-fab', type: 'button', title: 'Ask about a project (Q)', aria: { label: 'Ask about a project' }, hidden: true, onclick: () => toggleChat() }, icon('message'));
  const rail = h('nav', { class: 'rail', aria: { label: 'Main' } },
    h('a', { class: 'rail-brand', href: '/', aria: { label: 'Galactus home' } }, h('img', { src: new URL('../icons/icon.svg', import.meta.url).href, alt: '', width: 34, height: 34 })),
    nav().filter((n) => !n.foot).map(link),
    h('div', { class: 'rail-spacer' }),
    conn,
    bell,
    nav().filter((n) => n.foot).map(link));

  const moreBtn = h('button', { type: 'button', dataset: { nav: 'more' }, aria: { haspopup: 'dialog' } }, icon('more'), h('span', null, 'More'), badge());
  moreBtn.addEventListener('click', () => {
    const unread = data.notifications.value.filter((n) => !n.read).length;
    menu(null, [
      ...nav().filter((n) => n.more).map((n) => ({ icon: n.icon, label: n.label, run: () => navigate(n.href) })),
      'sep',
      data.mayNote() ? { icon: 'bulb', label: 'Write down an idea', hint: 'For later, or for an agent', run: () => import('./views/home.js').then((m) => m.openIdeaCapture()) } : null,
      data.workable().length ? { icon: 'question', label: 'Ask about a project', hint: 'What is going on, what is left', run: () => openChat() } : null,
      { icon: 'bell', label: 'Notifications', hint: unread ? `${unread} new` : 'Recent activity', run: () => openNotifications() },
      { icon: 'search', label: 'Search and commands', hint: 'Jump to any project, session or node', run: () => openPalette() },
    ], { title: 'More' });
  });
  const tabbar = h('nav', { class: 'tabbar', aria: { label: 'Main' } }, NAV.filter((n) => !n.more).map(link), moreBtn);

  const offline = h('div', { class: 'offline-bar', hidden: true, role: 'status' }, icon('offline'), h('span'));

  // Below its limits the disk stops everybody's work, so every page says so.
  const diskBar = h('div', { class: 'offline-bar', hidden: true, role: 'status' }, icon('database'), h('span'), can('settings.manage') ? h('a', { href: '/settings#cleanup' }, 'Limits and cleanup') : null);
  s.on(data.disk, (d) => {
    const b = diskBanner(d);
    diskBar.hidden = !b;
    if (!b) return;
    diskBar.dataset.tone = b.tone;
    diskBar.querySelector('span').textContent = b.text;
  }, { immediate: true });

  // A backup that fails is noticed the day it is needed, unless it is said.
  const backupBar = h('div', { class: 'offline-bar', hidden: true, role: 'status', dataset: { tone: 'warning' } }, icon('database'), h('span'), h('a', { href: '/settings#backups' }, 'Backups'));
  if (can('settings.manage')) {
    s.timer(() => { if (!document.hidden) data.refresh('meta'); }, 15 * 60_000);
    s.on(data.meta, (m) => {
      const text = backupBanner(m);
      backupBar.hidden = !text;
      backupBar.querySelector('span').textContent = text;
    }, { immediate: true });
  }

  appEl.prepend(rail);
  appEl.append(tabbar, askBtn);
  stage.prepend(diskBar, backupBar, offline);

  // What needs the user, on the Home tab; unread notifications on the bell.
  const setBadges = () => {
    const needs = data.needs.value.length;
    for (const el of appEl.querySelectorAll('[data-nav="home"] .nav-badge')) { el.hidden = !needs; el.textContent = needs > 99 ? '99+' : String(needs); }
    const unread = data.notifications.value.filter((n) => !n.read).length;
    for (const el of [bell.querySelector('.nav-badge'), moreBtn.querySelector('.nav-badge')]) { el.hidden = !unread; el.textContent = unread > 9 ? '9+' : String(unread); }
  };
  // Someone who may only look has nothing to ask about.
  s.watch([data.projects, shares], () => { askBtn.hidden = !data.workable().length; });
  s.on(data.needs, setBadges);
  s.on(data.notifications, setBadges);
  setBadges();

  let offlineTimer = null;
  s.on(sse.status, (st) => {
    conn.dataset.status = st;
    conn.title = st === 'live' ? 'Live updates connected' : st === 'connecting' ? 'Reconnecting…' : 'Live updates offline';
    conn.querySelector('.conn-text').textContent = conn.title;
    // Brief reconnects are not worth a banner.
    clearTimeout(offlineTimer);
    if (st === 'live') { offline.hidden = true; return; }
    offlineTimer = setTimeout(() => {
      offline.hidden = false;
      offline.querySelector('span').textContent = navigator.onLine === false ? 'You are offline. Showing what was loaded.' : 'Reconnecting to Galactus…';
    }, 4000);
  }, { immediate: true });

  // A toast goes with its notification: once the matter is settled there is
  // nothing left to open.
  const toasts = new Map();
  s.on(data.notifications, (list) => {
    const listed = new Set(list.map((n) => n.id));
    for (const [id, close] of toasts) if (!listed.has(id)) { toasts.delete(id); close(); }
  });
  let closing = null;
  const closeSoon = () => { if (!closing) closing = setTimeout(() => { closing = null; closeSettled(); }, 500); };
  for (const m of data.matters) s.on(m, closeSoon);
  s.listen(document, 'visibilitychange', () => { if (!document.hidden) closeSoon(); });
  s.add(() => clearTimeout(closing));

  s.add(data.onNotify((n) => {
    if (prefs.notifyKinds.value[n.kind] === false) return;
    // Something arrived: one soft chime (rate-limited, and never the tone
    // of the user's own actions, hence `sound: false` on the toast).
    sound.chime();
    // No toast for the screen the user is already looking at.
    if (n.url && location.pathname === n.url && !document.hidden) { data.markRead(n.id); return; }
    toasts.get(n.id)?.();
    toasts.set(n.id, toast({ title: n.title, body: n.body }, { tone: n.tone || 'info', sound: false, action: n.url ? { label: 'Open', run: () => { data.markRead(n.id); navigate(n.url); } } : undefined }));
  }));

  s.add(() => { rail.remove(); tabbar.remove(); askBtn.remove(); offline.remove(); diskBar.remove(); });
  return s;
}

function setNav(active, immersive) {
  for (const a of appEl.querySelectorAll('[data-nav]')) {
    const on = a.dataset.nav === active || (a.dataset.nav === 'more' && NAV.some((n) => n.more && n.id === active));
    if (on) a.setAttribute('aria-current', 'page'); else a.removeAttribute('aria-current');
  }
  // A session or a terminal takes the whole phone screen.
  document.body.classList.toggle('no-tabbar', !!immersive);
}

// ---------------------------------------------------------------- routing

function match(path) {
  for (const r of ROUTES) {
    const m = r.re.exec(path);
    if (!m) continue;
    const params = { ...(r.args || {}) };
    (r.params || []).forEach((name, i) => { params[name] = decodeURIComponent(m[i + 1]); });
    return { route: r, params };
  }
  return null;
}

const ctx = {
  navigate: (to, opts) => navigate(to, opts),
  setTitle(t) { document.title = t ? `${t} · Galactus` : 'Galactus'; },
  newSession: (opts) => newSession(opts),
};

async function render() {
  const token = ++navToken;
  const path = location.pathname.replace(/\/+$/, '') || '/';
  // An invitation link is /#/invite/<token>: the fragment stays out of every
  // request log. The door handles it.
  if (path !== '/login' && inviteToken(location.hash)) { navigate(`/login${location.hash}`, { replace: true }); return; }
  const moved = authed && movedTo(path, location.hash, can('settings.manage'));
  if (moved) { navigate(moved, { replace: true }); return; }
  const found = match(path);
  if (!found) {
    disposeCurrent();
    ctx.setTitle('Not found');
    mount(viewEl, h('div', { class: 'page' }, empty('search', 'Nothing here', `There is no screen at ${path}.`, h('a', { class: 'btn btn-primary', href: '/' }, 'Go home'))));
    setNav('', false);
    presence.setScene('page');
    return;
  }
  const { route, params } = found;
  if (!route.open && !authed) { navigate('/login', { replace: true }); return; }
  if (route.needs && !can(route.needs)) {
    disposeCurrent();
    ctx.setTitle('Not for you');
    mount(viewEl, h('div', { class: 'page' }, empty('lock', 'Only for administrators', 'Your role does not include this screen. Ask an administrator if you need something from it.', h('a', { class: 'btn btn-primary', href: '/' }, 'Go home'))));
    setNav('', false);
    presence.setScene('page');
    return;
  }
  params.query = Object.fromEntries(new URLSearchParams(location.search));
  const immersive = route.immersive && isPhone();
  setNav(route.nav, immersive);
  // A session has its own box to write in, and its menu leads to the chat.
  document.body.classList.toggle('no-ask', route.scene === 'work');
  // The backdrop keeps out of the way where the user reads and works.
  presence.setScene(route.scene || 'page');

  if (current && current.route.view === route.view && current.handle.update) {
    current.route = route;
    current.handle.update(params);
    return;
  }
  let mod;
  try {
    mod = await route.view.load();
  } catch (err) {
    if (token !== navToken) return;
    disposeCurrent();
    mount(viewEl, h('div', { class: 'page' }, h('div', { class: 'page-inner narrow' }, h('div', { class: 'page-head' }),
      errorBox(new Error(`This screen could not be loaded (${err.message}). Check the connection.`), () => render(), 'Loading failed'))));
    return;
  }
  if (token !== navToken) return;
  disposeCurrent();
  viewEl.replaceChildren();
  try {
    current = { route, handle: mod.mount(viewEl, params, ctx) || {} };
  } catch (err) {
    console.error(err);
    mount(viewEl, h('div', { class: 'page' }, h('div', { class: 'page-inner narrow' }, h('div', { class: 'page-head' }), errorBox(err, () => render(), 'This screen failed to open'))));
  }
}

function disposeCurrent() {
  if (!current) return;
  try { current.handle.dispose?.(); } catch (err) { console.error('view cleanup', err); }
  current = null;
}

export function navigate(to, { replace = false } = {}) {
  const url = new URL(to, location.origin);
  if (url.origin !== location.origin) { location.href = to; return; }
  const target = url.pathname + url.search + url.hash;
  if (target !== location.pathname + location.search + location.hash) {
    if (replace) history.replaceState(null, '', target);
    else history.pushState(null, '', target);
  }
  render();
}

function onLinkClick(e) {
  if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
  const a = e.target.closest && e.target.closest('a[href]');
  if (!a || a.target === '_blank' || a.hasAttribute('download')) return;
  const url = new URL(a.href, location.origin);
  if (url.origin !== location.origin || url.pathname.startsWith('/api/')) return;
  e.preventDefault();
  a.closest('dialog[open]')?.close();
  navigate(url.pathname + url.search + url.hash);
}

async function newSession(opts) {
  const m = await import('./views/session/new.js');
  return m.openNewSession(opts, ctx);
}

// ------------------------------------------------------------------- auth

/** user: who logged in, as GET /auth/state names them; null on a server without users. */
async function enter(user) {
  if (authed) return;
  me.set(user || null);
  // What is shared decides which actions the first screen offers.
  if (!seesAll()) await data.need('shares').catch(() => {});
  if (authed) return;
  authed = true;
  appEl.classList.remove('is-anon');
  chrome = buildChrome();
  sse.start();
  // What every screen and the navigation need.
  data.need('meta').catch(() => {});
  data.need('disk').catch(() => {});
  data.needNeeds().catch(() => {});
  syncNotifyPrefs();
  syncPush();
}

function leave() {
  authed = false;
  sse.stop();
  data.clear();
  chrome?.dispose();
  chrome = null;
  disposeChat();
  appEl.classList.add('is-anon');
  disposeCurrent();
}

window.addEventListener('galactus:unauthorized', () => {
  if (!authed) return;
  leave();
  toast('Your login expired. Log in again.', { tone: 'warning' });
  navigate('/login', { replace: true });
});
window.addEventListener('galactus:login', async (e) => {
  await enter(e.detail.user);
  navigate(sessionStorage.getItem('galactus.next') || '/', { replace: true });
  sessionStorage.removeItem('galactus.next');
});
window.addEventListener('galactus:logout', (e) => { leave(); navigate((e.detail && e.detail.to) || '/login', { replace: true }); });

// -------------------------------------------------------------- shortcuts

bindShortcuts({
  isActive: () => authed,
  go: (key) => { const n = nav().find((x) => x.key === key); if (n) { sound.play('tap'); navigate(n.href); } },
  palette: () => openPalette(),
  newSession: () => { if (data.mayStart()) newSession(); },
  notifications: () => openNotifications(),
  chat: () => { if (data.workable().length) toggleChat(); },
  help: () => openShortcuts(),
});

// --------------------------------------------------------- service worker

function promptUpdate(reg) {
  if (document.querySelector('.update-bar')) return;
  const bar = h('div', { class: 'update-bar', role: 'status' }, 'A new version of Galactus is ready.',
    h('button', { class: 'btn btn-sm btn-primary', type: 'button', onclick: () => {
      // The waiting worker takes over, then every tab reloads once.
      reg.waiting?.postMessage({ type: 'skip-waiting' });
      setTimeout(() => location.reload(), 1500);
    } }, 'Reload'),
    h('button', { class: 'icon-btn icon-btn-sm', type: 'button', aria: { label: 'Later' }, onclick: () => bar.remove() }, icon('x')));
  document.body.append(bar);
}

async function registerWorker() {
  if (!('serviceWorker' in navigator)) return;
  try {
    const reg = await navigator.serviceWorker.register('/sw.js', { scope: '/' });
    const watch = (w) => {
      if (!w) return;
      w.addEventListener('statechange', () => {
        // "installed" with an existing controller means an update is waiting.
        if (w.state === 'installed' && navigator.serviceWorker.controller) promptUpdate(reg);
      });
    };
    if (reg.waiting && navigator.serviceWorker.controller) promptUpdate(reg);
    watch(reg.installing);
    reg.addEventListener('updatefound', () => watch(reg.installing));
    let reloaded = false;
    navigator.serviceWorker.addEventListener('controllerchange', () => {
      if (reloaded || !document.querySelector('.update-bar')) return;
      reloaded = true;
      location.reload();
    });
    navigator.serviceWorker.addEventListener('message', (e) => {
      const m = e.data;
      if (m && m.type === 'navigate' && typeof m.url === 'string' && m.url.startsWith('/')) navigate(m.url);
    });
    // A phone keeps the app open for days; look for a new version when it
    // comes back to the front.
    document.addEventListener('visibilitychange', () => { if (!document.hidden) reg.update().catch(() => {}); });
  } catch (err) {
    console.warn('service worker registration failed', err);
  }
}

// -------------------------------------------------------------------- boot

// The home digest covers the time since the app was last in front.
const visitStart = prefs.lastVisit.value;
try {
  if (!sessionStorage.getItem('galactus.since')) sessionStorage.setItem('galactus.since', String(visitStart || 0));
} catch { /* private mode */ }
const stamp = () => { if (authed) prefs.lastVisit.set(Date.now()); };
document.addEventListener('visibilitychange', () => { if (document.hidden) stamp(); });
window.addEventListener('pagehide', stamp);

async function boot() {
  document.addEventListener('click', onLinkClick);
  sound.install();
  ambience.install();
  window.addEventListener('popstate', render);
  registerWorker();
  presence.start();
  let st;
  for (;;) {
    try {
      st = await api.auth.state();
      break;
    } catch (err) {
      mount(viewEl, h('div', { class: 'page' }, h('div', { class: 'page-inner narrow' }, h('div', { class: 'page-head' }),
        errorBox(err, () => location.reload(), 'Galactus is not reachable'))));
      await api.pause(5000); // and asks on, so that nobody has to press anything
    }
  }
  if (st.logged_in && !st.setup_needed) {
    await enter(st.user);
    if (location.pathname === '/login' && !inviteToken(location.hash)) history.replaceState(null, '', '/');
  } else {
    appEl.classList.add('is-anon');
    if (location.pathname !== '/login' && !inviteToken(location.hash)) {
      try { sessionStorage.setItem('galactus.next', location.pathname + location.search); } catch { /* private mode */ }
      history.replaceState(null, '', '/login');
    }
  }
  render();
}

boot();
