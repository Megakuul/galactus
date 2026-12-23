import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  ROOT, SCALE, RECIPES, SOUNDS, HALL, TIMBRES, SPACES, stepFreq, duration, plan, pickBase, slideStep, createLimiter,
  soundFor, resolveSound, rangeFraction, createSound, play, chime, unlock, sample, install,
} from '../ui/static/js/ui/sound.js';
import { createAmbience, brownNoise, RUMBLE } from '../ui/static/js/ui/ambience.js';

const tick = () => new Promise((r) => setTimeout(r, 0));

// ------------------------------------------------------------ fake elements

/** A stand-in for an element: just what the mapping reads. */
function el(tag, props = {}, parent = null) {
  const { attrs = {}, cls = '', ...rest } = props;
  return {
    tagName: tag.toUpperCase(),
    className: cls,
    parentElement: parent,
    getAttribute: (name) => (name in attrs ? attrs[name] : null),
    ...rest,
  };
}

// ------------------------------------------------------- fake AudioContext

function fakeAudio({ state = 'running', resume } = {}) {
  const made = [];
  class Param {
    constructor() { this.value = 0; this.events = []; }
    setValueAtTime(v, t) { this.events.push(['set', v, t]); }
    linearRampToValueAtTime(v, t) { this.events.push(['lin', v, t]); }
    exponentialRampToValueAtTime(v, t) { if (!(v > 0)) throw new RangeError('exponential ramp to 0'); this.events.push(['exp', v, t]); }
    setTargetAtTime(v, t, tau) { this.events.push(['to', v, t, tau]); }
  }
  class Node {
    constructor(kind) { this.kind = kind; this.to = []; }
    connect(n) { this.to.push(n); return n; }
    disconnect() { this.to = []; }
  }
  const source = (ctx, kind) => {
    const n = new Node(kind);
    n.start = (t) => { n.startAt = t; ctx.started.push(n); };
    n.stop = (t) => { n.stopAt = t; };
    return n;
  };
  class FakeAudioContext {
    constructor() {
      this.state = state;
      this.currentTime = 1;
      this.sampleRate = 8000;
      this.destination = new Node('destination');
      this.started = [];
      this.resumes = 0;
      this.suspends = 0;
      made.push(this);
    }
    createGain() { const n = new Node('gain'); n.gain = new Param(); return n; }
    createOscillator() { const n = source(this, 'osc'); n.type = 'sine'; n.frequency = new Param(); return n; }
    createBiquadFilter() { const n = new Node('filter'); n.frequency = new Param(); n.Q = new Param(); return n; }
    createBufferSource() { return source(this, 'noise'); }
    createBuffer(_ch, len) { const d = new Float32Array(len); return { getChannelData: () => d }; }
    createConvolver() { const n = new Node('room'); this.rooms = (this.rooms || 0) + 1; return n; }
    createDynamicsCompressor() { const n = new Node('comp'); for (const k of ['threshold', 'knee', 'ratio', 'attack', 'release']) n[k] = new Param(); return n; }
    resume() { this.resumes++; return resume ? resume(this) : Promise.resolve().then(() => { this.state = 'running'; }); }
    suspend() { this.suspends++; this.state = 'suspended'; return Promise.resolve(); }
    close() { this.state = 'closed'; return Promise.resolve(); }
  }
  return { FakeAudioContext, made };
}

/** An engine on a fake context and a clock the test moves. */
function rig(over = {}) {
  const audio = over.audio || fakeAudio(over.ctx);
  const st = { now: 1000, hidden: false, enabled: true, events: true, volume: 0.5, timers: [] };
  const s = createSound({
    audioContext: () => audio.FakeAudioContext,
    now: () => st.now,
    random: over.random || (() => 0),
    hidden: () => st.hidden,
    enabled: () => st.enabled,
    events: () => st.events,
    volume: () => st.volume,
    setTimeout: (fn, ms) => { st.timers.push({ fn, ms }); return st.timers.length; },
    clearTimeout: () => {},
    ...over.env,
  });
  return { s, st, audio, ctx: () => audio.made[audio.made.length - 1] };
}

// ------------------------------------------------------------------ table

const WANTED = ['tap', 'toggle-on', 'toggle-off', 'open', 'close', 'send', 'queue', 'answer', 'success', 'error', 'danger', 'slide', 'copy', 'signature', 'chime', 'hall-door', 'hall-swell', 'hall-toll'];

