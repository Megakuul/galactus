// The frame of the two settings screens (views/profile.js, views/settings.js):
// one page of sections, with links to each (/profile#notifications).

import { h, icon, mount as fill } from '../core/dom.js';
import { scope } from '../core/store.js';
import { pageHead } from '../ui/kit.js';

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
        sections.map((x) => h('a', { class: 'chip', href: `${path}#${x.id}` }, icon(x.icon), x.label))),
      sections.map((x) => build[x.id](s)))));

  const toHash = (smooth) => {
    const id = location.hash.slice(1);
    const el = sections.some((x) => x.id === id) ? document.getElementById(id) : null;
    if (el) el.scrollIntoView({ block: 'start', behavior: smooth ? 'smooth' : 'auto' });
  };
  // After the first layout, so the section is where it will stay.
  requestAnimationFrame(() => toHash(false));

  return { update: () => toHash(true), dispose: () => s.dispose() };
}
