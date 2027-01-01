// One conversation item -> one element. Kept free of scrolling and
// virtualisation concerns: the timeline view decides when to call this.

import { passSig } from '../../ui/pass.js';
import { h, icon, reconcile } from '../../core/dom.js';
import { fmtDuration, fmtCount, fmtClock, fmtCountdown } from '../../lib/format.js';
import { outputText } from '../../lib/tools.js';
import { isCard, noteParts } from '../../lib/timeline.js';
import { markdown } from '../../ui/content.js';
import { copyButton, countdown } from '../../ui/kit.js';
import { toolView, stepsView } from './toolviews.js';

function userItem(item) {
  const files = item.files.length ? h('div', { class: 'msg-files' }, item.files.map((f) => h('span', { class: 'chip' }, icon(/\.(png|jpe?g|gif|webp|svg)$/i.test(f) ? 'image' : 'attach'), h('span', { class: 'truncate' }, f.split('/').pop())))) : null;
  return h('div', { class: 'msg msg-user' },
    h('div', { class: 'msg-bubble' }, item.text ? markdown(item.text) : null, files),
    h('div', { class: 'msg-meta' }, fmtClock(item.time)));
}

function assistantItem(item) {
  return h('div', { class: 'msg msg-assistant' }, markdown(item.text),
    h('div', { class: 'msg-tools' }, h('span', { class: 'msg-meta' }, fmtClock(item.time)), copyButton(() => item.text, 'Copy message')));
}