test('the table has every sound, short and quiet', () => {
  assert.deepEqual([...SOUNDS].sort(), [...WANTED].sort());
  for (const name of SOUNDS) {
    const r = RECIPES[name];
    const d = duration(r);
    const most = HALL.includes(name) ? 5.5 : name === 'signature' ? 1.8 : name === 'chime' ? 0.8 : 0.7;
    assert.ok(d > 0 && d <= most, `${name} lasts ${d}`);
    assert.ok(r.base.length >= 1 && r.voices.length >= 1 && r.voices.length <= 4, name);
    assert.ok(SPACES[r.space || 'room'], `${name}: a known room`);
    for (const x of r.voices) {
      assert.ok(TIMBRES[x.w], `${name}: a known timbre`);
      assert.ok(x.g > 0 && x.g <= 0.2 && x.a >= 0.002 && x.d > 0, `${name}: voice envelope`);
    }
    if (r.noise) assert.ok(r.noise.g <= 0.06, `${name}: noise stays under the tone`);
  }
});

test('toggle-on and toggle-off are the same two notes in opposite order', () => {
  const on = plan('toggle-on', { random: () => 0 });
  const off = plan('toggle-off', { random: () => 0 });
  assert.deepEqual(on.voices.map((x) => x.freq), [...off.voices.map((x) => x.freq)].reverse());
  assert.ok(on.voices[1].freq > on.voices[0].freq);
  assert.ok(off.voices[1].freq < off.voices[0].freq);
});

// ------------------------------------------------------------------ pitch

/** Semitones above ROOT, folded into one octave. */
const semis = (f) => ((Math.round(12 * Math.log2(f / ROOT) * 1000) / 1000) % 12 + 12) % 12;

test('stepFreq walks the pentatonic scale', () => {
  assert.equal(stepFreq(0), ROOT);
  assert.equal(stepFreq(5), ROOT * 2);
  assert.equal(stepFreq(-5), ROOT / 2);
  assert.ok(Math.abs(stepFreq(3) - ROOT * 2 ** (7 / 12)) < 1e-9);
  for (let n = -10; n <= 20; n++) assert.ok(SCALE.includes(semis(stepFreq(n))), `step ${n}`);
});

test('every pitch of every sound stays in the scale, whatever the dice say', () => {
  for (const name of SOUNDS) {
    const deep = HALL.includes(name) || name === 'signature';
    for (let i = 0; i <= 40; i++) {
      const p = plan(name, { random: () => i / 40, value: i / 40 });
      for (const x of p.voices) {
        assert.ok(SCALE.includes(semis(x.freq)), `${name}: ${x.freq} Hz`);
        if (x.toFreq) assert.ok(SCALE.includes(semis(x.toFreq)), `${name} glides to ${x.toFreq} Hz`);
        assert.ok(x.freq >= (deep ? 50 : 100) && x.freq <= 1800, `${name}: ${x.freq} Hz is in the soft range`);
      }
    }
  }
  assert.equal(plan('no-such-sound'), null);
  assert.equal(plan('constructor'), null);
});

test('a repeat does not pick the pitch it just had', () => {
  const r = { base: [5, 6, 7, 8] };
  let last;
  for (let i = 0; i < 50; i++) {
    const next = pickBase(r, Math.random, last);
    assert.ok(r.base.includes(next));
    assert.notEqual(next, last);
    last = next;
  }
  assert.equal(pickBase(RECIPES.signature, Math.random, 0), 0, 'a single choice is kept');
  assert.equal(pickBase(r, () => 1, undefined), r.base[r.base.length - 1], 'random() === 1 stays in range');
});

test('slide follows the value', () => {
  assert.equal(slideStep(0), 5);
  assert.equal(slideStep(1), 15);
  assert.equal(slideStep(-3), 5);
  assert.equal(slideStep(7), 15);
  assert.equal(slideStep(NaN), 5);
  const f = [0, 0.25, 0.5, 0.75, 1].map((v) => plan('slide', { value: v }).voices[0].freq);
  for (let i = 1; i < f.length; i++) assert.ok(f[i] > f[i - 1]);
  assert.equal(f[0], 220);
  assert.equal(f[4], 880);
});

test('rangeFraction reads min, max and value', () => {
  assert.equal(rangeFraction({ min: '0', max: '100', value: '25' }), 0.25);
  assert.equal(rangeFraction({ min: '0.5', max: '8.5', value: '4.5' }), 0.5);
  assert.equal(rangeFraction({ min: '', max: '', value: '50' }), 0.5);
  assert.equal(rangeFraction({ min: '5', max: '5', value: '5' }), 0);
  assert.equal(rangeFraction({ min: '0', max: '10', value: '99' }), 1);
});

