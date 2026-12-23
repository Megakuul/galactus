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
// The background (a rumble while an agent works, the hall) is ui/ambience.js.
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
//   room   how much of the sound goes into the room (0 = dry); `space` names
//          the room, see SPACES
//   voices [{w: timbre, s: steps above the base, at: start, a: attack,
//            d: decay, g: peak gain, to: steps above the base the pitch
//            glides to, over: glide time, oct: octaves to shift by}]
//   noise  {type, f, q, at, a, d, g}: filtered white noise
const v = (w, s, at, a, d, g, more) => ({ w, s, at, a, d, g, ...more });

/**
 * What a voice is made of: sine partials [ratio, gain, decay], the last two
 * relative to the voice. The upper partials die first, which is what makes a
 * struck thing sound like a thing and a bare oscillator like a beep.
 */
export const TIMBRES = {
  pure: [[1, 1, 1]],
  felt: [[1, 1, 1], [2, 0.14, 0.5], [3, 0.03, 0.3]],        // a damped key
  key: [[1, 1, 1], [2, 0.5, 0.7], [3, 0.3, 0.5], [4.2, 0.16, 0.3]], // a solid key; without the overtones it sounds hollow
  glass: [[1, 1, 1], [2.002, 0.16, 0.7], [3.01, 0.045, 0.4]], // a small bell
  stone: [[1, 1, 1], [1.498, 0.3, 0.7], [2.01, 0.22, 0.5], [2.74, 0.07, 0.3]], // something large, far away
};

/** The rooms: length and how fast they darken. Made once, in memory. */
export const SPACES = {
  room: { len: 1.3, rise: 0.004, dark: 0.5 },
  hall: { len: 5.5, rise: 0.06, dark: 0.85 },
};

