import test from 'node:test';
import assert from 'node:assert/strict';
import { domainStatus, everyServer } from '../ui/static/js/lib/dns.js';

const machine = (id, reachable = true, drained = false) => ({ id, name: `name-${id}`, reachable, drained });
const rec = (machine_id, value, extra) => ({ machine_id, type: value.includes(':') ? 'AAAA' : 'A', value, ...extra });
const values = (rs) => rs.map((r) => r.value);

test('a domain says where it leads and what it should have', () => {
  const ms = [machine('a'), machine('b'), machine('c', false)];
  const [a, b, c] = [rec('a', '192.0.2.1'), rec('b', '192.0.2.2'), rec('c', '192.0.2.3')];
  const look = (state, records = [], others = [], problems = [], error) =>
    domainStatus({ state, records, others, error, problems: problems.map((address) => ({ address, why: 'no answer' })) }, ms, [a, b, c]);
  const every = ['192.0.2.1', '192.0.2.2', '192.0.2.3'];
  assert.equal(look('ok', [a, b, c]).pill[1], 'ok');
  const one = look('ok', [b]);
  assert.equal(one.pill[1], 'warning');
  assert.match(one.why, /^Works, but name-a, name-c is missing.* it goes on working/);
  assert.deepEqual(values(one.records), every);
  const partly = look('partly', [b, c], ['203.0.113.9'], ['203.0.113.9', '192.0.2.3']);
  assert.deepEqual(values(partly.records), every);
  assert.match(partly.why, /203\.0\.113\.9.*name-c.*Remove/);
  assert.doesNotMatch(look('partly', [b, c], [], ['192.0.2.3']).why, /Remove/);
  assert.match(look('down', [c]).why, /name-c/);
  assert.deepEqual(values(look('down', [c]).records), every);
  assert.match(look('elsewhere', [], ['203.0.113.9'], ['203.0.113.9']).why, /203\.0\.113\.9: no answer/);
  const proxied = look('ok', [], ['104.16.0.1', '104.16.0.2']);
  assert.equal(proxied.pill[1], 'ok');
  assert.match(proxied.why, /proxy \(104\.16\.0\.1, 104\.16\.0\.2\)/);
  assert.deepEqual(values(proxied.records), every, 'where the proxy should lead');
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
