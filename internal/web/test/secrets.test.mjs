import test from 'node:test';
import assert from 'node:assert/strict';
import { missingSecrets, secretNameProblem, secretUsers, secretValue, secretsLine, secretsOf, secretsOnly } from '../ui/static/js/lib/secrets.js';

const cluster = {
  secrets: [{ project_id: 'p', name: 'SMTP' }, { project_id: 'p', name: 'KEY', missing: true }, { project_id: 'q', name: 'OTHER' }],
  services: [{ project_id: 'p', name: 'web', spec: {} }, { project_id: 'p', name: 'job', spec: { secrets: ['KEY'] } }, { project_id: 'p', name: 'db', spec: { secrets: [] } }],
};

test('the secrets of a project, those a deployment waits for first', () => {
  assert.deepEqual(secretsOf(cluster, 'p').map((x) => x.name), ['KEY', 'SMTP']);
  assert.deepEqual(missingSecrets(cluster, 'p'), ['KEY']);
  assert.deepEqual(secretsOf({ name: 'an older server' }, 'p'), []);
  assert.deepEqual(secretsOnly(cluster), ['q']);
  assert.equal(secretsLine(cluster, 'p'), 'Needs a value: KEY');
  assert.equal(secretsLine(cluster, 'q'), '1 secret: OTHER');
  assert.equal(secretsLine(cluster, 'x'), 'No secrets');
});

test('a service gets all secrets unless it lists some', () => {
  assert.deepEqual(secretUsers(cluster, 'p', 'SMTP'), ['web']);
  assert.deepEqual(secretUsers(cluster, 'p', 'KEY'), ['web', 'job']);
});

test('names are those of environment variables', () => {
  assert.equal(secretNameProblem('STRIPE_KEY'), '');
  for (const bad of ['', '1A', 'A-B', 'PORT', 'GALACTUS_X']) assert.notEqual(secretNameProblem(bad), '');
});

test('a pasted line loses its line break, a key of several lines nothing', () => {
  assert.equal(secretValue(' sk_live_1\n'), 'sk_live_1');
  assert.equal(secretValue('-----BEGIN\nabc\n-----END\n'), '-----BEGIN\nabc\n-----END\n');
  assert.equal(secretValue('\n  '), '');
});
