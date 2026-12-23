// Settings: everything about this browser and this login on one page, in
// sections that can be linked to (/settings#notifications).

import { h, icon, mount as fill, reconcile, isTouch } from '../core/dom.js';
import { scope } from '../core/store.js';
import { fmtBytes, isZeroTime } from '../lib/format.js';
import * as api from '../core/api.js';
import * as auth from '../core/auth.js';
import * as data from '../core/data.js';
import * as prefs from '../core/prefs.js';
import { can, me } from '../core/me.js';
import { roleLabel } from '../lib/access.js';
import * as presence from '../ui/presence.js';
import * as sound from '../ui/sound.js';
import * as ambience from '../ui/ambience.js';
import { slider } from '../ui/kit.js';
import { integrations } from './integrations.js';
import { commits } from './commits.js';
import { cleanup } from './cleanup.js';
import { cleanedText, usageRows } from '../lib/disk.js';
import { pushState, enablePush, disablePush, openNotifications } from '../ui/notify.js';
import {
  sheet, confirm, busy, button, iconButton, pill, tag, timeEl, segmented, toggle, setting, field,
  skeleton, errorBox, note, section, pageHead, toast, toastError, errMsg, copyField,
} from '../ui/kit.js';

const SECTIONS = [
  { id: 'passkeys', label: 'Passkeys', icon: 'fingerprint' },
  { id: 'commits', label: 'Your commits', icon: 'edit' },
  { id: 'integrations', label: 'Integrations', icon: 'link', needs: 'instance.manage' },
  { id: 'cleanup', label: 'Cleanup', icon: 'archive', needs: 'instance.manage' },
  { id: 'notifications', label: 'Notifications', icon: 'bell' },
  { id: 'appearance', label: 'Appearance', icon: 'sun' },
  { id: 'sound', label: 'Sound', icon: 'activity' },
  { id: 'prompts', label: 'Quick prompts', icon: 'slash' },
  { id: 'about', label: 'About', icon: 'info' },
];

// The terminal accepts the same range from its own − / + controls.
const FONT_MIN = 9;
const FONT_MAX = 20;

const group = (...rows) => h('div', { class: 'list boxed st-group' }, rows);

export function mount(root, _params, ctx) {
  const s = scope();
  ctx.setTitle('Settings');

  const nav = h('nav', { class: 'st-nav', aria: { label: 'Sections' } },
    SECTIONS.filter((x) => !x.needs || can(x.needs)).map((x) => h('a', { class: 'chip', href: `/settings#${x.id}` }, icon(x.icon), x.label)));
  const page = h('div', { class: 'page' },
    h('div', { class: 'page-inner narrow st-page' },
      pageHead('Settings', { sub: ['This browser, this login, and how Galactus reaches you.', me.value ? [' You are ', h('b', null, me.value.name), `, ${roleLabel(me.value.role).toLowerCase()}.`] : null] }),
      nav,
      passkeys(s),
      commits(s),
      can('instance.manage') ? integrations(s) : null,
      can('instance.manage') ? cleanup(s) : null,
      notifications(s),
      appearance(s),
      sounds(s),
      quickPrompts(s),
      about(s)));
  fill(root, page);

  const toHash = (smooth) => {
    const id = location.hash.slice(1);
    const el = id && SECTIONS.some((x) => x.id === id) ? document.getElementById(id) : null;
    if (el) el.scrollIntoView({ block: 'start', behavior: smooth ? 'smooth' : 'auto' });
  };
  // After the first layout, so the section is where it will stay.
  requestAnimationFrame(() => toHash(false));

  return { update: () => toHash(true), dispose: () => s.dispose() };
}

// ---------------------------------------------------------------- passkeys

