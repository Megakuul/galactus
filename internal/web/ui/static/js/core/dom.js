// Element construction without HTML parsing. Every string passed as a child
// becomes a text node, so content from the server can never become markup.

import { play as sound } from '../ui/sound.js';

const SVG_NS = 'http://www.w3.org/2000/svg';
const PROPS = new Set(['value', 'checked', 'disabled', 'hidden', 'open', 'indeterminate', 'selected', 'readOnly', 'multiple']);

/**
 * h('button', {class: 'btn', onclick: fn, aria: {label: 'Close'}}, 'Text', child)
 * Props: class (string or array), dataset, aria (aria-* attributes), style
 * (object, applied through CSSOM because the CSP forbids style attributes),
 * on<event> handlers, a few DOM properties (value, checked, disabled, hidden
 * …), and anything else as an attribute (false/null skip it, true sets it
 * empty). Tags starting with "svg:" are created in the SVG namespace.
 */
export function h(tag, props, ...children) {
  const svg = tag.startsWith('svg:');
  const el = svg ? document.createElementNS(SVG_NS, tag.slice(4)) : document.createElement(tag);
  if (props) {
    for (const k in props) {
      const v = props[k];
      if (v == null || v === false) continue;
      if (k === 'class') el.setAttribute('class', Array.isArray(v) ? v.filter(Boolean).join(' ') : v);
      else if (k === 'dataset') Object.assign(el.dataset, v);
      else if (k === 'style') { for (const p in v) if (v[p] != null) el.style.setProperty(p, v[p]); }
      else if (k === 'aria') { for (const a in v) if (v[a] != null) el.setAttribute('aria-' + a, String(v[a])); }
      else if (k.startsWith('on') && typeof v === 'function') el.addEventListener(k.slice(2), v);
      else if (!svg && PROPS.has(k)) el[k] = v;
      else el.setAttribute(k, v === true ? '' : String(v));
    }
  }
  append(el, children);
  return el;
}

export function append(el, children) {
  for (const c of children) {
    if (c == null || c === false || c === true) continue;
    if (Array.isArray(c)) append(el, c);
    else if (c instanceof Node) el.append(c);
    else el.append(document.createTextNode(String(c)));
  }
  return el;
}

/** Replaces all children of el. */
export function mount(el, ...children) {
  el.replaceChildren();
  append(el, children);
  return el;
}

export function frag(...children) {
  return append(document.createDocumentFragment(), children);
}

// The sprite sits next to the scripts under the versioned static prefix.
const SPRITE = new URL('../../icons/sprite.svg', import.meta.url).pathname;

/** An icon from the sprite; decorative unless a label is given. */
export function icon(name, { label, size, cls } = {}) {
  const s = h('svg:svg', { class: ['icon', cls], 'aria-hidden': label ? null : 'true', role: label ? 'img' : null, focusable: 'false' });
  if (size) { s.style.width = size + 'px'; s.style.height = size + 'px'; }
  if (label) s.append(h('svg:title', null, label));
  s.append(h('svg:use', { href: `${SPRITE}#${name}` }));
  return s;
}

/** Swaps the glyph of an existing icon element. */
export function setIcon(svg, name) {
  svg.querySelector('use')?.setAttribute('href', `${SPRITE}#${name}`);
}

let idCounter = 0;
export const uid = (p = 'id') => `${p}-${++idCounter}`;

/**
 * Reconciles the children of `parent` with `items` by key, creating,
 * updating, moving and removing as little as possible. Existing elements are
 * kept (so focus, scroll and open/closed state inside them survive a live
 * update), and nothing moves unless its position really changed.
 * @param {(item) => string} key
 * @param {(item) => HTMLElement} create
 * @param {(el, item) => void} [update]
 * @param {(el) => void} [remove] takes an element out; leave() does it smoothly
 */
export function reconcile(parent, items, key, create, update, remove = (el) => el.remove()) {
  const old = new Map();
  for (const el of parent.children) if (el.dataset.key !== undefined) old.set(el.dataset.key, el);
  // What goes, goes first: the elements that stay need not move around it.
  const keys = items.map((item) => String(key(item)));
  const stay = new Set(keys);
  for (const [k, el] of old) if (!stay.has(k)) { old.delete(k); remove(el); }
  const present = (el) => { while (el && el.dataset.leaving !== undefined) el = el.nextElementSibling; return el; };
  let prev = null;
  for (const [i, item] of items.entries()) {
    const k = keys[i];
    let el = old.get(k);
    if (el) {
      old.delete(k);
      if (update) update(el, item);
    } else {
      el = create(item);
      el.dataset.key = k;
    }
    const want = present(prev ? prev.nextElementSibling : parent.firstElementChild);
    if (want !== el) parent.insertBefore(el, want);
    prev = el;
  }
}