// ------------------------------------------------------------ rate limiting

test('the limiter spaces one sound and caps how many overlap', () => {
  const l = createLimiter({ gap: 50, voices: 3 });
  assert.equal(l.allow('tap', 0, 80), true);
  assert.equal(l.allow('tap', 20, 80), false, 'same sound within the gap');
  assert.equal(l.allow('open', 20, 170), true, 'another sound is fine');
  assert.equal(l.allow('tap', 50, 80), true);
  assert.equal(l.allow('close', 55, 150), false, 'three are sounding');
  assert.equal(l.allow('close', 81, 150), true, 'the first tap has ended');
  assert.equal(l.allow('slide', 1000, 50, 80), true);
  assert.equal(l.allow('slide', 1060, 50, 80), false, 'own, longer gap');
  assert.equal(l.allow('slide', 1080, 50, 80), true);
});

test('a refused sound does not push the next one back', () => {
  const l = createLimiter({ gap: 50, voices: 4 });
  assert.equal(l.allow('tap', 0), true);
  assert.equal(l.allow('tap', 40), false);
  assert.equal(l.allow('tap', 50), true);
});

test('slide is held to about twelve a second', () => {
  const { s, st, ctx } = rig();
  s.unlock();
  let played = 0;
  for (let t = 0; t < 1000; t += 5) { st.now = 5000 + t; if (s.play('slide', { value: t / 1000 })) played++; }
  assert.ok(played >= 11 && played <= 13, `${played} in one second`);
  assert.equal(ctx().started.length, played * TIMBRES.key.length);
});

test('a burst of the same sound plays once, and at most six at a time', () => {
  const { s, st, ctx } = rig();
  s.unlock();
  assert.equal(s.play('tap'), true);
  assert.equal(s.play('tap'), false);
  st.now += 49;
  assert.equal(s.play('tap'), false);
  st.now += 1;
  assert.equal(s.play('tap'), true);
  // The first tap has ended by now.
  for (const name of ['open', 'close', 'answer', 'danger', 'error']) assert.equal(s.play(name), true, name);
  assert.equal(s.play('copy'), false, 'six are sounding');
  st.now += 800;
  assert.equal(s.play('copy'), true);
  assert.ok(ctx().started.length > 0);
});

// ------------------------------------------------------ element -> sound

test('buttons and links tap; plain content is silent', () => {
  assert.equal(soundFor(el('button', { cls: 'btn btn-primary' })), 'tap');
  assert.equal(soundFor(el('a', { attrs: { href: '/nodes' } })), 'tap');
  assert.equal(soundFor(el('a')), null, 'an anchor without href is not a link');
  assert.equal(soundFor(el('summary')), 'tap');
  assert.equal(soundFor(el('div', { attrs: { role: 'button' } })), 'tap');
  assert.equal(soundFor(el('div')), null);
  assert.equal(soundFor(el('p', {}, el('section', {}, el('main')))), null);
  assert.equal(soundFor(null), null);
  assert.equal(soundFor(undefined), null);
  assert.equal(soundFor('text'), null);
});

test('the control is found from what was hit inside it', () => {
  const button = el('button', { cls: 'icon-btn' });
  const svg = el('svg', { cls: undefined, classList: { contains: () => false } }, button);
  const use = el('use', {}, svg);
  assert.equal(soundFor(use), 'tap');
  const row = el('a', { cls: 'row', attrs: { href: '/sessions/1' } });
  assert.equal(soundFor(el('span', {}, el('div', {}, row))), 'tap');
});

test('destructive controls sound weightier', () => {
  assert.equal(soundFor(el('button', { cls: 'btn btn-danger' })), 'danger');
  assert.equal(soundFor(el('button', { cls: 'menu-item danger', attrs: { role: 'menuitem' } })), 'danger');
  assert.equal(soundFor(el('button', { cls: 'menu-item', attrs: { role: 'menuitem' } })), 'tap');
  assert.equal(soundFor(el('span', { cls: 'danger' }, el('button', { cls: 'btn' }))), 'tap', 'a red label is not a destructive button');
  assert.equal(soundFor(el('button', { classList: { contains: (c) => c === 'btn-danger' }, cls: undefined })), 'danger', 'classList is used when there is one');
});