function passkeys(s) {
  const list = h('div', { class: 'list boxed st-group' });
  const hint = h('div', { class: 'st-after' });
  const canAdd = auth.supported();
  const add = button('Add passkey', { icon: 'plus', size: 'sm', disabled: !canAdd, onclick: () => addPasskey() });
  const sec = section('Passkeys', { id: 'passkeys', actions: add });
  const logout = h('button', { class: 'btn btn-danger-quiet', type: 'button' }, icon('logout'), 'Log out');
  sec.append(
    h('p', { class: 'st-lead' }, 'Passkeys are the only way into Galactus. Each one lives on a device or a security key and is unlocked with its fingerprint, face or PIN.'),
    list, hint,
    group(setting('Log out of this browser', 'Ends this login and stops push notifications to this device. Your passkeys stay.', logout)));

  let keys = [];
  const draw = () => {
    sec.setCount(keys.length);
    reconcile(list, keys, (k) => k.id, (k) => {
      const title = h('div', { class: 'row-title' });
      const sub = h('div', { class: 'row-sub' });
      const row = h('div', { class: 'row' }, h('span', { class: 'st-ic' }, icon('fingerprint')),
        h('div', { class: 'row-body' }, title, sub),
        iconButton('trash', 'Remove passkey', { onclick: () => removePasskey(row.item) }));
      row.update = (item) => {
        row.item = item;
        title.textContent = item.name || 'Unnamed passkey';
        fill(sub, 'Added ', timeEl(item.created_at), ' · ', isZeroTime(item.last_used_at) ? 'never used' : ['last used ', timeEl(item.last_used_at)]);
      };
      row.update(k);
      return row;
    }, (row, k) => row.update(k));
    fill(hint,
      !canAdd ? note('This browser cannot create passkeys, so none can be added from here. Use a current browser over HTTPS.', { tone: 'warning', icon: 'alert' })
        : keys.length === 1 ? note('There is only one passkey. Add a second one on another device or a security key, so losing this one does not lock you out.', { icon: 'shield' })
          : null);
  };

  const load = async () => {
    fill(list, skeleton({ rows: 2 }));
    hint.replaceChildren();
    try {
      keys = await api.auth.passkeys();
    } catch (err) {
      if (s.alive) fill(list, h('div', { class: 'st-pad' }, errorBox(err, load, 'The passkeys could not be loaded')));
      return;
    }
    if (!s.alive) return;
    list.replaceChildren();
    draw();
  };
  load();

  async function addPasskey() {
    const added = await sheet({ title: 'Add a passkey' }, (close) => {
      const name = h('input', { class: 'input', type: 'text', value: auth.deviceName(), maxlength: 60, autocomplete: 'off', enterkeyhint: 'done' });
      const err = h('div');
      const go = h('button', { class: 'btn btn-primary', type: 'button' }, icon('fingerprint'), 'Create passkey');
      const run = () => busy(go, async () => {
        await auth.register({ name: name.value.trim() || auth.deviceName() });
        close(true);
      }, err);
      go.addEventListener('click', run);
      name.addEventListener('keydown', (e) => { if (e.key === 'Enter') { e.preventDefault(); run(); } });
      return {
        body: [
          h('p', { class: 'muted' }, 'The passkey is created on the device you are using now. To add another device, open Galactus on it, log in with a passkey you already have (a phone or password manager can lend one across devices), and add one there.'),
          field('Name', name, 'Shown in the list, so you know which one to remove if a device is lost.'),
          h('p', { class: 'st-foot' }, 'You are first asked to confirm with a passkey you already have, unless you did so in the last few minutes.'),
          err,
        ],
        foot: [h('button', { class: 'btn btn-ghost', type: 'button', onclick: () => close() }, 'Cancel'), go],
      };
    });
    if (!added) return;
    toast('Passkey added', { tone: 'ok' });
    load();
  }

  async function removePasskey(k) {
    // Not confirm(): the sheet stays open while the server asks for a fresh
    // passkey confirmation, and shows why a removal was refused.
    const removed = await sheet({ title: `Remove ${k.name || 'this passkey'}?` }, (close) => {
      const err = h('div');
      const go = h('button', { class: 'btn btn-danger', type: 'button' }, 'Remove passkey');
      go.addEventListener('click', () => busy(go, async () => {
        try {
          await api.auth.removePasskey(k.id);
        } catch (e) {
          // The server refuses to remove the last way in.
          if (e && e.status === 409) throw new Error('This is the last passkey, and removing it would lock you out. Add another one first.');
          throw e;
        }
        close(true);
      }, err));
      return {
        body: [
          h('p', null, 'It can no longer be used to log in. The device or key it lives on may still list it; delete it there too.'),
          note('Removing a passkey logs out every other device and browser. This one stays logged in.', { tone: 'warning', icon: 'alert' }),
          h('p', { class: 'st-foot' }, 'You are first asked to confirm with a passkey, unless you did so in the last few minutes.'),
          err,
        ],
        foot: [h('button', { class: 'btn btn-ghost', type: 'button', onclick: () => close() }, 'Cancel'), go],
      };
    });
    if (!removed) return;
    keys = keys.filter((x) => x.id !== k.id);
    draw();
    toast('Passkey removed', { tone: 'ok' });
  }

  logout.addEventListener('click', async () => {
    const ok = await confirm({ title: 'Log out?', message: 'You need a passkey to get back in. Running sessions and deployments carry on.', confirmLabel: 'Log out' });
    if (!ok) return;
    busy(logout, async () => {
      // A logged-out browser should not keep receiving what agents say.
      await disablePush().catch(() => {});
      await api.auth.logout();
      window.dispatchEvent(new CustomEvent('galactus:logout'));
    });
  });

  return sec;
}

