// The presence: the little life in the backdrop (css/presence.css; the
// concept and its rules are in internal/web/DESIGN.md). The picture itself
// is static markup and CSS; this module only
//
//   - blinks the eyes, rarely and at irregular intervals,
//   - lets the gaze drift toward the pointer (or the last touch, or the place
//     where something needs the user), by a few pixels and with heavy easing,
//   - sends one low pulse through the backdrop when an agent starts working,
//     a question arrives or a production deployment starts,
//   - lets the lids come down after a long time without anything happening.
//
// It never runs per frame: every movement is one class or one transform
// handed to the compositor, started from a timer or an event. Timers stop
// while the tab is hidden, at level "off", in the work scene (where the eyes
// are not shown) and under prefers-reduced-motion, which gets the still
// picture.

import * as sse from '../core/sse.js';
import * as data from '../core/data.js';
import * as prefs from '../core/prefs.js';

export const LEVELS = ['full', 'subtle', 'off'];

const root = document.documentElement;
const el = document.getElementById('presence');
const eyes = el ? [...el.querySelectorAll('.eye')] : [];
const still = matchMedia('(prefers-reduced-motion: reduce), (update: slow)');

const IDLE_MS = 4 * 60_000;    // without input or activity, before the lids come down
const GAZE_EVERY_MS = 320;     // the gaze follows at most this often
const PULSE_EVERY_MS = 6000;   // a burst of events is one pulse
const RANGE = { x: 9, y: 4 }; // px: how far the light in the eyes leans

let scene = 'page';
let started = false;
let drowsy = false;
let blinkTimer = 0;
let idleTimer = 0;
let pulseTimer = 0;
let returnTimer = 0;
let lastInput = Date.now();
let lastGaze = 0;
let lastPulse = 0;
let centre = null; // of the pair, in viewport px; measured when needed
let pointer = null; // last known pointer position

/** The level in force: the user's choice, or the default for this device. */
export const level = () => (LEVELS.includes(prefs.presence.value) ? prefs.presence.value : root.dataset.presenceAuto || 'full');

const shown = () => !!el && level() !== 'off';
const moving = () => shown() && !still.matches && !document.hidden;
const watching = () => moving() && scene !== 'work';

const between = (a, b) => a + Math.random() * (b - a);

// ------------------------------------------------------------------ blink

function blink() {
  el.classList.add('is-blink');
  setTimeout(() => el.classList.remove('is-blink'), drowsy ? 180 : 120);
}

function scheduleBlink() {
  clearTimeout(blinkTimer);
  if (!watching()) return;
  blinkTimer = setTimeout(() => {
    blink();
    // Now and then a second one right after, as eyes do.
    if (Math.random() < 0.16) setTimeout(blink, 420);
    scheduleBlink();
  }, drowsy ? between(18_000, 46_000) : between(6_000, 24_000));
}

// ------------------------------------------------------------------- gaze

function measure() {
  const [a, b] = eyes.map((e) => e.getBoundingClientRect());
  centre = { x: (a.left + b.right) / 2, y: (a.top + b.bottom) / 2 };
}

/** Lets the gaze drift toward a point of the viewport. */
function lookAt(x, y) {
  if (!watching() || level() !== 'full' || scene === 'door') return;
  if (!centre) measure();
  const dx = Math.max(-1, Math.min(1, (x - centre.x) / (window.innerWidth * 0.6)));
  const dy = Math.max(-1, Math.min(1, (y - centre.y) / (window.innerHeight * 0.7)));
  el.style.setProperty('--look', `${(dx * RANGE.x).toFixed(1)}px`);
  el.style.setProperty('--look-y', `${(dy * RANGE.y).toFixed(1)}px`);
}

function lookAhead() {
  if (!el) return;
  el.style.removeProperty('--look');
  el.style.removeProperty('--look-y');
}

/** A glance at an element, then back to where the pointer is. */
function glance(selector) {
  if (!watching()) return;
  const target = [...document.querySelectorAll(selector)].find((n) => n.offsetParent !== null);
  if (!target) return;
  const r = target.getBoundingClientRect();
  lookAt(r.left + r.width / 2, r.top + r.height / 2);
  clearTimeout(returnTimer);
  returnTimer = setTimeout(() => { if (pointer) lookAt(pointer.x, pointer.y); else lookAhead(); }, 4200);
}

// ------------------------------------------------------------------- idle

function armIdle() {
  clearTimeout(idleTimer);
  if (!watching()) return;
  idleTimer = setTimeout(() => {
    const quiet = Date.now() - Math.max(lastInput, lastPulse);
    if (quiet < IDLE_MS) { armIdle(); return; }
    drowsy = true;
    el.classList.add('is-drowsy');
    lookAhead();
  }, IDLE_MS + 500);
}

function wake() {
  lastInput = Date.now();
  if (!drowsy) return;
  drowsy = false;
  el.classList.remove('is-drowsy');
  armIdle();
  scheduleBlink();
}

