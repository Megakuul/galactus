import test from 'node:test';
import assert from 'node:assert/strict';
import { reserved, byProject, rollbackCommit, machineState, updateState, serviceState, nameProblem, projectURL, addressName, addressProblem, domainOf, domainProblem, ownDomains, readDomains, domainsProblem } from '../ui/static/js/lib/cluster.js';

const svc = (name, project_id, machine_id, memory_mb) => ({ name, project_id, machine_id, spec: { memory_mb } });
const dep = (commit, state, project_id = 'p', cluster_id = 'c') => ({ commit, state, project_id, cluster_id });

test('memory is what the services on a machine reserve', () => {
  const all = [svc('a', 'p', 'm1', 256), svc('b', 'p', 'm2', 512), svc('c', 'q', 'm1', 100)];
  assert.equal(reserved({ id: 'm1' }, all), 356);
  assert.equal(reserved({ id: 'm3' }, all), 0);
});

test('services are grouped by project, both in order of their names', () => {
  const groups = byProject([svc('web', 'p2', 'm', 1), svc('db', 'p1', 'm', 1), svc('api', 'p2', 'm', 1)], (id) => ({ p1: 'Zebra', p2: 'Ant' })[id]);
  assert.deepEqual(groups.map(([id, vs]) => [id, vs.map((v) => v.name)]), [['p2', ['api', 'web']], ['p1', ['db']]]);
});

test('a rollback goes to the version before the live one, once', () => {
  assert.equal(rollbackCommit([], 'p', 'c'), '');
  assert.equal(rollbackCommit([dep('a', 'live')], 'p', 'c'), '');
  assert.equal(rollbackCommit([dep('c', 'failed'), dep('b', 'live'), dep('b', 'live'), dep('x', 'live', 'q'), dep('y', 'live', 'p', 't'), dep('a', 'live')], 'p', 'c'), 'a');
  assert.equal(rollbackCommit([dep('a', 'rolled_back'), dep('b', 'live'), dep('a', 'live')], 'p', 'c'), '');
});

test('every cluster has its own version to go back to', () => {
  const deps = [dep('c', 'live', 'p', 'one'), dep('c', 'live', 'p', 'two'), dep('b', 'live', 'p', 'one'), dep('a', 'live', 'p', 'two')];
  assert.equal(rollbackCommit(deps, 'p', 'one'), 'b');
  assert.equal(rollbackCommit(deps, 'p', 'two'), 'a');
  assert.equal(rollbackCommit(deps, 'p', 'three'), '');
  assert.equal(rollbackCommit([dep('b', 'rolled_back', 'p', 'one'), ...deps], 'p', 'two'), 'a', 'a rollback elsewhere changes nothing here');
});

test('states', () => {
  assert.equal(machineState({ reachable: false, drained: true })[1], 'danger');
  assert.equal(machineState({ reachable: true, drained: true })[1], 'warning');
  assert.equal(machineState({ reachable: true })[1], 'ok');
  assert.equal(serviceState({ state: 'down', moving: true })[0], 'moving');
  assert.equal(serviceState({ state: 'failing' })[1], 'danger');
});

test('updates are mentioned when there is something to do', () => {
  for (const m of [{}, { update: 'on' }]) assert.equal(updateState(m), null);
  assert.equal(updateState({ update: 'failed' }).tone, 'danger');
  assert.match(updateState({ update: 'off' }).text, /not update/);
  assert.equal(updateState({ update: 'restart' }).text, 'restart due');
});

test('names of clusters and machines', () => {
  assert.equal(nameProblem('node-1'), '');
  for (const bad of ['', 'Node', '-a', 'a.b']) assert.notEqual(nameProblem(bad), '', bad);
});

test('the address of a project', () => {
  const c = { services: [{ project_id: 'p' }, { project_id: 'p', url: 'https://shop.preview.test' }, { project_id: 'q' }] };
  assert.equal(projectURL(c, 'p'), 'https://shop.preview.test');
  assert.equal(projectURL(c, 'q'), '');
  assert.equal(projectURL(undefined, 'p'), '');
  assert.equal(addressName('My  Shop!'), 'my-shop');
  assert.equal(addressName('***'), 'app');
  for (const good of ['a', 'my-shop', '2048']) assert.equal(addressProblem(good), '', good);
  for (const bad of ['', '-a', 'a-', 'a.b', 'A', 'a'.repeat(64)]) assert.notEqual(addressProblem(bad), '', bad);
});

test('a domain is taken with its wildcard or without', () => {
  assert.equal(domainOf(' *.Apps.Example.org. '), 'apps.example.org');
  assert.equal(domainProblem('apps.example.org'), '');
  assert.equal(domainProblem(''), '', 'none');
  for (const bad of ['apps', 'https://apps.example.org', '192.0.2.1', 'a b.org', '*.*.org']) assert.notEqual(domainProblem(bad), '', bad);
});

test('domains of the user\'s own are read as typed or pasted, and checked', () => {
  assert.deepEqual(readDomains(' https://Shop.example.org/cart?x=1, www.example.org.\nshop.example.org '), ['shop.example.org', 'www.example.org']);
  assert.deepEqual(readDomains(''), []);
  assert.equal(domainsProblem(['shop.example.org'], 'preview.example'), '');
  assert.equal(domainsProblem([], ''), '');
  assert.match(domainsProblem(['a.preview.example'], 'preview.example'), /preview domain/);
  assert.match(domainsProblem(['shop.apps.example.org'], '', 'apps.example.org'), /cluster’s domain/);
  assert.equal(domainsProblem(['apps.example.org', 'shop.example.org'], '', 'apps.example.org'), '');
  for (const bad of ['shop', '10.0.0.1', '-a.example.org', 'a_b.example.org', '*.example.org']) assert.match(domainsProblem([bad], ''), /full host name/, bad);
  const c = { services: [{ project_id: 'p' }, { project_id: 'p', own_domains: ['a.example.org'] }] };
  assert.deepEqual(ownDomains(c, 'p'), ['a.example.org']);
  assert.deepEqual(ownDomains(c, 'q'), []);
  assert.deepEqual(ownDomains(undefined, 'p'), []);
});
