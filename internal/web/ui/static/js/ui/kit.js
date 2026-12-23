// The component kit: every pattern in DESIGN.md as a small function that
// returns an element. Views compose these; they do not invent their own.

import { h, icon, mount, uid, copyText, isPhone, reducedMotion } from '../core/dom.js';
import { fmtRelative, fmtTime, fmtCountdown, isZeroTime, STATE_LABEL, stateTone, agentLabel, agentShort } from '../lib/format.js';
import * as sound from './sound.js';

export const errMsg = (err) => (err && err.message) || String(err || 'Something went wrong');

// ------------------------------------------------------------------ toasts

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

const TONE_ICON = { ok: 'circle-check', danger: 'alert-circle', warning: 'alert', attention: 'question', info: 'info' };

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
  const close = () => {
    if (!el.isConnected) return;
    el.classList.add('leaving');
    setTimeout(() => el.remove(), reducedMotion() ? 0 : 200);
  };
  if (action) el.append(h('button', { class: 'toast-action', type: 'button', onclick: () => { close(); action.run(); } }, action.label));
  el.append(h('button', { class: 'icon-btn icon-btn-sm', type: 'button', aria: { label: 'Dismiss' }, onclick: close }, icon('x')));
  host.append(el);
  while (host.children.length > 4) host.firstElementChild.remove();
  setTimeout(close, ms ?? (tone === 'danger' ? 9000 : action ? 7000 : 3800));
  return close;
}

export const toastError = (err) => toast(errMsg(err), { tone: 'danger' });

// ---------------------------------------------------- sheets and dialogs

/**
 * A modal: bottom sheet on a phone, dialog on a desktop.
 * build(close, dlg) returns the body (node or array) and may return
 * {body, foot}. Resolves with the value passed to close().
 * @param {{title: string, size?: 'wide'|'xwide', side?: boolean, dismissible?: boolean}} opts
 */
export function sheet(opts, build) {
  return new Promise((resolve) => {
    const titleID = uid('sheet');
    const dlg = h('dialog', { class: ['sheet', opts.size, opts.side && 'side'], aria: { labelledby: titleID } });
    let result;
    let done = false;
    const close = (value) => {
      if (done) return;
      done = true;
      result = value;
      dlg.close();
    };
    const built = build(close, dlg) || {};
    const parts = built instanceof Node || Array.isArray(built) ? { body: built } : built;
    mount(dlg,
      opts.side ? null : h('div', { class: 'sheet-grip', 'aria-hidden': 'true' }),
      h('div', { class: 'sheet-head' },
        h('h2', { class: 'sheet-title', id: titleID }, opts.title),
        parts.headActions || null,
        h('button', { class: 'icon-btn', type: 'button', dataset: { sound: 'none' }, aria: { label: 'Close' }, onclick: () => close() }, icon('x'))),
      h('div', { class: 'sheet-body' }, parts.body),
      parts.foot ? h('div', { class: 'sheet-foot' }, parts.foot) : null);
    dlg.addEventListener('close', () => {
      done = true;
      sound.play('close');
      const toasts = dlg.querySelector('#toasts');
      if (toasts) document.body.append(toasts);
      dlg.remove();
      if (opts.onClose) opts.onClose();
      resolve(result);
    });
    dlg.addEventListener('cancel', (e) => { if (opts.dismissible === false) e.preventDefault(); });
    // A press that starts and ends on the backdrop closes; a text selection
    // dragged out of the sheet does not.
    let downOnBackdrop = false;
    dlg.addEventListener('pointerdown', (e) => { downOnBackdrop = e.target === dlg; });
    dlg.addEventListener('click', (e) => { if (e.target === dlg && downOnBackdrop && opts.dismissible !== false) close(); });
    document.body.append(dlg);
    dlg.showModal();
    sound.play('open');
    if (opts.focus !== false) {
      const first = dlg.querySelector('[autofocus], .sheet-body input:not([type=hidden]), .sheet-body textarea, .sheet-body select');
      // Opening the keyboard at once on a phone hides half the sheet.
      if (first && !(isPhone() && !first.hasAttribute('autofocus'))) first.focus();
    }
  });
}