// ------------------------------------------------------------------ pulse

/** One low pulse through the backdrop. Bursts are joined into one. */
export function pulse() {
  if (!moving()) return;
  const now = Date.now();
  if (now - lastPulse < PULSE_EVERY_MS) return;
  lastPulse = now;
  if (drowsy) { drowsy = false; el.classList.remove('is-drowsy'); armIdle(); scheduleBlink(); }
  el.classList.add('is-pulse');
  clearTimeout(pulseTimer);
  pulseTimer = setTimeout(() => el.classList.remove('is-pulse'), 2800);
}

// ------------------------------------------------------------------ scene

/**
 * Where the user is: 'page' (lists and overviews), 'work' (a session or a
 * terminal: the eyes are not shown) or 'door' (login and first run: the eyes
 * open as the screen appears).
 */
export function setScene(next) {
  if (!el || next === scene && el.dataset.scene === next) return;
  const from = scene;
  scene = next;
  centre = null;
  lookAhead();
  if (next === 'door' && from !== 'door' && shown() && !still.matches) {
    // Shut without a transition, then open slowly once the screen is there.
    el.classList.add('is-shut');
    el.dataset.scene = next;
    setTimeout(() => {
      el.classList.add('is-opening');
      el.classList.remove('is-shut');
      setTimeout(() => el.classList.remove('is-opening'), 3200);
    }, 420);
  } else {
    el.classList.remove('is-shut', 'is-opening');
    el.dataset.scene = next;
  }
  restart();
}

// ------------------------------------------------------------------ wiring

function restart() {
  clearTimeout(blinkTimer);
  clearTimeout(idleTimer);
  if (!el) return;
  if (!watching()) {
    el.classList.remove('is-blink', 'is-drowsy', 'is-pulse');
    drowsy = false;
    if (!moving()) lookAhead();
    return;
  }
  scheduleBlink();
  armIdle();
}

function apply() {
  root.dataset.presence = level();
  centre = null;
  if (level() !== 'full') lookAhead();
  restart();
}

/** Starts the presence. Safe to call once at boot; does nothing without the layer. */
export function start() {
  if (started || !el) return;
  started = true;
  prefs.presence.subscribe(apply);
  apply();

  document.addEventListener('visibilitychange', restart);
  still.addEventListener('change', () => { lookAhead(); restart(); });
  window.addEventListener('resize', () => { centre = null; }, { passive: true });

  window.addEventListener('pointermove', (e) => {
    if (e.pointerType !== 'mouse') return;
    const now = e.timeStamp;
    if (now - lastGaze < GAZE_EVERY_MS) return;
    lastGaze = now;
    pointer = { x: e.clientX, y: e.clientY };
    wake();
    lookAt(pointer.x, pointer.y);
  }, { passive: true });
  // On touch there is no pointer to follow: look where the finger last was,
  // then toward whatever needs the user, or straight ahead again.
  window.addEventListener('pointerdown', (e) => {
    wake();
    if (e.pointerType === 'mouse') return;
    pointer = null;
    lookAt(e.clientX, e.clientY);
    clearTimeout(returnTimer);
    returnTimer = setTimeout(() => { if (data.questions.value.length) glance('[data-nav="home"]'); else lookAhead(); }, 5000);
  }, { passive: true });
  window.addEventListener('keydown', wake, { passive: true });

  // What it reacts to. Each map remembers what was already known, so only a
  // change pulses: a session that turns to working, a question or a
  // production deployment seen for the first time.
  const sessionState = new Map();
  const questionsSeen = new Set();
  const deploymentsSeen = new Set();
  data.sessions.subscribe((list) => { for (const s of list) if (!sessionState.has(s.id)) sessionState.set(s.id, s.state); });
  data.questions.subscribe((list) => { for (const q of list) questionsSeen.add(q.id); });
  data.deployments.subscribe((list) => { for (const d of list) deploymentsSeen.add(d.id); });

  sse.on('session.state', (s) => {
    const prev = sessionState.get(s.id);
    sessionState.set(s.id, s.state);
    if (s.state !== 'running' || prev === 'running') return;
    // First sight of a session that is already working is only news when
    // the session itself is new.
    if (prev === undefined && Date.now() - Date.parse(s.created_at) > 30_000) return;
    pulse();
  });
  sse.on('question', (q) => {
    if (q.answered || questionsSeen.has(q.id)) return;
    questionsSeen.add(q.id);
    pulse();
    glance('[data-nav="home"]');
  });
  sse.on('deployment', (d) => {
    if (deploymentsSeen.has(d.id)) return;
    deploymentsSeen.add(d.id);
    const running = d.state === 'pending' || d.state === 'backing_up' || d.state === 'building' || d.state === 'activating';
    if (running && data.targets.get(d.target_id)?.kind === 'production') pulse();
  });
}
