// Toasts: small pills under the top bar, newest first. Each one hangs on
// springs (lib/spring.js), so the stack can change, or be pushed by a finger,
// in the middle of a movement.

import { h, icon, reducedMotion } from '../core/dom.js';
import { spring, advance, settle } from '../lib/spring.js';
import * as sound from './sound.js';

const TONE_ICON = { ok: 'circle-check', danger: 'alert-circle', warning: 'alert', attention: 'question', info: 'info' };
const MAX = 3;
const GAP = 8;
const LEAVE_MS = 260;

let items = []; // newest first, without those that are leaving
const moving = new Set();
let frame = 0;
let last = 0;

function toastHost() {
  let host = document.getElementById('toasts');
  if (!host) {
    host = h('div', { id: 'toasts', class: 'toasts', role: 'region', aria: { live: 'polite', label: 'Notifications' } });
    document.body.append(host);
  }
  // A modal dialog is in the top layer; toasts raised while one is open go
  // inside it so they are not hidden underneath.
  const modal = [...document.querySelectorAll('dialog[open]')].pop();
  const parent = modal || document.body;
  if (host.parentNode !== parent) parent.append(host);
  return host;
}

function paint(it) {
  it.el.style.transform = `translateY(${it.y.value.toFixed(2)}px) scale(${it.scale.value.toFixed(4)})`;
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

/** Gives every toast its place below the newer ones. */
function arrange() {
  let y = 0;
  for (const it of items) {
    it.y.target = y;
    y += it.el.offsetHeight + GAP;
    move(it);
  }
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

/** A finger throws a toast up and out; pulled down it resists. */
function swipe(it, close) {
  const { el } = it;
  let from = null;
  el.addEventListener('pointerdown', (e) => {
    if (e.pointerType === 'mouse' || e.target.closest('button')) return;
    from = { y: e.clientY, base: it.y.value, at: e.timeStamp };
    it.drag = true;
    it.timer.hold();
    el.setPointerCapture(e.pointerId);
  });
  el.addEventListener('pointermove', (e) => {
    if (!from) return;
    const d = e.clientY - from.y;
    const value = from.base + (d < 0 ? d : d * 0.25);
    const dt = (e.timeStamp - from.at) / 1000;
    if (dt > 0) it.y.velocity = (value - it.y.value) / dt;
    from.at = e.timeStamp;
    it.y.value = value;
    paint(it);
  });
  const end = (e) => {
    if (!from) return;
    const d = e.clientY - from.y;
    from = null;
    it.drag = false;
    if (e.type === 'pointerup' && (d < -18 || it.y.velocity < -400)) { close(); return; }
    it.timer.run();
    move(it);
  };
  el.addEventListener('pointerup', end);
  el.addEventListener('pointercancel', end);
}

/**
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
  const el = h('div', { class: 'toast', dataset: { tone }, role: tone === 'danger' ? 'alert' : 'status' },
    icon(TONE_ICON[tone] || 'info'),
    h('div', { class: 'toast-body' }, m.title ? h('div', { class: 'toast-title' }, m.title) : null, m.body ? h('div', { class: m.title ? 'clamp-2 muted' : '' }, m.body) : null));
  const it = { el, y: spring(-28, 0), scale: spring(0.86, 1), fade: spring(0, 1), drag: false, timer: null };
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
  // It stays while it is being read or used.
  el.addEventListener('pointerenter', (e) => { if (e.pointerType === 'mouse') it.timer.hold(); });
  el.addEventListener('pointerleave', (e) => { if (e.pointerType === 'mouse') it.timer.run(); });
  el.addEventListener('focusin', () => it.timer.hold());
  el.addEventListener('focusout', () => it.timer.run());
  swipe(it, close);
  paint(it);
  host.prepend(el);
  items.unshift(it);
  for (const old of items.slice(MAX)) old.close();
  it.close = close;
  arrange();
  return close;
}
