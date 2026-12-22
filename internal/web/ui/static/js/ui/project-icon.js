// The project mark: a project's own icon, or its initials on a tinted tile.
//
// The icon comes from the project's repository (GET /projects/{id}/icon).
// Like a node's screenshot it has to be fetched and shown from a blob: URL;
// the API refuses an <img> that points at it. `project.icon` is the version
// of the image, empty for a project without one.

import { h } from '../core/dom.js';
import * as api from '../core/api.js';
import * as data from '../core/data.js';
import { projectInitials, projectHue } from '../lib/project.js';

const SIZE_CLASS = { 16: 'pmark-2xs', 20: 'pmark-xs', 24: 'pmark-sm', 32: null, 40: 'pmark-lg' };

// How long a failed load is remembered before the next mark tries again, and
// how long a replaced blob: URL stays valid for images still loading from it.
const RETRY_MS = 30000;
const REVOKE_MS = 10000;

// One blob: URL per project: {version, url: Promise<string>, ready: string}.
const cache = new Map();

function load(project) {
  const hit = cache.get(project.id);
  if (hit && hit.version === project.icon) return hit;
  const entry = { version: project.icon, ready: '', url: null };
  entry.url = api.projects.icon(project.id, project.icon).then((blob) => {
    entry.ready = URL.createObjectURL(blob);
    return entry.ready;
  });
  // A failed load is forgotten after a while, so that a later mark asks again.
  entry.url.catch(() => setTimeout(() => { if (cache.get(project.id) === entry) cache.delete(project.id); }, RETRY_MS));
  cache.set(project.id, entry);
  // The replaced image: one that is already shown keeps its pixels when its
  // URL goes, and one still loading from it gets the time to finish.
  if (hit) hit.url.then((url) => setTimeout(() => URL.revokeObjectURL(url), REVOKE_MS), () => {});
  return entry;
}

/**
 * The mark of a project, to stand next to its name (it is decorative and
 * hidden from assistive technology). Shows the project's icon when
 * `project.icon` is set, and otherwise, while it loads and when it fails,
 * the project's initials on a tile whose colour is derived from the
 * project's ID.
 *
 * @param {{id: string, name: string, icon?: string}} project
 * @param {{size?: 16|20|24|32|40}} [opts] edge in px, 32 by default
 * @returns {HTMLElement}
 */
export function projectMark(project, { size = 32 } = {}) {
  const p = project || {};
  const el = h('span', { class: ['pmark', SIZE_CLASS[size]], 'aria-hidden': 'true' }, projectInitials(p.name, size < 24 ? 1 : 2));
  el.style.setProperty('--pm-hue', String(projectHue(p.id || p.name)));
  if (!p.id || !p.icon) return el;
  const show = (url) => {
    const img = h('img', { class: 'pmark-img', alt: '', decoding: 'async', draggable: 'false' });
    // The tile changes only once the image is known to be one.
    img.addEventListener('load', () => { el.classList.add('has-icon'); el.replaceChildren(img); }, { once: true });
    img.src = url;
  };
  const entry = load(p);
  if (entry.ready) show(entry.ready); else entry.url.then(show, () => {});
  return el;
}

/**
 * A project's mark and name in one line, for places that name the project of
 * something else (a session row, a card's footer). For an ID that names no
 * known project it is the plain text `data.projectName` gives.
 *
 * @param {string} projectID
 * @param {{size?: 16|20|24|32|40}} [opts] 16 by default
 * @returns {HTMLElement}
 */
export function projectRef(projectID, { size = 16 } = {}) {
  const project = projectID ? data.projects.get(projectID) : null;
  return h('span', { class: 'pref' }, project ? projectMark(project, { size }) : null, data.projectName(projectID));
}

/** What a view puts in a row's signature so the mark follows the project. */
export const projectSig = (projectID) => `${data.projectName(projectID)}#${(projectID && data.projects.get(projectID)?.icon) || ''}`;
