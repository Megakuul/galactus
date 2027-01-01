// Everything the session screen knows about one session: the session
// record, its events reduced to a Timeline, and the things around it (jobs,
// questions, previews, checkout, deployments, pull request, artifacts,
// queue), all kept live. The screen's parts subscribe to the signals here.

import * as api from '../../core/api.js';
import * as sse from '../../core/sse.js';
import * as data from '../../core/data.js';
import * as seen from '../../core/seen.js';
import { can } from '../../core/me.js';
import { signal, scope } from '../../core/store.js';
import { Timeline } from '../../lib/timeline.js';
import { debounce } from '../../lib/format.js';

// Enough to fill several screens; older pages load on demand.
const PAGE = 400;

export function createModel(id) {
  const s = scope();
  const tl = new Timeline();
  const m = {
    id,
    scope: s,
    tl,
    session: signal(null),
    /** {status: 'loading'|'ready'|'error', error} for the first load */
    status: signal({ status: 'loading', error: null }),
    /** bumped when the timeline changed (events added or prepended) */
    changed: signal(0),
    /** bumped on every streaming delta */
    streamed: signal(0),
    hasEarlier: signal(false),
    loadingEarlier: signal(false),
    jobs: signal([]),
    questions: signal([]),
    /** bumped when the answers given before this page was open are known */
    answersRead: signal(0),
    previews: signal([]),
    deployments: signal([]),
    artifacts: signal([]),
    pr: signal(null),
    /** The last push of this session onto the default branch (a Delivered), or null. */
    delivery: signal(null),
    /** whether the session continues by itself after a usage limit; null: unknown */
    autoResume: signal(null),
    checkout: signal(undefined), // undefined: not loaded, null: not available
    /** open/closed state of collapsible items, by item key */
    open: new Map(),
  };

  const bump = () => m.changed.set(m.changed.value + 1);

  // ------------------------------------------------------------- loading

  async function loadEvents() {
    const events = await api.sessions.tail(id, PAGE);
    tl.reset();
    tl.add(events);
    m.hasEarlier.set(events.length >= PAGE && tl.firstSeq > 1);
    bump();
  }

  m.loadEarlier = async () => {
    if (m.loadingEarlier.value || !m.hasEarlier.value) return 0;
    m.loadingEarlier.set(true);
    try {
      const events = await api.sessions.tail(id, PAGE, tl.firstSeq);
      const n = tl.prepend(events);
      m.hasEarlier.set(events.length >= PAGE && tl.firstSeq > 1);
      if (n) bump();
      return n;
    } finally {
      m.loadingEarlier.set(false);
    }
  };

  /** Loads every earlier page (search and "jump to first" need all of it). */
  m.loadAll = async (onProgress) => {
    while (m.hasEarlier.value && s.alive) {
      await m.loadEarlier();
      if (onProgress) onProgress(tl.events.length);
    }
  };

  // After the stream was down: fetch what was missed instead of reloading.
  async function catchUp() {
    try {
      for (;;) {
        const events = await api.sessions.after(id, tl.lastSeq, 1000);
        if (!events.length) break;
        tl.add(events);
        bump();
        if (events.length < 1000) break;
      }
      m.session.set(await api.sessions.get(id));
    } catch { /* the next reconnect tries again */ }
    loadAround();
  }

  const mine = (x) => x && x.session_id === id;

  async function loadAround() {
    const sess = m.session.value;
    const settle = (p, apply) => p.then(apply).catch(() => {});
    settle(api.sessions.jobs(id), (v) => { m.jobs.set(v); for (const j of v) data.jobs.upsert(j); });
    settle(api.sessions.autoResume(id), (v) => m.autoResume.set(!!v.on));
    settle(api.previews.list(id), (v) => m.previews.set(v));
    settle(api.sessions.artifacts(id), (v) => m.artifacts.set(v));
    settle(api.sessions.checkout(id), (v) => m.checkout.set(v));
    data.need('questions').then(() => m.questions.set(data.questions.value.filter(mine))).catch(() => {});
    settle(api.questions.ofSession(id), (v) => { data.rememberAnswers(v); m.answersRead.update((n) => n + 1); });
    data.need('accounts', 'clusters').catch(() => {});
    if (sess) {
      if (can('instance.manage')) settle(api.deploy.list({ project: sess.project_id, limit: 50 }), (v) => m.deployments.set(v.filter(mine)));
      settle(api.pullRequests(sess.project_id, 50), (v) => m.pr.set(v.find(mine) || null));
      settle(api.deliveries(sess.project_id, 50), (v) => m.delivery.set(v.find(mine) || null));
    }
  }
  // Git state changes with every turn; refetch a little after things calm.
  const refreshAround = debounce(() => {
    if (!s.alive) return;
    api.sessions.checkout(id).then((v) => m.checkout.set(v)).catch(() => {});
    // There is no live topic for artifacts; a tool call may have made one.
    api.sessions.artifacts(id).then((v) => m.artifacts.set(v)).catch(() => {});
  }, 1200);

  let opened = false;
  m.reload = async () => {
    m.status.set({ status: 'loading', error: null });
    try {
      const [sess] = await Promise.all([api.sessions.get(id), loadEvents()]);
      m.session.set(sess);
      data.sessions.upsert(sess);
      seen.markSession(sess);
      if (!opened) seen.markOpened(sess.project_id);
      opened = true;
      m.status.set({ status: 'ready', error: null });
      loadAround();
    } catch (err) {
      if (s.alive) m.status.set({ status: 'error', error: err });
    }
  };

  // ---------------------------------------------------------------- live

  s.add(sse.on('session.event', (ev) => {
    if (ev.session_id !== id || m.status.value.status !== 'ready') return;
    if (tl.add(ev)) bump();
    // Switched, here or in another window.
    if (ev.kind === 'state') {
      const d = typeof ev.data === 'string' ? safeParse(ev.data) : ev.data;
      if (d && typeof d.auto_resume === 'boolean') m.autoResume.set(d.auto_resume);
    }
    if (ev.kind === 'tool_result' || ev.kind === 'state') refreshAround();
  }));
  s.add(sse.on('session.delta', (ev) => {
    if (ev.session_id !== id) return;
    const d = typeof ev.data === 'string' ? safeParse(ev.data) : ev.data;
    if (!d) return;
    tl.delta(d);
    m.streamed.set(m.streamed.value + 1);
  }));
  s.add(sse.on('session.state', (sess) => {
    if (sess.id !== id) return;
    const prev = m.session.value;
    m.session.set(sess);
    // Looking at the session counts as having seen its output.
    seen.markSession(sess);
    if (prev && prev.state === 'running' && sess.state !== 'running') refreshAround();
  }));
  s.add(sse.on('reconnect', catchUp));
  s.on(data.jobs, (all) => {
    // The collection holds jobs of every session seen; keep ours, newest first.
    const ours = all.filter(mine);
    if (ours.length || m.jobs.value.length) m.jobs.set(ours);
  });
  s.on(data.questions, (all) => m.questions.set(all.filter(mine)));
  s.add(sse.on('preview', (p) => { if (mine(p)) m.previews.set([p, ...m.previews.value.filter((x) => x.id !== p.id)]); }));
  s.add(sse.on('preview.removed', (pid) => m.previews.set(m.previews.value.filter((x) => x.id !== pid))));
  s.add(sse.on('deployment', (d) => { if (mine(d)) m.deployments.set([d, ...m.deployments.value.filter((x) => x.id !== d.id)]); }));
  s.add(sse.on('pull_request', (p) => { if (mine(p)) m.pr.set(p); }));
  s.add(sse.on('delivery', (d) => { if (mine(d)) m.delivery.set(d); }));
  s.add(seen.onBack(() => seen.markSession(m.session.value)));

  // -------------------------------------------------------------- actions

  m.send = (text, now = false) => api.sessions.send(id, text, now);
  m.unqueue = (messageID) => api.sessions.unqueue(id, messageID);
  /**
   * Delivers a queued message at once: the server takes it out of the queue
   * and puts it into the running turn. Older servers only know interrupt,
   * after which the queue is delivered anyway.
   */
  m.sendQueuedNow = async (q) => {
    try {
      await api.sessions.send(id, q.text, true);
    } catch (err) {
      if (!api.isMissing(err)) throw err;
      // The queue is untouched and goes next once the turn stops.
      await api.sessions.interrupt(id);
      return;
    }
    await api.sessions.unqueue(id, q.id).catch(() => {});
  };
  m.interrupt = () => api.sessions.interrupt(id);
  m.pause = () => api.sessions.pause(id);
  m.resume = () => api.sessions.resume(id);
  m.refreshAround = refreshAround;

  m.dispose = () => { refreshAround.cancel(); s.dispose(); };
  m.reload();
  return m;
}

function safeParse(text) {
  try { return JSON.parse(text); } catch { return null; }
}