test('switches and checkboxes sound their new state', () => {
  assert.equal(soundFor(el('input', { type: 'checkbox', checked: true, attrs: { role: 'switch' } })), 'toggle-on');
  assert.equal(soundFor(el('input', { type: 'checkbox', checked: false, attrs: { role: 'switch' } })), 'toggle-off');
  assert.equal(soundFor(el('input', { type: 'checkbox', checked: true })), 'toggle-on');
  assert.equal(soundFor(el('button', { attrs: { 'aria-pressed': 'true' } })), 'toggle-on');
  assert.equal(soundFor(el('button', { attrs: { 'aria-pressed': 'false' } })), 'toggle-off');
  assert.equal(soundFor(el('div', { attrs: { role: 'switch', 'aria-checked': 'true' } })), 'toggle-on');
  assert.equal(resolveSound(el('button', { attrs: { 'aria-pressed': 'false' } })).late, true, 'set by its handler: ask again afterwards');
  assert.equal(resolveSound(el('input', { type: 'checkbox', checked: true })).late, false, 'a checkbox already has its new state');
});

test('segmented controls and tabs tap', () => {
  assert.equal(soundFor(el('button', { cls: 'seg-btn', attrs: { role: 'radio', 'aria-checked': 'false' } })), 'tap');
  assert.equal(soundFor(el('button', { cls: 'tab', attrs: { role: 'tab', 'aria-selected': 'true' } })), 'tap');
  assert.equal(soundFor(el('button', { cls: 'palette-item', attrs: { role: 'option' } })), 'tap');
  assert.equal(soundFor(el('input', { type: 'radio' })), 'tap');
});

test('text fields, selects and a click on a slider are silent', () => {
  assert.equal(soundFor(el('input', { type: 'text' })), null);
  assert.equal(soundFor(el('input', { type: 'number' })), null);
  assert.equal(soundFor(el('input', { type: 'file' })), null);
  assert.equal(soundFor(el('textarea')), null);
  assert.equal(soundFor(el('select')), null);
  assert.equal(soundFor(el('input', { type: 'range' })), null);
  assert.equal(soundFor(el('input', { type: 'text' }, el('button'))), null, 'the nearest control decides');
});

test('range inputs slide on input, and only they do', () => {
  assert.equal(soundFor(el('input', { type: 'range', cls: 'slider' }), 'input'), 'slide');
  assert.equal(soundFor(el('input', { type: 'text' }), 'input'), null);
  assert.equal(soundFor(el('textarea'), 'input'), null);
  assert.equal(soundFor(el('input', { type: 'checkbox', checked: true }), 'input'), null);
  assert.equal(soundFor(el('input', { type: 'range', disabled: true }), 'input'), null);
  assert.equal(soundFor(el('input', { type: 'range', attrs: { 'data-sound': 'none' } }), 'input'), null);
});

test('disabled controls are silent', () => {
  assert.equal(soundFor(el('button', { disabled: true })), null);
  assert.equal(soundFor(el('button', { attrs: { 'aria-disabled': 'true' } })), null);
  assert.equal(soundFor(el('span', {}, el('button', { disabled: true }))), null);
  assert.equal(soundFor(el('input', { type: 'checkbox', checked: true, disabled: true })), null);
  assert.equal(soundFor(el('button', { matches: (sel) => sel === ':disabled' })), null, 'disabled through a fieldset');
  assert.equal(soundFor(el('button', { disabled: true, attrs: { 'data-sound': 'success' } })), null);
  assert.equal(soundFor(el('button', { matches: () => { throw new Error('bad selector'); } })), 'tap');
});

test('data-sound wins, and "none" silences', () => {
  assert.equal(soundFor(el('button', { cls: 'btn', attrs: { 'data-sound': 'send' } })), 'send');
  assert.equal(soundFor(el('button', { cls: 'btn btn-danger', attrs: { 'data-sound': 'none' } })), null);
  assert.equal(soundFor(el('button', { cls: 'btn-danger', attrs: { 'data-sound': 'tap' } })), 'tap');
  assert.equal(soundFor(el('div', { attrs: { 'data-sound': 'copy' } })), 'copy', 'also on something that is not a control');
  assert.equal(soundFor(el('button', {}, el('div', { attrs: { 'data-sound': 'none' } }))), null, 'an ancestor can silence a region');
  assert.equal(soundFor(el('span', {}, el('button', { attrs: { 'data-sound': 'danger' } }, el('div', { attrs: { 'data-sound': 'none' } })))), 'danger', 'the nearest one wins');
  assert.equal(soundFor(el('button', { attrs: { 'data-sound': 'no-such-sound' } })), null, 'a typo is silent, not a guess');
  assert.equal(soundFor(el('button', { attrs: { 'data-sound': '' } })), null);
  assert.equal(soundFor(el('button', { attrs: { 'data-sound': 'toString' } })), null);
  assert.equal(soundFor(el('button', { attrs: { 'data-sound': 'toggle', 'aria-pressed': 'true' } })), 'toggle-on');
});

