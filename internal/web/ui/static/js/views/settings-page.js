// The frame of the two settings screens (views/profile.js, views/settings.js):
// one page of sections, with links to each (/profile#notifications).

import { h, icon, mount as fill } from '../core/dom.js';
import { scope } from '../core/store.js';
import { major, pageHead } from '../ui/kit.js';

/** Rows in one box. */
export const group = (...rows) => h('div', { class: 'list boxed st-group' }, rows);

/**
 * @param {{path: string, title: string, sub: any, sections: {id, label, icon}[], build: Object<string, (s) => Element>}} page
 *   build makes the section of each id; its element carries that id.
 */
export function settingsPage(root, ctx, { path, title, sub, sections, build }) {
  const s = scope();
  ctx.setTitle(title);
  fill(root, h('div', { class: 'page' },
    h('div', { class: 'page-inner narrow st-page' },
      pageHead(title, { sub }),
      h('nav', { class: 'st-nav', aria: { label: 'Sections' } },
        sections.map((x) => h('a', { class: 'chip', href: `${path}#${x.id}` }, icon(x.icon), h('span', { class: 'chip-label' }, major(x.label))))),
      sections.map((x) => build[x.id](s)))));

  const toHash = (smooth) => {
    const id = location.hash.slice(1);
    const el = sections.some((x) => x.id === id) ? document.getElementById(id) : null;
    if (el) el.scrollIntoView({ block: 'start', behavior: smooth ? 'smooth' : 'auto' });
  };
  // After the first layout, so the section is where it will stay.
  requestAnimationFrame(() => toHash(false));
  // Sections above it load their content later and push it down: follow it
  // until the user moves, or for a few seconds.
  const inner = root.querySelector('.st-page');
  if (location.hash && typeof ResizeObserver === 'function') {
    const follow = new ResizeObserver(() => toHash(false));
    const stop = () => follow.disconnect();
    follow.observe(inner);
    for (const ev of ['wheel', 'touchstart', 'pointerdown', 'keydown']) s.listen(window, ev, stop, { passive: true });
    const t = setTimeout(stop, 3000);
    s.add(() => { clearTimeout(t); stop(); });
  }

  return { update: () => toHash(true), dispose: () => s.dispose() };
}
