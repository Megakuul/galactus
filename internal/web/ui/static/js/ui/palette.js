// Command palette (Ctrl/Cmd-K): jump to any project, session, node, cluster
// or screen, or run an action, by typing a few letters.

import { h, icon, mount } from '../core/dom.js';
import * as data from '../core/data.js';
import * as prefs from '../core/prefs.js';
import { can } from '../core/me.js';
import { rank } from '../lib/fuzzy.js';
import { STATE_LABEL, agentShort, plural } from '../lib/format.js';
import { avatar } from './kit.js';
import { projectMark } from './project-icon.js';
import * as sound from './sound.js';

let openDialog = null;

function go(path) {
  history.pushState(null, '', path);
  window.dispatchEvent(new PopStateEvent('popstate'));
}

function items() {
  const out = [];
  const add = (group, ic, title, sub, run, extra = '') => out.push({ group, icon: ic, title, sub, run, keys: [title, sub || '', extra] });
  if (data.mayStart()) add('Actions', 'plus', 'New session', 'Start an agent on a project', () => import('../views/session/new.js').then((m) => m.openNewSession({}, { navigate: go })));
  if (data.mayNote()) add('Actions', 'bulb', 'Capture an idea', 'Write it down for later', () => import('../views/home.js').then((m) => m.openIdeaCapture()));
  if (data.workable().length) add('Actions', 'question', 'Ask about a project', 'What is going on, what is left', () => import('./chat.js').then((m) => m.openChat()), 'chat btw status');
  if (can('users.manage')) add('Actions', 'user', 'Invite someone', 'Give a person a login', () => go('/settings#users'));
  if (can('nodes.enrol')) add('Actions', 'fleet', 'Add a node', 'Enrol a machine', () => go('/nodes?enrol=1'));
  add('Actions', 'bell', 'Open notifications', '', () => import('./notify.js').then((m) => m.openNotifications()));
  add('Actions', prefs.theme.value === 'light' ? 'moon' : 'sun', 'Switch theme', `Now: ${prefs.theme.value}`, () => {
    const dark = document.documentElement.dataset.theme === 'dark';
    prefs.theme.set(dark ? 'light' : 'dark');
  }, 'dark light appearance');
  add('Actions', 'activity', sound.isOn() ? 'Mute sounds' : 'Unmute sounds', `Interface sounds are ${sound.isOn() ? 'on' : 'off'}`, () => {
    const on = !sound.isOn();
    prefs.sound.set(on);
    // Heard when they come back; this runs inside the gesture that chose it.
    if (on) { sound.unlock(); sound.play('toggle-on'); }
  }, 'audio volume silence quiet');
  add('Actions', 'keyboard', 'Keyboard shortcuts', '', () => import('./shortcuts.js').then((m) => m.openShortcuts()));
  for (const [ic, title, path] of [['home', 'Home', '/'], ['agents', 'Agents', '/sessions'], ['projects', 'Projects', '/projects'], ['fleet', 'Fleet', '/nodes'],
    ['rocket', 'Deploy', '/deploy'], ['history', 'Deployment history', '/deploy?tab=history'], ['key', 'SSH keys', '/deploy?tab=keys'], ['accounts', 'Accounts', '/accounts'], ['user', 'Profile', '/profile'], ['user', 'Users and roles', '/settings#users'], ['shield', 'Security reports', '/settings#guard'], ['settings', 'Settings', '/settings']]) {
    if ((path.startsWith('/deploy') && !can('instance.manage')) || (path.startsWith('/settings') && !can('settings.manage'))) continue;
    add('Go to', ic, title, '', () => go(path));
  }
  for (const s of data.sessions.value) {
    add('Sessions', 'agents', data.sessionTitle(s), `${data.projectName(s.project_id)} · ${agentShort(s.agent)} · ${STATE_LABEL[s.state] || s.state}`, () => go(`/sessions/${s.id}`), s.branch || '');
    Object.assign(out[out.length - 1], { agent: s.agent, closed: s.state === 'closed' });
  }
  for (const p of data.projects.value) {
    if (p.archived) continue;
    add('Projects', 'projects', p.name, p.github_repo || p.slug, () => go(`/projects/${p.id}`), p.slug);
    out[out.length - 1].project = p;
  }
  for (const n of data.nodes.value) add('Nodes', 'fleet', n.name, `${n.capabilities?.os || ''} ${n.capabilities?.arch || ''} · ${n.online ? 'online' : 'offline'}`, () => go(`/nodes/${n.id}`));
  for (const c of data.clusters.value) add('Clusters', 'layers', c.name, `cluster · ${plural(c.machines.length, 'server')}`, () => go(`/deploy?cluster=${encodeURIComponent(c.id)}`));
  return out;
}

