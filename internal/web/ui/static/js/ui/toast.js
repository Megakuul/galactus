// Toasts: small pills in the bottom right corner, on a phone under the top
// bar. They lie on top of each other, the newest in front (lib/deck.js), and
// open into a list while they are pointed at, focused or after a tap. Each one
// hangs on springs (lib/spring.js), so the stack can change, or be pushed by a
// finger, in the middle of a movement.

import { h, icon, isPhone, reducedMotion } from '../core/dom.js';
import * as prefs from '../core/prefs.js';
import { spring, advance, settle } from '../lib/spring.js';
import { deck, clearOf } from '../lib/deck.js';
import * as sound from './sound.js';
import { toneFace } from './photos.js';

const TONE_ICON = { ok: 'circle-check', danger: 'alert-circle', warning: 'alert', attention: 'question', info: 'info' };
const MAX = 6;
const LEAVE_MS = 260;

let items = []; // newest first, without those that are leaving
let open = false; // the stack lies open
let closing = 0;
let watching = 0;
const moving = new Set();
let frame = 0;
let last = 0;

function toastHost() {
  let host = document.getElementById('toasts');
  if (!host) {
    host = h('div', { id: 'toasts', class: 'toasts', role: 'region', aria: { live: 'polite', label: 'Notifications' } });
    document.body.append(host);
    host.addEventListener('pointerenter', (e) => { if (e.pointerType === 'mouse') setOpen(true); });
    host.addEventListener('pointerleave', (e) => { if (e.pointerType === 'mouse') closeSoon(); });
    host.addEventListener('focusin', (e) => { if (e.target.matches(':focus-visible')) setOpen(true); });
    host.addEventListener('focusout', closeSoon);
  }
  // A modal dialog is in the top layer; toasts raised while one is open go
  // inside it so they are not hidden underneath.
  const modal = [...document.querySelectorAll('dialog[open]')].pop();
  const parent = modal || document.body;
  if (host.parentNode !== parent) parent.append(host);
  return host;
}

/** Keeps the corner clear of what is used there. What that is changes with
 *  the screen, so it is looked at for as long as there are toasts. */
function keepClear() {
  const host = document.getElementById('toasts');
  if (!host || !items.length) { clearInterval(watching); watching = 0; return; }
  if (!watching) watching = setInterval(keepClear, 250);
  if (isPhone()) return;
  const boxes = (sel) => [...document.querySelectorAll(sel)].map((el) => el.getBoundingClientRect()).filter((b) => b.width && b.height);
  const modal = host.parentNode !== document.body;
  const { right, bottom } = clearOf({ width: innerWidth, height: innerHeight },
    modal ? [] : boxes('.aside-win'), boxes(modal ? 'dialog[open] .sheet-foot' : '.ask-fab, .composer'));
  host.style.setProperty('--toast-right', `${right}px`);
  host.style.setProperty('--toast-bottom', `${bottom}px`);
}

/** Opens the stack or lets it fall together. Open, no time runs out. */
function setOpen(v) {
  clearTimeout(closing);
  if (open === v) return;
  open = v;
  for (const it of items) { if (v) it.timer.hold(); else it.timer.run(); }
  arrange();
}

/** Not at once: the pointer also leaves when the toast under it goes away. */
function closeSoon() {
  clearTimeout(closing);
  closing = setTimeout(() => {
    const host = document.getElementById('toasts');
    if (host && (host.matches(':hover') || host.querySelector(':focus-visible'))) return;
    setOpen(false);
  }, 200);
}

// A finger does not leave, it taps somewhere else.
document.addEventListener('pointerdown', (e) => {
  if (open && e.pointerType !== 'mouse' && !e.target.closest?.('#toasts')) setOpen(false);
}, true);

window.addEventListener('resize', () => {
  for (const it of items) measure(it);
  arrange();
});

/** y counts from the edge the stack hangs on: down on a phone, else up. */
function paint(it) {
  it.el.style.transform = `translateY(${(isPhone() ? it.y.value : -it.y.value).toFixed(2)}px) scale(${it.scale.value.toFixed(4)})`;
  it.el.style.opacity = Math.max(0, Math.min(1, it.fade.value)).toFixed(3);
}

function tick(now) {
  // A tab that was in the background does not catch up on what it missed.
  const dt = Math.min((now - last) / 1000, 1 / 20);
  last = now;
  for (const it of moving) {
    const y = !it.drag && advance(it.y, dt, undefined, 0.05);
    const scale = advance(it.scale, dt);
    const fade = advance(it.fade, dt);
    paint(it);
    if (!y && !scale && !fade) moving.delete(it);
  }
  frame = moving.size ? requestAnimationFrame(tick) : 0;
}

function move(it) {
  if (reducedMotion()) {
    for (const s of [it.y, it.scale, it.fade]) settle(s);
    paint(it);
    return;
  }
  moving.add(it);
  if (!frame) { last = performance.now(); frame = requestAnimationFrame(tick); }
}

/** Reads the size a toast has by itself. */
function measure(it) {
  const { style } = it.el;
  style.transition = 'none';
  style.width = style.height = '';
  const own = getComputedStyle(it.el); // without the scale it is painted with
  it.width = Math.ceil(parseFloat(own.width)) || 0;
  it.height = Math.ceil(parseFloat(own.height)) || 0;
  style.transition = '';
}

/** Gives every toast its place. A covered one takes the size of the newest, so
 *  that only its edge looks out. */