// ------------------------------------------------------------------ engine

const partials = (name) => RECIPES[name].voices.reduce((n, x) => n + TIMBRES[x.w].length, 0);

test('a play builds and starts its voices, quietly', () => {
  const { s, st, ctx } = rig();
  assert.equal(s.unlock(), true);
  st.volume = 0.5;
  assert.equal(s.play('tap'), true);
  const c = ctx();
  const oscs = c.started.filter((n) => n.kind === 'osc');
  assert.equal(oscs.length, partials('tap'));
  assert.equal(c.started.filter((n) => n.kind === 'noise').length, 1);
  const osc = oscs[0];
  assert.equal(osc.type, 'sine');
  const cents = 1200 * Math.log2(osc.frequency.events[0][1] / stepFreq(RECIPES.tap.base[0]));
  assert.ok(Math.abs(cents) <= 6.001, `${cents} cents off`);
  assert.ok(osc.startAt >= c.currentTime && osc.stopAt > osc.startAt && osc.stopAt - osc.startAt < 0.2);
  // osc -> gain -> low-pass -> sum -> master -> limiter; sum -> send -> room -> master -> destination
  const gain = osc.to[0];
  assert.equal(gain.kind, 'gain');
  assert.deepEqual(gain.gain.events.map((e) => e[0]), ['set', 'lin', 'exp']);
  assert.equal(gain.gain.events[1][1], RECIPES.tap.voices[0].g);
  const bus = gain.to[0];
  assert.equal(bus.kind, 'filter');
  assert.equal(bus.type, 'lowpass');
  assert.equal(bus.frequency.value, RECIPES.tap.lp);
  const sum = bus.to[0];
  const [master, send] = sum.to;
  assert.equal(send.gain.value, RECIPES.tap.room);
  assert.equal(send.to[0].kind, 'room');
  assert.equal(send.to[0].to[0], master);
  assert.equal(master.gain.events.at(-1)[1], 0.25, 'master is the volume squared');
  assert.equal(master.to[0].kind, 'comp');
  assert.equal(master.to[0].to[0], c.destination);
  // The sound lets go of its nodes when its last voice ends.
  const last = c.started.find((n) => typeof n.onended === 'function');
  last.onended();
  assert.deepEqual(bus.to, []);
  assert.deepEqual(sum.to, []);
});

test('every sound renders on the fake context', () => {
  for (const name of SOUNDS) {
    const { s, ctx } = rig();
    s.unlock();
    assert.equal(s.play(name, { value: 0.5 }), true, name);
    assert.equal(ctx().started.filter((n) => n.kind === 'osc').length, partials(name), name);
  }
});

test('nothing plays before a gesture has made the context', () => {
  const { s, audio } = rig();
  assert.equal(s.play('tap'), false);
  assert.equal(s.chime(), false);
  assert.equal(audio.made.length, 0, 'play() never creates the context');
  s.unlock();
  assert.equal(audio.made.length, 1);
  s.unlock();
  assert.equal(audio.made.length, 1, 'one context');
});

test('no context is made before the page has had a gesture', () => {
  let active = false;
  const { s, audio } = rig({ env: { active: () => active } });
  assert.equal(s.unlock(), false);
  assert.equal(audio.made.length, 0);
  active = true;
  assert.equal(s.unlock(), true);
  assert.equal(audio.made.length, 1);
});

test('muted plays nothing and does not even make a context', () => {
  const { s, st, audio, ctx } = rig();
  st.enabled = false;
  assert.equal(s.unlock(), false);
  assert.equal(audio.made.length, 0);
  assert.equal(s.play('tap'), false);
  st.enabled = true;
  s.unlock();
  assert.equal(s.play('tap'), true);
  const n = ctx().started.length;
  st.enabled = false;
  st.now += 1000;
  assert.equal(s.play('tap'), false);
  assert.equal(s.play('signature'), false);
  assert.equal(s.chime(), false);
  assert.equal(ctx().started.length, n);
});

test('a hidden page plays nothing', () => {
  const { s, st, ctx } = rig();
  s.unlock();
  st.hidden = true;
  for (const name of SOUNDS) assert.equal(s.play(name), false, name);
  assert.equal(s.chime(), false);
  assert.equal(ctx().started.length, 0);
  st.hidden = false;
  assert.equal(s.play('tap'), true);
  // Hiding the page also stops what is sounding.
  const bus = ctx().started.find((n) => n.kind === 'osc').to[0].to[0];
  s.hush();
  assert.equal(ctx().suspends, 1);
  assert.deepEqual(bus.to, [], 'nothing is left to ring when the context wakes');
});

