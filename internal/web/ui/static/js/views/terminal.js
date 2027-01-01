// A terminal over the API's terminal WebSocket: attached to a session's agent
// CLI, or running a CLI's login for an account. Binary frames carry raw bytes
// both ways; a text frame from the browser is a control message (resize).
//
// The emulator (xterm.js, vendored) is loaded only here. If it cannot load,
// the screen says so instead of staying blank.

import { h, icon, mount as fill, setIcon, isPhone, copyText } from '../core/dom.js';
import { scope } from '../core/store.js';
import * as api from '../core/api.js';
import * as data from '../core/data.js';
import * as prefs from '../core/prefs.js';
import { isAdmin } from '../core/me.js';
import { agentLabel } from '../lib/format.js';
import { button, iconButton, pill, note, errorBox, spinner, confirm, toast, avatar } from '../ui/kit.js';

// Settings steps through the same range.
const FONT_MIN = 9;
const FONT_MAX = 20;

const ESC = '\x1b';
// [label, bytes, {repeat, mod, name, icon}]: name is spoken where the label is a glyph or an icon.
const KEYS = [
  ['Esc', ESC], ['Tab', '\t'],
  ['Ctrl', null, { mod: 'ctrl' }], ['Alt', null, { mod: 'alt' }],
  ['', `${ESC}[D`, { repeat: true, name: 'Left', icon: 'chevron-left' }], ['', `${ESC}[B`, { repeat: true, name: 'Down', icon: 'chevron-down' }],
  ['', `${ESC}[A`, { repeat: true, name: 'Up', icon: 'chevron-up' }], ['', `${ESC}[C`, { repeat: true, name: 'Right', icon: 'chevron-right' }],
  ['Home', `${ESC}[H`], ['End', `${ESC}[F`], ['PgUp', `${ESC}[5~`, { repeat: true }], ['PgDn', `${ESC}[6~`, { repeat: true }],
  ['|', '|', { name: 'Pipe' }], ['/', '/', { name: 'Slash' }], ['-', '-', { name: 'Dash' }], ['~', '~', { name: 'Tilde' }],
  ['^C', '\x03', { name: 'Control C' }], ['^D', '\x04', { name: 'Control D' }],
  ['Enter', '\r'],
];

/**
 * Applies sticky modifiers to what a key would send, the way a hardware
 * keyboard does: Ctrl maps a letter to its control code, Alt prefixes Esc,
 * and cursor keys take xterm's modifier parameter.
 */
