// Interface sounds: short, quiet tones for the user's own actions, and one
// soft chime for things that arrive. Everything is synthesised with the Web
// Audio API (no audio files, nothing fetched).
//
// Three layers, the first two pure so they can be tested without a browser:
//   1. the table: RECIPES (name -> recipe), plan() (recipe -> concrete
//      frequencies and times), createLimiter(), soundFor() (element -> name);
//   2. createSound(env): the engine around an injected AudioContext;
//   3. the instance the app uses (play, chime, install, …), bound to the
//      preferences in core/prefs.js.
//
// Rules the engine keeps: the AudioContext is only created inside a user
// gesture; nothing plays while the page is hidden or the sounds are off;
// and no call here ever throws: without audio it silently does nothing.
//
// Wiring: install() puts one delegated listener on the document that maps
// the control that was activated to a sound. `data-sound="name"` on the
// control (or an ancestor) overrides the mapping, `data-sound="none"`
// silences it. Outcomes (sent, answered, failed, …) are explicit play()
// calls in the few central places they pass through: core/api.js, the kit's
// toast()/sheet()/menu(), the palette and the composer.

import * as prefs from '../core/prefs.js';

// ------------------------------------------------------------------ pitch

/** A2. Every pitch is a step of the major pentatonic scale above it. */
export const ROOT = 110;
/** Semitones of the scale within one octave. */
export const SCALE = [0, 2, 4, 7, 9];

/** Frequency of scale step n: step 0 is ROOT, step 5 the octave above. */
export function stepFreq(n) {
  const step = Math.round(n);
  const octave = Math.floor(step / SCALE.length);
  const degree = ((step % SCALE.length) + SCALE.length) % SCALE.length;
  return ROOT * 2 ** (octave + SCALE[degree] / 12);
}

// ---------------------------------------------------------------- recipes

// Times are seconds, gains are peak linear amplitude before the master
// volume. A recipe:
//   base   scale steps one is picked from at random for each play
//   lp     cutoff (Hz) of the low-pass every voice of the sound goes through
//   gap    least time (ms) between two plays of this sound (default 50)
//   voices [{w: waveform, s: steps above the base, at: start, a: attack,
//            d: decay, g: peak gain, to: steps above the base the pitch
//            glides to, over: glide time, oct: octaves to shift by}]
//   noise  {type, f, q, at, a, d, g}: filtered white noise
const v = (w, s, at, a, d, g, more) => ({ w, s, at, a, d, g, ...more });

