// The presence: Barack Obama in photographs behind the interface
// (css/presence.css; the rules are in internal/web/DESIGN.md). This module only
// says which photographs the screen in view shows, and lets each one come in
// once it is loaded, so that none builds up line by line. Nothing here runs
// while the user reads.

import { isPhone } from '../core/dom.js';
import * as prefs from '../core/prefs.js';
import { photoURL, screenPhotos } from './photos.js';

export const LEVELS = ['full', 'subtle', 'off'];

const root = document.documentElement;
const el = document.getElementById('presence');
const loaded = new Set();

let at = null; // [screen, id] in view
let started = false;

/** The level in force: the user's choice, or the default for this device. */
export const level = () => (LEVELS.includes(prefs.presence.value) ? prefs.presence.value : root.dataset.presenceAuto || 'full');

/** Hands a photograph to the style sheet as --NAME, and --NAME-in: 1 once it is there. */
function show(name, url) {
  const set = (v) => root.style.setProperty(`--${name}-in`, v);
  root.style.setProperty(`--${name}`, url ? `url("${url}")` : 'none');
  if (!url || loaded.has(url)) { set(url ? '1' : '0'); return; }
  set('0');
  const img = new Image();
  img.onload = () => {
    loaded.add(url);
    if (root.style.getPropertyValue(`--${name}`).includes(url)) set('1');
  };
  img.src = url;
}

/**
 * Where the user is: 'door' (login and first run) and 'lost' (no such screen)
 * are one photograph from edge to edge, 'page' has one at its top and one at
 * its end, and 'work' (a session, a terminal) has none but that of its list.
 */
export function setScene(scene, screen, id) {
  at = [scene, screen, id];
  if (!el) return;
  root.dataset.scene = scene;
  paint();
}

function paint() {
  if (!at || !el) return;
  const [scene, screen, id] = at;
  const off = level() === 'off';
  const phone = isPhone();
  const p = off ? {} : screenPhotos(screen, id);
  const work = scene === 'work';
  const size = phone ? '' : 'wide';
  root.style.setProperty('--cover-y', `${p.y ?? 30}%`);
  root.style.setProperty('--side-y', phone ? 'var(--cover-y)' : '');
  show('cover', !work && p.cover && photoURL(p.cover, size));
  // On a phone the list is the screen, so it gets the better one.
  show('side', p.side && !(work && phone) && photoURL(phone ? p.cover : p.side));
  show('end', !work && p.end && photoURL(p.end));
  show('whole', p.full && (phone ? photoURL(p.tall, 'tall') : photoURL(p.full, 'wide')));
}

/** Starts the presence. Safe to call once at boot; does nothing without the layer. */
export function start() {
  if (started || !el) return;
  started = true;
  prefs.presence.subscribe(() => { root.dataset.presence = level(); paint(); });
  root.dataset.presence = level();
  matchMedia('(max-width: 899px)').addEventListener('change', paint);
  paint();
}
