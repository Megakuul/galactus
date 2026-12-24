// Global keyboard shortcuts and the sheet that lists them. Single keys only
// act when no text field has focus and no dialog is open; "g" then a letter
// goes to a screen.

import { h, modalsAside } from '../core/dom.js';
import { can } from '../core/me.js';
import { sheet } from './kit.js';

const mac = typeof navigator !== 'undefined' && /Mac|iPhone|iPad/.test(navigator.platform || navigator.userAgent);
const MOD = mac ? '⌘' : 'Ctrl';

const GROUPS = [
  ['Everywhere', [
    [[MOD, 'K'], 'Search and commands'],
    [['C'], 'New session'],
    [['Q'], 'Ask about a project'],
    [['N'], 'Notifications'],
    [['?'], 'This list'],
    [['Esc'], 'Close a sheet or panel'],
  ]],
  ['Go to', [
    [['G', 'H'], 'Home'],
    [['G', 'S'], 'Agents'],
    [['G', 'P'], 'Projects'],
    [['G', 'F'], 'Fleet'],
    [['G', 'D'], 'Deploy', 'instance.manage'],
    [['G', 'A'], 'Accounts'],
    [['G', 'M'], 'Profile'],
    [['G', ','], 'Settings', 'settings.manage'],
  ]],
  ['In a session', [
    [['/'], 'Focus the message box'],
    [[MOD, '↵'], 'Send'],
    [['Esc'], 'Interrupt (when the box is empty and focused)'],
    [[MOD, 'F'], 'Search this session'],
    [['J'], 'Next turn'],
    [['K'], 'Previous turn'],
    [['E'], 'Jump to latest'],
    [['I'], 'Toggle the context panel'],
    [['O'], 'Turn outline'],
    [['T'], 'Open the terminal'],
  ]],
  ['In a terminal', [
    [['Ctrl', 'Shift', 'C'], 'Copy the selection'],
  ]],
];

export function openShortcuts() {
  return sheet({ title: 'Keyboard shortcuts', size: 'wide', focus: false }, () => h('div', { class: 'shortcuts' }, GROUPS.map(([name, rows]) =>
    h('div', null, h('div', { class: 'label' }, name), rows.filter(([, , needs]) => !needs || can(needs)).map(([keys, what]) =>
      h('div', { class: 'shortcut' }, h('span', null, what), h('span', { class: 'keys' }, keys.map((k, i) => [i > 0 && keys[0] === 'G' ? 'then' : null, h('span', { class: 'kbd' }, k)]))))))));
}

const typing = (el) => el && (el.tagName === 'INPUT' || el.tagName === 'TEXTAREA' || el.tagName === 'SELECT' || el.isContentEditable || el.closest?.('.xterm'));

/** Per-screen single-key shortcuts register here and are removed on dispose. */
const local = new Map();
export function screenKeys(map) {
  for (const [k, fn] of Object.entries(map)) local.set(k, fn);
  return () => { for (const k of Object.keys(map)) local.delete(k); };
}

export function bindShortcuts({ isActive, go, palette, newSession, notifications, chat, help }) {
  let gAt = 0;
  document.addEventListener('keydown', (e) => {
    if (!isActive()) return;
    const mod = e.ctrlKey || e.metaKey;
    if (mod && !e.shiftKey && !e.altKey && e.key.toLowerCase() === 'k') { e.preventDefault(); palette(); return; }
    if (mod && !e.shiftKey && !e.altKey && e.key.toLowerCase() === 'f' && local.has('mod+f')) { e.preventDefault(); local.get('mod+f')(e); return; }
    if (mod || e.altKey) return;
    if (typing(e.target) || document.querySelector('dialog[open]') || modalsAside()) return;
    const key = e.key.length === 1 ? e.key.toLowerCase() : e.key;
    if (Date.now() - gAt < 1200) {
      gAt = 0;
      e.preventDefault();
      go(key);
      return;
    }
    if (key === 'g') { gAt = Date.now(); return; }
    if (key === '?') { e.preventDefault(); help(); return; }
    if (local.has(key)) { e.preventDefault(); local.get(key)(e); return; }
    if (key === 'c') { e.preventDefault(); newSession(); return; }
    if (key === 'n') { e.preventDefault(); notifications(); return; }
    if (key === 'q') { e.preventDefault(); chat(); }
  });
}