export const RECIPES = {
  // Muted pluck with a faint click.
  tap: { base: [5, 6, 7, 8], lp: 1400,
    voices: [v('triangle', 0, 0, 0.002, 0.07, 0.22)],
    noise: { type: 'bandpass', f: 1800, q: 0.8, at: 0, a: 0.001, d: 0.018, g: 0.05 } },
  // Two notes going up, and the same two coming down.
  'toggle-on': { base: [5, 6, 7], lp: 2000,
    voices: [v('sine', 0, 0, 0.003, 0.08, 0.2), v('sine', 2, 0.055, 0.003, 0.08, 0.2)] },
  'toggle-off': { base: [5, 6, 7], lp: 2000,
    voices: [v('sine', 2, 0, 0.003, 0.08, 0.2), v('sine', 0, 0.055, 0.003, 0.08, 0.18)] },
  // A short glide up with a breath of noise, and its mirror.
  open: { base: [3, 4, 5], lp: 1600,
    voices: [v('sine', 0, 0, 0.015, 0.15, 0.16, { to: 3, over: 0.12 })],
    noise: { type: 'bandpass', f: 900, q: 0.7, at: 0, a: 0.03, d: 0.11, g: 0.03 } },
  close: { base: [3, 4, 5], lp: 1600,
    voices: [v('sine', 3, 0, 0.01, 0.14, 0.14, { to: 0, over: 0.11 })],
    noise: { type: 'bandpass', f: 700, q: 0.7, at: 0, a: 0.02, d: 0.1, g: 0.025 } },
  // Three plucks leaving upwards.
  send: { base: [5, 6], lp: 1800,
    voices: [v('triangle', 0, 0, 0.002, 0.07, 0.18), v('triangle', 3, 0.045, 0.002, 0.07, 0.16), v('sine', 5, 0.09, 0.003, 0.09, 0.12)] },
  // The same pluck twice, the second quieter: set aside for later.
  queue: { base: [5, 6, 7], lp: 1400,
    voices: [v('triangle', 0, 0, 0.002, 0.06, 0.16), v('triangle', 0, 0.08, 0.002, 0.06, 0.11)] },
  // Two notes at once: settled.
  answer: { base: [6, 7], lp: 2000,
    voices: [v('sine', 0, 0, 0.005, 0.16, 0.14), v('sine', 3, 0, 0.005, 0.16, 0.12)] },
  // Three rising notes.
  success: { base: [5, 6], lp: 2400, gap: 400,
    voices: [v('sine', 0, 0, 0.003, 0.09, 0.16), v('sine', 2, 0.05, 0.003, 0.09, 0.16), v('sine', 4, 0.1, 0.003, 0.09, 0.15)] },
  // Two low notes stepping down; dull, not an alarm.
  error: { base: [3, 4], lp: 900, gap: 400,
    voices: [v('triangle', 1, 0, 0.006, 0.11, 0.2), v('triangle', 0, 0.07, 0.006, 0.11, 0.2)] },
  // A thud: the pitch drops an octave onto a low note.
  danger: { base: [0, 1], lp: 700,
    voices: [v('sine', 5, 0, 0.002, 0.18, 0.32, { to: 0, over: 0.06 }), v('triangle', 5, 0, 0.002, 0.12, 0.06)],
    noise: { type: 'lowpass', f: 300, q: 0.7, at: 0, a: 0.002, d: 0.06, g: 0.08 } },
  // A tick whose pitch is the slider's position (see slideStep()).
  slide: { base: [5], lp: 2400, gap: 80,
    voices: [v('sine', 0, 0, 0.002, 0.045, 0.1)] },
  // Two small high ticks.
  copy: { base: [10, 11], lp: 3000,
    voices: [v('triangle', 0, 0, 0.001, 0.03, 0.1), v('triangle', 0, 0.055, 0.001, 0.03, 0.1)],
    noise: { type: 'bandpass', f: 2500, q: 1, at: 0, a: 0.001, d: 0.012, g: 0.04 } },
  // A low hum that swells and goes: root, its fifth, the octaves around it.
  signature: { base: [0], lp: 700, gap: 1500,
    voices: [
      v('sine', 0, 0, 0.2, 0.65, 0.18, { oct: -1 }),
      v('sine', 0, 0, 0.25, 0.6, 0.22),
      v('sine', 3, 0.08, 0.3, 0.5, 0.1),
      v('triangle', 5, 0.15, 0.35, 0.38, 0.05)],
    noise: { type: 'lowpass', f: 400, q: 0.5, at: 0, a: 0.3, d: 0.5, g: 0.02 } },
  // One soft bell-like note with a trace of its octave.
  chime: { base: [10, 12, 13], lp: 3000,
    voices: [v('sine', 0, 0, 0.006, 0.19, 0.12), v('sine', 5, 0, 0.006, 0.12, 0.035)] },
};

export const SOUNDS = Object.keys(RECIPES);

const DEFAULT_GAP = 50;
/** Outcome tones that say more than the generic "success". */
const SPECIFIC = new Set(['send', 'queue', 'answer', 'signature']);
const OUTCOMES = new Set(['send', 'queue', 'answer', 'signature', 'success', 'error']);