// ----------------------------------------------------------- notifications

const isIOS = () => /iPad|iPhone|iPod/.test(navigator.userAgent) || (navigator.platform === 'MacIntel' && navigator.maxTouchPoints > 1);
const isStandalone = () => matchMedia('(display-mode: standalone)').matches || navigator.standalone === true;

// navigator.serviceWorker.ready never settles when registration failed, and
// the switch must not spin forever.
const within = (promise, ms, message) => Promise.race([promise, new Promise((_, reject) => setTimeout(() => reject(new Error(message)), ms))]);

function notifications(s) {
  const sec = section('Notifications', { id: 'notifications' });
  const state = h('span');
  const action = h('button', { class: 'btn btn-sm', type: 'button', hidden: true });
  const err = h('div', { class: 'st-after' });
  const explain = h('div', { class: 'st-after' });
  const hint = h('div', { class: 'setting-hint' });
  const push = h('div', { class: 'setting' }, h('div', { class: 'setting-text' }, h('div', { class: 'setting-title st-title-row' }, 'Push to this device', state), hint), action);

  let current = '';
  const paint = (st) => {
    current = st;
    fill(state, st === 'on' ? pill('On', 'ok') : st === 'off' ? pill('Off', 'muted') : st === 'denied' ? pill('Blocked', 'danger') : st === 'unsupported' ? pill('Not available', 'muted') : pill('Checking…', 'muted'));
    action.hidden = st !== 'on' && st !== 'off';
    action.className = st === 'off' ? 'btn btn-sm btn-primary' : 'btn btn-sm';
    action.textContent = st === 'on' ? 'Turn off' : 'Turn on';
    hint.textContent = st === 'on' ? 'Questions, finished turns, pull requests and deployments reach this device even when Galactus is closed.'
      : st === 'off' ? 'Get told when an agent needs you or finishes, even when Galactus is closed.'
        : 'Notifications when Galactus is closed.';
    let why = null;
    if (st === 'denied') why = note('Notifications are blocked for this site in the browser. Allow them in the site settings (the icon next to the address, or the system settings for an installed app), then reload this page.', { tone: 'warning', icon: 'alert' });
    if (st === 'unsupported') {
      why = !window.isSecureContext ? note('Push needs HTTPS. This page was not loaded over a secure connection.', { tone: 'warning', icon: 'lock' })
        : isIOS() && !isStandalone() ? note('On an iPhone or iPad, push only works for apps on the Home Screen. Tap Share, then “Add to Home Screen”, open Galactus from its new icon and come back to this page.', { icon: 'info' })
          : note('This browser does not support push notifications. In-app notifications still work while Galactus is open.', { icon: 'info' });
    }
    fill(explain, why);
    test.disabled = !('Notification' in window) || Notification.permission === 'denied';
  };
  const check = () => pushState().then((st) => { if (s.alive) paint(st); }).catch((e) => { if (s.alive) { paint('off'); fill(err, h('p', { class: 'inline-error' }, errMsg(e))); } });

  action.addEventListener('click', () => busy(action, async () => {
    try {
      if (current === 'on') await disablePush();
      else await within(enablePush(), 20_000, 'The service worker did not answer. Reload the page and try again.');
    } finally {
      await check();
    }
  }, err));

  const test = button('Send test', { icon: 'send', size: 'sm' });
  test.addEventListener('click', () => busy(test, async () => {
    if (!('Notification' in window)) throw new Error('This browser cannot show notifications.');
    const perm = Notification.permission === 'default' ? await Notification.requestPermission() : Notification.permission;
    if (perm !== 'granted') { await check(); throw new Error('Notifications are not allowed for this site, so nothing can be shown.'); }
    const reg = await within(navigator.serviceWorker.ready, 5000, 'The service worker is not running. Reload the page and try again.');
    await reg.showNotification('Galactus test', {
      body: 'This is how a notification looks on this device.',
      icon: new URL('../../icons/icon-192.png', import.meta.url).pathname,
      badge: new URL('../../icons/badge-96.png', import.meta.url).pathname,
      tag: 'galactus-test',
      data: { url: '/settings#notifications' },
    });
    toast('Test notification shown', { tone: 'ok' });
  }, err));

  const kinds = prefs.NOTIFY_KINDS.map((k) => {
    const sw = toggle(prefs.notifyKinds.value[k.id] !== false, (on) => prefs.notifyKinds.set({ ...prefs.notifyKinds.value, [k.id]: on }), k.label);
    s.on(prefs.notifyKinds, (v) => { sw.input.checked = v[k.id] !== false; });
    return setting(k.label, k.hint, sw);
  });

  sec.append(
    group(push,
      setting('Test notification', 'Shows one locally, without going through the server.', test),
      setting('Notification centre', 'What happened recently, newest first.', button('Open', { icon: 'bell', size: 'sm', onclick: () => openNotifications() }))),
    err, explain,
    h('div', { class: 'st-sub' }, h('span', { class: 'label' }, 'What to be told about')),
    group(kinds),
    h('p', { class: 'st-foot' }, 'These switches are kept in this browser. They decide which events raise a toast while Galactus is open and which pushes this device shows; a push for a muted kind arrives silently, because browsers insist on showing every push.'));

  paint('');
  check();
  // Permission can change in another tab or in the system settings.
  s.listen(document, 'visibilitychange', () => { if (!document.hidden) check(); });
  return sec;
}

