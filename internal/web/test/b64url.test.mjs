import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  encode, decode, creationOptionsFromJSON, requestOptionsFromJSON, credentialToJSON, vapidKey,
} from '../ui/static/js/lib/b64url.js';

const bytes = (...b) => new Uint8Array(b);

test('encode is base64url without padding', () => {
  assert.equal(encode(bytes()), '');
  assert.equal(encode(bytes(0xfb, 0xff)), '-_8');
  assert.equal(encode(bytes(1, 2, 3, 4)), 'AQIDBA');
  assert.equal(encode(bytes(0xff, 0xfe, 0xfd).buffer), '__79');
  // views into a larger buffer use only their own bytes
  const big = bytes(9, 9, 1, 2, 9);
  assert.equal(encode(big.subarray(2, 4)), 'AQI');
});

test('decode accepts url and std alphabets, with or without padding', () => {
  assert.deepEqual(new Uint8Array(decode('-_8')), bytes(0xfb, 0xff));
  assert.deepEqual(new Uint8Array(decode('+/8=')), bytes(0xfb, 0xff));
  assert.deepEqual(new Uint8Array(decode('AQIDBA==')), bytes(1, 2, 3, 4));
  assert.throws(() => decode('a$b'));
  assert.throws(() => decode('abcde'));
});

test('round trip of all byte values and large input', () => {
  const all = new Uint8Array(256 * 300);
  for (let i = 0; i < all.length; i++) all[i] = i & 0xff;
  assert.deepEqual(new Uint8Array(decode(encode(all))), all);
});

test('creation options from go-webauthn shape', () => {
  const json = {
    publicKey: {
      rp: { name: 'Galactus', id: 'g.example' },
      user: { name: 'owner', displayName: 'Owner', id: encode(bytes(7, 7)) },
      challenge: encode(bytes(1, 2, 3)),
      pubKeyCredParams: [{ type: 'public-key', alg: -7 }],
      excludeCredentials: [{ type: 'public-key', id: encode(bytes(5)), transports: ['internal'] }],
      authenticatorSelection: { residentKey: 'required', userVerification: 'preferred' },
      timeout: 60000,
    },
  };
  const o = creationOptionsFromJSON(json);
  assert.ok(o.publicKey.challenge instanceof ArrayBuffer);
  assert.deepEqual(new Uint8Array(o.publicKey.challenge), bytes(1, 2, 3));
  assert.deepEqual(new Uint8Array(o.publicKey.user.id), bytes(7, 7));
  assert.equal(o.publicKey.user.name, 'owner');
  assert.deepEqual(new Uint8Array(o.publicKey.excludeCredentials[0].id), bytes(5));
  assert.deepEqual(o.publicKey.excludeCredentials[0].transports, ['internal']);
  assert.equal(o.publicKey.rp.id, 'g.example');
  // input unchanged
  assert.equal(typeof json.publicKey.challenge, 'string');
});

test('creation options bare shape and validation', () => {
  const o = creationOptionsFromJSON({ challenge: 'AQ', user: { id: 'Ag', name: 'x', displayName: 'x' }, rp: { name: 'r' } });
  assert.deepEqual(new Uint8Array(o.publicKey.challenge), bytes(1));
  assert.throws(() => creationOptionsFromJSON({ publicKey: { user: { id: 'AQ' } } }));
  assert.throws(() => creationOptionsFromJSON(null));
});

test('request options; conditional mediation dropped', () => {
  const o = requestOptionsFromJSON({
    publicKey: { challenge: 'AQID', rpId: 'g.example', allowCredentials: [{ type: 'public-key', id: 'BQ' }], userVerification: 'preferred' },
    mediation: 'conditional',
  });
  assert.deepEqual(new Uint8Array(o.publicKey.challenge), bytes(1, 2, 3));
  assert.deepEqual(new Uint8Array(o.publicKey.allowCredentials[0].id), bytes(5));
  assert.equal(o.mediation, undefined);
  const p = requestOptionsFromJSON({ publicKey: { challenge: 'AQ' } });
  assert.equal(p.publicKey.allowCredentials, undefined);
});

test('attestation credential to JSON', () => {
  const cred = {
    id: 'cred-id',
    rawId: bytes(1, 2).buffer,
    type: 'public-key',
    authenticatorAttachment: 'platform',
    response: {
      clientDataJSON: bytes(3).buffer,
      attestationObject: bytes(4).buffer,
      getTransports: () => ['internal', 'hybrid'],
      getAuthenticatorData: () => bytes(6).buffer,
      getPublicKey: () => bytes(8).buffer,
      getPublicKeyAlgorithm: () => -7,
    },
    getClientExtensionResults: () => ({ credProps: { rk: true } }),
  };
  assert.deepEqual(credentialToJSON(cred), {
    id: 'cred-id',
    rawId: 'AQI',
    type: 'public-key',
    authenticatorAttachment: 'platform',
    clientExtensionResults: { credProps: { rk: true } },
    response: {
      clientDataJSON: 'Aw',
      attestationObject: 'BA',
      transports: ['internal', 'hybrid'],
      authenticatorData: 'Bg',
      publicKey: 'CA',
      publicKeyAlgorithm: -7,
    },
  });
});

test('assertion credential to JSON; empty userHandle omitted', () => {
  const base = {
    id: 'x', rawId: bytes(1).buffer, type: 'public-key',
    response: { clientDataJSON: bytes(2).buffer, authenticatorData: bytes(3).buffer, signature: bytes(4).buffer, userHandle: bytes(5).buffer },
  };
  const j = credentialToJSON(base);
  assert.deepEqual(j.response, { clientDataJSON: 'Ag', authenticatorData: 'Aw', signature: 'BA', userHandle: 'BQ' });
  assert.deepEqual(j.clientExtensionResults, {});
  const k = credentialToJSON({ ...base, response: { ...base.response, userHandle: new ArrayBuffer(0) } });
  assert.equal('userHandle' in k.response, false);
});

test('vapid key decodes to Uint8Array', () => {
  const k = vapidKey(encode(bytes(4, 1, 2)));
  assert.ok(k instanceof Uint8Array);
  assert.deepEqual(k, bytes(4, 1, 2));
});