/** Length of a recipe in seconds. */
export function duration(recipe) {
  let end = 0;
  for (const x of recipe.voices || []) end = Math.max(end, x.at + x.a + x.d);
  if (recipe.noise) end = Math.max(end, recipe.noise.at + recipe.noise.a + recipe.noise.d);
  return end;
}

const clamp01 = (x) => (Number.isFinite(x) ? Math.min(1, Math.max(0, x)) : 0);

/** The scale step a slider at `value` (0..1) sounds: two octaves, A3 to A5. */
export const slideStep = (value) => 5 + Math.round(clamp01(Number(value)) * 10);

/**
 * Picks the base step of a play: at random among the recipe's choices, but
 * not the one just used when there is another, so a repeat never sounds
 * identical.
 */
export function pickBase(recipe, random = Math.random, last) {
  const choices = recipe.base.length > 1 && last !== undefined ? recipe.base.filter((s) => s !== last) : recipe.base;
  const i = Math.min(choices.length - 1, Math.max(0, Math.floor(random() * choices.length)));
  return choices[i];
}

/**
 * Turns a recipe into what is actually played: every voice with its
 * frequency in Hz. Returns null for a name that is not in the table.
 * @param {string} name
 * @param {{value?: number, random?: () => number, last?: number}} [opts]
 */
export function plan(name, { value, random = Math.random, last } = {}) {
  const recipe = Object.prototype.hasOwnProperty.call(RECIPES, name) ? RECIPES[name] : null;
  if (!recipe) return null;
  const base = name === 'slide' && value !== undefined ? slideStep(value) : pickBase(recipe, random, last);
  const shift = (x) => 2 ** (x.oct || 0);
  return {
    name,
    base,
    lp: recipe.lp,
    dur: duration(recipe),
    voices: recipe.voices.map((x) => ({
      wave: x.w,
      freq: stepFreq(base + x.s) * shift(x),
      toFreq: x.to === undefined ? null : stepFreq(base + x.to) * shift(x),
      over: x.over || 0,
      at: x.at, a: x.a, d: x.d, g: x.g,
    })),
    noise: recipe.noise || null,
  };
}

// ----------------------------------------------------------- rate limiting

/**
 * Keeps bursts from stacking up: the same sound at most every `gap` ms, and
 * at most `voices` sounds at once. allow() records the play when it says yes.
 */
export function createLimiter({ gap = DEFAULT_GAP, voices = 4 } = {}) {
  const last = new Map();
  let ends = [];
  return {
    allow(name, now, durMs = 0, minGap = gap) {
      const prev = last.get(name);
      if (prev !== undefined && now - prev < minGap) return false;
      ends = ends.filter((t) => t > now);
      if (ends.length >= voices) return false;
      last.set(name, now);
      ends.push(now + durMs);
      return true;
    },
  };
}

// ------------------------------------------------------ element -> sound

// These read an element through getAttribute, tagName, classList/className,
// type, checked, disabled and parentElement only, so a plain object can
// stand in for one in a test.
const attr = (el, name) => (typeof el.getAttribute === 'function' ? el.getAttribute(name) : null);
const tagOf = (el) => String(el.tagName || '').toLowerCase();
const typeOf = (el) => String(el.type || '').toLowerCase();
function hasClass(el, name) {
  if (el.classList && typeof el.classList.contains === 'function') return el.classList.contains(name);
  return typeof el.className === 'string' && ` ${el.className} `.includes(` ${name} `);
}

const ROLES = new Set(['button', 'link', 'tab', 'radio', 'option', 'switch', 'checkbox', 'menuitem', 'menuitemradio', 'menuitemcheckbox']);
const CHECK_ROLES = new Set(['switch', 'checkbox', 'menuitemcheckbox']);

function isControl(el) {
  const t = tagOf(el);
  if (t === 'button' || t === 'summary' || t === 'input' || t === 'select' || t === 'textarea') return true;
  if (t === 'a') return attr(el, 'href') != null;
  const role = attr(el, 'role');
  return role != null && ROLES.has(role);
}

