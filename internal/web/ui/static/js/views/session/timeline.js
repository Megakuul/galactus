// The conversation scroller. It keeps thousands of events smooth by giving
// every item a holder of known height and only building the contents of
// holders near the viewport (and dropping them again when they are far
// away). It also owns everything about scroll position: staying pinned to
// the end while new output arrives, never moving what the user is reading
// when they are not at the end, keeping the place when earlier pages are
// added above, and jumping to a turn or a search hit.

import { h, icon, mount, nearBottom, reducedMotion } from '../../core/dom.js';
import { fmtTime } from '../../lib/format.js';
import { search, preparing } from '../../lib/timeline.js';
import { markdown, setMarkdown } from '../../ui/content.js';
import { spinner, empty, toastError } from '../../ui/kit.js';
import { startPhoto } from '../../ui/photos.js';
import { fill, renderList, depSignature, holderKind } from './items.js';

// Build contents this far outside the viewport, so a fling rarely shows a
// blank holder; drop them again beyond it.
const MARGIN = 1400;
const NATIVE_ANCHOR = typeof CSS !== 'undefined' && CSS.supports && CSS.supports('overflow-anchor', 'auto');
const HIGHLIGHTS = typeof CSS !== 'undefined' && 'highlights' in CSS && typeof Highlight === 'function';

function estimate(item) {
  switch (item.type) {
    case 'user': return 64 + Math.min(400, Math.ceil(item.text.length / 60) * 22);
    case 'assistant': return 40 + Math.min(900, Math.ceil(item.text.length / 70) * 24);
    case 'tool': return item.view.kind === 'galactus' ? 120 : 44;
    case 'thinking': return 40;
    case 'steps': return 44 * Math.min(2, item.children.length);
    case 'error': return 64;
    default: return 36;
  }
}