/**
 * Asks before something consequential. `typed` demands that the user types
 * that exact text first (restore, delete project).
 */
export function confirm({ title = 'Are you sure?', message, detail, confirmLabel = 'Confirm', cancelLabel = 'Cancel', danger = false, typed } = {}) {
  return sheet({ title }, (close) => {
    const ok = h('button', { class: ['btn', danger ? 'btn-danger' : 'btn-primary'], type: 'button', disabled: !!typed, onclick: () => close(true) }, confirmLabel);
    const body = [];
    if (message) body.push(h('p', null, message));
    if (detail) body.push(typeof detail === 'string' ? h('p', { class: 'muted small' }, detail) : detail);
    if (typed) {
      const input = h('input', { class: 'input mono', type: 'text', autocomplete: 'off', autocapitalize: 'off', spellcheck: 'false', autofocus: true, aria: { label: `Type ${typed} to confirm` } });
      input.addEventListener('input', () => { ok.disabled = input.value.trim() !== typed; });
      input.addEventListener('keydown', (e) => { if (e.key === 'Enter' && !ok.disabled) close(true); });
      body.push(field(h('span', null, 'Type ', h('code', null, typed), ' to confirm'), input));
    }
    return { body, foot: [h('button', { class: 'btn btn-ghost', type: 'button', onclick: () => close(false) }, cancelLabel), ok] };
  }).then((v) => v === true);
}

/**
 * A list of actions: an action sheet on a phone, a popover next to `anchor`
 * on a desktop. items: [{icon, label, hint, danger, disabled, run} | 'sep']
 */
export function menu(anchor, items, { title = 'Actions' } = {}) {
  const list = (close) => h('div', { class: 'menu', role: 'menu' }, items.filter(Boolean).map((it) => {
    if (it === 'sep') return h('div', { class: 'menu-sep', role: 'separator' });
    const attrs = { class: ['menu-item', it.danger && 'danger'], role: 'menuitem', type: 'button', disabled: !!it.disabled };
    const content = [it.icon ? icon(it.icon) : null, h('span', { class: 'grow' }, it.label, it.hint ? h('small', null, it.hint) : null)];
    if (it.href) return h('a', { ...attrs, type: null, href: it.href, target: it.external ? '_blank' : null, rel: it.external ? 'noopener' : null, onclick: () => close() }, content, it.external ? icon('external') : null);
    return h('button', { ...attrs, onclick: () => { close(); it.run(); } }, content);
  }));
  if (isPhone() || !anchor) {
    return sheet({ title, focus: false }, (close) => {
      const m = list(close);
      return { body: m };
    });
  }
  return new Promise((resolve) => {
    const pop = h('div', { class: 'popover' });
    const close = () => {
      if (pop.isConnected) sound.play('close');
      pop.remove();
      document.removeEventListener('pointerdown', outside, true);
      document.removeEventListener('keydown', onKey, true);
      window.removeEventListener('resize', close);
      anchor.setAttribute('aria-expanded', 'false');
      resolve();
    };
    const outside = (e) => { if (!pop.contains(e.target)) close(); };
    const onKey = (e) => {
      if (e.key === 'Escape') { e.stopPropagation(); close(); anchor.focus(); }
      if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
        e.preventDefault();
        const els = [...pop.querySelectorAll('.menu-item:not(:disabled)')];
        const i = els.indexOf(document.activeElement);
        els[(i + (e.key === 'ArrowDown' ? 1 : -1) + els.length) % els.length]?.focus();
      }
    };
    pop.append(list(close));
    (anchor.closest('dialog[open]') || document.body).append(pop);
    const r = anchor.getBoundingClientRect();
    const pr = pop.getBoundingClientRect();
    const left = Math.max(8, Math.min(window.innerWidth - pr.width - 8, r.right - pr.width));
    const below = r.bottom + 6 + pr.height < window.innerHeight;
    pop.style.left = `${left}px`;
    pop.style.top = `${below ? r.bottom + 6 : Math.max(8, r.top - pr.height - 6)}px`;
    anchor.setAttribute('aria-expanded', 'true');
    sound.play('open');
    pop.querySelector('.menu-item:not(:disabled)')?.focus();
    document.addEventListener('pointerdown', outside, true);
    document.addEventListener('keydown', onKey, true);
    window.addEventListener('resize', close);
  });
}