function isDisabled(el) {
  if (el.disabled === true || attr(el, 'aria-disabled') === 'true') return true;
  try { return typeof el.matches === 'function' && el.matches(':disabled'); } catch { return false; }
}

const toggleName = (on) => (on ? 'toggle-on' : 'toggle-off');

/** Where a toggle-like control keeps its state, or null when it is not one. */
function stateOf(el) {
  if (!el) return null;
  if (tagOf(el) === 'input' && typeOf(el) === 'checkbox') return { on: el.checked === true, late: false };
  const role = attr(el, 'role');
  if (role != null && CHECK_ROLES.has(role) && attr(el, 'aria-checked') != null) return { on: attr(el, 'aria-checked') === 'true', late: true };
  if (attr(el, 'aria-pressed') != null) return { on: attr(el, 'aria-pressed') === 'true', late: true };
  return null;
}

function defaultSound(ctl) {
  const t = tagOf(ctl);
  if (t === 'select' || t === 'textarea') return null;
  if (t === 'input') {
    const type = typeOf(ctl);
    if (type === 'checkbox') return toggleName(ctl.checked === true);
    if (type === 'radio' || type === 'button' || type === 'submit' || type === 'reset') return hasClass(ctl, 'btn-danger') ? 'danger' : 'tap';
    return null; // text, number, range (that one sounds on input), file, …
  }
  if (hasClass(ctl, 'btn-danger') || (hasClass(ctl, 'menu-item') && hasClass(ctl, 'danger'))) return 'danger';
  const st = stateOf(ctl);
  if (st) return toggleName(st.on);
  return 'tap';
}

/**
 * What activating `target` sounds like: {name, late, ctl} or null for
 * silence. `late` means the state the name was read from (aria-pressed,
 * aria-checked) is set by the control's own handler, so the caller should
 * ask again once that has run. type: 'click' or 'input'.
 */
export function resolveSound(target, type = 'click') {
  if (!target || typeof target !== 'object') return null;
  let ctl = null;
  let explicit = null;
  for (let el = target, depth = 0; el && depth < 64; el = el.parentElement || null, depth++) {
    if (isDisabled(el)) return null;
    if (explicit === null) {
      const ds = attr(el, 'data-sound');
      if (ds != null) explicit = String(ds).trim();
    }
    if (!ctl && isControl(el)) ctl = el;
    if (explicit !== null) break;
  }
  if (type === 'input') {
    if (tagOf(target) !== 'input' || typeOf(target) !== 'range') return null;
    if (explicit === null) return { name: 'slide', late: false, ctl: target };
  } else if (explicit === null) {
    if (!ctl) return null;
    const name = defaultSound(ctl);
    if (!name) return null;
    const st = name === 'toggle-on' || name === 'toggle-off' ? stateOf(ctl) : null;
    return { name, late: !!(st && st.late), ctl };
  }
  if (explicit === 'toggle') {
    const st = stateOf(ctl || target);
    return st ? { name: toggleName(st.on), late: st.late, ctl: ctl || target } : null;
  }
  if (!Object.prototype.hasOwnProperty.call(RECIPES, explicit)) return null; // "none", "", a typo
  return { name: explicit, late: false, ctl: ctl || target };
}

/**
 * The name of the sound for activating `target`, or null. Toggle states are
 * read as they are now: call it once the control has its new state.
 */
export function soundFor(target, type = 'click') {
  const r = resolveSound(target, type);
  return r ? r.name : null;
}

/** Where a range input stands between its min and max, 0..1. */
export function rangeFraction(el) {
  const num = (x, fallback) => (x === '' || x == null || !Number.isFinite(Number(x)) ? fallback : Number(x));
  const min = num(el.min, 0);
  const max = num(el.max, 100);
  return max > min ? clamp01((num(el.value, min) - min) / (max - min)) : 0;
}

// ------------------------------------------------------------------ engine