test('unknown names are refused', () => {
  const { s } = rig();
  s.unlock();
  for (const name of ['', 'nope', 'toString', '__proto__', undefined, null, 7, {}]) assert.equal(s.play(name), false);
});

test('a suspended context is woken; the sound plays only if it wakes at once', async () => {
  const quick = rig({ ctx: { state: 'suspended' } });
  quick.s.unlock();
  await tick();
  quick.ctx().state = 'suspended';
  assert.equal(quick.s.play('tap'), true);
  assert.equal(quick.ctx().started.length, 0, 'not scheduled on a stopped clock');
  await tick();
  assert.ok(quick.ctx().started.length > 0, 'played once running');

  const slow = rig({ ctx: { state: 'suspended', resume: (c) => new Promise((r) => setTimeout(() => { c.state = 'running'; r(); }, 5)) } });
  slow.s.unlock();
  slow.s.play('tap');
  slow.st.now += 2000; // by the clock the engine reads, the wake-up took two seconds
  await new Promise((r) => setTimeout(r, 15));
  assert.equal(slow.ctx().started.length, 0, 'a late sound is dropped, not played out of nowhere');
});

test('resume() rejecting, returning nothing or throwing is harmless', async () => {
  const rejections = [];
  const onReject = (e) => rejections.push(e);
  process.on('unhandledRejection', onReject);
  for (const resume of [() => Promise.reject(new Error('NotAllowedError')), () => undefined, () => { throw new Error('boom'); }]) {
    const { s, ctx } = rig({ ctx: { state: 'suspended', resume } });
    assert.doesNotThrow(() => s.unlock());
    assert.doesNotThrow(() => s.play('tap'));
    assert.doesNotThrow(() => s.chime());
    assert.doesNotThrow(() => s.sample());
    await tick();
    assert.equal(ctx().started.length, 0);
  }
  await new Promise((r) => setTimeout(r, 10));
  process.off('unhandledRejection', onReject);
  assert.deepEqual(rejections, []);
});

test('no AudioContext at all: nothing throws, nothing plays', () => {
  for (const audioContext of [() => undefined, () => null, () => 'nope', undefined]) {
    const s = createSound({ audioContext });
    assert.equal(s.unlock(), false);
    assert.equal(s.play('tap'), false);
    assert.equal(s.chime(), false);
    assert.doesNotThrow(() => s.sample());
    assert.doesNotThrow(() => s.hush());
    assert.equal(s.context, null);
  }
  assert.doesNotThrow(() => createSound().play('tap'));
});

test('a constructor that throws: nothing throws, and it is left alone after three tries', () => {
  let tries = 0;
  class Throwing { constructor() { tries++; throw new Error('NotSupportedError'); } }
  const s = createSound({ audioContext: () => Throwing });
  for (let i = 0; i < 10; i++) {
    assert.equal(s.unlock(), false);
    assert.equal(s.play('tap'), false);
  }
  assert.equal(tries, 3);
  assert.equal(s.context, null);
});

test('a context that breaks half-way never throws', () => {
  // Each factory method in turn throws; unlock/play must swallow it.
  for (const broken of ['createGain', 'createOscillator', 'createBiquadFilter', 'createBufferSource', 'createBuffer', 'createDynamicsCompressor', 'createConvolver']) {
    const audio = fakeAudio();
    audio.FakeAudioContext.prototype[broken] = () => { throw new Error(`${broken} failed`); };
    const { s } = rig({ audio });
    assert.doesNotThrow(() => { s.unlock(); s.play('tap'); s.play('signature'); s.chime(); }, broken);
  }
  // A getter that throws on the environment side.
  const s = createSound({ audioContext: () => { throw new Error('no window'); }, enabled: () => true });
  assert.doesNotThrow(() => s.unlock());
  const t = createSound({ enabled: () => { throw new Error('prefs gone'); } });
  assert.equal(t.play('tap'), false);
});

test('a closed context is replaced on the next gesture', () => {
  const { s, st, audio, ctx } = rig();
  s.unlock();
  ctx().state = 'closed';
  assert.equal(s.play('tap'), false);
  st.now += 100;
  s.unlock();
  assert.equal(audio.made.length, 2);
  assert.equal(s.play('tap'), true);
});