// ----------------------------------------------------------------- buttons

/**
 * Runs an async action while showing the button as busy. Errors go to errEl
 * when given, otherwise to a toast. Returns the action's result or undefined.
 */
export async function busy(button, fn, errEl) {
  if (button.classList.contains('is-busy')) return undefined;
  button.classList.add('is-busy');
  button.setAttribute('aria-busy', 'true');
  if (errEl) errEl.replaceChildren();
  try {
    return await fn();
  } catch (err) {
    if (err && err.name === 'AbortError') return undefined;
    if (errEl) mount(errEl, h('p', { class: 'inline-error', role: 'alert' }, errMsg(err)));
    else toastError(err);
    return undefined;
  } finally {
    button.classList.remove('is-busy');
    button.removeAttribute('aria-busy');
  }
}

export function button(label, { icon: ic, kind, size, onclick, type = 'button', title, disabled, href, external } = {}) {
  const cls = ['btn', kind && `btn-${kind}`, size && `btn-${size}`];
  const kids = [ic ? icon(ic) : null, label];
  if (href) return h('a', { class: cls, href, title, target: external ? '_blank' : null, rel: external ? 'noopener' : null }, kids);
  return h('button', { class: cls, type, onclick, title, disabled }, kids);
}

export function iconButton(ic, label, { onclick, small, href, pressed, cls } = {}) {
  const attrs = { class: ['icon-btn', small && 'icon-btn-sm', cls], title: label, aria: { label, pressed: pressed === undefined ? null : String(pressed) } };
  if (href) return h('a', { ...attrs, href }, icon(ic));
  return h('button', { ...attrs, type: 'button', onclick }, icon(ic));
}