const SILENT = 0.0001;
const IDLE_MS = 30000;
const CHIME_GAP_MS = 4000;

/**
 * @param {object} [env] everything the engine takes from outside:
 *   audioContext() -> constructor or nothing, now() -> ms, random(),
 *   hidden(), enabled(), volume() -> 0..1, events() -> whether chimes are
 *   on, active() -> whether the page has had a user gesture, setTimeout,
 *   clearTimeout.
 */
export function createSound(env = {}) {
  const getCtor = env.audioContext || (() => undefined);
  const now = env.now || (() => Date.now());
  const random = env.random || Math.random;
  const hidden = env.hidden || (() => false);
  const enabled = env.enabled || (() => true);
  const volume = env.volume || (() => 0.6);
  const events = env.events || (() => true);
  const active = env.active || (() => true);
  const later = env.setTimeout || ((fn, ms) => { const t = setTimeout(fn, ms); if (t && typeof t.unref === 'function') t.unref(); return t; });
  const cancel = env.clearTimeout || ((t) => clearTimeout(t));
  const limiter = createLimiter(env.limits);
  const guard = (fn, fallback) => (...args) => { try { return fn(...args); } catch { return fallback; } };

  let ctx = null;
  let master = null;
  let noiseBuffer = null;
  let failures = 0;
  let dead = false;
  let idleTimer = null;
  let lastChime = -Infinity;
  let lastOutcome = -Infinity;
  let lastSpecific = -Infinity;
  let sampleRun = 0;
  const lastBase = new Map();

  const drop = () => {
    const old = ctx;
    ctx = null; master = null; noiseBuffer = null;
    if (old && typeof old.close === 'function' && old.state !== 'closed') {
      try { const p = old.close(); if (p && typeof p.catch === 'function') p.catch(() => {}); } catch { /* gone anyway */ }
    }
  };

  const resume = () => {
    try {
      const p = ctx.resume();
      if (p && typeof p.then === 'function') { p.catch(() => {}); return p; }
    } catch { /* stays suspended */ }
    return null;
  };

  /**
   * Makes the context ready; call from a user gesture. Creates it on the
   * first one (never while the sounds are off) and wakes it when the browser
   * or the idle timer suspended it.
   */
  function unlock() {
    if (dead || !enabled() || !active()) return false;
    if (ctx && ctx.state === 'closed') drop();
    if (!ctx) {
      const Ctor = getCtor();
      if (typeof Ctor !== 'function') { dead = true; return false; }
      try {
        ctx = new Ctor({ latencyHint: 'interactive' });
        master = ctx.createGain();
        master.gain.value = 0;
        let out = ctx.destination;
        // A gentle limiter, so sounds that overlap cannot clip.
        if (typeof ctx.createDynamicsCompressor === 'function') {
          const comp = ctx.createDynamicsCompressor();
          comp.threshold.value = -10; comp.knee.value = 6; comp.ratio.value = 8; comp.attack.value = 0.003; comp.release.value = 0.1;
          comp.connect(out);
          out = comp;
        }
        master.connect(out);
      } catch {
        drop();
        // A browser that refuses three times is left alone.
        if (++failures >= 3) dead = true;
        return false;
      }
    }
    if (ctx.state !== 'running') resume();
    return true;
  }

  function noise() {
    if (!noiseBuffer) {
      const n = Math.floor(ctx.sampleRate || 44100);
      noiseBuffer = ctx.createBuffer(1, n, ctx.sampleRate || 44100);
      const d = noiseBuffer.getChannelData(0);
      for (let i = 0; i < n; i++) d[i] = Math.random() * 2 - 1;
    }
    return noiseBuffer;
  }

  /** attack to `peak`, then an exponential decay to silence. */
  function envelope(param, t, a, d, peak) {
    param.value = 0;
    param.setValueAtTime(SILENT, t);
    param.linearRampToValueAtTime(peak, t + a);
    param.exponentialRampToValueAtTime(SILENT, t + a + d);
  }

  function render(p) {
    const t0 = ctx.currentTime + 0.005;
    const vol = clamp01(Number(volume()));
    master.gain.setValueAtTime(vol * vol, ctx.currentTime);
    const bus = ctx.createBiquadFilter();
    bus.type = 'lowpass';
    bus.frequency.value = p.lp;
    bus.Q.value = 0.5;
    bus.connect(master);
    let lastNode = null;
    let lastEnd = 0;
    const track = (node, end) => { if (end >= lastEnd) { lastEnd = end; lastNode = node; } };
    for (const x of p.voices) {
      const start = t0 + x.at;
      const end = start + x.a + x.d;
      const osc = ctx.createOscillator();
      osc.type = x.wave;
      osc.frequency.setValueAtTime(x.freq, start);
      if (x.toFreq) osc.frequency.exponentialRampToValueAtTime(x.toFreq, start + x.over);
      const g = ctx.createGain();
      envelope(g.gain, start, x.a, x.d, x.g);
      osc.connect(g);
      g.connect(bus);
      osc.start(start);
      osc.stop(end + 0.03);
      track(osc, end);
    }
    if (p.noise) {
      const x = p.noise;
      const start = t0 + x.at;
      const end = start + x.a + x.d;
      const src = ctx.createBufferSource();
      src.buffer = noise();
      const f = ctx.createBiquadFilter();
      f.type = x.type;
      f.frequency.value = x.f;
      f.Q.value = x.q;
      const g = ctx.createGain();
      envelope(g.gain, start, x.a, x.d, x.g);
      src.connect(f);
      f.connect(g);
      g.connect(master);
      src.start(start);
      src.stop(end + 0.03);
      track(src, end);
    }
    // Let go of the sound's own nodes once its last voice has ended.
    if (lastNode) lastNode.onended = () => { try { bus.disconnect(); } catch { /* already gone */ } };
  }

  const suspend = () => {
    if (!ctx || ctx.state !== 'running' || typeof ctx.suspend !== 'function') return;
    try { const p = ctx.suspend(); if (p && typeof p.catch === 'function') p.catch(() => {}); } catch { /* keeps running */ }
  };

  // An idle context keeps the audio device open; give it back after a while.
  function idle() {
    if (idleTimer != null) cancel(idleTimer);
    idleTimer = later(() => { idleTimer = null; suspend(); }, IDLE_MS);
  }

  /**
   * Plays a sound by name. Returns true when it was accepted. opts.value
   * (0..1) is the position for `slide`; opts.force skips the rate limit.
   */
  function play(name, opts = {}) {
    if (!Object.prototype.hasOwnProperty.call(RECIPES, name)) return false;
    if (dead || !ctx || !enabled() || hidden()) return false;
    if (ctx.state === 'closed') { drop(); return false; }
    const recipe = RECIPES[name];
    const t = now();
    if (!opts.force) {
      // "Sent" has already said that it worked.
      if (name === 'success' && t - lastSpecific < 700) return false;
      if (!limiter.allow(name, t, duration(recipe) * 1000, recipe.gap || DEFAULT_GAP)) return false;
    }
    const p = plan(name, { value: opts.value, random, last: lastBase.get(name) });
    lastBase.set(name, p.base);
    if (OUTCOMES.has(name)) lastOutcome = t;
    if (SPECIFIC.has(name)) lastSpecific = t;
    const go = guard(() => { render(p); idle(); });
    if (ctx.state === 'running') { go(); return true; }
    // Suspended: scheduling now would pile the sounds up for later. Play only
    // if the context wakes at once.
    const woke = resume();
    if (woke) woke.then(() => { if (ctx && ctx.state === 'running' && now() - t < 250 && enabled() && !hidden()) go(); }, () => {});
    return true;
  }

  /**
   * The one sound for something arriving: at most one per four seconds, not
   * as an echo of what the user just did, and only when chimes are on.
   */
  function chime() {
    if (!events()) return false;
    const t = now();
    if (t - lastChime < CHIME_GAP_MS || t - lastOutcome < 1500) return false;
    if (!play('chime')) return false;
    lastChime = t;
    return true;
  }

  /** A few of the sounds in a row, for the settings page. */
  function sample(names = ['tap', 'toggle-on', 'toggle-off', 'open', 'send', 'success', 'chime', 'signature'], stepMs = 340) {
    unlock();
    const run = ++sampleRun;
    names.forEach((name, i) => later(() => { if (run === sampleRun) play(name, { force: true }); }, i * stepMs));
    return names.length;
  }

  /** The page was hidden: stop at once, tails included. */
  function hush() { sampleRun++; suspend(); }

  return {
    unlock: guard(unlock, false),
    play: guard(play, false),
    chime: guard(chime, false),
    sample: guard(sample, 0),
    hush: guard(hush),
    /** For tests and the settings page: the context, if there is one. */
    get context() { return ctx; },
  };
}

