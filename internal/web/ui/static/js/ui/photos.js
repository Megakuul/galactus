// The photographs of rain frogs: which one stands where. They are in
// static/photos, made by tools/photos.py, which also writes the page that names
// their authors. What a screen shows is chosen here and nowhere else, so that no
// two neighbours show the same one.

import { h } from '../core/dom.js';
import { sessions } from '../core/data.js';
import { pref } from '../core/prefs.js';
import { allot, hash } from '../lib/frogs.js';

const WIDE = new Set(['moss', 'copper', 'dusk', 'stripes', 'earth', 'night', 'desert', 'dune', 'namaqua', 'clay', 'shore', 'bark', 'forest', 'rust', 'garden', 'burrow', 'ombela', 'pale', 'slope']);
const TALL = new Set(['dusk', 'burrow']);
const FACES = ['moss', 'umber', 'elder', 'stripes', 'earth', 'dune', 'copper', 'watch', 'sand', 'dusk', 'namaqua', 'litter', 'granite', 'charcoal', 'clay', 'moon', 'shore', 'grass', 'ember', 'gravel', 'pale', 'terracotta', 'olive', 'forest', 'desert', 'ombela', 'night', 'garden', 'ridge', 'rust', 'hill', 'bark', 'slope', 'burrow'];

/** Where a photograph is: as a card, 'wide', 'tall' or only the 'face'. A size
 *  it does not have falls back to the card. */
export function photoURL(name, size = '') {
  const has = size === 'wide' ? WIDE.has(name) : size === 'tall' ? TALL.has(name) : size === 'face';
  return new URL(`../../photos/${name}${has ? `-${size}` : ''}.webp`, import.meta.url).href;
}

const picture = (src, cls, width, height) => h('img', { class: cls, src, alt: '', width, height, decoding: 'async', draggable: 'false' });

/** A head in a circle. */
export const face = (name, cls) => picture(photoURL(name, 'face'), ['face', cls], 96, 96);

/** A photograph as a card. */
export const photo = (name, cls) => picture(photoURL(name), ['photo', cls], 480, 320);

const pick = (list, word) => list[hash(word) % list.length];

// ---------------------------------------------------------------- sessions

// Kept in this browser, so that a session keeps its frog when others come and go.
const given = pref('frogs', {});

function frogOf(id) {
  const known = given.value || {};
  if (FACES.includes(known[id])) return known[id];
  if (!sessions.has(id)) return pick(FACES, id);
  const all = allot(FACES, known, sessions.value);
  // Those not loaded at the moment keep theirs; the oldest are forgotten some day.
  given.set(Object.fromEntries(Object.entries({ ...known, ...all }).slice(-500)));
  return all[id];
}

/** Each session is one frog, the same one wherever it is named. */
export const sessionFace = (id) => face(frogOf(id), 'session-face');

/** The same frog in full, where its conversation starts. */
export const startPhoto = (id) => photo(frogOf(id), 'start-photo');

// ---------------------------------------------------------------- screens

// cover: at the top of the page. side: at the top of the list beside it. end:
// under the last thing on the page. full and tall: the whole screen, on a
// display and on a phone. y: the part of the cover that stays in view, in
// percent from its top.
const SCREENS = {
  home: { cover: 'moss', y: 32, end: 'hill' },
  sessions: { cover: 'dusk', side: 'watch', y: 34 },
  projects: { cover: 'earth', y: 28, end: 'elder' },
  nodes: { cover: 'dune', side: 'gravel', y: 44, end: 'rock' },
  node: { cover: 'bark', side: 'gravel', y: 56, end: 'digging' },
  deploy: { cover: 'copper', y: 34, end: 'litter' },
  accounts: { cover: 'desert', y: 38, end: 'umber' },
  profile: { cover: 'shore', y: 52, end: 'moon' },
  settings: { cover: 'stripes', y: 30, end: 'eye' },
  login: { full: 'night', tall: 'dusk' },
  lost: { full: 'burrow', tall: 'burrow' },
};
// A project keeps the same one; there are eight of them.
const PROJECT = [
  { cover: 'forest', y: 42, end: 'terracotta' },
  { cover: 'namaqua', y: 38, end: 'olive' },
  { cover: 'rust', y: 48, end: 'granite' },
  { cover: 'garden', y: 48, end: 'ember' },
  { cover: 'clay', y: 52, end: 'sand' },
  { cover: 'pale', y: 50, end: 'grass' },
  { cover: 'ombela', y: 36, end: 'charcoal' },
  { cover: 'slope', y: 36, end: 'ridge' },
];

export const screenPhotos = (screen, id) => (screen === 'project' ? pick(PROJECT, id) : SCREENS[screen]) || {};

// ----------------------------------------------------------- empty states

// By the icon the empty state names.
const EMPTY = {
  projects: 'hill', agents: 'night', fleet: 'rock', production: 'digging', filter: 'eye', search: 'eye',
  accounts: 'umber', key: 'umber', shield: 'elder', lock: 'burrow', terminal: 'digging', rocket: 'litter', layers: 'granite',
  history: 'slope', 'circle-check': 'moon', pr: 'garden', message: 'sand', bell: 'ridge', bulb: 'olive', archive: 'terracotta',
  display: 'shore', file: 'grass',
};

export const emptyPhoto = (ic) => photo(EMPTY[ic] || 'charcoal', 'empty-photo');
