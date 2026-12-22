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
 */
export function reconcile(parent, items, key, create, update) {
  const old = new Map();
  for (const el of parent.children) if (el.dataset.key !== undefined) old.set(el.dataset.key, el);
  let prev = null;
  for (const item of items) {
    const k = String(key(item));
    let el = old.get(k);
    if (el) {
      old.delete(k);
      if (update) update(el, item);
    } else {
      el = create(item);
      el.dataset.key = k;
    }
    const want = prev ? prev.nextElementSibling : parent.firstElementChild;
    if (want !== el) parent.insertBefore(el, want);
    prev = el;
  }
  for (const el of old.values()) el.remove();
}

/** True when a scroller is within `slack` px of its end. */
export function nearBottom(el, slack = 80) {
  return el.scrollHeight - (el.scrollTop + el.clientHeight) < slack;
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