function thinkingItem(item, env) {
  const open = env.model.open.get(item.key) === true;
  const first = item.text.trim().split('\n')[0].replace(/^[*_#\s]+|[*_\s]+$/g, '');
  const d = h('details', { class: 'thinking', open },
    h('summary', null, icon('thinking'), h('span', { class: 'thinking-label' }, 'Thought'), h('span', { class: 'thinking-peek truncate' }, first), icon('chevron-right', { cls: 'twist' })));
  let built = false;
  const build = () => { if (!built) { built = true; d.append(h('div', { class: 'thinking-body' }, markdown(item.text))); } };
  if (open) build();
  d.addEventListener('toggle', () => { if (d.open) build(); env.model.open.set(item.key, d.open); });
  return d;
}

function systemItem(item, env) {
  if (item.interrupted) return h('div', { class: 'divider' }, icon('stop'), 'Interrupted by you');
  const { title, body } = noteParts(item.text);
  if (!body) return h('div', { class: 'divider' }, icon('info'), title);
  const open = env.model.open.get(item.key) === true;
  const d = h('details', { class: 'sysnote', open },
    h('summary', null, icon('info'), h('span', null, title), h('span', { class: 'faint' }, 'automatic message'), icon('chevron-right', { cls: 'twist' })),
    h('div', { class: 'sysnote-body small muted' }, markdown(body)));
  d.addEventListener('toggle', () => env.model.open.set(item.key, d.open));
  return d;
}

function errorItem(item) {
  if (item.warning) return h('div', { class: 'warnline' }, icon('alert'), h('span', null, item.message));
  return h('div', { class: 'errline', role: 'alert' }, icon('alert-circle'), h('div', { class: 'grow' }, h('div', { class: 'errline-title' }, 'Error'), h('div', { class: 'errline-text' }, item.message)));
}

function turnEnd(item) {
  const parts = [];
  if (item.durationMs) parts.push(fmtDuration(item.durationMs / 1000));
  const tokens = item.input + item.output;
  if (tokens) parts.push(`${fmtCount(tokens)} tokens`);
  if (item.cost) parts.push(`$${item.cost < 0.01 ? item.cost.toFixed(4) : item.cost.toFixed(2)}`);
  return h('div', { class: 'divider turn-end' }, icon('check'), 'Turn finished', parts.length ? h('span', { class: 'faint num' }, parts.join(' · ')) : null);
}

function stateItem(item) {
  // The session manager's running commentary: one quiet line.
  if (item.note) return h('div', { class: 'divider is-note' }, icon('info'), h('span', null, item.detail || item.state));
  const map = {
    limited: ['hourglass', 'Usage limit reached', 'warning'],
    failed: ['alert-circle', 'The session stopped with an error', 'danger'],
    waiting: ['question', 'Waiting for an answer', 'attention'],
    closed: ['archive', item.auto ? 'Session closed automatically' : 'Session closed', 'muted'],
    paused: ['pause', 'Session paused', 'muted'],
    idle: ['info', 'Idle', 'muted'],
  };
  const [ic, text, tone] = map[item.state] || ['info', item.state, 'muted'];
  const el = h('div', { class: 'statenote', dataset: { tone } }, icon(ic), h('div', { class: 'grow' }, h('b', null, text), item.detail ? h('div', { class: 'small muted' }, item.detail) : null));
  if (item.state === 'limited' && item.until && fmtCountdown(item.until)) el.append(h('span', { class: 'small' }, 'lifts in ', countdown(item.until, { done: 'a moment' })));
  return el;
}

/**
 * Builds the element for an item. env: {model, renderChildren}.
 * A card inside may carry `cleanup()` (a live log to stop).
 */
export function renderItem(item, env) {
  switch (item.type) {
    case 'user': return userItem(item);
    case 'assistant': return assistantItem(item);
    case 'thinking': return thinkingItem(item, env);
    case 'tool': return toolView(item, env);
    case 'steps': return stepsView(item, env);
    case 'system': return systemItem(item, env);
    case 'error': return errorItem(item);
    case 'turnend': return turnEnd(item);
    case 'state': return stateItem(item);
    default: return h('div');
  }
}

/** How a tool's holder is styled: a card, or its kind of row. '' for non-tools. */
export function holderKind(item) {
  if (item.type !== 'tool') return '';
  return isCard(item) ? 'card' : item.view.kind;
}

/**
 * What outside the event stream a galactus card shows: when this string
 * changes the card is redrawn (a job finished, a question was answered).
 */
export function depSignature(item, model) {
  if (item.type === 'steps') return item.children.map((c) => depSignature(c, model)).join('');
  if (item.type !== 'tool') return '';
  let sig = '';
  const v = item.view;
  if (v.kind === 'galactus') {
    const text = item.done ? outputText(item.output) : '';
    if (v.sub === 'run') {
      const want = JSON.stringify(v.argv);
      sig = model.jobs.value.filter((j) => JSON.stringify(j.argv) === want || (text && text.includes(j.id))).map((j) => `${j.id}:${j.state}:${j.exit ? j.exit.exit_code : ''}`).join(',');
    } else if (v.sub === 'ask') sig = model.questions.value.map((q) => `${q.id}:${passSig(q)}`).join(',') + model.answersRead.value;
    else if (v.sub === 'preview') sig = model.previews.value.map((p) => p.id).join(',');
    else if (v.sub === 'deploy') sig = model.deployments.value.map((d) => `${d.id}:${d.state}`).join(',');
    else if (v.sub === 'pr') sig = model.pr.value ? model.pr.value.pr.url : '';
    else if (v.sub === 'artifact') sig = model.artifacts.value.map((a) => a.name).join(',');
  }
  for (const c of item.children) sig += depSignature(c, model);
  return sig;
}

/** (Re)draws one item inside its holder element. */
export function fill(holder, item, env) {
  const cur = holder.firstElementChild;
  if (cur && typeof cur.update === 'function' && holder.dataset.item === item.key) {
    // A sub-agent thread updates in place and redraws only its changed steps;
    // a question keeps a half-typed answer and closes smoothly.
    holder.dataset.rev = String(item.rev);
    holder.dataset.sig = depSignature(item, env.model);
    cur.update(item);
    return;
  }
  holder.dataset.item = item.key;
  for (const c of holder.querySelectorAll('.gcard')) {
    if (c.cleanup) { c.cleanup(); c.cleanup = null; }
  }
  holder.dataset.rev = String(item.rev);
  holder.dataset.sig = depSignature(item, env.model);
  holder.dataset.type = item.type;
  const kind = holderKind(item);
  if (kind) holder.dataset.kind = kind;
  else delete holder.dataset.kind;
  holder.replaceChildren(renderItem(item, env));
}

/**
 * Renders a list of items into a container, keeping the elements of items
 * that did not change (so a live log or an open detail inside a sub-agent
 * thread survives the arrival of a sibling).
 */
export function renderList(container, items, env) {
  const make = (item) => {
    const el = h('div', { class: 'tl-child' });
    fill(el, item, env);
    return el;
  };
  reconcile(container, items, (it) => it.key, make, (el, item) => {
    if (Number(el.dataset.rev) !== item.rev || el.dataset.sig !== depSignature(item, env.model)) fill(el, item, env);
  });
}