const cssDuration = (name, fallback) => parseFloat(getComputedStyle(document.documentElement).getPropertyValue(name)) || fallback;

/**
 * Closes an element and then removes it: it fades and folds up, and what is
 * below it follows. It takes no input any more and reconcile() no longer
 * counts it. `done` runs once it is gone.
 */
export function leave(el, done) {
  if (el.dataset.leaving !== undefined) return;
  delete el.dataset.key;
  el.dataset.leaving = '';
  el.inert = true;
  const end = () => { el.remove(); if (done) done(); };
  if (reducedMotion() || !el.animate || !el.offsetHeight) { end(); return; }
  const css = getComputedStyle(el);
  // The gap to its neighbour closes with it, or it would jump at the end.
  const gap = parseFloat(getComputedStyle(el.parentElement).rowGap) || 0;
  el.style.overflow = 'hidden';
  el.style.minHeight = '0';
  el.style.flexShrink = '0';
  el.animate([
    { height: `${el.offsetHeight}px`, paddingTop: css.paddingTop, paddingBottom: css.paddingBottom, borderTopWidth: css.borderTopWidth, borderBottomWidth: css.borderBottomWidth, marginBottom: css.marginBottom, opacity: 1 },
    { opacity: 0, offset: .6 },
    { height: 0, paddingTop: 0, paddingBottom: 0, borderTopWidth: 0, borderBottomWidth: 0, marginBottom: `${-gap}px`, opacity: 0 },
  ], { duration: cssDuration('--dur-3', 300), easing: 'ease-in-out', fill: 'forwards' }).finished.then(end, end);
}

/** Runs `change`, which redraws `el`, and glides from the old height to the new one. */
export function resize(el, change) {
  const from = el.offsetHeight;
  change();
  if (reducedMotion() || !el.animate || !from) return;
  const to = el.offsetHeight;
  if (Math.abs(to - from) < 1) return;
  el.animate([{ height: `${from}px`, overflow: 'hidden' }, { height: `${to}px`, overflow: 'hidden' }], { duration: cssDuration('--dur-3', 300), easing: 'ease-in-out' });
}

/** True when a scroller is within `slack` px of its end. */
export function nearBottom(el, slack = 80) {
  return el.scrollHeight - (el.scrollTop + el.clientHeight) < slack;
}

let aside = 0;
/** True while withoutModals() has the dialogs put away. */
export const modalsAside = () => aside > 0;

/**
 * Runs `prompt` with the open modal dialogs put away, and shows them again
 * afterwards. Password managers draw their passkey prompt into the page; a
 * modal dialog is above everything there and takes every click, so the prompt
 * would sit behind it, out of reach.
 */
export async function withoutModals(prompt) {
  const focused = document.activeElement;
  const open = [...document.querySelectorAll('dialog[open]')];
  // Taken out rather than closed: close() would count as the user's answer.
  for (const d of open) { d.remove(); d.removeAttribute('open'); }
  aside++;
  try {
    return await prompt();
  } finally {
    aside--;
    for (const d of open) { document.body.append(d); d.showModal(); }
    if (open.length) focused?.focus();
  }
}

export const reducedMotion = () => typeof matchMedia === 'function' && matchMedia('(prefers-reduced-motion: reduce)').matches;
export const isPhone = () => typeof matchMedia === 'function' && matchMedia('(max-width: 899px)').matches;
export const isTouch = () => typeof matchMedia === 'function' && matchMedia('(pointer: coarse)').matches;

/** Copies text; resolves to whether it worked (and then it is heard). */
export async function copyText(text) {
  const ok = await copyQuietly(text);
  if (ok) sound('copy');
  return ok;
}

async function copyQuietly(text) {
  try {
    await navigator.clipboard.writeText(text);
    return true;
  } catch {
    // Clipboard API needs a secure context; fall back to a selection.
    const ta = h('textarea', { class: 'sr-only', readOnly: true, 'aria-hidden': 'true' });
    ta.value = text;
    document.body.append(ta);
    ta.select();
    let ok = false;
    try { ok = document.execCommand('copy'); } catch { ok = false; }
    ta.remove();
    return ok;
  }
}
