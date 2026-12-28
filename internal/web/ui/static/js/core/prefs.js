// What only this browser knows: appearance, quick prompts, drafts. What was
// seen is in core/seen.js, for all devices of a person. Each preference is a
// signal persisted to localStorage; private windows may throw there, and then
// the app simply forgets when it is closed.

import { signal } from './store.js';

const PREFIX = 'galactus.';

function read(key, fallback) {
  try {
    const v = localStorage.getItem(PREFIX + key);
    return v == null ? fallback : JSON.parse(v);
  } catch { return fallback; }
}

function write(key, value) {
  try {
    if (value === undefined || value === null) localStorage.removeItem(PREFIX + key);
    else localStorage.setItem(PREFIX + key, JSON.stringify(value));
  } catch { /* not persisted */ }
}

const cache = new Map();

/** A persisted signal. The same key always returns the same signal. */
export function pref(key, fallback) {
  if (cache.has(key)) return cache.get(key);
  const sig = signal(read(key, fallback));
  sig.subscribe((v) => write(key, v));
  cache.set(key, sig);
  return sig;
}

export const theme = pref('theme', 'system');       // system | light | dark
export const density = pref('density', 'comfortable'); // comfortable | compact
export const termFontSize = pref('term.font', 0);    // 0 = automatic
// The backdrop (ui/presence.js): full | subtle | off; null = the default for
// this device, which theme.js works out before the first paint.
export const presence = pref('presence', null);
// Interface sounds (ui/sound.js): on or off, the volume 0..1, and whether
// incoming events chime; null = the default for this device (on, off under
// prefers-reduced-motion).
export const sound = pref('sound', true);
export const soundVolume = pref('sound.volume', 0.6);
export const soundEvents = pref('sound.events', null);
// Background sounds (ui/ambience.js): on or off, same default as the chime,
// and their loudness 0..1 relative to the volume.
export const soundAmbience = pref('sound.ambience', null);
export const soundAmbienceVolume = pref('sound.ambience.volume', 0.5);

export const DEFAULT_PROMPTS = [
  { id: 'status', name: 'status', text: 'Summarise where this work stands: what is done, what is left, and anything you need from me.' },
  { id: 'tests', name: 'tests', text: 'Run the full test suite on a node, fix what fails, and report the result.' },
  { id: 'sync', name: 'sync', text: 'Bring this branch up to date with the default branch (fetch, rebase or merge), resolve conflicts carefully, and test only what the merged changes can affect.' },
  { id: 'review', name: 'review', text: 'Review the diff of this branch against the default branch as a strict reviewer. List concrete problems by file and line, then fix them.' },
  { id: 'pr', name: 'pr', text: 'Make sure the work is committed and the memory files are current, then open a pull request with a clear title and description.' },
];
export const quickPrompts = pref('prompts', DEFAULT_PROMPTS);
// Browsers keep the prompts they first saw. This one asked for all tests after
// every merge; whoever changed its words keeps them.
const OLD_SYNC = 'Bring this branch up to date with the default branch (fetch, rebase or merge), resolve conflicts carefully, and run the tests afterwards.';
if (quickPrompts.value.some((p) => p.text === OLD_SYNC)) {
  const text = DEFAULT_PROMPTS.find((p) => p.id === 'sync').text;
  quickPrompts.set(quickPrompts.value.map((p) => (p.text === OLD_SYNC ? { ...p, text } : p)));
}

// Kinds match the "kind" field of the push payload in docs/API.md.
export const NOTIFY_KINDS = [
  { id: 'question', label: 'Questions', hint: 'An agent is blocked on a decision.' },
  { id: 'session', label: 'Sessions', hint: 'A session stopped and cannot go on without you.' },
  { id: 'pull_request', label: 'Shipped work', hint: 'An agent pushed to a default branch or opened a pull request. Only with the switch for what worked.' },
  { id: 'deployment', label: 'Deployments and servers', hint: 'A deployment, a backup or an update failed, a service keeps failing, a server is gone or its disk is full.' },
  { id: 'account', label: 'Accounts', hint: 'An account has lost its login.' },
];
export const notifyKinds = pref('notify.kinds', { question: true, session: true, pull_request: true, deployment: true, account: true });
// Whether toasts (ui/toast.js) and the notification centre (core/data.js) also
// say that something worked. Off: only errors, warnings and notices.
export const toastSuccess = pref('toast.success', false);

/** Drafts are read and written directly: they change on every keystroke. */
export const drafts = {
  get: (id) => read('draft.' + id, ''),
  set: (id, text) => write('draft.' + id, text || null),
};

/** Small per-key store for anything else (collapsed sections, last tab). */
export const ui = {
  get: (key, fallback) => read('ui.' + key, fallback),
  set: (key, value) => write('ui.' + key, value),
};