export function createTimelineView(model) {
  const tl = model.tl;
  const s = model.scope.child();
  const top = h('div', { class: 'tl-top' });
  const list = h('div', { class: 'tl-list', role: 'log', aria: { label: 'Conversation', live: 'off' } });
  const streamEl = h('div', { class: 'tl-stream', hidden: true, aria: { live: 'off' } });
  const column = h('div', { class: 'tl-column' }, top, list, streamEl);
  const scroller = h('div', { class: 'tl-scroll', tabindex: '0', aria: { label: 'Conversation' } }, column);
  const jump = h('button', { class: 'tl-jump', type: 'button', hidden: true }, icon('arrow-down'), h('span', null, 'Jump to latest'));
  const el = h('div', { class: 'tl' }, scroller, jump);

  /** key -> {el, item, rendered, h} */
  const holders = new Map();
  let firstKey = '';
  let synced = 0;
  let pinned = true;
  let query = '';
  let hits = [];
  let hitIndex = -1;
  let unseen = 0;

  const env = { model, renderChildren: (container, items) => renderList(container, items, env) };

  // ------------------------------------------------------ virtualisation

  const io = new IntersectionObserver((entries) => {
    for (const e of entries) {
      const w = holders.get(e.target.dataset.key);
      if (!w) continue;
      if (e.isIntersecting) { if (!w.rendered) render(w); } else if (w.rendered) drop(w);
    }
    if (query) paintHighlights();
  }, { root: scroller, rootMargin: `${MARGIN}px 0px` });

  // Without native scroll anchoring (Safari) a holder above the viewport
  // that changes height would push the text being read; compensate by hand.
  const ro = new ResizeObserver((entries) => {
    let shift = 0;
    const viewTop = scroller.scrollTop;
    for (const e of entries) {
      if (e.target === column) continue;
      const w = holders.get(e.target.dataset.key);
      if (!w) continue;
      const hNow = e.contentRect.height;
      if (!NATIVE_ANCHOR && !pinned && w.h && e.target.offsetTop + w.h <= viewTop) shift += hNow - w.h;
      w.h = hNow;
    }
    if (shift) scroller.scrollTop = viewTop + shift;
    if (pinned) toBottom();
  });
  ro.observe(column);

  function render(w) {
    fill(w.el, w.item, env);
    w.rendered = true;
    w.el.style.minHeight = '';
    w.el.classList.remove('is-holder');
  }

  function drop(w) {
    // Never pull the floor from under the user: keep what has focus, what
    // they are typing into, and what is streaming a live log.
    if (w.el.contains(document.activeElement) || w.el.querySelector('.gcard-tail, textarea')) return;
    const height = w.el.offsetHeight;
    for (const c of w.el.querySelectorAll('.gcard')) { if (c.cleanup) c.cleanup(); }
    w.el.style.minHeight = `${height}px`;
    w.el.replaceChildren();
    w.el.classList.add('is-holder');
    delete w.el.dataset.item;
    w.rendered = false;
  }

  function stamp(holder, item) {
    holder.dataset.type = item.type;
    const kind = holderKind(item);
    if (kind) holder.dataset.kind = kind; else delete holder.dataset.kind;
  }

  function makeHolder(item, eager) {
    const holder = h('div', { class: 'tl-item is-holder', dataset: { key: item.key } });
    stamp(holder, item);
    holder.style.minHeight = `${estimate(item)}px`;
    const w = { el: holder, item, rendered: false, h: 0 };
    holders.set(item.key, w);
    io.observe(holder);
    if (!NATIVE_ANCHOR) ro.observe(holder);
    if (eager) render(w);
    return w;
  }

  function sync() {
    const items = tl.items;
    const changed = tl.takeChanged();
    const sameStart = items.length > 0 && items[0].key === firstKey && items.length >= synced;
    if (!sameStart) {
      // A page was added above, or the timeline was rebuilt: place every
      // holder, reusing the ones that exist.
      const live = new Set();
      let prev = null;
      for (const item of items) {
        live.add(item.key);
        let w = holders.get(item.key);
        if (!w) w = makeHolder(item, false);
        else {
          // The rebuild made new item objects; in-place updaters hold the old ones.
          w.item = item;
          stamp(w.el, item);
          if (w.rendered) { delete w.el.dataset.item; fill(w.el, item, env); }
        }
        const want = prev ? prev.nextSibling : list.firstChild;
        if (want !== w.el) list.insertBefore(w.el, want);
        prev = w.el;
      }
      for (const [key, w] of holders) {
        if (live.has(key)) continue;
        io.unobserve(w.el);
        ro.unobserve(w.el);
        w.el.remove();
        holders.delete(key);
      }
    } else {
      for (const key of changed) {
        const w = holders.get(key);
        if (w && w.rendered) fill(w.el, w.item, env);
        else if (w) stamp(w.el, w.item);
      }
      for (let i = synced; i < items.length; i++) {
        // At the end of the conversation the new item is what the user is
        // watching: build it at once so there is no blank frame.
        const w = makeHolder(items[i], pinned || i >= items.length - 3);
        list.append(w.el);
        if (!pinned) unseen++;
      }
    }
    firstKey = items.length ? items[0].key : '';
    synced = items.length;
    paintTop();
    paintStream();
    paintJump();
    if (query) runSearch(false);
    if (pinned) toBottom();
  }

  // Redraw the cards whose outside data (jobs, questions …) changed.
  function refreshDeps() {
    for (const w of holders.values()) {
      if (!w.rendered || w.item.type !== 'tool') continue;
      if (w.el.dataset.sig !== depSignature(w.item, model)) fill(w.el, w.item, env);
    }
  }

  // -------------------------------------------------------------- top area

  function paintTop() {
    if (!tl.items.length && !tl.stream.text && !tl.stream.tool) {
      mount(top, empty('message', 'Awaiting instruction', 'Tell the agent what you want done. It works in the background and files a question if it needs a decision.'));
      return;
    }
    if (model.hasEarlier.value) {
      const btn = h('button', { class: 'btn btn-sm btn-ghost', type: 'button', onclick: () => loadEarlier() }, icon('history'), 'Load earlier messages');
      mount(top, model.loadingEarlier.value ? h('div', { class: 'tl-loading' }, spinner(), 'Loading earlier messages…') : btn);
    } else {
      const sess = model.session.value;
      mount(top, sess ? startPhoto(sess.id) : null, h('div', { class: 'divider' }, icon('play'), `Session started${sess ? ' ' + fmtTime(sess.created_at) : ''}`));
    }
  }

  async function loadEarlier() {
    if (model.loadingEarlier.value || !model.hasEarlier.value) return;
    const before = scroller.scrollHeight;
    const topBefore = scroller.scrollTop;
    // The browser's own anchoring does not act at offset 0 and would add to
    // ours elsewhere, so it is off for this one adjustment.
    scroller.style.overflowAnchor = 'none';
    paintTop();
    try {
      const loading = model.loadEarlier();
      paintTop();
      await loading;
    } catch (err) {
      toastError(err);
    }
    // sync() ran through the model's change signal before this continues.
    await Promise.resolve();
    scroller.scrollTop = topBefore + (scroller.scrollHeight - before);
    scroller.style.overflowAnchor = '';
    paintTop();
  }

  // ---------------------------------------------------------- scroll state

  function toBottom() {
    scroller.scrollTop = scroller.scrollHeight;
  }

  function paintJump() {
    jump.hidden = pinned;
    jump.querySelector('span').textContent = unseen ? `${unseen} new` : tl.stream.text || model.session.value?.state === 'running' ? 'Follow live' : 'Jump to latest';
    jump.classList.toggle('has-new', unseen > 0);
  }

  // Only the user moving up lets go of the end: content that grows under a
  // pinned view also leaves it "not at the end" for a moment.
  let lastTop = 0;
  s.listen(scroller, 'scroll', () => {
    const atEnd = nearBottom(scroller, 70);
    const movedUp = scroller.scrollTop < lastTop - 4;
    lastTop = scroller.scrollTop;
    const next = atEnd ? true : movedUp ? false : pinned;
    if (next !== pinned) {
      pinned = next;
      if (pinned) unseen = 0;
      paintJump();
    }
    if (scroller.scrollTop < 700 && model.hasEarlier.value && !model.loadingEarlier.value && synced) loadEarlier();
  }, { passive: true });
  jump.addEventListener('click', () => { pinned = true; unseen = 0; toBottom(); paintJump(); });

  function scrollToKey(key, { block = 'start' } = {}) {
    const w = holders.get(key);
    if (!w) return false;
    pinned = false;
    if (!w.rendered) render(w);
    const go = () => w.el.scrollIntoView({ block, behavior: 'auto' });
    go();
    // Holders around it take their real height once built; settle again.
    requestAnimationFrame(() => { go(); requestAnimationFrame(go); });
    w.el.classList.add('is-target');
    setTimeout(() => w.el.classList.remove('is-target'), 1600);
    paintJump();
    return true;
  }

  // --------------------------------------------------------------- stream

  let shown = 0;
  let raf = 0;
  let lastPaint = 0;
  let streamBox = null;
  let thinkBox = null;
  let toolBox = null;

  function paintStream() {
    const { text, thinking, tool } = tl.stream;
    if (!text && !thinking && !tool) {
      if (!streamEl.hidden) { streamEl.hidden = true; streamEl.replaceChildren(); }
      shown = 0; streamBox = null; thinkBox = null; toolBox = null;
      if (raf) { cancelAnimationFrame(raf); raf = 0; }
      return;
    }
    streamEl.hidden = false;
    // A tool call being written is named, never spelled out: its input is
    // JSON in fragments, and the finished call follows as a step.
    if (tool) {
      if (!toolBox) toolBox = h('div', { class: 'tl-preparing' }, h('span', { class: 'orbit is-live' }), h('span'));
      toolBox.lastChild.textContent = preparing(tool.name) + '…';
      if (toolBox.parentNode !== streamEl) streamEl.append(toolBox);
    } else if (toolBox) { toolBox.remove(); toolBox = null; }
    if (!text && !thinking) {
      if (streamBox || thinkBox) { streamEl.replaceChildren(toolBox); streamBox = null; thinkBox = null; shown = 0; }
      return;
    }
    if (thinking && !text) {
      if (!thinkBox) {
        thinkBox = h('div', { class: 'thinking is-live' }, h('div', { class: 'thinking-live-head' }, h('span', { class: 'orbit is-live' }), 'Thinking'), h('div', { class: 'thinking-live-text' }));
        streamEl.replaceChildren(thinkBox);
        if (toolBox) streamEl.append(toolBox);
        streamBox = null;
      }
      // The tail of the thought is what is being written; show that.
      thinkBox.lastChild.textContent = thinking.length > 320 ? '…' + thinking.slice(-320) : thinking;
      return;
    }
    if (!streamBox) {
      streamBox = markdown('', { cls: 'md is-streaming' });
      streamEl.replaceChildren(h('div', { class: 'msg msg-assistant' }, streamBox));
      if (toolBox) streamEl.append(toolBox);
      thinkBox = null;
      shown = 0;
    }
    if (reducedMotion()) { shown = text.length; setMarkdown(streamBox, text); return; }
    if (!raf) raf = requestAnimationFrame(typeStep);
  }

  // Reveals the buffered text a little faster than it arrives, so the
  // display glides instead of jumping in network-sized pieces.
  function typeStep(now) {
    raf = 0;
    const text = tl.stream.text;
    if (!streamBox || !text) return;
    if (shown < text.length) {
      shown = Math.min(text.length, shown + Math.max(2, Math.ceil((text.length - shown) * 0.22)));
      if (now - lastPaint > 48 || shown === text.length) {
        lastPaint = now;
        setMarkdown(streamBox, text.slice(0, shown));
      }
      raf = requestAnimationFrame(typeStep);
    } else if (now - lastPaint > 0 && streamBox.dataset.len !== String(shown)) {
      streamBox.dataset.len = String(shown);
      setMarkdown(streamBox, text);
    }
  }

  // --------------------------------------------------------------- search

  function paintHighlights() {
    if (!HIGHLIGHTS) return;
    if (!query) { CSS.highlights.delete('tl-search'); return; }
    const q = query.toLowerCase();
    const ranges = [];
    for (const key of hits) {
      const w = holders.get(key);
      if (!w || !w.rendered) continue;
      const walker = document.createTreeWalker(w.el, NodeFilter.SHOW_TEXT);
      for (let node = walker.nextNode(); node; node = walker.nextNode()) {
        const lower = node.nodeValue.toLowerCase();
        for (let i = lower.indexOf(q); i >= 0; i = lower.indexOf(q, i + q.length)) {
          const r = new Range();
          r.setStart(node, i);
          r.setEnd(node, i + q.length);
          ranges.push(r);
        }
      }
    }
    CSS.highlights.set('tl-search', new Highlight(...ranges));
  }

  function runSearch(move) {
    const prevKey = hits[hitIndex];
    hits = search(tl, query);
    for (const w of holders.values()) w.el.classList.toggle('is-hit', false);
    for (const key of hits) holders.get(key)?.el.classList.add('is-hit');
    if (!hits.length) hitIndex = -1;
    else if (move) hitIndex = hits.length - 1; // start from the latest
    else hitIndex = Math.max(0, hits.indexOf(prevKey));
    if (move && hits.length) showHit();
    paintHighlights();
  }

  function showHit() {
    const key = hits[hitIndex];
    const w = holders.get(key);
    if (!w) return;
    // A hit inside a collapsed tool call is only visible when it is open.
    if (w.item.type === 'tool' || w.item.type === 'thinking' || w.item.type === 'steps') {
      if (model.open.get(key) !== true) { model.open.set(key, true); if (w.rendered) { delete w.el.dataset.item; fill(w.el, w.item, env); } }
    }
    for (const x of holders.values()) x.el.classList.remove('is-current');
    scrollToKey(key, { block: 'center' });
    w.el.classList.add('is-current');
    requestAnimationFrame(paintHighlights);
  }

  // ----------------------------------------------------------------- wire

  s.on(model.changed, sync);
  s.on(model.streamed, () => { paintStream(); if (pinned) toBottom(); });
  s.on(model.hasEarlier, paintTop);
  s.on(model.loadingEarlier, paintTop);
  for (const sig of [model.jobs, model.questions, model.answersRead, model.previews, model.deployments, model.artifacts, model.pr]) s.on(sig, refreshDeps);
  s.add(() => {
    io.disconnect();
    ro.disconnect();
    if (raf) cancelAnimationFrame(raf);
    if (HIGHLIGHTS) CSS.highlights.delete('tl-search');
    for (const w of holders.values()) for (const c of w.el.querySelectorAll('.gcard')) { if (c.cleanup) c.cleanup(); }
  });

  sync();

  return {
    el,
    scroller,
    scrollToKey,
    toBottom: () => { pinned = true; unseen = 0; toBottom(); paintJump(); },
    isPinned: () => pinned,
    /** Sets the search text; returns {count, index}. */
    setQuery(q) {
      query = q.trim();
      el.classList.toggle('is-searching', !!query);
      if (!query) {
        hits = []; hitIndex = -1;
        for (const w of holders.values()) w.el.classList.remove('is-hit', 'is-current');
        paintHighlights();
      } else runSearch(true);
      return { count: hits.length, index: hitIndex };
    },
    stepHit(dir) {
      if (!hits.length) return { count: 0, index: -1 };
      hitIndex = (hitIndex + dir + hits.length) % hits.length;
      showHit();
      return { count: hits.length, index: hitIndex };
    },
    hitState: () => ({ count: hits.length, index: hitIndex }),
    /** Moves to the previous/next user turn relative to the viewport. */
    stepTurn(dir) {
      const viewTop = scroller.scrollTop;
      const turns = tl.turns.map((t) => ({ t, w: holders.get(t.key) })).filter((x) => x.w);
      if (!turns.length) return;
      let target;
      if (dir > 0) target = turns.find((x) => x.w.el.offsetTop > viewTop + 8);
      else target = [...turns].reverse().find((x) => x.w.el.offsetTop < viewTop - 8);
      if (target) scrollToKey(target.t.key);
      else if (dir > 0) { pinned = true; toBottom(); paintJump(); }
    },
    dispose: () => s.dispose(),
  };
}
