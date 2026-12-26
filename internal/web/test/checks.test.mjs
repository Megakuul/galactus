import test from 'node:test';
import assert from 'node:assert/strict';
import { projectState, whereText, withCheck } from '../ui/static/js/lib/checks.js';

test('a check is added, changed and refused', () => {
  const one = withCheck([], '', { name: ' go-test ', run: ' go test ./... ', if: 'go.mod', os: '' });
  assert.deepEqual(one, [{ name: 'go-test', run: 'go test ./...', if: 'go.mod' }]);
  const two = withCheck(one, '', { name: 'build', run: 'nix build', os: 'linux' });
  assert.deepEqual(two.map((c) => c.name), ['build', 'go-test']);
  assert.deepEqual(withCheck(two, 'build', { name: 'nix', run: 'nix build' }).map((c) => c.name), ['go-test', 'nix']);
  assert.throws(() => withCheck(two, '', { name: 'build', run: 'x' }), /already/);
  assert.throws(() => withCheck(two, 'build', { name: 'go-test', run: 'x' }), /already/);
  assert.throws(() => withCheck([], '', { name: 'a b', run: 'x' }), /spaces/);
  assert.throws(() => withCheck([], '', { name: 'a', run: ' ' }), /command/);
});

test('what a check says about itself', () => {
  assert.equal(whereText({ if: 'go.mod', os: 'windows' }), 'projects with go.mod · on Windows');
  assert.equal(whereText({}), 'every project');
  assert.equal(projectState({ off: true, from: 'project' }).tone, 'warning');
  assert.match(projectState({ applies: false, if: 'go.mod' }).text, /no go.mod/);
  assert.equal(projectState({ applies: true, from: 'project' }).text, 'From this project');
  assert.equal(projectState({ applies: true, from: 'shared' }).text, 'For all projects');
});