export function copyButton(getText, label = 'Copy', { small = true } = {}) {
  const ic = icon('copy');
  // Silent on the press: copyText() plays `copy` once the text is copied.
  const b = h('button', { class: ['icon-btn', small && 'icon-btn-sm'], type: 'button', title: label, dataset: { sound: 'none' }, aria: { label } }, ic);
  b.addEventListener('click', async (e) => {
    e.stopPropagation();
    const ok = await copyText(typeof getText === 'function' ? getText() : getText);
    if (!ok) { toast('Copying is not allowed here. Select the text and copy it by hand.', { tone: 'warning' }); return; }
    ic.querySelector('use').setAttribute('href', ic.querySelector('use').getAttribute('href').replace(/#.*/, '#check'));
    b.classList.add('copied');
    setTimeout(() => ic.querySelector('use').setAttribute('href', ic.querySelector('use').getAttribute('href').replace(/#.*/, '#copy')), 1400);
  });
  return b;
}

/** A read-only value with a copy button (commands, keys, tokens). */
export function copyField(text, { wrap = false, label = 'Copy' } = {}) {
  return h('div', { class: ['copy-field', wrap && 'wrap'] }, h('code', { tabindex: '0' }, text), copyButton(text, label, { small: false }));
}

// ------------------------------------------------------------ small pieces

export function pill(text, tone = 'muted', { dot = true } = {}) {
  return h('span', { class: ['pill', !dot && 'no-dot'], dataset: { tone } }, text);
}

export function statePill(state) {
  return pill(STATE_LABEL[state] || state || 'unknown', stateTone(state));
}

export function tag(text, { tone, icon: ic, mark, title } = {}) {
  return h('span', { class: 'tag', dataset: tone ? { tone } : null, title }, mark ? vendorMark(mark) : ic ? icon(ic) : null, text);
}

export const label = (text) => h('span', { class: 'label' }, text);

// The products' own marks (Claude, Codex, Antigravity, Gemini), kept apart
// from the UI icon set; like the sprite they sit under the versioned static
// prefix.
const PROVIDERS = new URL('../../icons/providers.svg', import.meta.url).pathname;
const AGENT_GLYPH = { claude: 'claude', codex: 'codex', antigravity: 'antigravity', gemini: 'gemini' };
const AVATAR_SIZE = { 16: 'avatar-2xs', 20: 'avatar-xs', 24: 'avatar-sm' };

/**
 * The mark of an agent/provider: its logo on a tile in its colour. 32px, or
 * `size` 16/20/24 (`small` is 24). Decorative by default because the name
 * stands next to it; pass `label: true` where it does not, and the mark
 * carries the name itself.
 */
export function avatar(agent, { small = false, live = false, size = 0, label: named = false } = {}) {
  const glyph = h('svg:svg', { class: 'mark', 'aria-hidden': 'true', focusable: 'false' }, h('svg:use', { href: `${PROVIDERS}#${AGENT_GLYPH[agent] || 'unknown'}` }));
  return h('span', { class: ['avatar', AVATAR_SIZE[size] || (small && 'avatar-sm'), live && 'is-live'], dataset: { agent: agent || '' }, title: agentLabel(agent),
    role: named ? 'img' : null, 'aria-label': named ? agentLabel(agent) : null, 'aria-hidden': named ? null : 'true' }, glyph);
}

// The marks of the makers of a machine's system, processor and graphics.
const VENDORS = new URL('../../icons/vendors.svg', import.meta.url).pathname;

/**
 * A maker's mark (see lib/vendor.js for the names), in the colour of the text
 * around it. Decorative: what it stands for is always written next to it.
 */
export function vendorMark(mark) {
  return h('svg:svg', { class: 'vmark', dataset: { mark }, 'aria-hidden': 'true', focusable: 'false' }, h('svg:use', { href: `${VENDORS}#${mark}` }));
}

export function agentTag(agent) {
  return h('span', { class: 'hstack gap-1 small muted' }, avatar(agent, { small: true }), agentShort(agent));
}

/** A <time> that keeps saying "3 min ago" correctly. */
export function timeEl(t, { prefix = '', clock = false } = {}) {
  if (isZeroTime(t)) return h('span', { class: 'faint' }, prefix ? `${prefix}never` : 'never');
  const el = h('time', { datetime: new Date(t).toISOString(), title: fmtTime(t), dataset: { rel: prefix || ' ' } }, prefix + fmtRelative(t));
  if (clock) el.dataset.clock = '1';
  return el;
}

/** Counts down to a time ("1h 50m"); shows `done` afterwards. */
export function countdown(t, { done = 'now', prefix = '' } = {}) {
  const el = h('span', { class: 'num', dataset: { until: isZeroTime(t) ? '' : new Date(t).toISOString(), done, prefix } });
  el.textContent = prefix + (fmtCountdown(t) || done);
  return el;
}

// One ticker keeps every relative time and countdown on screen current.
if (typeof document !== 'undefined') {
  setInterval(() => {
    if (document.hidden) return;
    for (const el of document.querySelectorAll('time[data-rel]')) {
      const next = (el.dataset.rel === ' ' ? '' : el.dataset.rel) + fmtRelative(el.dateTime);
      if (el.textContent !== next) el.textContent = next;
    }
    for (const el of document.querySelectorAll('[data-until]')) {
      const next = (el.dataset.prefix || '') + (fmtCountdown(el.dataset.until) || el.dataset.done);
      if (el.textContent !== next) el.textContent = next;
    }
  }, 1000);
}

/**
 * A labelled usage bar. update(percent, {valueText, tone}); percent < 0
 * means unknown and draws a hatched bar instead of pretending to be 0.
 */
export function meter(labelText, { warnAt = 70, dangerAt = 90, thin = false } = {}) {
  const value = h('b');
  const fill = h('div', { class: 'meter-fill' });
  const bar = h('div', { class: ['meter-bar', thin && 'thin'], role: 'progressbar', aria: { label: labelText, valuemin: 0, valuemax: 100 } }, fill);
  const el = h('div', { class: 'meter' }, h('div', { class: 'meter-top' }, h('span', null, labelText), value), bar);
  el.update = (percent, { valueText, tone } = {}) => {
    const known = percent != null && percent >= 0 && Number.isFinite(percent);
    const p = known ? Math.min(100, percent) : 0;
    fill.style.width = `${p}%`;
    bar.classList.toggle('unknown', !known);
    if (known) bar.setAttribute('aria-valuenow', String(Math.round(p))); else bar.removeAttribute('aria-valuenow');
    value.textContent = valueText ?? (known ? `${Math.round(p)}%` : 'unknown');
    el.dataset.tone = tone || (!known ? 'muted' : p >= dangerAt ? 'danger' : p >= warnAt ? 'warning' : '');
    return el;
  };
  return el;
}

export function progress(fraction) {
  const bar = h('i');
  const el = h('div', { class: 'progress', role: 'progressbar', aria: { valuemin: 0, valuemax: 100 } }, bar);
  el.update = (f) => {
    el.classList.toggle('indeterminate', f == null);
    if (f != null) { bar.style.width = `${Math.round(Math.max(0, Math.min(1, f)) * 100)}%`; el.setAttribute('aria-valuenow', String(Math.round(f * 100))); }
    return el;
  };
  return el.update(fraction);
}

export const spinner = () => h('span', { class: 'spinner', role: 'status', aria: { label: 'Loading' } });

// --------------------------------------------------------------- controls

export function field(labelContent, control, hint) {
  const id = control.id || uid('f');
  control.id = id;
  const hintEl = hint ? h('span', { class: 'field-hint', id: id + '-hint' }, hint) : null;
  if (hintEl) control.setAttribute('aria-describedby', hintEl.id);
  return h('div', { class: 'field' }, h('label', { class: 'field-label', for: id }, labelContent), control, hintEl);
}

export function select(options, value, attrs = {}) {
  const el = h('select', { class: 'select', ...attrs });
  for (const o of options) {
    const opt = typeof o === 'string' ? { value: o, label: o } : o;
    el.append(h('option', { value: opt.value, disabled: !!opt.disabled }, opt.label));
  }
  el.value = value ?? '';
  return el;
}

export function toggle(checked, onchange, labelText) {
  const input = h('input', { type: 'checkbox', role: 'switch', checked: !!checked, aria: { label: labelText } });
  input.addEventListener('change', () => onchange(input.checked, input));
  const el = h('span', { class: 'switch' }, input, h('span', { class: 'switch-track' }));
  el.input = input;
  return el;
}

/** A row with a title, a hint and a control on the right. */
export function setting(title, hint, control) {
  return h('div', { class: 'setting' }, h('div', { class: 'setting-text' }, h('div', { class: 'setting-title' }, title), hint ? h('div', { class: 'setting-hint' }, hint) : null), control);
}

/**
 * One choice of a few. options: [{value, label, icon}]
 * Returns the element; el.value reads the choice, el.set(v) changes it.
 */
export function segmented(options, value, onchange, { label: aria, block = false } = {}) {
  const el = h('div', { class: ['seg', block && 'block'], role: 'radiogroup', aria: { label: aria } });
  const buttons = options.map((o) => {
    const b = h('button', { class: 'seg-btn', type: 'button', role: 'radio', dataset: { value: o.value } }, o.icon ? icon(o.icon) : null, o.label);
    b.addEventListener('click', () => { if (el.value !== o.value) { el.set(o.value); onchange(o.value); } });
    return b;
  });
  el.append(...buttons);
  el.set = (v) => {
    el.value = v;
    for (const b of buttons) {
      const on = b.dataset.value === String(v);
      b.setAttribute('aria-checked', String(on));
      b.tabIndex = on ? 0 : -1;
    }
  };
  el.addEventListener('keydown', (e) => {
    if (e.key !== 'ArrowRight' && e.key !== 'ArrowLeft') return;
    const i = buttons.findIndex((b) => b.dataset.value === String(el.value));
    const next = buttons[(i + (e.key === 'ArrowRight' ? 1 : -1) + buttons.length) % buttons.length];
    next.click();
    next.focus();
    e.preventDefault();
  });
  el.set(value);
  return el;
}

/**
 * One choice of a few where each needs a sentence of explanation: a radio
 * group of cards (the `.pick` pattern). options: [{value, title, text}]
 * el.value reads the choice, el.set(v) changes it; a value that is not
 * among the options leaves nothing chosen. Arrow keys move the choice.
 */
export function choiceCards(options, value, onchange, { label: aria, grid = false } = {}) {
  const el = h('div', { class: ['pick pick-cards', grid && 'pick-grid'], role: 'radiogroup', aria: { label: aria } });
  const buttons = options.map((o) => {
    const b = h('button', { class: 'pick-item', type: 'button', role: 'radio', dataset: { value: o.value } },
      h('div', { class: 'grow' }, h('div', { class: 'pick-title' }, o.title), o.text ? h('div', { class: 'pick-sub' }, o.text) : null),
      h('span', { class: 'pick-check' }, icon('check')));
    b.addEventListener('click', () => { if (el.value !== o.value) { el.set(o.value); onchange(o.value); } });
    return b;
  });
  el.append(...buttons);
  el.set = (v) => {
    el.value = v;
    const chosen = buttons.findIndex((b) => b.dataset.value === String(v));
    buttons.forEach((b, i) => {
      b.setAttribute('aria-checked', String(i === chosen));
      // With nothing chosen the first card is the way into the group.
      b.tabIndex = i === Math.max(chosen, 0) ? 0 : -1;
    });
  };
  el.addEventListener('keydown', (e) => {
    const step = { ArrowRight: 1, ArrowDown: 1, ArrowLeft: -1, ArrowUp: -1 }[e.key];
    if (!step && e.key !== 'Home' && e.key !== 'End') return;
    const i = buttons.indexOf(document.activeElement);
    if (i < 0) return;
    const next = buttons[e.key === 'Home' ? 0 : e.key === 'End' ? buttons.length - 1 : (i + step + buttons.length) % buttons.length];
    next.click();
    next.focus();
    e.preventDefault();
  });
  el.set(value);
  return el;
}

/**
 * Tabs with panels built on first use. tabs: [{id, label, count, render(panel)}]
 */
export function tabs(items, { initial, onchange, label: aria } = {}) {
  const bar = h('div', { class: 'tabs', role: 'tablist', aria: { label: aria } });
  const panels = h('div');
  const built = new Map();
  const btns = new Map();
  let current = null;
  const select_ = (id, focus) => {
    if (!btns.has(id)) id = items[0].id;
    current = id;
    for (const [k, b] of btns) {
      b.setAttribute('aria-selected', String(k === id));
      b.tabIndex = k === id ? 0 : -1;
    }
    if (!built.has(id)) {
      const panel = h('div', { class: 'tab-panel', role: 'tabpanel', id: `panel-${id}`, aria: { labelledby: `tab-${id}` } });
      built.set(id, panel);
      panels.append(panel);
      items.find((t) => t.id === id).render(panel);
    }
    for (const [k, p] of built) p.hidden = k !== id;
    if (focus) btns.get(id).focus();
    btns.get(id).scrollIntoView({ block: 'nearest', inline: 'nearest' });
  };
  for (const t of items) {
    const countEl = h('span', { class: 'count', hidden: t.count == null }, t.count ?? '');
    const b = h('button', { class: 'tab', type: 'button', role: 'tab', id: `tab-${t.id}`, aria: { controls: `panel-${t.id}` } }, t.label, countEl);
    b.addEventListener('click', () => { select_(t.id); if (onchange) onchange(t.id); });
    b.setCount = (n) => { countEl.hidden = n == null; countEl.textContent = n ?? ''; };
    btns.set(t.id, b);
    bar.append(b);
  }
  bar.addEventListener('keydown', (e) => {
    if (e.key !== 'ArrowRight' && e.key !== 'ArrowLeft') return;
    const ids = items.map((t) => t.id);
    const next = ids[(ids.indexOf(current) + (e.key === 'ArrowRight' ? 1 : -1) + ids.length) % ids.length];
    select_(next, true);
    if (onchange) onchange(next);
    e.preventDefault();
  });
  const el = h('div', null, bar, panels);
  el.select = select_;
  el.setCount = (id, n) => btns.get(id)?.setCount(n);
  el.panel = (id) => built.get(id);
  select_(initial || items[0].id);
  return el;
}

/**
 * A range slider with a number box next to it; both edit the same value.
 * onchange fires when the user settles (release, blur, Enter); oninput on
 * every movement.
 */
export function slider({ min, max, step, value, unit = '', label: aria, format = (v) => String(v), onchange, oninput }) {
  const range = h('input', { class: 'slider', type: 'range', min, max, step, aria: { label: aria } });
  const num = h('input', { class: 'input num', type: 'number', min, max, step, inputmode: 'decimal', aria: { label: `${aria} (${unit.trim() || 'value'})` } });
  const paint = () => {
    const f = max > min ? ((Number(range.value) - min) / (max - min)) * 100 : 0;
    range.style.setProperty('--fill', `${f}%`);
  };
  const el = h('div', { class: 'slider-row' }, range, h('div', { class: 'slider-num' }, num, unit ? h('span', { class: 'faint small' }, unit) : null));
  el.set = (v) => {
    range.value = String(v);
    if (document.activeElement !== num) num.value = format(Number(range.value));
    paint();
  };
  el.get = () => Number(range.value);
  el.disable = (d) => { range.disabled = d; num.disabled = d; };
  range.addEventListener('input', () => { num.value = format(Number(range.value)); paint(); if (oninput) oninput(el.get()); });
  range.addEventListener('change', () => onchange(el.get()));
  const commit = () => {
    const v = Number(num.value);
    if (!Number.isFinite(v)) { num.value = format(el.get()); return; }
    const clamped = Math.min(max, Math.max(min, v));
    const before = el.get();
    range.value = String(clamped);
    num.value = format(Number(range.value));
    paint();
    if (el.get() !== before) onchange(el.get());
  };
  num.addEventListener('change', commit);
  num.addEventListener('keydown', (e) => { if (e.key === 'Enter') { e.preventDefault(); num.blur(); } });
  el.set(value);
  return el;
}

// -------------------------------------------------- loading, empty, error

export function skeleton({ rows = 4, cards = 0 } = {}) {
  if (cards) return h('div', { class: 'grid', 'aria-hidden': 'true' }, Array.from({ length: cards }, () => h('div', { class: 'skel skel-card' })));
  return h('div', { role: 'status', aria: { label: 'Loading' } }, Array.from({ length: rows }, (_, i) =>
    h('div', { class: 'skel-row', 'aria-hidden': 'true' },
      h('span', { class: 'skel', style: { width: '34px', height: '34px', 'border-radius': '10px', flex: 'none' } }),
      h('div', { class: 'grow vstack' },
        h('span', { class: 'skel', style: { width: `${62 - (i % 3) * 11}%`, height: '13px' } }),
        h('span', { class: 'skel', style: { width: `${38 + (i % 2) * 14}%`, height: '11px' } })))));
}

export function empty(ic, title, text, action, { compact = false } = {}) {
  return h('div', { class: ['empty', compact && 'compact'] },
    h('div', { class: 'empty-art', 'aria-hidden': 'true' }, icon(ic)),
    h('div', { class: 'empty-title' }, title),
    text ? h('p', { class: 'empty-text' }, text) : null,
    action || null);
}

export function errorBox(err, retry, title = 'This could not be loaded') {
  return h('div', { class: 'error-box', role: 'alert' }, icon('alert-circle'),
    h('div', { class: 'grow' },
      h('div', { class: 'error-box-title' }, title),
      h('div', { class: 'error-box-text' }, errMsg(err)),
      retry ? h('button', { class: 'btn btn-sm', type: 'button', onclick: retry }, icon('refresh'), 'Try again') : null));
}

export function note(text, { tone, icon: ic = 'info' } = {}) {
  return h('div', { class: 'note', dataset: tone ? { tone } : null }, icon(ic), h('div', { class: 'grow' }, text));
}

/**
 * Renders one of loading / error / content into `host` from a resource
 * state signal ({status, error}), so every screen handles the three states
 * the same way. `content()` is called once the data is there.
 */
export function gate(scope, host, state, { loading, content, retry }) {
  let shown = '';
  scope.watch([state], (st) => {
    const status = st.status === 'idle' ? 'loading' : st.status;
    if (status === shown) return;
    shown = status;
    if (status === 'loading') mount(host, loading ? loading() : skeleton());
    else if (status === 'error') mount(host, errorBox(st.error, retry));
    else { host.replaceChildren(); content(host); }
  });
}

// ------------------------------------------------------------ page chrome

export function section(title, { count, actions, id } = {}) {
  const countEl = h('span', { class: 'count', hidden: count == null }, count ?? '');
  const el = h('section', { class: 'section', id },
    h('div', { class: 'section-head' }, h('h2', { class: 'section-title' }, title), countEl,
      actions ? h('div', { class: 'section-actions' }, actions) : null));
  el.setCount = (n) => { countEl.hidden = n == null; countEl.textContent = n ?? ''; };
  return el;
}

/** Page head: optional back link, title, subtitle, actions on the right. */
export function pageHead(title, { sub, back, actions } = {}) {
  const titleEl = h('h1', { class: 'page-title', tabindex: '-1' }, title);
  const subEl = h('div', { class: 'page-sub', hidden: !sub }, sub || '');
  const el = h('header', { class: 'page-head' },
    h('div', { class: 'grow' },
      back ? h('a', { class: 'back', href: back.href }, icon('chevron-left'), back.label) : null,
      titleEl, subEl),
    actions ? h('div', { class: 'page-actions' }, actions) : null);
  el.setTitle = (t) => { titleEl.textContent = t; };
  el.setSub = (s) => { subEl.hidden = !s; mount(subEl, s || ''); };
  return el;
}

/** Submits the enclosing form with Ctrl/Cmd+Enter from a textarea. */
export function submitOnCtrlEnter(textarea) {
  textarea.addEventListener('keydown', (e) => {
    if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) { e.preventDefault(); textarea.form?.requestSubmit(); }
  });
}

export function autoGrow(textarea, maxPx = 260) {
  const fit = () => {
    textarea.style.height = 'auto';
    textarea.style.height = Math.min(textarea.scrollHeight + 2, maxPx) + 'px';
    textarea.style.overflowY = textarea.scrollHeight + 2 > maxPx ? 'auto' : 'hidden';
  };
  textarea.addEventListener('input', fit);
  requestAnimationFrame(fit);
  return fit;
}

/**
 * Pull to refresh for a scrolling element on touch devices. `refresh`
 * returns a promise.
 */
export function pullToRefresh(scroller, refresh) {
  const ind = h('div', { class: 'ptr', 'aria-hidden': 'true' }, icon('arrow-down'));
  scroller.prepend(ind);
  let startY = 0;
  let pulling = false;
  let dist = 0;
  const THRESHOLD = 64;
  scroller.addEventListener('touchstart', (e) => {
    if (scroller.scrollTop > 0 || ind.classList.contains('busy')) return;
    startY = e.touches[0].clientY;
    pulling = true;
    dist = 0;
  }, { passive: true });
  scroller.addEventListener('touchmove', (e) => {
    if (!pulling) return;
    dist = (e.touches[0].clientY - startY) * 0.5;
    if (dist <= 0 || scroller.scrollTop > 0) { ind.style.height = '0px'; return; }
    ind.classList.add('pulling');
    ind.style.height = `${Math.min(dist, 90)}px`;
    ind.classList.toggle('ready', dist >= THRESHOLD);
  }, { passive: true });
  const end = async () => {
    if (!pulling) return;
    pulling = false;
    ind.classList.remove('pulling');
    if (dist >= THRESHOLD) {
      ind.classList.remove('ready');
      ind.classList.add('busy');
      ind.querySelector('use').setAttribute('href', ind.querySelector('use').getAttribute('href').replace(/#.*/, '#refresh'));
      ind.style.height = '48px';
      try { await refresh(); } catch (err) { toastError(err); }
      ind.classList.remove('busy');
      ind.querySelector('use').setAttribute('href', ind.querySelector('use').getAttribute('href').replace(/#.*/, '#arrow-down'));
    }
    ind.style.height = '0px';
  };
  scroller.addEventListener('touchend', end);
  scroller.addEventListener('touchcancel', end);
  return ind;
}