function marked(text, ranges) {
  if (!ranges || !ranges.length) return text;
  const out = [];
  let i = 0;
  for (const [a, b] of ranges) {
    if (a > i) out.push(text.slice(i, a));
    out.push(h('mark', null, text.slice(a, b)));
    i = b;
  }
  out.push(text.slice(i));
  return out;
}

export function openPalette() {
  if (openDialog) { openDialog.querySelector('input').focus(); return; }
  // Jump targets need the collections; they fill in as they arrive.
  data.need('sessions', 'projects', 'nodes', 'clusters').then(() => { if (openDialog) draw(); }).catch(() => {});

  const input = h('input', { type: 'text', placeholder: 'Jump to or run…', autocomplete: 'off', autocapitalize: 'off', spellcheck: 'false', role: 'combobox', aria: { label: 'Search projects, sessions, nodes and actions', expanded: 'true', controls: 'palette-list', autocomplete: 'list' } });
  const list = h('div', { class: 'palette-list', id: 'palette-list', role: 'listbox' });
  const dlg = h('dialog', { class: 'palette', aria: { label: 'Command palette' } },
    h('div', { class: 'palette-input' }, icon('search'), input, h('span', { class: 'kbd' }, 'esc')),
    list,
    h('div', { class: 'palette-foot' }, h('span', null, h('span', { class: 'kbd' }, '↑'), h('span', { class: 'kbd' }, '↓'), 'move'), h('span', null, h('span', { class: 'kbd' }, '↵'), 'open')));
  let shown = [];
  let sel = 0;

  const select = (i) => {
    sel = Math.max(0, Math.min(shown.length - 1, i));
    list.querySelectorAll('.palette-item').forEach((el, idx) => {
      el.setAttribute('aria-selected', String(idx === sel));
      if (idx === sel) { el.scrollIntoView({ block: 'nearest' }); input.setAttribute('aria-activedescendant', el.id); }
    });
  };
  const run = (it) => { dlg.close(); it.run(); };
  function draw() {
    const q = input.value.trim();
    // Closed sessions are found when asked for, below everything else.
    const all = items().filter((it) => q || !it.closed);
    const ranked = rank(q, all, (it) => it.keys, q ? 40 : 200, (it) => it.closed);
    // Without a query show a useful start: actions, screens, live sessions.
    shown = q ? ranked : ranked.filter((r) => r.item.group !== 'Nodes' && r.item.group !== 'Clusters').slice(0, 30);
    list.replaceChildren();
    if (!shown.length) { mount(list, h('div', { class: 'empty compact' }, h('div', { class: 'empty-title' }, 'No match'), h('p', { class: 'empty-text' }, 'Try the name of a project, session, node or screen.'))); return; }
    let group = '';
    shown.forEach((r, idx) => {
      if (!q && r.item.group !== group) { group = r.item.group; list.append(h('div', { class: 'palette-group label' }, group)); }
      const el = h('button', { class: 'palette-item', type: 'button', role: 'option', id: `pal-${idx}` }, r.item.agent ? avatar(r.item.agent, { size: 20 }) : r.item.project ? projectMark(r.item.project, { size: 20 }) : icon(r.item.icon),
        h('span', { class: 'grow truncate' }, marked(r.item.title, r.ranges)),
        r.item.sub ? h('span', { class: 'faint xs truncate' }, q ? `${r.item.group} · ${r.item.sub}` : r.item.sub) : q ? h('span', { class: 'faint xs' }, r.item.group) : null);
      el.addEventListener('click', () => run(r.item));
      el.addEventListener('pointermove', () => { if (sel !== idx) select(idx); });
      list.append(el);
    });
    select(0);
  }
  input.addEventListener('input', draw);
  input.addEventListener('keydown', (e) => {
    if (e.key === 'ArrowDown') { e.preventDefault(); select(sel + 1); }
    else if (e.key === 'ArrowUp') { e.preventDefault(); select(sel - 1); }
    else if (e.key === 'Enter') { e.preventDefault(); if (shown[sel]) run(shown[sel].item); }
  });
  dlg.addEventListener('click', (e) => { if (e.target === dlg) dlg.close(); });
  dlg.addEventListener('close', () => { sound.play('close'); dlg.remove(); openDialog = null; });
  document.body.append(dlg);
  openDialog = dlg;
  dlg.showModal();
  sound.play('open');
  draw();
  input.focus();
}
