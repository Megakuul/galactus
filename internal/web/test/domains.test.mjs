import test from 'node:test';
import assert from 'node:assert/strict';
import { certificateOf, certificateStatus, checkStatus, domainsOf, needsRecords, stepMark } from '../ui/static/js/lib/domains.js';

test('a service has its address, where it works meanwhile, and domains of its own', () => {
  const v = { url: 'https://shop.preview.test', certificate: { domain: 'shop.apps.example', state: 'waiting', error: 'no record' }, spec: { domains: ['shop.example.org'] } };
  assert.deepEqual(domainsOf(v).map((d) => [d.domain, d.check, d.address, d.problem]), [
    ['shop.apps.example', true, true, 'no record'], ['shop.preview.test', false, false, ''], ['shop.example.org', true, false, '']]);
  const moved = { url: 'https://shop.apps.example', certificate: { domain: 'shop.apps.example', state: 'valid' }, spec: {} };
  assert.deepEqual(domainsOf(moved).map((d) => [d.domain, d.status[1]]), [['shop.apps.example', 'ok']]);
  assert.deepEqual(domainsOf({ url: 'https://shop.preview.test', spec: {} }).map((d) => [d.check, d.status]), [[false, null]]);
  assert.deepEqual(domainsOf({ spec: {} }), []);
});

test('a domain of one\'s own shows its certificate once Galactus has it', () => {
  const v = (c) => ({ spec: { domains: ['shop.example.org'] }, domain_certificates: [{ domain: 'shop.example.org', ...c }] });
  assert.deepEqual(domainsOf(v({ state: 'waiting', error: 'no' }))[0].status, null, 'its server may have one');
  assert.equal(domainsOf(v({ state: 'valid', ends_at: '2027-01-01T00:00:00Z' }))[0].status[1], 'ok');
  assert.equal(certificateOf(v({ state: 'waiting' }), 'shop.example.org').state, 'waiting');
  assert.equal(certificateOf(v({}), 'other.example.org'), null);
  assert.equal(certificateOf(undefined, 'x'), null);
});

test('a certificate that works but could not be renewed is only a warning', () => {
  assert.equal(certificateStatus({ state: 'valid' })[1], 'ok');
  assert.equal(certificateStatus({ state: 'valid', error: 'x' })[1], 'warning');
  assert.equal(certificateStatus({ state: 'failed', error: 'x' })[1], 'danger');
  assert.equal(certificateStatus(undefined), null);
});

test('a check says how the domain is and whether records help', () => {
  const check = (dns, reach, certificate, more) => ({ steps: Object.entries({ dns, reach, certificate }).map(([name, state]) => ({ name, state })), ...more });
  assert.equal(checkStatus(check('ok', 'ok', 'ok'))[1], 'ok');
  assert.equal(checkStatus(check('warning', 'ok', 'ok'))[1], 'warning');
  assert.equal(checkStatus(check('ok', 'ok', 'waiting'))[1], 'live');
  assert.equal(checkStatus(check('failed', 'skipped', 'skipped'))[1], 'danger');
  assert.equal(needsRecords(check('failed', 'skipped', 'skipped')), true);
  assert.equal(needsRecords(check('ok', 'failed', 'failed')), false, 'the record is right, the port is not');
  assert.equal(needsRecords(check('ok', 'ok', 'ok', { proxied: true })), false, 'a proxy that works needs nothing');
  assert.equal(stepMark('skipped')[1], 'muted');
});