// -------------------------------------------------------------- appearance

function appearance(s) {
  const sec = section('Appearance', { id: 'appearance' });
  const theme = segmented([
    { value: 'system', label: 'System', icon: 'display' },
    { value: 'light', label: 'Light', icon: 'sun' },
    { value: 'dark', label: 'Dark', icon: 'moon' },
  ], prefs.theme.value, (v) => prefs.theme.set(v), { label: 'Theme' });
  const density = segmented([
    { value: 'comfortable', label: 'Comfortable' },
    { value: 'compact', label: 'Compact' },
  ], prefs.density.value, (v) => prefs.density.set(v), { label: 'Density' });
  // Until the user chooses, the level is the default for this device.
  const presenceControl = segmented([
    { value: 'full', label: 'Full' },
    { value: 'subtle', label: 'Subtle' },
    { value: 'off', label: 'Off' },
  ], presence.level(), (v) => prefs.presence.set(v), { label: 'Presence' });
  s.on(prefs.theme, (v) => theme.set(v));
  s.on(prefs.density, (v) => density.set(v));
  s.on(prefs.presence, () => presenceControl.set(presence.level()));

  const value = h('output', { class: 'st-step-value num' });
  const less = iconButton('minus', 'Smaller terminal text', { onclick: () => step(-1) });
  const more = iconButton('plus', 'Larger terminal text', { onclick: () => step(1) });
  // Below the smallest size comes "Auto" (0): the terminal picks by screen.
  const step = (d) => {
    const v = prefs.termFontSize.value;
    const next = v === 0 ? (d > 0 ? FONT_MIN : 0) : v + d < FONT_MIN ? 0 : Math.min(FONT_MAX, v + d);
    prefs.termFontSize.set(next);
  };
  const paint = (v) => {
    value.textContent = v ? `${v} px` : 'Auto';
    less.disabled = v === 0;
    more.disabled = v >= FONT_MAX;
  };
  s.on(prefs.termFontSize, paint, { immediate: true });

  sec.append(group(
    h('div', { class: 'setting st-wrap' }, h('div', { class: 'setting-text' }, h('div', { class: 'setting-title' }, 'Theme'), h('div', { class: 'setting-hint' }, 'System follows the device between light and dark.')), theme),
    h('div', { class: 'setting st-wrap' }, h('div', { class: 'setting-text' }, h('div', { class: 'setting-title' }, 'Density'), h('div', { class: 'setting-hint' }, 'Compact fits more on a desktop screen; its controls are small for fingers.')), density),
    h('div', { class: 'setting st-wrap' }, h('div', { class: 'setting-text' }, h('div', { class: 'setting-title' }, 'Presence'), h('div', { class: 'setting-hint' }, 'What sits behind the interface. Full: it watches, blinks and follows. Subtle: dimmer and still. Off: a plain backdrop. Kept in this browser.')), presenceControl),
    setting('Terminal text size', 'Auto picks a size for the screen. The − and + in a terminal change this too.',
      h('div', { class: 'st-step', role: 'group', aria: { label: 'Terminal text size' } }, less, value, more))));
  return sec;
}