// ------------------------------------------------------------ the instance

const reducedMotion = () => typeof matchMedia === 'function' && matchMedia('(prefers-reduced-motion: reduce)').matches;

/** Whether sounds are on at all. */
export const isOn = () => prefs.sound.value !== false;

/**
 * Whether incoming events chime. Until the user chooses, they do, except
 * where the device asks for reduced motion.
 */
export function eventsOn() {
  const choice = prefs.soundEvents.value;
  return choice == null ? !reducedMotion() : choice !== false;
}

const main = createSound({
  audioContext: () => (typeof window !== 'undefined' ? window.AudioContext || window.webkitAudioContext : undefined),
  enabled: isOn,
  events: eventsOn,
  volume: () => { const x = Number(prefs.soundVolume.value); return Number.isFinite(x) ? x : 0.6; },
  hidden: () => typeof document !== 'undefined' && document.visibilityState === 'hidden',
  // Creating a context before any gesture only earns a console warning.
  active: () => { const ua = typeof navigator !== 'undefined' ? navigator.userActivation : null; return !ua || ua.hasBeenActive !== false; },
});

export const { play, chime, unlock, sample } = main;

let installed = false;

/**
 * Wires the document once: a gesture readies the audio, a click (which is
 * also what Enter and Space on a control produce) plays the control's
 * sound, a range input plays `slide`. The listeners are passive and do one
 * short walk up from the target; nothing runs on scroll or per frame.
 */
