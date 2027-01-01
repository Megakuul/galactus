// The photographs of Barack Obama: which one stands where. They are in
// static/photos, made by tools/photos.py; internal/web/VENDORED.md lists their
// sources. What a screen shows is chosen here and nowhere else, so that no two
// neighbours show the same one.

import { h } from '../core/dom.js';

const WIDE = new Set(['feet', 'pirate', 'mic-drop', 'scale', 'hush', 'biden', 'arms', 'run', 'peek', 'under-desk', 'football', 'punch', 'golf', 'facepalm']);
const TALL = new Set(['facepalm', 'not-impressed', 'pint']);
// Those with a head large enough for a small round picture.
const FACES = ['koala', 'feet', 'pirate-laugh', 'mic-drop', 'hush', 'biden', 'arms', 'peek', 'facepalm', 'not-impressed', 'pint', 'spider', 'tan-suit', 'putt', 'cheers', 'scale', 'pirate', 'portrait'];

/** Where a photograph is: as a card, 'wide', 'tall' or only the 'face'. A size
 *  it does not have falls back to the card. */
export function photoURL(name, size = '') {
  const has = size === 'wide' ? WIDE.has(name) : size === 'tall' ? TALL.has(name) : size === 'face';
  return new URL(`../../photos/${name}${has ? `-${size}` : ''}.webp`, import.meta.url).href;
}

const picture = (src, cls, width, height) => h('img', { class: cls, src, alt: '', width, height, decoding: 'async', draggable: 'false' });

/** His head in a circle. */
export const face = (name, cls) => picture(photoURL(name, 'face'), ['face', cls], 96, 96);

/** A photograph as a card. */
export const photo = (name, cls) => picture(photoURL(name), ['photo', cls], 480, 320);

const pick = (list, word) => {
  // These two numbers give the titles of one page different heads.
  let n = 35;
  for (const c of String(word)) n = (Math.imul(n, 41) + c.codePointAt(0)) >>> 0;
  return list[n % list.length];
};

/** The head that goes with a title: always the same one for the same words. */
export const faceOf = (word) => pick(FACES, word);

// ---------------------------------------------------------------- screens

// cover: at the top of the page. side: at the top of the list beside it. end:
// under the last thing on the page. full and tall: the whole screen, on a
// display and on a phone. y: the part of the cover that stays in view, in
// percent from its top.
const SCREENS = {
  home: { cover: 'feet', y: 46, end: 'koala' },
  sessions: { cover: 'pirate', side: 'pirate-laugh', y: 20 },
  projects: { cover: 'peek', y: 6, end: 'cheers' },
  nodes: { cover: 'run', side: 'golf', y: 60, end: 'hoops' },
  node: { cover: 'scale', side: 'golf', y: 5, end: 'hoops' },
  deploy: { cover: 'mic-drop', y: 0, end: 'lightsaber' },
  accounts: { cover: 'hush', y: 5, end: 'spider' },
  profile: { cover: 'arms', y: 8, end: 'tan-suit' },
  settings: { cover: 'under-desk', y: 60, end: 'putt' },
  login: { full: 'biden', tall: 'pint' },
  lost: { full: 'facepalm', tall: 'facepalm' },
};
// A project keeps the same one; there are four of them.
const PROJECT = [
  { cover: 'football', y: 80, end: 'koala' },
  { cover: 'golf', y: 90, end: 'spider' },
  { cover: 'punch', y: 50, end: 'hoops' },
  { cover: 'lightsaber', y: 14, end: 'crowd' },
];

export const screenPhotos = (screen, id) => (screen === 'project' ? pick(PROJECT, id) : SCREENS[screen]) || {};

// ----------------------------------------------------------- empty states

// By the icon the empty state names.
const EMPTY = {
  projects: 'koala', agents: 'pirate-laugh', fleet: 'run', production: 'scale', filter: 'under-desk', search: 'under-desk',
  accounts: 'hush', key: 'hush', shield: 'arms', lock: 'not-impressed', terminal: 'facepalm', rocket: 'mic-drop', layers: 'putt',
  history: 'hoops', 'circle-check': 'spider', pr: 'punch', message: 'cheers', bell: 'golf', bulb: 'lightsaber', archive: 'tan-suit',
  display: 'peek', file: 'not-impressed',
};

export const emptyPhoto = (ic) => photo(EMPTY[ic] || 'portrait', 'empty-photo');

// Where a conversation starts.
const START = ['cheers', 'putt', 'spider', 'koala', 'crowd', 'hoops', 'tan-suit', 'football', 'punch', 'lightsaber'];
export const startPhoto = (id) => photo(pick(START, id), 'start-photo');

// ------------------------------------------------------------ small words

const TONE = { ok: 'pint', danger: 'facepalm', warning: 'not-impressed', attention: 'hush', info: 'biden' };
export const toneFace = (tone) => face(TONE[tone] || TONE.info);