// ------------------------------------------------------------------ sound

function sounds(s) {
  const sec = section('Sound', { id: 'sound' });
  const master = toggle(sound.isOn(), (on) => {
    prefs.sound.set(on);
    // Heard when they come back; this runs inside the gesture that chose it.
    if (on) { sound.unlock(); sound.play('toggle-on'); }
  }, 'Interface sounds');
  const percent = () => Math.round(Math.min(1, Math.max(0, Number(prefs.soundVolume.value) || 0)) * 100);
  const setVolume = (v) => prefs.soundVolume.set(v / 100);
  const volume = slider({ min: 0, max: 100, step: 5, value: percent(), unit: '%', label: 'Sound volume', oninput: setVolume, onchange: setVolume });
  const events = toggle(sound.eventsOn(), (on) => prefs.soundEvents.set(on), 'Chime for incoming events');
  const background = toggle(sound.ambienceOn(), (on) => prefs.soundAmbience.set(on), 'Background sounds');
  const share = () => Math.round(Math.min(1, Math.max(0, Number(prefs.soundAmbienceVolume.value) || 0)) * 100);
  const setShare = (v) => prefs.soundAmbienceVolume.set(v / 100);
  const backVolume = slider({ min: 0, max: 100, step: 5, value: share(), unit: '%', label: 'Background volume', oninput: setShare, onchange: setShare });
  const backSample = button('Play background', { icon: 'play', size: 'sm', onclick: () => ambience.preview() });
  backSample.dataset.sound = 'none';
  const paintBackground = () => {
    const on = sound.isOn() && sound.ambienceOn();
    background.input.checked = sound.ambienceOn();
    background.input.disabled = !sound.isOn();
    backVolume.disable(!on);
    backSample.disabled = !on;
  };
  const sample = button('Play sample', { icon: 'play', size: 'sm', onclick: () => sound.sample() });
  // The sample is its own demonstration; no tap on top of it.
  sample.dataset.sound = 'none';

  s.on(prefs.sound, () => {
    const on = sound.isOn();
    master.input.checked = on;
    volume.disable(!on);
    events.input.disabled = !on;
    sample.disabled = !on;
  }, { immediate: true });
  s.on(prefs.soundVolume, () => { if (volume.get() !== percent()) volume.set(percent()); });
  s.watch([prefs.sound, prefs.soundAmbience], paintBackground);
  s.on(prefs.soundAmbienceVolume, () => { if (backVolume.get() !== share()) backVolume.set(share()); });
  s.on(prefs.soundEvents, () => { events.input.checked = sound.eventsOn(); });

  sec.append(group(
    setting('Interface sounds', 'Short, quiet tones for what you do here: a tap, a switch, a message sent. Made in this browser, nothing is downloaded. Kept in this browser.', master),
    h('div', { class: 'setting st-wrap' }, h('div', { class: 'setting-text' }, h('div', { class: 'setting-title' }, 'Volume'), h('div', { class: 'setting-hint' }, 'On top of the volume of the device.')), volume),
    setting('Chime for incoming events', 'One soft note when an agent asks something or finishes a turn while this tab is in front. At most one every few seconds.', events),
    setting('Listen', 'A few of the sounds in a row, at the volume above.', sample),
    setting('Background sounds', 'A very low rumble while the chat you have open is working, and every few minutes a deep sound from somewhere in the hall. Silent while this tab is in the background or left alone.', background),
    h('div', { class: 'setting st-wrap' }, h('div', { class: 'setting-text' }, h('div', { class: 'setting-title' }, 'Background volume'), h('div', { class: 'setting-hint' }, 'Relative to the volume above. Small speakers carry little of it; headphones carry all.')), backVolume),
    setting('Listen to the background', 'A few seconds of the rumble and one sound of the hall.', backSample)));
  return sec;
}