export const RECIPES = {
  // What is clicked is dry and short: a contact, with just enough body to
  // have a pitch. A long bare tone in a room sounds like a hollow box.
  tap: { base: [10], lp: 4200, room: 0.03,
    voices: [v('key', 0, 0, 0.002, 0.04, 0.05)],
    noise: { type: 'bandpass', f: 2600, q: 0.5, at: 0, a: 0.001, d: 0.014, g: 0.05 } },
  // Two notes going up, and the same two coming down.
  'toggle-on': { base: [9], lp: 3600, room: 0.05,
    voices: [v('key', 0, 0, 0.002, 0.045, 0.045), v('key', 2, 0.055, 0.002, 0.07, 0.045)],
    noise: { type: 'bandpass', f: 2400, q: 0.5, at: 0, a: 0.001, d: 0.012, g: 0.03 } },
  'toggle-off': { base: [9], lp: 3000, room: 0.05,
    voices: [v('key', 2, 0, 0.002, 0.045, 0.042), v('key', 0, 0.055, 0.002, 0.07, 0.04)],
    noise: { type: 'bandpass', f: 2000, q: 0.5, at: 0, a: 0.001, d: 0.012, g: 0.03 } },
  // A breath with an open fifth in it; closing lets it go again.
  open: { base: [5], lp: 1300, room: 0.3,
    voices: [v('felt', 0, 0, 0.03, 0.28, 0.06), v('felt', 3, 0.035, 0.03, 0.3, 0.045)],
    noise: { type: 'bandpass', f: 650, q: 0.6, at: 0, a: 0.05, d: 0.16, g: 0.016 } },
  close: { base: [5], lp: 1000, room: 0.25,
    voices: [v('felt', 3, 0, 0.015, 0.16, 0.035), v('felt', 0, 0.035, 0.015, 0.24, 0.05)],
    noise: { type: 'bandpass', f: 480, q: 0.6, at: 0, a: 0.02, d: 0.13, g: 0.012 } },
  // Three keys leaving upwards, each lighter than the one before.
  send: { base: [5], lp: 2000, room: 0.35,
    voices: [v('felt', 0, 0, 0.004, 0.18, 0.085), v('felt', 3, 0.06, 0.004, 0.22, 0.065), v('glass', 5, 0.12, 0.005, 0.36, 0.045)] },
  // The same key twice, the second quieter: set aside for later.
  queue: { base: [7], lp: 1500, room: 0.2,
    voices: [v('felt', 0, 0, 0.004, 0.13, 0.075), v('felt', 0, 0.11, 0.004, 0.17, 0.045)] },
  // Two notes at once: settled.
  answer: { base: [6], lp: 1800, room: 0.35,
    voices: [v('felt', 0, 0, 0.008, 0.42, 0.07), v('felt', 3, 0.012, 0.008, 0.38, 0.05)] },
  // Root, fifth, octave, ringing into each other.
  success: { base: [5], lp: 2400, gap: 400, room: 0.35,
    voices: [v('felt', 0, 0, 0.005, 0.3, 0.06), v('felt', 3, 0.075, 0.005, 0.32, 0.055), v('glass', 5, 0.15, 0.006, 0.45, 0.05)] },
  // Two low notes stepping down; dull, not an alarm.
  error: { base: [5], lp: 750, gap: 400, room: 0.18,
    voices: [v('felt', 1, 0, 0.008, 0.16, 0.11), v('felt', 0, 0.1, 0.008, 0.26, 0.11)] },
  // A weight set down: the pitch drops an octave onto a low note.
  danger: { base: [0], lp: 600, room: 0.25,
    voices: [v('pure', 5, 0, 0.003, 0.3, 0.2, { to: 0, over: 0.05 }), v('stone', 5, 0, 0.004, 0.2, 0.05)],
    noise: { type: 'lowpass', f: 260, q: 0.6, at: 0, a: 0.002, d: 0.07, g: 0.06 } },
  // A tick whose pitch is the slider's position (see slideStep()).
  slide: { base: [5], lp: 3600, gap: 80, room: 0.02,
    voices: [v('key', 0, 0, 0.002, 0.035, 0.035)] },
  // Two small dry ticks.
  copy: { base: [10], lp: 4400, room: 0.03,
    voices: [v('key', 0, 0, 0.002, 0.03, 0.035), v('key', 3, 0.06, 0.002, 0.04, 0.03)],
    noise: { type: 'bandpass', f: 3000, q: 0.6, at: 0, a: 0.001, d: 0.012, g: 0.03 } },
  // The hall takes notice: root, its fifth, the octaves around it.
  signature: { base: [0], lp: 650, gap: 2500, room: 0.5, space: 'hall',
    voices: [
      v('pure', 0, 0, 0.25, 1.3, 0.072, { oct: -1 }),
      v('felt', 0, 0, 0.3, 1.2, 0.079),
      v('felt', 3, 0.1, 0.35, 1, 0.036),
      v('felt', 5, 0.2, 0.4, 0.8, 0.022)],
    noise: { type: 'lowpass', f: 320, q: 0.5, at: 0, a: 0.4, d: 0.9, g: 0.01 } },
  // One small bell, some way off.
  chime: { base: [10], lp: 2600, room: 0.5,
    voices: [v('glass', 0, 0, 0.006, 0.75, 0.05), v('pure', 3, 0.02, 0.01, 0.5, 0.014)] },

  // The hall itself (ui/ambience.js): rare, deep, mostly reverberation.
  // A great door closing somewhere else in the building.
  'hall-door': { base: [0], lp: 320, room: 1.4, space: 'hall',
    voices: [v('stone', 0, 0, 0.02, 0.9, 0.04), v('pure', 3, 0, 0.012, 0.6, 0.048, { to: 0, over: 0.12, oct: -1 })],
    noise: { type: 'lowpass', f: 180, q: 0.5, at: 0, a: 0.015, d: 0.35, g: 0.04 } },
  // Air moving through something very large.
  'hall-swell': { base: [0], lp: 380, room: 1.1, space: 'hall',
    voices: [v('pure', 0, 0, 1.8, 3, 0.026, { oct: -1 }), v('felt', 0, 0.3, 2, 2.8, 0.018), v('pure', 3, 0.8, 1.9, 2.4, 0.009)],
    noise: { type: 'lowpass', f: 240, q: 0.4, at: 0, a: 1.9, d: 2.6, g: 0.01 } },
  // One low note struck far away and left to ring.
  'hall-toll': { base: [0, 3], lp: 520, room: 1.3, space: 'hall',
    voices: [v('stone', 0, 0, 0.03, 2.4, 0.026), v('pure', 0, 0, 0.05, 2.8, 0.026, { oct: -1 })] },
};

