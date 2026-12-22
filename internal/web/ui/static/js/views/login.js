// The door: first-run setup (setup token + first passkey) or login with a
// passkey. Which one is asked of the server, and the screen switches if the
// server then says otherwise.

import { h, icon, mount as fill } from '../core/dom.js';
import { scope } from '../core/store.js';
import * as api from '../core/api.js';
import * as auth from '../core/auth.js';
import { busy, field, note, errorBox, spinner, errMsg } from '../ui/kit.js';

/** What the user should read for a failed ceremony, by status. */
function explain(err, what) {
  switch (err && err.status) {
    case 403: return 'The setup token was not accepted. Check it against the galactusd log and try again.';
    case 429: return 'Too many attempts. Wait a minute, then try again.';
    case 400: return `The ${what} took too long or was already used. Try again.`;
    default: return errMsg(err);
  }
}

export function mount(root, _params, ctx) {
  const s = scope();
  ctx.setTitle('Log in');

  const body = h('div', { class: 'lg-body' });
  const mark = document.querySelector('link[rel="icon"]');
  fill(root, h('div', { class: 'lg' },
    h('div', { class: 'lg-sky', 'aria-hidden': 'true' }, h('i'), h('i'), h('i'), h('i')),
    h('div', { class: 'lg-card' },
      h('div', { class: 'lg-brand' },
        h('img', { class: 'lg-mark', src: mark ? mark.href : '', alt: '', width: 56, height: 56 }),
        h('h1', { class: 'lg-name', tabindex: '-1' }, 'Galactus'),
        h('p', { class: 'lg-tag' }, 'Your fleet of coding agents and the machines they run on, in one console.')),
      body),
    h('p', { class: 'lg-foot' }, icon('shield'), 'Passkeys only. There is no password to steal.')));

  const unsupported = () => note('This browser cannot use passkeys. Open Galactus over HTTPS in a current Safari, Chrome, Edge or Firefox.', { tone: 'danger', icon: 'alert' });
  const done = () => window.dispatchEvent(new CustomEvent('galactus:login'));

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
      done();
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
    const name = h('input', { class: 'input', type: 'text', value: auth.deviceName(), maxlength: 60, autocomplete: 'off', enterkeyhint: 'go' });
    const err = h('div', { class: 'lg-err' });
    const go = h('button', { class: 'btn btn-primary btn-lg btn-block', type: 'submit', disabled: !auth.supported() }, icon('fingerprint'), 'Create passkey');
    const form = h('form', { class: 'lg-form', novalidate: true },
      h('div', { class: 'lg-step' }, h('span', { class: 'label' }, 'First run'), h('h2', { class: 'lg-step-title' }, 'Create the first passkey')),
      message ? note(message, { tone: 'accent' }) : null,
      auth.supported() ? null : unsupported(),
      field('Setup token', token, 'Printed in the galactusd log on first start. It proves you run this server.'),
      field('Passkey name', name, 'So you can tell your passkeys apart later.'),
      go, err);
    form.addEventListener('submit', (e) => {
      e.preventDefault();
      const value = token.value.trim();
      if (!value) { fill(err, h('p', { class: 'inline-error', role: 'alert' }, 'Enter the setup token from the galactusd log.')); token.focus(); return; }
      busy(go, async () => {
        try {
          await auth.register({ setupToken: value, name: name.value.trim() || auth.deviceName() });
        } catch (e2) {
          // Someone (you, elsewhere) already finished setup.
          if (e2 && e2.status === 401) { showLogin('A passkey already exists on this server. Log in with it; more can be added in Settings.'); return; }
          if (e2 && e2.status === 403) token.select();
          throw new Error(explain(e2, 'setup'));
        }
        done();
      }, err);
    });
    fill(body, form);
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
    if (st.logged_in && !st.setup_needed) { done(); return; }
    if (st.setup_needed) showSetup(); else showLogin();
  }
  load();

  return { dispose: () => s.dispose() };
}