// ----------------------------------------------------------- quick prompts

const NAME_RE = /^[a-z0-9][a-z0-9-]*$/;

function quickPrompts(s) {
  const list = h('div', { class: 'list boxed st-group' });
  const sec = section('Quick prompts', {
    id: 'prompts',
    actions: button('Add prompt', { icon: 'plus', size: 'sm', onclick: () => edit(null) }),
  });
  const none = h('div', { class: 'st-none' }, 'No quick prompts. Add one, or restore the defaults.');
  sec.append(
    h('p', { class: 'st-lead' }, 'Saved messages for the session composer. Type ', h('code', null, '/'), ' and the name there to insert one.'),
    list, none,
    h('div', { class: 'st-restore' }, button('Restore defaults', { icon: 'history', kind: 'ghost', size: 'sm', onclick: () => restore() })));

  const move = (id, d) => {
    const arr = [...prefs.quickPrompts.value];
    const i = arr.findIndex((p) => p.id === id);
    const j = i + d;
    if (i < 0 || j < 0 || j >= arr.length) return;
    [arr[i], arr[j]] = [arr[j], arr[i]];
    prefs.quickPrompts.set(arr);
  };

  const row = (p0) => {
    const name = h('div', { class: 'row-title mono' });
    const text = h('div', { class: 'st-prompt-text clamp-2' });
    const open = h('button', { class: 'st-prompt-open', type: 'button' }, name, text);
    const up = iconButton('chevron-up', 'Move up', { onclick: () => move(el.item.id, -1) });
    const down = iconButton('chevron-down', 'Move down', { onclick: () => move(el.item.id, 1) });
    const el = h('div', { class: 'row st-prompt' }, open, h('div', { class: 'st-prompt-move' }, up, down));
    open.addEventListener('click', () => edit(el.item));
    el.update = (p, i, n) => {
      el.item = p;
      name.textContent = `/${p.name}`;
      text.textContent = p.text;
      open.setAttribute('aria-label', `Edit /${p.name}`);
      up.disabled = i === 0;
      down.disabled = i === n - 1;
    };
    return el;
  };

  s.watch([prefs.quickPrompts], (all) => {
    const arr = Array.isArray(all) ? all : [];
    sec.setCount(arr.length);
    reconcile(list, arr, (p) => p.id, row);
    [...list.children].forEach((el, i) => el.update(arr[i], i, arr.length));
    list.hidden = !arr.length;
    none.hidden = arr.length > 0;
  });

  async function restore() {
    const ok = await confirm({ title: 'Restore the default prompts?', message: 'Your own prompts and any changes to the defaults are replaced.', confirmLabel: 'Restore defaults', danger: true });
    if (ok) { prefs.quickPrompts.set(prefs.DEFAULT_PROMPTS); toast('Default prompts restored', { tone: 'ok' }); }
  }

  function edit(prompt) {
    return sheet({ title: prompt ? `Edit /${prompt.name}` : 'New quick prompt' }, (close) => {
      const name = h('input', { class: 'input mono', type: 'text', value: prompt ? prompt.name : '', maxlength: 24, placeholder: 'deploy-check', autocomplete: 'off', autocapitalize: 'off', spellcheck: 'false' });
      const text = h('textarea', { class: 'textarea', rows: 6, placeholder: 'What the agent should do…' });
      text.value = prompt ? prompt.text : '';
      const err = h('div');
      // Typing "Deploy Check" should just work.
      name.addEventListener('input', () => {
        const clean = name.value.toLowerCase().replace(/[\s_]+/g, '-').replace(/[^a-z0-9-]/g, '');
        if (clean !== name.value) name.value = clean;
      });
      const fail = (msg, el) => { fill(err, h('p', { class: 'inline-error', role: 'alert' }, msg)); el.focus(); };
      const save = () => {
        const n = name.value.trim().replace(/^\/+/, '');
        const t = text.value.trim();
        if (!NAME_RE.test(n)) return fail('The name needs lowercase letters, digits or dashes, and cannot start with a dash.', name);
        if (prefs.quickPrompts.value.some((p) => p.name === n && (!prompt || p.id !== prompt.id))) return fail(`There already is a prompt called /${n}.`, name);
        if (!t) return fail('Write the text this prompt inserts.', text);
        const all = prefs.quickPrompts.value;
        prefs.quickPrompts.set(prompt
          ? all.map((p) => (p.id === prompt.id ? { ...p, name: n, text: t } : p))
          : [...all, { id: `p-${Date.now().toString(36)}`, name: n, text: t }]);
        return close();
      };
      name.addEventListener('keydown', (e) => { if (e.key === 'Enter') { e.preventDefault(); text.focus(); } });
      text.addEventListener('keydown', (e) => { if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) { e.preventDefault(); save(); } });
      const remove = prompt ? h('button', { class: 'btn btn-danger-quiet', type: 'button', onclick: () => {
        prefs.quickPrompts.set(prefs.quickPrompts.value.filter((p) => p.id !== prompt.id));
        close();
        toast(`/${prompt.name} deleted`, { action: { label: 'Undo', run: () => prefs.quickPrompts.set([...prefs.quickPrompts.value, prompt]) } });
      } }, icon('trash'), 'Delete') : null;
      return {
        body: [field('Name', name, 'Used as /name in the composer.'), field('Text', text), err],
        foot: [remove, h('button', { class: 'btn btn-ghost', type: 'button', onclick: () => close() }, 'Cancel'), h('button', { class: 'btn btn-primary', type: 'button', onclick: save }, prompt ? 'Save' : 'Add prompt')],
      };
    });
  }

  return sec;
}

