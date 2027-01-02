// Service worker: caches the app shell for fast and offline starts, and shows
// push notifications that open the right screen when tapped.
//
// __STATIC__ and the SHELL list are filled in by the Go handler. Asset URLs
// contain a hash of all files, so a new build gets a new cache name. A new
// worker installs next to the old one and WAITS: the page shows "new version
// available" and tells it to take over (skip-waiting) when the user agrees,
// so a tab never runs half old, half new code.

const STATIC = '__STATIC__';
const CACHE = 'galactus-' + STATIC.split('/').pop();
const SHELL = ["__SHELL__"];
const PREFS_CACHE = 'galactus-prefs';
const PREFS_URL = '/__prefs/notify';

self.addEventListener('install', (event) => {
  event.waitUntil((async () => {
    const cache = await caches.open(CACHE);
    // One missing file must not leave the worker uninstalled; cache what we can.
    await Promise.all(SHELL.map((u) => cache.add(new Request(u, { cache: 'reload' })).catch(() => {})));
    // The very first install has nothing to be consistent with.
    if (!self.registration.active) await self.skipWaiting();
  })());
});

self.addEventListener('activate', (event) => {
  event.waitUntil((async () => {
    for (const key of await caches.keys()) {
      if (key.startsWith('galactus-') && key !== CACHE && key !== PREFS_CACHE) await caches.delete(key);
    }
    await self.clients.claim();
  })());
});

self.addEventListener('message', (event) => {
  if (event.data && event.data.type === 'skip-waiting') self.skipWaiting();
});

self.addEventListener('fetch', (event) => {
  const req = event.request;
  if (req.method !== 'GET') return;
  const url = new URL(req.url);
  if (url.origin !== self.location.origin) return;
  // The API is never cached: its answers are live state.
  if (url.pathname.startsWith('/api/')) return;
  // Documents of their own, not screens of the app.
  if (url.pathname === '/welcome' || url.pathname === '/credits') return;

  if (url.pathname.startsWith('/static/')) {
    // Immutable, versioned assets: cache first.
    event.respondWith((async () => {
      const cache = await caches.open(CACHE);
      const hit = await cache.match(req);
      if (hit) return hit;
      const res = await fetch(req);
      if (res.ok && url.pathname.startsWith(STATIC + '/')) cache.put(req, res.clone());
      return res;
    })());
    return;
  }

  if (req.mode === 'navigate') {
    // The shell document: this worker's own copy, so the HTML always
    // matches the assets this worker cached. The network is only the
    // fallback (first load, or the cache was evicted). New versions arrive
    // through the worker update, not through this request.
    event.respondWith((async () => {
      const cache = await caches.open(CACHE);
      const hit = await cache.match('/');
      if (hit) return hit;
      return fetch(req);
    })());
  }
});

// --------------------------------------------------------------- push

async function kinds() {
  try {
    const cache = await caches.open(PREFS_CACHE);
    const res = await cache.match(PREFS_URL);
    return res ? await res.json() : {};
  } catch { return {}; }
}

// Payload per docs/API.md: {title, body, url, tag, kind, project_id,
// session_id, question_id, deployment_id, close}; url is a UI path.
function describe(data) {
  if (!data || typeof data !== 'object') {
    return { title: 'Raincall', body: typeof data === 'string' ? data : '', url: '/', tag: '', kind: '' };
  }
  let url = typeof data.url === 'string' ? data.url : '';
  if (!url) {
    if (data.session_id) url = '/sessions/' + data.session_id;
    else if (data.deployment_id) url = '/deployments/' + data.deployment_id;
    else if (data.project_id) url = '/projects/' + data.project_id;
  }
  // Only same-origin paths: a notification must not open arbitrary sites.
  if (!url.startsWith('/') || url.startsWith('//')) {
    try {
      const u = new URL(url, self.location.origin);
      url = u.origin === self.location.origin ? u.pathname + u.search : '/';
    } catch { url = '/'; }
  }
  return { title: data.title || 'Raincall', body: data.body || '', url, tag: data.tag || '', kind: data.kind || '' };
}

// Takes notifications off the screen whose matter is settled, by their tags.
async function closeSettled(tags) {
  for (const tag of tags) {
    for (const n of await self.registration.getNotifications({ tag })) n.close();
  }
}

self.addEventListener('push', (event) => {
  let data = null;
  if (event.data) {
    try { data = event.data.json(); } catch { data = event.data.text(); }
  }
  const settled = data && Array.isArray(data.close) ? data.close.filter((t) => t && typeof t === 'string') : [];
  const n = describe(data);
  event.waitUntil((async () => {
    await closeSettled(settled).catch(() => {});
    if (settled.length && !data.title) return;
    const enabled = await kinds();
    // Browsers require a visible notification for every push, so a muted
    // kind is shown silently and without interrupting rather than dropped.
    const muted = n.kind && enabled[n.kind] === false;
    const opts = {
      body: n.body,
      icon: STATIC + '/icons/icon-192.png',
      badge: STATIC + '/icons/badge-96.png',
      data: { url: n.url },
      silent: !!muted,
    };
    if (n.tag) opts.tag = n.tag;
    else if (muted) opts.tag = 'galactus-muted';
    await self.registration.showNotification(n.title, opts);
  })());
});

self.addEventListener('notificationclick', (event) => {
  event.notification.close();
  const url = (event.notification.data && event.notification.data.url) || '/';
  event.waitUntil((async () => {
    const wins = await self.clients.matchAll({ type: 'window', includeUncontrolled: true });
    for (const w of wins) {
      if (new URL(w.url).origin !== self.location.origin) continue;
      await w.focus();
      w.postMessage({ type: 'navigate', url });
      return;
    }
    await self.clients.openWindow(url);
  })());
});