export function install(doc = typeof document !== 'undefined' ? document : null) {
  if (installed || !doc || typeof doc.addEventListener !== 'function') return;
  installed = true;
  const capture = { capture: true, passive: true };
  const ready = () => { if (isOn()) main.unlock(); };
  doc.addEventListener('pointerdown', ready, capture);
  doc.addEventListener('keydown', ready, capture);
  doc.addEventListener('click', (e) => {
    if (!isOn()) return;
    try {
      main.unlock();
      const r = resolveSound(e.target, 'click');
      if (!r) return;
      // A toggle button gets its new state from its own handler.
      if (r.late) setTimeout(() => { const name = soundFor(e.target, 'click'); if (name) main.play(name); }, 0);
      else main.play(r.name);
    } catch { /* a sound is never worth an error */ }
  }, capture);
  // Bubbling, so the slider's own handler has run (the volume slider is
  // heard at its new volume).
  doc.addEventListener('input', (e) => {
    const el = e.target;
    if (!el || el.type !== 'range' || !isOn()) return;
    try {
      const r = resolveSound(el, 'input');
      if (r) main.play(r.name, r.name === 'slide' ? { value: rangeFraction(el) } : undefined);
    } catch { /* as above */ }
  }, { passive: true });
  doc.addEventListener('visibilitychange', () => { if (doc.visibilityState === 'hidden') main.hush(); }, { passive: true });
}
