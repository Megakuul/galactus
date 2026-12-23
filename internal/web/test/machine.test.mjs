import test from 'node:test';
import assert from 'node:assert/strict';
import { hostProblem, loginOf, machineName } from '../ui/static/js/lib/machine.js';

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