test('an idle context is suspended, and a gesture wakes it', () => {
  const { s, st, ctx } = rig();
  s.unlock();
  s.play('tap');
  const idle = st.timers.at(-1);
  assert.equal(idle.ms, 30000);
  idle.fn();
  assert.equal(ctx().state, 'suspended');
  s.unlock();
  assert.equal(ctx().resumes, 1);
});

// ------------------------------------------------------------------ chimes

test('chime: at most one per four seconds', () => {
  const { s, st } = rig();
  s.unlock();
  assert.equal(s.chime(), true);
  st.now += 3999;
  assert.equal(s.chime(), false);
  st.now += 1;
  assert.equal(s.chime(), true);
});

test('chime: has its own switch, and needs the tab in front', () => {
  const { s, st } = rig();
  s.unlock();
  st.events = false;
  assert.equal(s.chime(), false);
  assert.equal(s.play('tap'), true, 'the other sounds do not depend on it');
  st.events = true;
  st.hidden = true;
  assert.equal(s.chime(), false);
  st.hidden = false;
  assert.equal(s.chime(), true, 'a refused chime did not use up the four seconds');
});

test('chime: not as an echo of what the user just did', () => {
  const { s, st } = rig();
  s.unlock();
  assert.equal(s.play('success'), true);
  st.now += 800;
  assert.equal(s.chime(), false);
  st.now += 800;
  assert.equal(s.chime(), true);
});

// --------------------------------------------------------------- outcomes

test('success is not stacked on a more specific outcome', () => {
  const { s, st } = rig();
  s.unlock();
  assert.equal(s.play('answer'), true);
  st.now += 300;
  assert.equal(s.play('success'), false, '"answered" was already heard');
  st.now += 500;
  assert.equal(s.play('success'), true);
  st.now += 200;
  assert.equal(s.play('success'), false, 'and not twice in a row');
});

test('a failure is heard once for a burst of failures', () => {
  const { s, st } = rig();
  s.unlock();
  assert.equal(s.play('error'), true);
  st.now += 150;
  assert.equal(s.play('error'), false);
  st.now += 300;
  assert.equal(s.play('error'), true);
});

test('the sample plays its sounds in order and can be restarted', () => {
  const { s, st, ctx } = rig();
  s.unlock();
  const n = s.sample();
  assert.ok(n >= 4);
  const first = st.timers.filter((t) => t.ms % 520 === 0 && t.ms < n * 520);
  assert.equal(first.length, n);
  s.sample(); // a second press cancels the first run
  for (const t of first) { st.now += 520; t.fn(); }
  assert.equal(ctx().started.length, 0);
  for (const t of st.timers.slice(first.length, first.length + n)) { st.now += 520; t.fn(); }
  assert.ok(ctx().started.filter((x) => x.kind === 'osc').length >= n);
});

test('each space is made once, and a browser without them plays dry', () => {
  const { s, st, ctx } = rig();
  s.unlock();
  for (const name of ['tap', 'open', 'signature', 'send']) { assert.equal(s.play(name), true); st.now += 3000; }
  assert.equal(ctx().rooms, 2);
  const audio = fakeAudio();
  audio.FakeAudioContext.prototype.createConvolver = undefined;
  const dry = rig({ audio });
  dry.s.unlock();
  assert.equal(dry.s.play('signature'), true);
  assert.ok(dry.ctx().started.length > 0);
});

test('a held context is not suspended for being idle', () => {
  const { s, st, ctx } = rig();
  s.unlock();
  const release = s.hold();
  s.play('tap');
  st.timers.at(-1).fn();
  assert.equal(ctx().suspends, 0);
  release();
  release(); // twice counts once
  st.timers.at(-1).fn();
  assert.equal(ctx().suspends, 1);
});

// ------------------------------------------------------------- background

/** The background on a fake engine; `fire` runs the pending timers up to ms. */
function place(over = {}) {
  const r = rig(over);
  const env = { on: true, level: 0.36 };
  let timers = [];
  const a = createAmbience({
    engine: r.s, on: () => env.on, level: () => env.level, hallLevel: () => 1,
    hidden: () => r.st.hidden, now: () => r.st.now, random: () => 0,
    setTimeout: (fn, ms) => { const t = { fn, at: r.st.now + ms }; timers.push(t); return t; },
    clearTimeout: (t) => { timers = timers.filter((x) => x !== t); },
  });
  const pass = (ms) => { r.st.now += ms; const due = timers.filter((t) => t.at <= r.st.now); timers = timers.filter((t) => t.at > r.st.now); for (const t of due) t.fn(); };
  return { ...r, a, env, pass, pending: () => timers.length };
}
/** What the rumble's gain was last told. */
const rumbleGain = (ctx) => ctx.started.filter((n) => n.kind === 'noise' && n.to[0].kind === 'filter').at(-1).to[0].to[0].to[0];

