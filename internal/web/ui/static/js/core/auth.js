// Passkey registration and login against /api/v1/auth/*.

import { auth, ApiError } from './api.js';
import { withoutModals } from './dom.js';
import { creationOptionsFromJSON, requestOptionsFromJSON, credentialToJSON } from '../lib/b64url.js';

export const supported = () => typeof window.PublicKeyCredential === 'function' && !!navigator.credentials;

// Browsers report a cancelled prompt and a timeout the same way; say what
// the user can do about it rather than the DOMException text.
function explain(err) {
  if (err instanceof ApiError) return err;
  const name = err && err.name;
  if (name === 'NotAllowedError') return new Error('The passkey prompt was cancelled or timed out. Try again.');
  if (name === 'InvalidStateError') return new Error('This device already holds a passkey for Galactus.');
  if (name === 'SecurityError') return new Error('Passkeys need HTTPS and a matching domain (or localhost).');
  if (name === 'NotSupportedError') return new Error('This browser or device cannot create a suitable passkey.');
  return err instanceof Error ? err : new Error(String(err));
}

/**
 * Registers a passkey. name is what it is called in the list (e.g. "Pixel 9").
 * On the first run setupToken is required and userName is what the
 * administrator is called; invite is the token of an invitation link, which
 * makes a new user.
 */
export async function register({ setupToken, userName, invite, name } = {}) {
  if (!supported()) throw new Error('This browser does not support passkeys.');
  const body = {};
  if (setupToken) body.setup_token = setupToken;
  if (userName) body.user_name = userName;
  if (invite) body.invite = invite;
  if (name) body.name = name;
  const opts = await auth.registerBegin(body);
  let cred;
  try {
    cred = await withoutModals(() => navigator.credentials.create(creationOptionsFromJSON(opts)));
  } catch (err) {
    throw explain(err);
  }
  await auth.registerFinish(credentialToJSON(cred));
}

export async function login() {
  if (!supported()) throw new Error('This browser does not support passkeys.');
  const opts = await auth.loginBegin();
  let cred;
  try {
    cred = await withoutModals(() => navigator.credentials.get(requestOptionsFromJSON(opts)));
  } catch (err) {
    throw explain(err);
  }
  await auth.loginFinish(credentialToJSON(cred));
}

/** A reasonable default name for a new passkey: the device, roughly. */
export function deviceName() {
  const ua = navigator.userAgent;
  const os = /iPhone/.test(ua) ? 'iPhone' : /iPad/.test(ua) ? 'iPad' : /Android/.test(ua) ? 'Android' : /Mac OS X/.test(ua) ? 'Mac' : /Windows/.test(ua) ? 'Windows PC' : /Linux/.test(ua) ? 'Linux PC' : 'This device';
  const br = /Firefox\//.test(ua) ? 'Firefox' : /Edg\//.test(ua) ? 'Edge' : /Chrome\//.test(ua) ? 'Chrome' : /Safari\//.test(ua) ? 'Safari' : '';
  return br ? `${os} (${br})` : os;
}

/**
 * Proves presence with an existing passkey so that the server accepts the
 * next consequential action (docs/API.md "Re-authentication").
 */
export async function confirmPresence() {
  if (!supported()) throw new Error('This browser does not support passkeys.');
  const opts = await auth.reauthBegin();
  let cred;
  try {
    cred = await withoutModals(() => navigator.credentials.get(requestOptionsFromJSON(opts)));
  } catch (err) {
    throw explain(err);
  }
  return auth.reauthFinish(credentialToJSON(cred));
}
