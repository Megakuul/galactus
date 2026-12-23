// Background sounds, at the edge of hearing:
//
//   - the rumble: a low hum, as of machinery under the floor, while the chat
//     the user has open is working. It comes up slowly, settles lower after a
//     while and fades when the work is done;
//   - the hall: every few minutes one deep, distant sound with a long
//     reverberation (the hall-* recipes in ui/sound.js).
//
// Both play through the engine of ui/sound.js: one AudioContext, one volume,
// one mute. They stop while the page is hidden, and once nobody has touched
// the page for ten minutes, so a forgotten tab is silent. Views only say
// working(key, on); everything else happens here.

import * as prefs from '../core/prefs.js';
import { main, HALL, isOn, volume, ambienceOn } from './sound.js';

/** The rumble's loudness before the volumes; the hall's are in its recipes. */
export const RUMBLE = 0.03;
const SETTLED = 0.55;             // of RUMBLE, once it has been noticed
const SETTLE_MS = 14_000;
const RISE = 1.6;                 // s, time constants of the fades
const FALL = 0.9;
const AWAY_MS = 10 * 60_000;
const HALL_FIRST = [50_000, 110_000];
const HALL_EVERY = [150_000, 380_000];

// The hum under the noise: [Hz, gain]. The pairs beat slowly against each
// other. Small speakers have nothing below 150 Hz; the upper two are what
// remains there.
const HUM = [[55, 0.5], [55.23, 0.4], [110, 0.16], [110.17, 0.12], [164.8, 0.05], [220.1, 0.02]];

/** Brown noise that loops without a seam. At 8 kHz: it is low-passed anyway. */
export function brownNoise(ctx, seconds = 9, rate = 8000) {
  const n = seconds * rate;
  const fade = rate; // one second of overlap
  const buf = ctx.createBuffer(2, n, rate);
  for (let ch = 0; ch < 2; ch++) {
    const raw = new Float32Array(n + fade);
    let y = 0;
    for (let i = 0; i < raw.length; i++) { y = y * 0.985 + (Math.random() * 2 - 1) * 0.12; raw[i] = y; }
    const d = buf.getChannelData(ch);
    for (let i = 0; i < n; i++) {
      const x = i / fade;
      d[i] = i < fade ? raw[i] * Math.sqrt(x) + raw[n + i] * Math.sqrt(1 - x) : raw[i];
    }
  }
  return buf;
}

/**
 * @param {object} env engine (createSound()), on() -> whether background
 *   sounds are wanted, level() -> their loudness 0..1 with every volume in
 *   it, hallLevel() -> the same without the master volume, which the engine
 *   applies itself, hidden(), now(), random(), setTimeout, clearTimeout.
 */
