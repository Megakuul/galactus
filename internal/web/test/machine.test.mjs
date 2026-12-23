import test from 'node:test';
import assert from 'node:assert/strict';
import { hostProblem, installState, loginOf, machineName, openInstalls, restartWaits, resumeLog } from '../ui/static/js/lib/machine.js';

test('the address may name a user and a port', () => {
  assert.deepEqual(loginOf('192.0.2.10'), { user: 'root', host: '192.0.2.10', port: 22 });
  assert.deepEqual(loginOf(' nixos@box.example.org:2222 '), { user: 'nixos', host: 'box.example.org', port: 2222 });
  assert.deepEqual(loginOf('2001:db8::7'), { user: 'root', host: '2001:db8::7', port: 22 });
  assert.deepEqual(loginOf('me@2001:db8::7'), { user: 'me', host: '2001:db8::7', port: 22 });
});

test('what is no address is named', () => {
  for (const ok of ['192.0.2.10', 'root@box', 'box.example.org:22', '2001:db8::7']) assert.equal(hostProblem(ok), '', ok);
  for (const bad of ['', '-oProxyCommand=x', 'a b', 'Root User@box', 'box:70000', 'https://box/']) assert.notEqual(hostProblem(bad), '', bad);
});

test('a name is made of what a host name may have', () => {
  assert.equal(machineName('rescue.local_1'), 'rescuelocal1');
  assert.equal(machineName('-box-'), 'box');
  assert.equal(machineName(undefined), '');
});

test('installations are shown until they are done, failed ones until tried again', () => {
  const at = (min) => new Date(Date.UTC(2026, 0, 1, 0, min)).toISOString();
  const all = [
    { id: 'wait', host: 'd', role: 'cluster', cluster_id: 'c', state: 'queued', started_at: at(9) },
    { id: 'again', host: 'a', role: 'cluster', cluster_id: 'c', state: 'installing', started_at: at(8) },
    { id: 'node', host: 'f', state: 'installing', started_at: at(7) },
    { id: 'done', host: 'c', role: 'cluster', cluster_id: 'c', state: 'installed', started_at: at(6) },
    { id: 'bad', host: 'b', role: 'cluster', cluster_id: 'c', state: 'interrupted', started_at: at(5) },
    { id: 'old', host: 'a', role: 'cluster', cluster_id: 'c', state: 'failed', started_at: at(4) },
  ];
  all.push({ id: 'other', host: 'a', role: 'cluster', cluster_id: 'd', state: 'failed', started_at: at(3) });
  assert.deepEqual(openInstalls(all, 'c').map((m) => m.id), ['bad', 'again', 'wait']);
  assert.deepEqual(openInstalls(all, 'd').map((m) => m.id), ['other']);
  assert.deepEqual(openInstalls(all, '').map((m) => m.id), ['node']);
  assert.equal(installState({ state: 'queued' })[0], 'waiting');
});

test('what a restart waits for is said', () => {
  assert.equal(restartWaits([{ name: 'a', state: 'installing' }]), '');
  assert.match(restartWaits([{ name: 'a', holds_restart: true }, { name: 'b', holds_restart: true }]), /installation of a, b is over/);
});

test('a log that starts over goes on where it was', () => {
  let out = '';
  const log = resumeLog((c) => { out += c; });
  log.push('one\ntw');
  log.restart();
  log.push('on');
  log.push('e\ntwo\nth');
  log.restart();
  log.push('one\ntwo\nthree\n');
  log.push('four\n');
  assert.equal(out, 'one\ntwo\nthree\nfour\n');
});