function withMods(seq, ctrl, alt) {
  if (!ctrl && !alt) return seq;
  const m = 1 + (alt ? 2 : 0) + (ctrl ? 4 : 0);
  let csi = /^\x1b\[([A-DFH])$/.exec(seq);
  if (csi) return `${ESC}[1;${m}${csi[1]}`;
  csi = /^\x1b\[(\d+)~$/.exec(seq);
  if (csi) return `${ESC}[${csi[1]};${m}~`;
  if (seq.length !== 1) return seq;
  let c = seq;
  if (ctrl) {
    const code = c.toUpperCase().charCodeAt(0);
    if (code >= 64 && code <= 95) c = String.fromCharCode(code & 31);
    else if (c === ' ') c = '\x00';
    else if (c === '?') c = '\x7f';
  }
  return alt ? ESC + c : c;
}

/** Ctrl+Shift+C, the copy key of desktop terminals (Ctrl+C has to reach the program). */
const isCopyChord = (e) => e.ctrlKey && e.shiftKey && !e.altKey && !e.metaKey && e.keyCode === 67;

const cssVar = (name) => getComputedStyle(document.documentElement).getPropertyValue(name).trim();

/** xterm colours from the design tokens; ANSI maps as the log view maps it. */
function readTheme() {
  const c = cssVar;
  const base = [c('--text-3'), c('--danger'), c('--ok'), c('--warn'), c('--live'), c('--attention'), c('--syn-type'), c('--text')];
  const names = ['black', 'red', 'green', 'yellow', 'blue', 'magenta', 'cyan', 'white'];
  const theme = {
    background: c('--code-bg'), foreground: c('--text'), cursor: c('--accent'), cursorAccent: c('--code-bg'),
    selectionBackground: c('--accent-line'), selectionInactiveBackground: c('--accent-soft'),
  };
  names.forEach((n, i) => {
    theme[n] = base[i];
    theme[`bright${n[0].toUpperCase()}${n.slice(1)}`] = i === 0 ? c('--text-2') : base[i];
  });
  return theme;
}

const landscapePhone = () => matchMedia('(orientation: landscape) and (max-height: 520px)').matches;
const autoFont = () => (landscapePhone() ? 11 : isPhone() ? 12 : 14);
const fontSize = () => prefs.termFontSize.value || autoFont();

/** How long a lost terminal is connected again by itself, in milliseconds. */
const COME_BACK = 120_000;

const STATUS = {
  loading: ['Loading…', 'muted'],
  connecting: ['Connecting…', 'warning'],
  connected: ['Connected', 'ok'],
  waiting: ['Reconnecting…', 'warning'],
  ended: ['Ended', 'muted'],
  failed: ['Disconnected', 'danger'],
  unavailable: ['Unavailable', 'danger'],
};

export function mount(root, params, ctx) {
  const s = scope();
  const login = params.kind === 'login';
  const id = params.id;
  const back = login ? { href: '/accounts', label: 'Accounts' } : { href: `/sessions/${encodeURIComponent(id)}`, label: 'Session' };
  const noteKey = `term.note.${params.kind}`;

  let term = null;
  let fit = null;
  let ws = null;
  let status = 'loading';
  let opened = false;   // the current socket reached "open"
  let ctrl = false;
  let alt = false;

  ctx.setTitle(login ? 'Account login' : 'Terminal');

  if (!login && !isAdmin()) {
    // What is typed here cannot be checked by the guard, so the server refuses it.
    fill(root, h('div', { class: 'page' }, h('div', { class: 'page-inner narrow tm-refused' },
      note('Only administrators can open a session’s terminal: what is typed there goes to the machine without a check. Send the session a message instead.', { icon: 'shield' }),
      button('Back to session', { icon: 'chevron-left', href: back.href }))));
    return { dispose: () => s.dispose() };
  }

  // ------------------------------------------------------------- chrome

  const title = h('h1', { class: 'tm-title truncate', tabindex: '-1' }, login ? 'Account login' : 'Terminal');
  const sub = h('span', { class: 'tm-sub truncate' });
  const state = h('span', { class: 'tm-state', role: 'status' });
  const size = h('span', { class: 'tm-size num', title: 'Terminal text size' });
  const smaller = iconButton('minus', 'Smaller text', { onclick: () => setFont(fontSize() - 1) });
  const larger = iconButton('plus', 'Larger text', { onclick: () => setFont(fontSize() + 1) });
  const keysToggle = iconButton('keyboard', 'Key bar', { cls: 'tm-keys-toggle', pressed: false, onclick: () => showKeys(!keysShown) });
  const labelled = (ic, text, kind) => h('button', { class: ['btn btn-sm tm-act', kind], type: 'button', title: text, aria: { label: text }, hidden: true }, icon(ic), h('span', null, text));
  const reconnect = labelled('refresh', 'Reconnect', 'btn-primary');
  const disconnect = labelled('stop', 'Disconnect', '');

  const head = h('header', { class: 'tm-head' },
    h('a', { class: 'icon-btn tm-back', href: back.href, title: `Back to ${back.label.toLowerCase()}`, aria: { label: `Back to ${back.label.toLowerCase()}` } }, icon('chevron-left')),
    h('div', { class: 'tm-heading' }, title, h('div', { class: 'tm-meta' }, state, sub)),
    h('div', { class: 'tm-tools' },
      h('div', { class: 'tm-font', role: 'group', aria: { label: 'Text size' } }, smaller, size, larger),
      keysToggle, reconnect, disconnect));

  const info = note(login
    ? h('ol', { class: 'tm-steps' },
      h('li', null, 'The CLI\'s own login runs below. Choose the subscription login if it asks how.'),
      h('li', null, 'Open the link it prints, sign in there, and paste the code back if it gives you one.'),
      h('li', null, 'When it says you are logged in, the terminal ends and the account joins the pool.'))
    : 'This is the agent CLI itself, resumed on this session. The headless run is paused while this terminal is attached and resumes when you disconnect or leave.');
  info.classList.add('tm-note');
  info.append(iconButton('x', 'Hide this explanation', { small: true, onclick: () => { info.hidden = true; prefs.ui.set(noteKey, true); refit(); } }));
  info.hidden = prefs.ui.get(noteKey, false) === true;

  const link = h('div', { class: 'tm-link', hidden: true });
  const host = h('div', { class: 'tm-host' });
  const wait = h('div', { class: 'tm-wait' }, spinner(), h('span', null, 'Loading the terminal…'));
  const screen = h('div', { class: 'tm-screen' }, host, wait);
  const end = h('div', { class: 'tm-end', hidden: true, role: 'status' });
  const keys = h('div', { class: 'tm-keys', role: 'toolbar', aria: { label: 'Terminal keys' } });
  const el = h('div', { class: 'tm', dataset: { kind: params.kind } }, head, info, link, screen, end, keys);
  fill(root, el);

  // What is attached, by name, as soon as it is known.
  if (login) {
    s.watch([data.accounts], () => {
      const a = data.accounts.get(id);
      if (a) { title.textContent = `Log in: ${a.label}`; fill(sub, avatar(a.provider, { size: 16 }), ' ', agentLabel(a.provider)); ctx.setTitle(`Log in: ${a.label}`, { named: true }); }
    });
    data.need('accounts').catch(() => {});
  } else {
    s.watch([data.sessions, data.projects], () => {
      const x = data.sessions.get(id);
      if (x) { title.textContent = data.sessionTitle(x); fill(sub, avatar(x.agent, { size: 16 }), ` ${agentLabel(x.agent)} · ${data.projectName(x.project_id)}`); ctx.setTitle(`Terminal: ${data.sessionTitle(x)}`, { named: true }); }
    });
    data.need('sessions', 'projects').catch(() => {});
  }

  // ------------------------------------------------------------- status

  function setStatus(next, detail) {
    status = next;
    const [text, tone] = STATUS[next];
    fill(state, pill(text, tone));
    el.dataset.status = next;
    reconnect.hidden = next !== 'ended' && next !== 'failed';
    disconnect.hidden = next !== 'connected' && next !== 'connecting' && next !== 'waiting';
    wait.hidden = next !== 'loading';
    if (next === 'ended' || next === 'failed') showEnd(next, detail); else end.hidden = true;
    refit();
  }

  function showEnd(kind, detail) {
    const again = button(login ? 'Run login again' : kind === 'ended' ? 'Attach again' : 'Reconnect', { icon: 'refresh', size: 'sm', kind: kind === 'failed' ? 'primary' : undefined, onclick: connect });
    const leave = button(`Back to ${back.label.toLowerCase()}`, { icon: 'chevron-left', size: 'sm', kind: kind === 'ended' ? 'primary' : undefined, href: back.href });
    const text = kind === 'ended'
      ? (login ? 'The login terminal ended. If the CLI said you are logged in, the account is ready; its usage appears once it reports in.' : 'The terminal is detached. The headless run has the session again.')
      : `${opened ? 'The connection was lost' : 'The terminal could not be reached'}${detail ? `: ${detail}` : '.'}${login ? '' : ' The headless run has the session again.'}`;
    end.dataset.tone = kind === 'failed' ? 'danger' : '';
    fill(end, icon(kind === 'failed' ? 'alert-circle' : 'circle-check'), h('p', { class: 'grow' }, text), h('div', { class: 'tm-end-actions' }, again, leave));
    end.hidden = false;
  }

  // -------------------------------------------------------------- socket

  const enc = new TextEncoder();
  const send = (bytes) => {
    if (ws && ws.readyState === WebSocket.OPEN) ws.send(typeof bytes === 'string' ? enc.encode(bytes) : bytes);
  };

  // Until when a connection that was lost is made again by itself.
  let comeBack = 0;
  let again = null;

  function hangUp(code = 1000) {
    clearTimeout(again);
    if (!ws) return;
    const old = ws;
    ws = null;
    old.onopen = old.onmessage = old.onclose = old.onerror = null;
    try { old.close(code); } catch { /* already closed */ }
  }

  function connect() {
    if (!term || !s.alive) return;
    hangUp();
    opened = false;
    setStatus('connecting');
    const url = login ? api.accounts.loginURL(id, term.cols, term.rows) : api.sessions.terminalURL(id, term.cols, term.rows);
    const sock = new WebSocket(url);
    ws = sock;
    sock.binaryType = 'arraybuffer';
    sock.onopen = () => {
      opened = true;
      comeBack = 0;
      setStatus('connected');
      // The size may have changed while connecting (keyboard, rotation).
      sock.send(JSON.stringify({ type: 'resize', cols: term.cols, rows: term.rows }));
      term.focus();
    };
    sock.onmessage = (m) => {
      term.write(m.data instanceof ArrayBuffer ? new Uint8Array(m.data) : m.data);
      if (login) scanSoon();
    };
    sock.onclose = (e) => {
      if (ws !== sock) return;
      ws = null;
      const clean = opened && (e.code === 1000 || e.code === 1001);
      // Galactus restarts, or the network is gone for a moment.
      if (opened && !clean) comeBack = Date.now() + COME_BACK;
      if (!clean && Date.now() < comeBack && s.alive) {
        if (opened) term.write(`\r\n\x1b[2m[${login ? 'the login was cut off and starts again' : 'connection lost, connecting again'}]\x1b[0m\r\n`);
        setStatus('waiting');
        again = setTimeout(connect, 1500);
        return;
      }
      term.write(`\r\n\x1b[2m[${clean ? 'terminal ended' : 'connection closed'}]\x1b[0m\r\n`);
      setStatus(clean ? 'ended' : 'failed', e.reason || (e.code && e.code !== 1006 ? `code ${e.code}` : ''));
      // A finished login changes the account; do not wait for the stream.
      if (login) data.refresh('accounts');
    };
  }

  disconnect.addEventListener('click', async () => {
    if (login && status === 'connected' && !(await confirm({ title: 'Stop the login?', message: 'The CLI\'s login is cut off where it is. You can run it again at any time.', confirmLabel: 'Stop login' }))) return;
    if (!ws && status !== 'waiting') return;
    comeBack = 0;
    hangUp();
    term?.write('\r\n\x1b[2m[disconnected]\x1b[0m\r\n');
    setStatus('ended');
    if (login) data.refresh('accounts');
  });
  reconnect.addEventListener('click', () => { comeBack = 0; connect(); });
  // Leaving the page (not just this screen) must release the terminal: a
  // session's headless run stays paused for as long as it is attached.
  s.listen(window, 'pagehide', () => hangUp());
  s.add(() => hangUp());

  // ------------------------------------------------------------ key bar

  let keysShown = false;
  function showKeys(on) {
    keysShown = on;
    keys.hidden = !on;
    keysToggle.setAttribute('aria-pressed', String(on));
    refit();
  }

  const modButtons = {};
  const setMods = (c, a) => {
    ctrl = c;
    alt = a;
    modButtons.ctrl?.setAttribute('aria-pressed', String(c));
    modButtons.alt?.setAttribute('aria-pressed', String(a));
  };

  /** Bytes for a key bar key, honouring application cursor mode like a real keyboard. */
  const fromBar = (seq) => {
    const out = withMods(seq, ctrl, alt);
    const cursor = /^\x1b\[([A-DFH])$/.exec(out);
    return cursor && term?.modes.applicationCursorKeysMode ? `${ESC}O${cursor[1]}` : out;
  };

  function press(seq) {
    send(fromBar(seq));
    if (ctrl || alt) setMods(false, false);
  }

  async function paste() {
    let text = '';
    try {
      text = await navigator.clipboard.readText();
    } catch {
      toast('The browser did not allow reading the clipboard. Long-press in the terminal and choose Paste instead.', { tone: 'warning' });
      return;
    }
    if (text) term?.paste(text);
  }

  async function copySelection() {
    const text = term?.getSelection();
    if (!text) return;
    const ok = await copyText(text);
    // Without the Clipboard API the copy goes through a field that takes focus.
    term?.focus();
    if (!ok) toast('Copying is not allowed here.', { tone: 'warning' });
  }

  function keyButton([text, seq, opt = {}]) {
    const b = h('button', { class: ['tm-key', opt.mod && 'tm-key-mod'], type: 'button', tabindex: '-1', aria: { label: opt.name || null, pressed: opt.mod ? 'false' : null } }, opt.icon ? icon(opt.icon) : text);
    if (opt.mod) modButtons[opt.mod] = b;
    let hadFocus = false;
    let hold = null;
    let repeat = null;
    let repeated = false;
    const stop = () => { clearTimeout(hold); clearInterval(repeat); hold = repeat = null; };
    // Tapping a key must not take focus from the terminal, or the phone's
    // keyboard closes under the user's thumbs.
    b.addEventListener('pointerdown', (e) => {
      hadFocus = host.contains(document.activeElement);
      e.preventDefault();
      if (!opt.repeat) return;
      repeated = false;
      // A hold repeats; a drag that scrolls the bar cancels the pointer first.
      hold = setTimeout(() => { repeated = true; press(seq); repeat = setInterval(() => press(seq), 70); }, 420);
    });
    b.addEventListener('mousedown', (e) => e.preventDefault());
    for (const type of ['pointerup', 'pointercancel', 'pointerleave']) b.addEventListener(type, stop);
    s.add(stop);
    b.addEventListener('click', () => {
      if (repeated) { repeated = false; return; }
      if (opt.mod === 'ctrl') setMods(!ctrl, alt);
      else if (opt.mod === 'alt') setMods(ctrl, !alt);
      else if (opt.paste) paste();
      else press(seq);
      if (hadFocus) term?.focus();
    });
    return b;
  }
  keys.append(...KEYS.map(keyButton));
  if (navigator.clipboard && typeof navigator.clipboard.readText === 'function') keys.append(keyButton(['Paste', null, { paste: true }]));
  showKeys(matchMedia('(pointer: coarse)').matches);

  // ------------------------------------------------------------ sizing

  let fitFrame = 0;
  function refit() {
    if (!fit || fitFrame) return;
    fitFrame = requestAnimationFrame(() => {
      fitFrame = 0;
      try { fit.fit(); } catch { /* not laid out */ }
    });
  }
  s.add(() => cancelAnimationFrame(fitFrame));

  function paintFont() {
    const px = fontSize();
    size.textContent = prefs.termFontSize.value ? `${px}` : 'Auto';
    smaller.disabled = px <= FONT_MIN;
    larger.disabled = px >= FONT_MAX;
    if (term && term.options.fontSize !== px) { term.options.fontSize = px; refit(); }
  }
  const setFont = (px) => prefs.termFontSize.set(Math.max(FONT_MIN, Math.min(FONT_MAX, px)));
  s.on(prefs.termFontSize, paintFont, { immediate: true });

  // On a phone the on-screen keyboard covers the layout viewport instead of
  // shrinking it, so the screen follows the visual viewport: the key bar then
  // sits right above the keyboard and the terminal keeps every visible row.
  const vv = window.visualViewport;
  function followViewport() {
    // Only while the keyboard (or a pinch) makes the two viewports differ;
    // otherwise the screen simply fills its place in the layout.
    const covered = vv && isPhone() && (vv.height < window.innerHeight - 1 || vv.offsetTop > 0);
    if (covered) {
      const top = root.getBoundingClientRect().top;
      el.style.flex = 'none';
      el.style.height = `${Math.max(120, Math.round(vv.height - top))}px`;
      el.style.transform = vv.offsetTop ? `translateY(${Math.round(vv.offsetTop)}px)` : '';
    } else {
      el.style.flex = '';
      el.style.height = '';
      el.style.transform = '';
    }
    paintFont();
    refit();
  }
  if (vv) { s.listen(vv, 'resize', followViewport); s.listen(vv, 'scroll', followViewport); }
  s.listen(window, 'resize', followViewport);
  s.listen(window, 'orientationchange', () => setTimeout(followViewport, 250));
  followViewport();

  // ------------------------------------------------- links (login only)

  // A CLI login prints a long link that a phone cannot select comfortably
  // inside a terminal, so the newest one is offered as real buttons.
  let scanTimer = 0;
  let shownURL = '';
  function scanSoon() {
    clearTimeout(scanTimer);
    scanTimer = setTimeout(scan, 250);
  }
  s.add(() => clearTimeout(scanTimer));
  function scan() {
    if (!term || !s.alive) return;
    const buf = term.buffer.active;
    const lines = [];
    for (let y = Math.max(0, buf.length - term.rows - 60); y < buf.length; y++) {
      const line = buf.getLine(y);
      if (line) lines.push({ text: line.translateToString(true), wrapped: line.isWrapped });
    }
    let found = '';
    for (let i = 0; i < lines.length; i++) {
      const at = lines[i].text.search(/https?:\/\//);
      if (at < 0) continue;
      let url = lines[i].text.slice(at);
      // The link continues on the next row when the terminal wrapped it, or
      // when the CLI broke it itself at the full width.
      while (i + 1 < lines.length && !/\s/.test(url) && (lines[i + 1].wrapped || lines[i].text.length >= term.cols - 1) && /^\S/.test(lines[i + 1].text)) {
        i++;
        url += lines[i].text;
      }
      url = url.split(/\s/)[0].replace(/[)\]>.,;'"]+$/, '');
      try { if (/^https?:$/.test(new URL(url).protocol)) found = url; } catch { /* not a link */ }
    }
    if (!found || found === shownURL) return;
    shownURL = found;
    const copy = button('Copy', { icon: 'copy', size: 'sm' });
    copy.addEventListener('click', async () => {
      if (await copyText(found)) { setIcon(copy.querySelector('.icon'), 'check'); setTimeout(() => setIcon(copy.querySelector('.icon'), 'copy'), 1400); } else toast('Copying is not allowed here.', { tone: 'warning' });
    });
    fill(link, icon('link'),
      h('div', { class: 'grow' }, h('div', { class: 'tm-link-title' }, 'Login link'), h('div', { class: 'tm-link-url truncate mono' }, found.replace(/^https?:\/\//, ''))),
      copy,
      button('Open', { icon: 'external', size: 'sm', kind: 'primary', href: found, external: true }));
    link.hidden = false;
    refit();
  }

  // ------------------------------------------------------------ emulator

  let mirror = null;
  loadXterm().then(async ({ Terminal, FitAddon }) => {
    // Cell metrics are measured once at open; the font has to be there.
    await document.fonts.load(`${fontSize()}px "JetBrains Mono Variable"`).catch(() => {});
    if (!s.alive) return;
    term = new Terminal({
      cursorBlink: true,
      fontSize: fontSize(),
      fontFamily: '"JetBrains Mono Variable", ui-monospace, SFMono-Regular, Menlo, Consolas, "Liberation Mono", monospace',
      scrollback: 5000,
      macOptionIsMeta: true,
      theme: readTheme(),
    });
    fit = new FitAddon();
    term.loadAddon(fit);
    mirror = mirrorStyles(host);
    term.open(host);
    s.add(() => { mirror?.disconnect(); term.dispose(); term = null; fit = null; });
    try { fit.fit(); } catch { /* not laid out yet; the observer follows */ }

    term.attachCustomKeyEventHandler((e) => {
      if (!isCopyChord(e)) return true;
      // Also without a selection: the browser would open its inspector.
      e.preventDefault();
      if (e.type === 'keydown' && !e.repeat) copySelection();
      return false;
    });
    term.onData((d) => {
      // A sticky Ctrl or Alt from the key bar applies to the next typed key.
      if ((ctrl || alt) && d.length === 1) { send(withMods(d, ctrl, alt)); setMods(false, false); } else send(d);
    });
    term.onBinary((d) => send(Uint8Array.from(d, (ch) => ch.charCodeAt(0) & 0xff)));
    term.onResize(({ cols, rows }) => {
      if (ws && ws.readyState === WebSocket.OPEN) ws.send(JSON.stringify({ type: 'resize', cols, rows }));
    });

    const ro = new ResizeObserver(refit);
    ro.observe(host);
    s.add(() => ro.disconnect());

    const themeWatch = new MutationObserver(() => { if (term) term.options.theme = readTheme(); });
    themeWatch.observe(document.documentElement, { attributes: true, attributeFilter: ['data-theme'] });
    s.add(() => themeWatch.disconnect());

    connect();
  }).catch((err) => {
    if (!s.alive) return;
    setStatus('unavailable');
    fill(screen, h('div', { class: 'tm-broken' }, errorBox(
      new Error(`The terminal emulator could not be loaded (${err && err.message ? err.message : err}). If reloading does not help, this build of Galactus lacks the vendored xterm.js.`),
      () => location.reload(), 'The terminal is unavailable')));
  });

  setStatus('loading');
  return { dispose: () => s.dispose() };
}

async function loadXterm() {
  ensureCSS(new URL('../../vendor/xterm/xterm.css', import.meta.url).pathname);
  const [x, f] = await Promise.all([
    import('../../vendor/xterm/xterm.mjs'),
    import('../../vendor/xterm/addon-fit.mjs'),
  ]);
  return { Terminal: x.Terminal, FitAddon: f.FitAddon };
}

function ensureCSS(href) {
  if (document.querySelector(`link[href="${href}"]`)) return;
  document.head.append(h('link', { rel: 'stylesheet', href }));
}

// xterm.js puts its per-terminal rules (cell size, colours) into <style>
// elements it creates. A strict Content-Security-Policy without
// 'unsafe-inline' for styles blocks those. Constructed stylesheets are not
// subject to style-src, so mirror each such element into one.
function mirrorStyles(root) {
  if (!('adoptedStyleSheets' in document) || typeof CSSStyleSheet !== 'function') return null;
  const sheets = new Map();
  const sync = (el) => {
    let sheet = sheets.get(el);
    if (!sheet) {
      sheet = new CSSStyleSheet();
      sheets.set(el, sheet);
      document.adoptedStyleSheets = [...document.adoptedStyleSheets, sheet];
    }
    try { sheet.replaceSync(el.textContent || ''); } catch { /* malformed rule: ignore */ }
  };
  const scan = () => root.querySelectorAll('style').forEach(sync);
  const mo = new MutationObserver(scan);
  mo.observe(root, { subtree: true, childList: true, characterData: true });
  return {
    disconnect() {
      mo.disconnect();
      const gone = new Set(sheets.values());
      document.adoptedStyleSheets = document.adoptedStyleSheets.filter((sh) => !gone.has(sh));
    },
  };
}
