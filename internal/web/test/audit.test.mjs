import test from 'node:test';
import assert from 'node:assert/strict';
import { auditActions, matchAudit, resultTone } from '../ui/static/js/lib/audit.js';

test('results read as good, bad or neither', () => {
  for (const ok of ['ok', 'live', 'rolled back', 'created', 'joined']) assert.equal(resultTone(ok), 'ok', ok);
  for (const bad of ['failed: no room', 'error: x', 'refused']) assert.equal(resultTone(bad), 'danger', bad);
  assert.equal(resultTone('requested'), 'muted');
  assert.equal(resultTone(undefined), 'muted');
});

test('the log is filtered by action and text', () => {
  const log = [{ action: 'move', detail: 'web', result: 'ok', session_id: '' }, { action: 'deploy', detail: 'abc123', result: 'live', session_id: 's' }, { action: 'move', result: 'ok', session_id: 's' }];
  const find = (action, text) => log.filter((e) => matchAudit(e, action, text, 'Orbit')).length;
  assert.deepEqual(auditActions(log), ['deploy', 'move']);
  assert.deepEqual([find('', ''), find('move', ''), find('', 'ABC'), find('', 'orbit'), find('', 'you'), find('deploy', 'web')], [3, 2, 1, 3, 1, 0]);
});