// ------------------------------------------------------------------ about

/** The asset version is the path segment the server puts after /static/. */
function assetVersion() {
  const parts = new URL(import.meta.url).pathname.split('/');
  const v = parts[parts.indexOf('static') + 1];
  return v && v !== 'js' ? v : 'unversioned';
}

function about(s) {
  const sec = section('About', { id: 'about' });
  const body = h('div', { class: 'st-about' });
  sec.append(body);
  const brand = h('div', { class: 'st-brand' },
    h('img', { src: new URL('../../icons/icon.svg', import.meta.url).href, alt: '', width: 40, height: 40 }),
    h('div', { class: 'grow' }, h('div', { class: 'st-brand-name' }, 'Galactus'), h('div', { class: 'muted small' }, 'A console for a fleet of coding agents and the machines they run on.')));
  const keys = isTouch() ? null
    : group(setting('Keyboard shortcuts', 'Everything that can be done without the mouse.', button('Show', { icon: 'keyboard', size: 'sm', onclick: () => import('../ui/shortcuts.js').then((m) => m.openShortcuts()).catch(toastError) })));

  s.watch([data.meta, data.stateOf('meta')], (meta, st) => {
    if (st.status === 'error') { fill(body, brand, errorBox(st.error, () => data.need('meta').catch(() => {}), 'Server details could not be loaded'), keys); return; }
    if (!meta) { fill(body, brand, h('div', { class: 'list boxed' }, skeleton({ rows: 3 })), keys); return; }
    const row = (name, value) => h('div', { class: 'st-kv' }, h('dt', { class: 'label' }, name), h('dd', null, value));
    fill(body, brand,
      h('dl', { class: 'list boxed st-group st-kvs' },
        row('Server version', tag(meta.version || 'unknown')),
        row('Web app build', tag(assetVersion())),
        row('Preview domain', meta.preview_domain ? h('span', { class: 'mono' }, meta.preview_domain) : h('span', { class: 'faint' }, 'Previews are disabled')),
        meta.upload_max_bytes ? row('Largest upload', fmtBytes(meta.upload_max_bytes)) : null,
        meta.reauth_seconds ? row('Passkey confirmation lasts', `${Math.max(1, Math.round(meta.reauth_seconds / 60))} min`) : null,
        row('Integrations', h('div', { class: 'hstack wrap st-tags' },
          meta.github_configured === undefined ? null : meta.github_configured ? tag('GitHub on', { tone: 'ok', icon: 'branch' }) : tag('GitHub not connected', { icon: 'branch' }),
          meta.backup_configured ? tag('Backups on', { tone: 'ok', icon: 'database' }) : tag('Backups not set up', { icon: 'database' }),
          meta.discord_enabled ? tag('Discord on', { tone: 'ok', icon: 'discord' }) : tag('Discord off', { icon: 'discord' })))),
      meta.node_url ? h('div', { class: 'st-node' }, h('span', { class: 'label' }, 'Node URL'), copyField(meta.node_url, { label: 'Copy node URL' }), h('p', { class: 'st-foot' }, 'The address machines use to join the fleet.')) : null,
      keys);
  });
  data.need('meta').catch(() => {});
  if (can('instance.manage')) sec.append(diskUsage(s));
  return sec;
}