test('the rumble follows the work: up slowly, lower after a while, away at the end', () => {
  const { s, a, ctx, pass } = place();
  s.unlock();
  a.working('one', true);
  assert.equal(a.rumbling, true);
  const g = rumbleGain(ctx());
  assert.equal(g.gain.value, 0, 'from silence');
  assert.deepEqual(g.gain.events.at(-1).slice(0, 2), ['to', RUMBLE * 0.36]);
  assert.ok(g.gain.events.at(-1)[3] > 1, 'slowly');
  const n = ctx().started.length;
  a.working('two', true);
  a.working('one', true);
  assert.equal(ctx().started.length, n, 'two things working are one rumble');
  assert.equal(g.gain.events.length, 1, 'and do not disturb the fade');
  pass(15_000);
  assert.ok(g.gain.events.at(-1)[1] < RUMBLE * 0.36);
  a.working('one', false);
  assert.equal(a.rumbling, true);
  a.working('two', false);
  assert.equal(a.rumbling, false);
  assert.equal(g.gain.events.at(-1)[1], 0);
  assert.ok(ctx().started.slice(-6).every((x) => x.stopAt > ctx().currentTime), 'stops after the fade');
});

test('the rumble waits for a gesture, and starts with it', () => {
  let active = false;
  const { a, audio } = place({ env: { active: () => active } });
  a.working('one', true);
  assert.equal(a.rumbling, false);
  assert.equal(audio.made.length, 0);
  active = true;
  a.touched(true);
  assert.equal(a.rumbling, true);
});

test('no background while hidden, switched off, or left alone', () => {
  const { s, st, a, env, pass, pending } = place();
  s.unlock();
  a.working('one', true);
  st.hidden = true;
  a.update();
  assert.equal(a.rumbling, false);
  assert.equal(pending(), 0, 'no timers either');
  st.hidden = false;
  a.update();
  assert.equal(a.rumbling, true);
  env.on = false;
  a.update();
  assert.equal(a.rumbling, false);
  env.on = true;
  a.update();
  pass(10 * 60_000);
  a.check();
  assert.equal(a.rumbling, false, 'nobody there');
  assert.equal(pending(), 0);
  a.touched(false);
  assert.equal(a.rumbling, true, 'someone is back');
});

test('the rumble moves to a new context when the browser closed the old one', () => {
  const { s, a, audio } = place();
  s.unlock();
  a.working('one', true);
  audio.made[0].state = 'closed';
  s.unlock();
  a.update();
  assert.equal(audio.made.length, 2);
  assert.equal(a.rumbling, true);
  assert.ok(audio.made[1].started.length > 0);
});

test('the hall is heard rarely, and not the same sound twice running', () => {
  const { s, a, ctx, pass } = place();
  s.unlock();
  a.update();
  const heard = () => ctx().started.length;
  pass(40_000);
  assert.equal(heard(), 0);
  pass(10_000);
  const first = heard();
  assert.ok(first > 0);
  const low = ctx().started.map((n) => n.frequency?.events[0][1]).filter(Boolean);
  assert.ok(Math.max(...low) < 500, 'deep');
  a.touched(false);
  pass(140_000);
  assert.equal(heard(), first, 'minutes apart');
  pass(10_000);
  assert.ok(heard() > first);
});

test('the noise of the rumble loops without a step', () => {
  const data = [];
  brownNoise({ createBuffer: (ch, n) => { for (let i = 0; i < ch; i++) data.push(new Float32Array(n)); return { getChannelData: (i) => data[i] }; } }, 3, 1000);
  for (const d of data) {
    let most = 0;
    for (let i = 1; i < d.length; i++) most = Math.max(most, Math.abs(d[i] - d[i - 1]));
    assert.ok(Math.abs(d[0] - d.at(-1)) <= most * 1.5);
    assert.ok(d.every((x) => Number.isFinite(x) && Math.abs(x) < 3));
  }
});

// ------------------------------------------- the app's instance, in Node

test('the module instance does nothing, safely, where there is no audio', () => {
  // No window, no document, no AudioContext here.
  assert.equal(unlock(), false);
  assert.equal(play('tap'), false);
  assert.equal(chime(), false);
  assert.doesNotThrow(() => sample());
  assert.doesNotThrow(() => install());
  assert.doesNotThrow(() => install(null));
  assert.doesNotThrow(() => install({}));
});
