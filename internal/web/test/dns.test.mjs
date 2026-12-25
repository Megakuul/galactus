import test from 'node:test';
import assert from 'node:assert/strict';
import { advised, domainStatus, everyServer } from '../ui/static/js/lib/dns.js';

const machine = (id, reachable = true, drained = false) => ({ id, name: `name-${id}`, reachable, drained });
const rec = (machine_id, value, extra) => ({ machine_id, type: value.includes(':') ? 'AAAA' : 'A', value, ...extra });
const values = (rs) => rs.map((r) => r.value);

test('the records to create are those of one server that works', () => {
  const a = rec('a', '192.0.2.1'), b = rec('b', '192.0.2.2'), b6 = rec('b', '2001:db8::2');
  assert.deepEqual(values(advised([machine('a'), machine('b')], [a, b, b6])), ['192.0.2.1']);
  assert.deepEqual(values(advised([machine('a', false), machine('b')], [a, b, b6])), ['192.0.2.2', '2001:db8::2']);
  assert.deepEqual(values(advised([machine('a', true, true), machine('b')], [a, b])), ['192.0.2.2']);
  assert.deepEqual(values(advised([machine('a'), machine('b', false)], [rec('a', '10.0.0.1', { private: true }), b])), ['192.0.2.2']);
  assert.deepEqual(values(advised([machine('a', false)], [a])), ['192.0.2.1'], 'better than nothing');
  assert.deepEqual(values(advised([machine('a')], [rec('a', '10.0.0.1', { private: true }), rec('a', '2001:db8::1')])), ['2001:db8::1']);
  assert.deepEqual(advised([machine('a')], []), []);
});

test('a domain says where it leads and what it should have', () => {
  const ms = [machine('a'), machine('b'), machine('c', false)];
  const [a, b, c] = [rec('a', '192.0.2.1'), rec('b', '192.0.2.2'), rec('c', '192.0.2.3')];
  const look = (state, records = [], others = [], problems = [], error) =>
    domainStatus({ state, records, others, error, problems: problems.map((address) => ({ address, why: 'no answer' })) }, ms, [a, b, c]);
  const ok = look('ok', [b]);
  assert.equal(ok.pill[1], 'ok');
  assert.deepEqual(values(ok.records), ['192.0.2.2'], 'what is right stays');
  const partly = look('partly', [b, c], ['203.0.113.9'], ['203.0.113.9', '192.0.2.3']);
  assert.deepEqual(values(partly.records), ['192.0.2.2']);
  assert.match(partly.why, /203\.0\.113\.9.*name-c/);
  assert.deepEqual(values(look('partly', [c], ['203.0.113.9'], ['192.0.2.3']).records), ['192.0.2.1']);
  assert.match(look('down', [c]).why, /name-c/);
  assert.deepEqual(values(look('down', [c]).records), ['192.0.2.1']);
  assert.match(look('elsewhere', [], ['203.0.113.9'], ['203.0.113.9']).why, /203\.0\.113\.9: no answer/);
  const proxied = look('ok', [], ['104.16.0.1', '104.16.0.2']);
  assert.equal(proxied.pill[1], 'ok');
  assert.match(proxied.why, /proxy \(104\.16\.0\.1, 104\.16\.0\.2\)/);
  assert.deepEqual(values(proxied.records), ['192.0.2.1'], 'where the proxy should lead');
  const blocked = look('blocked', [a], [], ['192.0.2.1']);
  assert.equal(blocked.pill[1], 'danger');
  assert.match(blocked.why, /192\.0\.2\.1 \(name-a\): no answer/);
  assert.equal(look('missing').pill[1], 'danger');
  assert.match(look('unknown', [], [], [], 'no answer').why, /no answer/);
});

test('the domain of a cluster leads to all of its servers', () => {
  const ms = [machine('a'), machine('b'), machine('c')];
  const [a, b, c] = [rec('a', '192.0.2.1'), rec('b', '192.0.2.2'), rec('c', '10.0.0.3', { private: true })];
  assert.deepEqual(values(everyServer(ms, [a, b, c])), ['192.0.2.1', '192.0.2.2']);
  assert.deepEqual(values(everyServer(ms, [c])), ['10.0.0.3']);
  const look = (state, records = []) => domainStatus({ domain: '*.apps.example.org', state, records, others: [], problems: [] }, ms, [a, b, c]);
  assert.equal(look('ok', [a, b]).pill[1], 'ok');
  const partly = look('ok', [b]);
  assert.equal(partly.pill[1], 'warning');
  assert.match(partly.why, /name-a is missing/);
  assert.deepEqual(values(partly.records), ['192.0.2.1', '192.0.2.2']);
  assert.deepEqual(values(look('missing').records), ['192.0.2.1', '192.0.2.2']);
});
