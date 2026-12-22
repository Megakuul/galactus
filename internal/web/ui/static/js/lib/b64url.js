// base64url and the WebAuthn JSON <-> ArrayBuffer conversions.
//
// The server (go-webauthn) sends options with binary fields as base64url
// strings and expects the credential back in the same JSON form (the shape of
// PublicKeyCredential.toJSON()). Browsers that implement
// PublicKeyCredential.parseCreationOptionsFromJSON could do this natively, but
// not all do, so we convert by hand.

/** @param {ArrayBuffer|ArrayBufferView} buf */
export function encode(buf) {
  const bytes = buf instanceof ArrayBuffer
    ? new Uint8Array(buf)
    : new Uint8Array(buf.buffer, buf.byteOffset, buf.byteLength);
  let bin = '';
  for (let i = 0; i < bytes.length; i += 0x8000) {
    bin += String.fromCharCode.apply(null, bytes.subarray(i, i + 0x8000));
  }
  return btoa(bin).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
}

/**
 * Decodes base64url (and, leniently, standard base64 with or without
 * padding) into an ArrayBuffer.
 * @param {string} str
 * @returns {ArrayBuffer}
 */
export function decode(str) {
  if (typeof str !== 'string') throw new TypeError('base64url: expected a string');
  let s = str.trim().replace(/-/g, '+').replace(/_/g, '/').replace(/=+$/, '');
  if (/[^A-Za-z0-9+/]/.test(s) || s.length % 4 === 1) {
    throw new Error('base64url: invalid input');
  }
  s += '='.repeat((4 - (s.length % 4)) % 4);
  const bin = atob(s);
  const out = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
  return out.buffer;
}

function descriptorsFromJSON(list) {
  if (!Array.isArray(list)) return undefined;
  return list.map((d) => ({ ...d, id: decode(d.id) }));
}

// go-webauthn wraps the options as {"publicKey": {...}, "mediation": ...};
// other servers send them bare. Accept both.
function unwrap(json) {
  if (!json || typeof json !== 'object') throw new Error('WebAuthn: options missing');
  if (json.publicKey && typeof json.publicKey === 'object') {
    return { publicKey: json.publicKey, mediation: json.mediation };
  }
  return { publicKey: json, mediation: undefined };
}

/** Options for navigator.credentials.create(). */
export function creationOptionsFromJSON(json) {
  const { publicKey: pk, mediation } = unwrap(json);
  if (!pk.challenge || !pk.user || pk.user.id == null) {
    throw new Error('WebAuthn: creation options lack challenge or user');
  }
  const publicKey = {
    ...pk,
    challenge: decode(pk.challenge),
    user: { ...pk.user, id: decode(pk.user.id) },
  };
  const exclude = descriptorsFromJSON(pk.excludeCredentials);
  if (exclude) publicKey.excludeCredentials = exclude;
  const out = { publicKey };
  if (mediation) out.mediation = mediation;
  return out;
}

/** Options for navigator.credentials.get(). */
export function requestOptionsFromJSON(json) {
  const { publicKey: pk, mediation } = unwrap(json);
  if (!pk.challenge) throw new Error('WebAuthn: request options lack a challenge');
  const publicKey = { ...pk, challenge: decode(pk.challenge) };
  const allow = descriptorsFromJSON(pk.allowCredentials);
  if (allow) publicKey.allowCredentials = allow;
  const out = { publicKey };
  // "conditional" mediation needs an autofill input; a button-driven login
  // must not inherit it.
  if (mediation && mediation !== 'conditional') out.mediation = mediation;
  return out;
}

const b = (v) => (v == null ? undefined : encode(v));

/**
 * Serialises a PublicKeyCredential (attestation or assertion) to JSON with
 * base64url strings, as PublicKeyCredential.toJSON() would.
 */
export function credentialToJSON(cred) {
  if (!cred) throw new Error('WebAuthn: no credential');
  const r = cred.response || {};
  const response = { clientDataJSON: b(r.clientDataJSON) };
  if (r.attestationObject) {
    response.attestationObject = b(r.attestationObject);
    if (typeof r.getTransports === 'function') {
      try { response.transports = r.getTransports(); } catch { /* optional */ }
    }
    if (typeof r.getAuthenticatorData === 'function') {
      try { response.authenticatorData = b(r.getAuthenticatorData()); } catch { /* optional */ }
    }
    if (typeof r.getPublicKey === 'function') {
      try {
        const pkey = r.getPublicKey();
        if (pkey) response.publicKey = b(pkey);
      } catch { /* optional */ }
    }
    if (typeof r.getPublicKeyAlgorithm === 'function') {
      try { response.publicKeyAlgorithm = r.getPublicKeyAlgorithm(); } catch { /* optional */ }
    }
  } else {
    response.authenticatorData = b(r.authenticatorData);
    response.signature = b(r.signature);
    if (r.userHandle && r.userHandle.byteLength) response.userHandle = b(r.userHandle);
  }
  let ext = {};
  if (typeof cred.getClientExtensionResults === 'function') {
    try { ext = cred.getClientExtensionResults() || {}; } catch { ext = {}; }
  }
  const out = {
    id: cred.id,
    rawId: b(cred.rawId),
    type: cred.type || 'public-key',
    response,
    clientExtensionResults: ext,
  };
  if (cred.authenticatorAttachment) out.authenticatorAttachment = cred.authenticatorAttachment;
  return out;
}

/** Decodes a VAPID public key for PushManager.subscribe(). */
export function vapidKey(str) {
  return new Uint8Array(decode(str));
}
