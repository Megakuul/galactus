import test from 'node:test';
import assert from 'node:assert/strict';
import { reserved, byProject, rollbackCommit, machineState, updateState, lossState, serviceState, nameProblem, projectURL, addressName, addressProblem, domainOf, domainProblem, ownDomains, readDomains, domainsProblem, lostText, outlook, failedOver, restoreView, restoresEnded, failoverChoice, failoverChoices, failoverRequest, ifLost } from '../ui/static/js/lib/cluster.js';

const svc = (name, project_id, machine_id, memory_mb) => ({ name, project_id, machine_id, spec: { memory_mb } });
const dep = (commit, state, project_id = 'p', cluster_id = 'c') => ({ commit, state, project_id, cluster_id });

test('memory is what the services on a machine reserve', () => {
  const all = [svc('a', 'p', 'm1', 256), svc('b', 'p', 'm2', 512), svc('c', 'q', 'm1', 100)];
  assert.equal(reserved({ id: 'm1' }, all), 356);
  assert.equal(reserved({ id: 'm3' }, all), 0);
});

test('a lost server says what waits and what happens by itself', () => {
  const now = Date.parse('2026-12-25T12:00:00Z');
  const v = (name, more) => ({ project_id: 'p', name, ...more });
  const due = { failover_minutes: 15, failover_at: '2026-12-25T12:12:00Z' };
  assert.equal(lostText([v('db'), v('cache', due)], () => 'Shop', now), '1 service waits for you: Shop: db. Shop: cache starts from its latest backup in about 12 min unless the server answers');
  assert.equal(outlook(v('db', { failover_minutes: 15, move_error: 'there is no backup of db\nmore' }), now), 'could not start from its backup: there is no backup of db');
  assert.equal(outlook(v('db', { move_error: 'no room' }), now), '');
});

test('a service that runs from a backup is told once', () => {
  const view = (at) => [{ services: [{ id: 'v', restored: at && { at } }] }];
  assert.equal(failedOver(view(), view('1')).length, 1);
  assert.equal(failedOver(view('1'), view('1')).length, 0);
  assert.equal(failedOver([], view('1')).length, 0, 'it was so before');
});

test('the choice that is set can be shown, whatever it is', () => {
  const values = (v) => failoverChoices(v).map((c) => c.value);
  assert.deepEqual(values({}), ['wait', 'copy:1', 'copy:5', 'copy:15', 'copy:60', 'backup:5', 'backup:15', 'backup:30', 'backup:60', 'backup:240', 'backup:720']);
  const label = (v) => failoverChoices(v).find((c) => c.value === failoverChoice(v)).label;
  assert.equal(label({ failover_minutes: 90 }), 'Latest backup, after 90 minutes');
  assert.equal(label({ failover_loss_minutes: 1 }), 'Copy, at most 1 minute lost');
  assert.equal(label({ failover_loss_minutes: 30 }), 'Copy, at most 30 minutes lost');
  assert.equal(label({}), 'Wait for me');
  assert.deepEqual(['wait', 'copy:5', 'backup:60'].map(failoverRequest), [{ minutes: 0, loss_minutes: 0 }, { minutes: 0, loss_minutes: 5 }, { minutes: 60, loss_minutes: 0 }]);
});

test('what would happen is a warning where something else was wanted', () => {
  const v = (does, more) => ({ if_lost: { does, text: 'x' }, spec: { persistent: true }, ...more });
  assert.equal(ifLost({ spec: {} }), null);
  assert.equal(ifLost(v('copy', { failover_loss_minutes: 1 })).tone, 'ok');
  assert.equal(ifLost(v('waits', { failover_loss_minutes: 1 })).tone, 'warning');
  assert.equal(ifLost(v('waits')).tone, 'muted', 'that is the choice');
  assert.equal(ifLost(v('waits', { spec: {} })).tone, 'warning', 'without data it should move');
  assert.match(outlook({ copy_problem: 'its copy was 5m old' }), /did not go on .*: its copy was 5m old\. It waits/);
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
  assert.match(updateState({ update: 'off' }).text, /not set up yet/);
  assert.match(updateState({ update: 'off', update_detail: 'waits until the update works on a' }).hint, /waits until the update works on a\./);
  assert.match(updateState({ update: 'disabled' }).text, /off by you/);
  assert.match(updateState({ update: 'manual' }).text, /not update/);
  assert.match(updateState({ update: 'setup', update_detail: 'builds the new version' }).hint, /Now it builds the new version\./);
  assert.match(updateState({ update: 'setup_failed', update_detail: 'SSH does not answer' }).problem, /SSH does not answer/);
  for (const update of ['off', 'setup', 'failed']) assert.equal(updateState({ update }).problem, undefined);
  assert.equal(updateState({ update: 'restart' }).text, 'restart due');
});

test('a server that the others could not replace says what would stay behind', () => {
  assert.equal(lossState({}), null);
  assert.equal(lossState({ stranded: [] }), null);
  assert.match(lossState({ stranded: ['web', 'db', 'web'] }).hint, /no room for web, db\./);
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

test('a restore says where it is, how it ended and what became of the old data', () => {
  const zero = '0001-01-01T00:00:00Z';
  const at = (step, more) => ({ id: 'v', name: 'db', restore: { step, backup: '2026-12-25T13:00:00Z', started_at: '2026-12-25T15:00:00Z', ...more } });
  const states = (v) => restoreView(v).steps.map((s) => s.status).join(' ');
  assert.equal(restoreView({ name: 'db' }), null);
  const copying = at('copy', { saved_at: '2026-12-25T15:00:10Z', ended_at: zero });
  assert.equal(states(copying), 'done done active todo todo');
  assert.equal(serviceState({ ...copying, state: 'down' })[0], 'restoring');
  assert.match(restoreView(copying).more, /off meanwhile/);
  const end = { ended_at: '2026-12-25T15:01:00Z' };
  const good = at('check', { ...end, saved_at: '2026-12-25T15:00:10Z' });
  assert.equal(states(good), 'done done done done done');
  assert.match(restoreView(good).text, /^db has the data from .* and works$/);
  assert.match(restoreView(good).more, /^The data it had before is the backup of /);
  const bad = at('copy', { ...end, error: 'stopped halfway\n', save_error: 'no room' });
  assert.equal(states(bad), 'warn done failed todo todo');
  assert.match(restoreView(bad).text, /was not restored$/);
  assert.equal(restoreView(bad).more, 'Stopped halfway\nThe data it had before could not be saved: no room');
  assert.match(restoreView(at('check', { ...end, error: 'exit 1' })).text, /is back, but db does not answer/);
  const start = restoreView(at('start', { ...end, error: 'job failed' }));
  assert.match(start.text, /is back, but db was not seen running$/);
  assert.ok(start.back && !restoreView(bad).back && !restoreView(good).back);
  const view = (v) => [{ services: [v] }];
  assert.equal(restoresEnded(view(copying), view(good)).length, 1);
  assert.equal(restoresEnded(view(good), view(good)).length, 0);
  assert.equal(restoresEnded([], view(good)).length, 0);
});