/** The sounds that belong to the place, not to anything the user did. */
export const HALL = Object.keys(RECIPES).filter((n) => n.startsWith('hall-'));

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
    room: recipe.room || 0,
    space: recipe.space || 'room',
    // No two strikes of a real thing are the same: a few cents, half a dB.
    tune: 2 ** (((random() - 0.5) * 12) / 1200),
    level: 1 - random() * 0.08,
    dur: duration(recipe),
    voices: recipe.voices.map((x) => ({
      timbre: x.w,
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
export function createLimiter({ gap = DEFAULT_GAP, voices = 6 } = {}) {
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
const DRY = 0.9; // the direct sound, next to what the room gives back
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
  let output = null;     // what everything ends in: the limiter, or the device
  let noiseBuffer = null;
  let rooms = new Map(); // space -> convolver
  const impulses = new Map(); // space -> its impulse response, kept for the context
  const live = new Set(); // the last node of every sound that still sounds
  let holds = 0;         // background sounds that need the context awake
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
    ctx = null; master = null; output = null; noiseBuffer = null;
    rooms.clear(); impulses.clear(); live.clear();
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
        output = out;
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

  /**
   * The reverberation of a space: noise that builds up quickly, dies away
   * and loses its treble as it does. Null where the browser has none.
   */
  function roomFor(space) {
    if (typeof ctx.createConvolver !== 'function') return null;
    let conv = rooms.get(space);
    if (conv) return conv;
    let ir = impulses.get(space);
    if (!ir) {
      const { len, rise, dark } = SPACES[space];
      const rate = ctx.sampleRate || 44100;
      const n = Math.floor(len * rate);
      ir = ctx.createBuffer(2, n, rate);
      for (let ch = 0; ch < 2; ch++) {
        const d = ir.getChannelData(ch);
        let y = 0;
        for (let i = 0; i < n; i++) {
          const x = i / n;
          const k = 0.5 * (1 - dark) ** (2 * x); // one-pole low-pass, closing
          y += k * (Math.random() * 2 - 1 - y);
          d[i] = y * Math.min(1, i / (rise * rate)) * 10 ** (-3 * x) * (1 - x);
        }
      }
      impulses.set(space, ir);
    }
    conv = ctx.createConvolver();
    conv.buffer = ir;
    conv.connect(master);
    rooms.set(space, conv);
    return conv;
  }

  /** attack to `peak`, then an exponential decay to silence. */
  function envelope(param, t, a, d, peak) {
    param.value = 0;
    param.setValueAtTime(SILENT, t);
    param.linearRampToValueAtTime(peak, t + a);
    param.exponentialRampToValueAtTime(SILENT, t + a + d);
  }

  function render(p, level = 1) {
    const t0 = ctx.currentTime + 0.005;
    const vol = clamp01(Number(volume()));
    master.gain.setValueAtTime(vol * vol, ctx.currentTime);
    // voices -> low-pass -> sum -> master, and sum -> room -> master
    const sum = ctx.createGain();
    sum.gain.value = DRY * p.level * level;
    sum.connect(master);
    const conv = p.room > 0 ? roomFor(p.space) : null;
    let send = null;
    if (conv) {
      send = ctx.createGain();
      send.gain.value = p.room;
      sum.connect(send);
      send.connect(conv);
    }
    const bus = ctx.createBiquadFilter();
    bus.type = 'lowpass';
    bus.frequency.value = p.lp;
    bus.Q.value = 0.5;
    bus.connect(sum);
    let lastNode = null;
    let lastEnd = 0;
    const track = (node, end) => { if (end >= lastEnd) { lastEnd = end; lastNode = node; } };
    for (const x of p.voices) {
      const start = t0 + x.at;
      for (const [ratio, gain, decay] of TIMBRES[x.timbre]) {
        const end = start + x.a + x.d * decay;
        const osc = ctx.createOscillator();
        osc.type = 'sine';
        osc.frequency.setValueAtTime(x.freq * ratio * p.tune, start);
        if (x.toFreq) osc.frequency.exponentialRampToValueAtTime(x.toFreq * ratio * p.tune, start + x.over);
        const g = ctx.createGain();
        envelope(g.gain, start, x.a, x.d * decay, x.g * gain);
        osc.connect(g);
        g.connect(bus);
        osc.start(start);
        osc.stop(end + 0.03);
        track(osc, end);
      }
    }
    if (p.noise) {
      const x = p.noise;
      const start = t0 + x.at;
      const end = start + x.a + x.d;
      const src = ctx.createBufferSource();
      src.buffer = noise();
      src.loop = true; // the long sounds outlast the buffer
      const f = ctx.createBiquadFilter();
      f.type = x.type;
      f.frequency.value = x.f;
      f.Q.value = x.q;
      const g = ctx.createGain();
      envelope(g.gain, start, x.a, x.d, x.g);
      src.connect(f);
      f.connect(g);
      g.connect(sum);
      src.start(start);
      src.stop(end + 0.03);
      track(src, end);
    }
    // Let go of the sound's own nodes once its last voice has ended.
    const free = () => { live.delete(free); for (const n of [bus, sum, send]) { try { if (n) n.disconnect(); } catch { /* already gone */ } } };
    live.add(free);
    if (lastNode) lastNode.onended = free;
  }

  const suspend = () => {
    if (!ctx || ctx.state !== 'running' || typeof ctx.suspend !== 'function') return;
    try { const p = ctx.suspend(); if (p && typeof p.catch === 'function') p.catch(() => {}); } catch { /* keeps running */ }
  };

  // An idle context keeps the audio device open; give it back after a while.
  function idle() {
    if (idleTimer != null) cancel(idleTimer);
    idleTimer = later(() => { idleTimer = null; if (holds > 0) idle(); else suspend(); }, IDLE_MS);
  }

  /**
   * Plays a sound by name. Returns true when it was accepted. opts.value
   * (0..1) is the position for `slide`; opts.level scales the loudness;
   * opts.force skips the rate limit.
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
    const go = guard(() => { render(p, opts.level); idle(); });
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
  function sample(names = ['tap', 'toggle-on', 'toggle-off', 'open', 'send', 'success', 'chime', 'signature'], stepMs = 520) {
    unlock();
    const run = ++sampleRun;
    names.forEach((name, i) => later(() => { if (run === sampleRun) play(name, { force: true }); }, i * stepMs));
    return names.length;
  }

  /**
   * The page was hidden: stop at once. What still rings is cut off, or it
   * would go on when the context wakes for something else.
   */
  function hush() {
    sampleRun++;
    for (const free of [...live]) free();
    for (const conv of rooms.values()) { try { conv.disconnect(); } catch { /* already gone */ } }
    rooms = new Map();
    suspend();
  }

  /** Keeps the context awake while a background sound runs; returns the release. */
  function hold() {
    let held = true;
    holds++;
    return () => { if (held) { held = false; holds--; idle(); } };
  }

  return {
    unlock: guard(unlock, false),
    play: guard(play, false),
    chime: guard(chime, false),
    sample: guard(sample, 0),
    hush: guard(hush),
    hold,
    /** Where background sounds connect to; null without a context. */
    get output() { return output; },
    /** For tests and the settings page: the context, if there is one. */
    get context() { return ctx; },
  };
}

// ------------------------------------------------------------ the instance

const reducedMotion = () => typeof matchMedia === 'function' && matchMedia('(prefers-reduced-motion: reduce)').matches;

/** Whether sounds are on at all. */
export const isOn = () => prefs.sound.value !== false;

/** The volume of all sounds, 0..1. */
export const volume = () => { const x = Number(prefs.soundVolume.value); return Number.isFinite(x) ? clamp01(x) : 0.6; };

/**
 * Whether incoming events chime. Until the user chooses, they do, except
 * where the device asks for reduced motion.
 */
export function eventsOn() {
  const choice = prefs.soundEvents.value;
  return choice == null ? !reducedMotion() : choice !== false;
}

/** Whether there are background sounds (ui/ambience.js); same default. */
export function ambienceOn() {
  const choice = prefs.soundAmbience.value;
  return choice == null ? !reducedMotion() : choice !== false;
}

/** The app's engine; ui/ambience.js plays through it too. */
export const main = createSound({
  audioContext: () => (typeof window !== 'undefined' ? window.AudioContext || window.webkitAudioContext : undefined),
  enabled: isOn,
  events: eventsOn,
  volume,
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
