// The door: first-run setup (setup token + first passkey), login with a
// passkey, or an invitation (/login#/invite/<token>), which makes a new user.
// Which of the first two is asked of the server, and the screen switches if
// the server then says otherwise.

import { h, icon, mount as fill } from '../core/dom.js';
import { scope } from '../core/store.js';
import * as api from '../core/api.js';
import * as auth from '../core/auth.js';
import { inviteToken, ROLES } from '../lib/access.js';
import { disablePush } from '../ui/notify.js';
import { NAME } from '../lib/name.js';
import { countdown, busy, field, note, errorBox, spinner, errMsg } from '../ui/kit.js';

/** What the user should read for a failed ceremony, by status. */
function explain(err, what) {
  switch (err && err.status) {
    // A login is refused for a reason of its own: the user is disabled.
    case 403: return what === 'login' ? errMsg(err) : 'The setup token was not accepted. Check it against the galactusd log and try again.';
    case 429: return 'Too many attempts. Wait a minute, then try again.';
    case 400: return `The ${what} took too long or was already used. Try again.`;
    default: return errMsg(err);
  }
}

export function mount(root, _params, ctx) {
  const s = scope();
  ctx.setTitle('Log in');

  const body = h('div', { class: 'lg-body' });
  fill(root, h('div', { class: 'lg' },
    h('div', { class: 'lg-sky', 'aria-hidden': 'true' }, h('i'), h('i'), h('i'), h('i')),
    h('div', { class: 'lg-card' },
      h('div', { class: 'lg-brand' },
        h('img', { class: 'lg-mark', src: new URL('../../icons/icon.svg', import.meta.url).href, alt: '', width: 56, height: 56 }),
        h('h1', { class: 'lg-name', tabindex: '-1' }, NAME),
        h('p', { class: 'lg-tag' }, 'Your coding agents and the machines they run on, in one console. Yes, we can.')),
      body),
    h('p', { class: 'lg-foot' }, icon('shield'), 'Passkeys only. There is no password to steal.')));

  const unsupported = () => note('This browser cannot use passkeys. Open Galactus over HTTPS in a current Safari, Chrome, Edge or Firefox.', { tone: 'danger', icon: 'alert' });
  const enter = (user) => window.dispatchEvent(new CustomEvent('galactus:login', { detail: { user: user || null } }));
  // Logged in now: as whom, the server says.
  const done = async () => enter((await api.auth.state()).user);

  function showLogin(message) {
    ctx.setTitle('Log in');
    const err = h('div', { class: 'lg-err' });
    const go = h('button', { class: 'btn btn-primary btn-lg btn-block', type: 'button', disabled: !auth.supported() }, icon('fingerprint'), 'Log in with passkey');
    go.addEventListener('click', () => busy(go, async () => {
      try {
        await auth.login();
      } catch (e) {
        // No passkey exists (yet, or any more): this is a first run.
        if (e && e.status === 409) { showSetup('No passkey is registered on this server yet. Create the first one.'); return; }
        throw new Error(explain(e, 'login'));
      }
      await done();
    }, err));
    fill(body,
      message ? note(message, { tone: 'accent' }) : null,
      auth.supported() ? null : unsupported(),
      go, err,
      h('p', { class: 'lg-hint' }, 'Your device asks for its fingerprint, face or PIN. A passkey on another device works too: choose it in the prompt.'));
    if (auth.supported()) go.focus({ preventScroll: true });
  }

  function showSetup(message) {
    ctx.setTitle('Set up');
    const token = h('input', { class: 'input mono', type: 'text', required: true, autocomplete: 'off', autocapitalize: 'off', autocorrect: 'off', spellcheck: 'false', placeholder: 'Setup token', enterkeyhint: 'next' });
    const who = h('input', { class: 'input', type: 'text', maxlength: 64, autocomplete: 'name', placeholder: 'Admin', enterkeyhint: 'next' });
    const name = h('input', { class: 'input', type: 'text', value: auth.deviceName(), maxlength: 60, autocomplete: 'off', enterkeyhint: 'go' });
    const err = h('div', { class: 'lg-err' });
    const go = h('button', { class: 'btn btn-primary btn-lg btn-block', type: 'submit', disabled: !auth.supported() }, icon('fingerprint'), 'Create passkey');
    const form = h('form', { class: 'lg-form', novalidate: true },
      h('div', { class: 'lg-step' }, h('span', { class: 'label' }, 'First run'), h('h2', { class: 'lg-step-title' }, 'Create the first passkey')),
      message ? note(message, { tone: 'accent' }) : null,
      auth.supported() ? null : unsupported(),
      field('Setup token', token, 'Printed in the galactusd log on first start. It proves you run this server.'),
      field('Your name', who, 'What others see once you invite someone. You are the administrator.'),
      field('Passkey name', name, 'So you can tell your passkeys apart later.'),
      go, err);
    form.addEventListener('submit', (e) => {
      e.preventDefault();
      const value = token.value.trim();
      if (!value) { fill(err, h('p', { class: 'inline-error', role: 'alert' }, 'Enter the setup token from the galactusd log.')); token.focus(); return; }
      busy(go, async () => {
        try {
          await auth.register({ setupToken: value, userName: who.value.trim(), name: name.value.trim() || auth.deviceName() });
        } catch (e2) {
          // Someone (you, elsewhere) already finished setup.
          if (e2 && e2.status === 401) { showLogin('A passkey already exists on this server. Log in with it; more can be added in your profile.'); return; }
          if (e2 && e2.status === 403) token.select();
          throw new Error(explain(e2, 'setup'));
        }
        await done();
      }, err);
    });
    fill(body, form);
  }

  function showInvite(token, info) {
    ctx.setTitle('Invitation');
    const role = ROLES.find((r) => r.value === info.role);
    const name = h('input', { class: 'input', type: 'text', value: auth.deviceName(), maxlength: 60, autocomplete: 'off', enterkeyhint: 'go' });
    const err = h('div', { class: 'lg-err' });
    const go = h('button', { class: 'btn btn-primary btn-lg btn-block', type: 'submit', disabled: !auth.supported() }, icon('fingerprint'), 'Create passkey');
    const form = h('form', { class: 'lg-form', novalidate: true },
      h('div', { class: 'lg-step' }, h('span', { class: 'label' }, info.existing ? 'A new passkey for you' : 'You are invited'), h('h2', { class: 'lg-step-title' }, info.existing ? `Welcome back, ${info.name}` : `Welcome, ${info.name}`)),
      role && !info.existing ? h('p', { class: 'small muted' }, h('b', null, role.label), `: ${role.text}`) : null,
      auth.supported() ? null : unsupported(),
      field('Passkey name', name, 'So you can tell your passkeys apart later. The passkey is your login; there is no password.'),
      go, err,
      h('p', { class: 'lg-hint' }, 'The link works once, for ', countdown(info.expires_at, { done: 'a moment' }), '.'));
    form.addEventListener('submit', (e) => {
      e.preventDefault();
      busy(go, async () => {
        try {
          await auth.register({ invite: token, name: name.value.trim() || auth.deviceName() });
        } catch (e2) {
          if (e2 && e2.status === 403) { showInvalid(); return; }
          throw new Error(explain(e2, 'registration'));
        }
        await done();
      }, err);
    });
    fill(body, form);
  }

  function showInvalid() {
    ctx.setTitle('Invitation');
    fill(body,
      note('This invitation is not valid any more: it was used, revoked or has expired. Ask whoever sent it for a new link.', { tone: 'warning', icon: 'hourglass' }),
      h('button', { class: 'btn btn-block', type: 'button', onclick: () => ctx.navigate('/login', { replace: true }) }, 'Log in instead'));
  }

  // The link was opened in a browser that is somebody's already.
  function showLoggedIn(user) {
    ctx.setTitle('Invitation');
    const err = h('div', { class: 'lg-err' });
    const out = h('button', { class: 'btn btn-block', type: 'button' }, icon('logout'), 'Log out and accept it');
    out.addEventListener('click', () => busy(out, async () => {
      await disablePush().catch(() => {});
      await api.auth.logout();
      window.dispatchEvent(new CustomEvent('galactus:logout', { detail: { to: `/login${location.hash}` } }));
    }, err));
    fill(body,
      note(['You are logged in', user ? [' as ', h('b', null, user.name)] : null, '. An invitation makes a new user, so it is for somebody else or for another browser.'], { tone: 'accent' }),
      h('button', { class: 'btn btn-primary btn-lg btn-block', type: 'button', onclick: () => { ctx.navigate('/', { replace: true }); } }, 'Stay logged in'),
      out, err);
  }

  async function load() {
    fill(body, h('div', { class: 'lg-wait' }, spinner()));
    let st;
    try {
      st = await api.auth.state();
    } catch (err) {
      if (s.alive) fill(body, errorBox(err, load, 'Galactus is not reachable'));
      return;
    }
    if (!s.alive) return;
    const token = inviteToken(location.hash);
    if (token && !st.setup_needed) {
      if (st.logged_in) { showLoggedIn(st.user); return; }
      try {
        const info = await api.auth.invite(token);
        if (s.alive) showInvite(token, info);
      } catch (err) {
        if (!s.alive) return;
        if (err.status === 404) showInvalid(); else fill(body, errorBox(err, load, 'The invitation could not be read'));
      }
      return;
    }
    if (st.logged_in && !st.setup_needed) { enter(st.user); return; }
    if (st.setup_needed) showSetup(); else showLogin();
  }
  load();

  // The same screen again with another link.
  return { update: () => load(), dispose: () => s.dispose() };
}