/** What uses the server's disk, and the button that cleans the caches. */
function diskUsage(s) {
  const box = h('div', { class: 'st-disk', hidden: true });
  let timer;
  s.add(() => clearTimeout(timer));
  const clean = button('Clean caches now', { icon: 'trash', size: 'sm', onclick: () => busy(clean, async () => {
    try {
      toast(cleanedText(await api.disk.clean()), { tone: 'ok' });
      await load(true);
    } catch (err) { toastError(err); }
  }) });
  const paint = (u) => {
    const rows = usageRows(u);
    fill(box, h('div', { class: 'list boxed st-group' },
      setting('What uses the server\'s disk', rows.length ? ['Measured ', timeEl(u.measured_at), u.measuring ? ', measuring again' : ''] : 'Being measured', clean),
      rows.length ? rows.map((r) => setting(r.title, r.hint, h('span', { class: 'muted st-size' }, r.size))) : skeleton({ rows: 5 })));
  };
  const load = async (refresh) => {
    clearTimeout(timer);
    try {
      const u = await api.disk.usage(refresh);
      if (!s.alive) return;
      box.hidden = false;
      paint(u);
      if (u.measuring) timer = setTimeout(() => load(false), 2000);
    } catch (err) {
      if (s.alive && !api.isMissing(err)) { box.hidden = false; fill(box, errorBox(err, () => load(false), 'The use of the disk could not be read')); }
    }
  };
  load(false);
  return box;
}