export function createAmbience(env) {
  const { engine, on, level, hallLevel, hidden } = env;
  const now = env.now || (() => Date.now());
  const random = env.random || Math.random;
  const later = env.setTimeout || ((fn, ms) => setTimeout(fn, ms));
  const cancel = env.clearTimeout || ((t) => clearTimeout(t));
  const guard = (fn) => (...args) => { try { return fn(...args); } catch { return undefined; } };

  const busy = new Set();
  let rumble = null; // {ctx, gain, sources, release, settled, to}
  let noise = null;  // {ctx, buffer}
  let settleTimer = null;
  let hallTimer = null;
  let hallStarted = false;
  let lastHall = '';
  let lastInput = now();

  const attended = () => now() - lastInput < AWAY_MS;
  const allowed = () => on() && !hidden() && attended();

  const target = () => RUMBLE * level() * (rumble.settled ? SETTLED : 1);
  // Always from the value it has now, so a fade can turn round half-way.
  const glide = (to, tau) => { rumble.to = to; rumble.gain.gain.setTargetAtTime(to, rumble.ctx.currentTime, tau); };

  function start() {
    // Without a gesture yet there is no context; the next one asks again.
    if (!engine.unlock()) return;
    const ctx = engine.context;
    if (!noise || noise.ctx !== ctx) noise = { ctx, buffer: brownNoise(ctx) };
    const gain = ctx.createGain();
    gain.gain.value = 0;
    const sources = [];
    const src = ctx.createBufferSource();
    src.buffer = noise.buffer;
    src.loop = true;
    const lp = ctx.createBiquadFilter();
    lp.type = 'lowpass';
    lp.frequency.value = 150;
    lp.Q.value = 0.3;
    const air = ctx.createGain();
    air.gain.value = 0.7;
    src.connect(lp);
    lp.connect(air);
    air.connect(gain);
    sources.push(src);
    // It breathes: one slow wave on the noise.
    const wave = ctx.createOscillator();
    wave.frequency.value = 0.07;
    const depth = ctx.createGain();
    depth.gain.value = 0.25;
    wave.connect(depth);
    depth.connect(air.gain);
    sources.push(wave);
    for (const [f, g] of HUM) {
      const osc = ctx.createOscillator();
      osc.frequency.value = f;
      const og = ctx.createGain();
      og.gain.value = g;
      osc.connect(og);
      og.connect(gain);
      sources.push(osc);
    }
    gain.connect(engine.output);
    for (const x of sources) x.start();
    rumble = { ctx, gain, sources, release: engine.hold(), settled: false };
    glide(target(), RISE);
    settleTimer = later(guard(() => { settleTimer = null; if (rumble) { rumble.settled = true; glide(target(), 5); } }), SETTLE_MS);
  }

  function stop(atOnce) {
    const r = rumble;
    if (settleTimer != null) { cancel(settleTimer); settleTimer = null; }
    try {
      if (atOnce) r.gain.disconnect();
      else glide(0, FALL);
      const end = r.ctx.currentTime + (atOnce ? 0 : FALL * 8);
      r.sources[0].onended = () => { try { r.gain.disconnect(); } catch { /* already gone */ } };
      for (const x of r.sources) x.stop(end);
    } finally {
      rumble = null;
      r.release();
    }
  }

  /** Brings what sounds in line with what should. */
  function update() {
    // The engine replaced a context the browser had closed.
    if (rumble && rumble.ctx !== engine.context) stop(true);
    const want = busy.size > 0 && allowed();
    if (want && !rumble) start();
    else if (!want && rumble) stop(hidden());
    else if (rumble && rumble.to !== target()) glide(target(), 0.1); // a volume was changed
    if (!allowed()) {
      if (hallTimer != null) { cancel(hallTimer); hallTimer = null; }
    } else if (hallTimer == null) scheduleHall();
  }

  function scheduleHall() {
    const [a, b] = hallStarted ? HALL_EVERY : HALL_FIRST;
    hallTimer = later(guard(() => {
      hallTimer = null;
      hallStarted = true;
      if (allowed()) hall();
      update();
    }), a + random() * (b - a));
  }

  /** One sound of the hall, not the one heard last. */
  function hall() {
    const names = HALL.filter((n) => n !== lastHall);
    const name = names[Math.min(names.length - 1, Math.floor(random() * names.length))];
    if (!engine.unlock() || !engine.play(name, { force: true, level: hallLevel() })) return false;
    lastHall = name;
    return true;
  }

  /** Something the user can see is working (or no longer is). */
  function working(key, isWorking) {
    if (isWorking === busy.has(key)) return;
    if (isWorking) busy.add(key); else busy.delete(key);
    update();
  }

  /** The user did something. `gesture`: it may have made audio possible. */
  function touched(gesture) {
    const was = attended();
    lastInput = now();
    if (!was || (gesture && busy.size && !rumble)) update();
  }

  // Being away is noticed by a slow check, not by a timer per input.
  const check = () => { if (rumble && !attended()) update(); };

  let previewTimers = [];
  /** A few seconds of both, for the settings page. */
  function preview() {
    for (const t of previewTimers) cancel(t);
    working('preview', true);
    previewTimers = [later(guard(hall), 3500), later(guard(() => working('preview', false)), 9000)];
  }

  return {
    working: guard(working), update: guard(update), touched: guard(touched), check: guard(check), hall: guard(hall), preview: guard(preview),
    /** For tests: whether the rumble is on. */
    get rumbling() { return !!rumble; },
  };
}

// ------------------------------------------------------------ the instance

const share = () => { const x = Number(prefs.soundAmbienceVolume.value); return Number.isFinite(x) ? Math.min(1, Math.max(0, x)) : 0.5; };
// Half-way on the slider is the level the sounds were made for.
const loudness = () => (share() * 2) ** 2;

const place = createAmbience({
  engine: main,
  on: () => isOn() && ambienceOn() && share() > 0 && volume() > 0,
  level: () => volume() ** 2 * loudness(),
  hallLevel: loudness,
  hidden: () => typeof document !== 'undefined' && document.visibilityState === 'hidden',
});

export const { working, preview } = place;

let installed = false;

/** Wires the page once. Call after sound.install(), whose listeners ready the audio. */
export function install(doc = typeof document !== 'undefined' ? document : null) {
  if (installed || !doc || typeof doc.addEventListener !== 'function') return;
  installed = true;
  const passive = { capture: true, passive: true };
  for (const type of ['pointerdown', 'keydown', 'click']) doc.addEventListener(type, () => place.touched(true), passive);
  for (const type of ['pointermove', 'wheel']) doc.addEventListener(type, () => place.touched(false), passive);
  doc.addEventListener('visibilitychange', () => {
    // Coming back is being there.
    if (doc.visibilityState !== 'hidden') place.touched(false);
    place.update();
  }, { passive: true });
  for (const p of [prefs.sound, prefs.soundVolume, prefs.soundAmbience, prefs.soundAmbienceVolume]) p.subscribe(() => place.update());
  setInterval(place.check, 30_000);
  place.update();
}