function arrange() {
  if (!items.length) open = false;
  const places = deck(items.map((it) => it.height), open);
  items.forEach((it, i) => {
    const { y, scale, fade, covered } = places[i];
    const size = covered ? items[0] : it;
    it.y.target = y;
    it.scale.target = scale;
    it.fade.target = fade;
    it.el.style.width = `${size.width}px`;
    it.el.style.height = `${size.height}px`;
    it.el.style.zIndex = String(MAX - i);
    it.el.toggleAttribute('data-covered', covered);
    move(it);
  });
  keepClear();
}

/** Runs `fn` after `ms`, not counting the time it is held. */
function countdown(fn, ms) {
  let left = ms;
  let started = 0;
  let timer = 0;
  const run = () => { if (!timer) { started = Date.now(); timer = setTimeout(fn, left); } };
  const hold = () => {
    if (!timer) return;
    clearTimeout(timer);
    timer = 0;
    left = Math.max(1000, left - (Date.now() - started));
  };
  run();
  return { run, hold };
}

/** A finger throws a toast out over its edge; pulled the other way it resists.
 *  A tap opens the stack, or closes it. */
function swipe(it, close) {
  const { el } = it;
  let from = null;
  const away = (e) => (e.clientY - from.y) * (isPhone() ? 1 : -1);
  el.addEventListener('pointerdown', (e) => {
    if (e.pointerType === 'mouse' || e.target.closest('button')) return;
    from = { y: e.clientY, base: it.y.value, at: e.timeStamp };
    it.drag = true;
    it.timer.hold();
    el.setPointerCapture(e.pointerId);
  });
  el.addEventListener('pointermove', (e) => {
    if (!from) return;
    const d = away(e);
    const value = from.base + (d < 0 ? d : d * 0.25);
    const dt = (e.timeStamp - from.at) / 1000;
    if (dt > 0) it.y.velocity = (value - it.y.value) / dt;
    from.at = e.timeStamp;
    it.y.value = value;
    paint(it);
  });
  const end = (e) => {
    if (!from) return;
    const d = away(e);
    from = null;
    it.drag = false;
    if (e.type === 'pointerup' && (d < -18 || it.y.velocity < -400)) { close(); return; }
    if (!open) it.timer.run();
    if (e.type === 'pointerup' && Math.abs(d) < 6 && (open || items.length > 1)) setOpen(!open);
    move(it);
  };
  el.addEventListener('pointerup', end);
  el.addEventListener('pointercancel', end);
}

/** Says to a screen reader what is not shown. */
function whisper(host, m) {
  const el = h('div', { class: 'sr-only' }, [m.title, m.body].filter(Boolean).join('. '));
  host.append(el);
  setTimeout(() => el.remove(), 2000);
}

/**
 * Tone `ok` is for "it worked" and is heard but not shown, unless the user
 * wants it (Profile > Notifications). What the page does not show by itself
 * and the user has to know is a notice: `info`.
 * @param {string|{title, body}} message
 * @param {{tone?: string, ms?: number, action?: {label, run}, sound?: boolean}} [opts]
 *   sound: false for a toast that is not the result of the user's own action.
 */
export function toast(message, { tone = 'info', ms, action, sound: audible = true } = {}) {
  // The one place a success is heard. Failures are heard where they happen
  // (core/api.js), so a danger toast stays silent and nothing plays twice.
  if (tone === 'ok' && audible) sound.play('success');
  const host = toastHost();
  const m = typeof message === 'string' ? { body: message } : message;
  if (tone === 'ok' && !prefs.toastSuccess.value) { whisper(host, m); return () => {}; }
  const el = h('div', { class: 'toast', dataset: { tone }, role: tone === 'danger' ? 'alert' : 'status' },
    h('span', { class: 'toast-pic' }, toneFace(tone), icon(TONE_ICON[tone] || 'info')),
    h('div', { class: 'toast-body' }, m.title ? h('div', { class: 'toast-title' }, m.title) : null, m.body ? h('div', { class: m.title ? 'clamp-2 muted' : '' }, m.body) : null));
  const it = { el, y: spring(-28, 0), scale: spring(0.86, 1), fade: spring(0, 1), width: 0, height: 0, drag: false, timer: null };
  const close = () => {
    if (!items.includes(it)) return;
    items = items.filter((x) => x !== it);
    it.timer.hold();
    it.drag = false;
    el.inert = true;
    el.style.zIndex = '-1';
    it.y.target = Math.min(it.y.value, it.y.target) - 20;
    it.scale.target = 0.92;
    it.fade.target = 0;
    move(it);
    // Not at the end of the movement: a tab in the background draws no frames.
    setTimeout(() => { moving.delete(it); el.remove(); }, reducedMotion() ? 0 : LEAVE_MS);
    arrange();
  };
  if (action) el.append(h('button', { class: 'toast-action', type: 'button', onclick: () => { close(); action.run(); } }, action.label));
  el.append(h('button', { class: 'toast-x', type: 'button', aria: { label: 'Dismiss' }, onclick: close }, icon('x')));
  it.timer = countdown(close, ms ?? (tone === 'danger' ? 9000 : action ? 7000 : 3800));
  if (open) it.timer.hold();
  swipe(it, close);
  paint(it);
  host.prepend(el);
  measure(it);
  items.unshift(it);
  for (const old of items.slice(MAX)) old.close();
  it.close = close;
  arrange();
  return close;
}
