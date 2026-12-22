import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  ROOT, SCALE, RECIPES, SOUNDS, stepFreq, duration, plan, pickBase, slideStep, createLimiter,
  soundFor, resolveSound, rangeFraction, createSound, play, chime, unlock, sample, install,
} from '../ui/static/js/ui/sound.js';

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

const WANTED = ['tap', 'toggle-on', 'toggle-off', 'open', 'close', 'send', 'queue', 'answer', 'success', 'error', 'danger', 'slide', 'copy', 'signature', 'chime'];

test('the table has every sound, short and quiet', () => {
  assert.deepEqual([...SOUNDS].sort(), [...WANTED].sort());
  for (const name of SOUNDS) {
    const r = RECIPES[name];
    const d = duration(r);
    if (name === 'signature') assert.ok(d > 0.3 && d <= 0.9, `${name} lasts ${d}`);
    else assert.ok(d > 0 && d <= 0.2, `${name} lasts ${d}`);
    assert.ok(r.base.length >= 1 && r.voices.length >= 1 && r.voices.length <= 4, name);
    for (const x of r.voices) {
      assert.ok(['sine', 'triangle'].includes(x.w), `${name}: soft waveforms only`);
      assert.ok(x.g > 0 && x.g <= 0.35 && x.a > 0 && x.d > 0, `${name}: voice envelope`);
    }
    if (r.noise) assert.ok(r.noise.g <= 0.1, `${name}: noise stays under the tone`);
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
    for (let i = 0; i <= 40; i++) {
      const p = plan(name, { random: () => i / 40, value: i / 40 });
      for (const x of p.voices) {
        assert.ok(SCALE.includes(semis(x.freq)), `${name}: ${x.freq} Hz`);
        if (x.toFreq) assert.ok(SCALE.includes(semis(x.toFreq)), `${name} glides to ${x.toFreq} Hz`);
        assert.ok(x.freq >= 50 && x.freq <= 1800, `${name}: ${x.freq} Hz is in the soft range`);
      }
    }
  }
  assert.equal(plan('no-such-sound'), null);
  assert.equal(plan('constructor'), null);
});

test('a repeat does not pick the pitch it just had', () => {
  const r = RECIPES.tap;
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
  assert.equal(ctx().started.length, played);
});

test('a burst of the same sound plays once, and at most four at a time', () => {
  const { s, st, ctx } = rig();
  s.unlock();
  assert.equal(s.play('tap'), true);
  assert.equal(s.play('tap'), false);
  st.now += 49;
  assert.equal(s.play('tap'), false);
  st.now += 1;
  assert.equal(s.play('tap'), true);
  // The first tap (72 ms) has ended, the second is sounding; three more fit,
  // the fifth does not.
  st.now += 30;
  assert.equal(s.play('open'), true);
  assert.equal(s.play('answer'), true);
  assert.equal(s.play('danger'), true);
  assert.equal(s.play('copy'), false);
  st.now += 400;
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

test('a play builds and starts its voices, quietly', () => {
  const { s, st, ctx } = rig();
  assert.equal(s.unlock(), true);
  st.volume = 0.5;
  assert.equal(s.play('tap'), true);
  const c = ctx();
  const oscs = c.started.filter((n) => n.kind === 'osc');
  assert.equal(oscs.length, RECIPES.tap.voices.length);
  assert.equal(c.started.filter((n) => n.kind === 'noise').length, 1);
  const osc = oscs[0];
  assert.equal(osc.type, 'triangle');
  assert.equal(osc.frequency.events[0][1], stepFreq(RECIPES.tap.base[0]));
  assert.ok(osc.startAt >= c.currentTime && osc.stopAt > osc.startAt && osc.stopAt - osc.startAt < 0.2);
  // osc -> gain -> low-pass -> master -> limiter -> destination
  const gain = osc.to[0];
  assert.equal(gain.kind, 'gain');
  assert.deepEqual(gain.gain.events.map((e) => e[0]), ['set', 'lin', 'exp']);
  assert.equal(gain.gain.events[1][1], RECIPES.tap.voices[0].g);
  const bus = gain.to[0];
  assert.equal(bus.kind, 'filter');
  assert.equal(bus.type, 'lowpass');
  assert.equal(bus.frequency.value, RECIPES.tap.lp);
  const master = bus.to[0];
  assert.equal(master.gain.events.at(-1)[1], 0.25, 'master is the volume squared');
  assert.equal(master.to[0].kind, 'comp');
  assert.equal(master.to[0].to[0], c.destination);
  // The sound lets go of its nodes when its last voice ends.
  const last = c.started.find((n) => typeof n.onended === 'function');
  last.onended();
  assert.deepEqual(bus.to, []);
});

test('every sound renders on the fake context', () => {
  for (const name of SOUNDS) {
    const { s, ctx } = rig();
    s.unlock();
    assert.equal(s.play(name, { value: 0.5 }), true, name);
    assert.equal(ctx().started.filter((n) => n.kind === 'osc').length, RECIPES[name].voices.length, name);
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
  s.hush();
  assert.equal(ctx().suspends, 1);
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
  for (const broken of ['createGain', 'createOscillator', 'createBiquadFilter', 'createBufferSource', 'createBuffer', 'createDynamicsCompressor']) {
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
  const first = st.timers.filter((t) => t.ms % 340 === 0 && t.ms < n * 340);
  assert.equal(first.length, n);
  s.sample(); // a second press cancels the first run
  for (const t of first) { st.now += 340; t.fn(); }
  assert.equal(ctx().started.length, 0);
  for (const t of st.timers.slice(first.length, first.length + n)) { st.now += 340; t.fn(); }
  assert.ok(ctx().started.filter((x) => x.kind === 'osc').length >= n);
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
