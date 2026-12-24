import test from 'node:test';
import assert from 'node:assert/strict';
import { can, levelOf, reaches, shareable, shareSummary, inviteToken, initials, byRole } from '../ui/static/js/lib/access.js';

const mira = { id: 'm', name: 'Mira', role: 'member', permissions: ['projects.create'] };
const users = [{ id: 'a', name: 'Ada', role: 'admin' }, mira, { id: 'j', name: 'Jonas', role: 'guest' }, { id: 't', name: 'Theo', role: 'member', disabled: true }];

test('permissions come from the user; a server without users holds nothing back', () => {
  assert.equal(can(mira, 'projects.create'), true);
  assert.equal(can(mira, 'users.manage'), false);
  assert.equal(can({ id: 'j', role: 'guest', permissions: null }, 'projects.create'), false);
  assert.equal(can(null, 'users.manage'), true);
});

test('levels', () => {
  const shares = { project: { p: { owner: 'a', level: 'read' } } };
  assert.equal(levelOf(users[0], {}, 'project', 'p'), 'manage');
  assert.equal(levelOf(mira, shares, 'project', 'p'), 'read');
  assert.equal(levelOf(mira, shares, 'project', 'other'), 'none');
  assert.equal(levelOf(mira, shares, 'node', 'p'), 'none');
  assert.equal(levelOf(null, null, 'node', 'p'), 'manage');
  assert.equal(reaches('use', 'read'), true);
  assert.equal(reaches('read', 'use'), false);
  assert.equal(reaches('none', 'read'), false);
});

test('a maintainer reaches everything, a blocked user is offered nothing new', () => {
  const lena = { id: 'l', name: 'Lena', role: 'maintainer', permissions: ['instance.manage'] };
  assert.equal(levelOf(lena, {}, 'project', 'p'), 'manage');
  assert.equal(can(lena, 'settings.manage'), false);
  const people = [...users, lena, { id: 'r', name: 'Ravi', role: 'member', blocked: true }];
  assert.deepEqual(shareable(people, { owner: 'm', grants: {} }).map((u) => u.id), ['j']);
  assert.deepEqual(shareable(people, { owner: 'm', grants: { r: 'use' } }).map((u) => u.id), ['j', 'r']);
  assert.deepEqual([...people].sort(byRole).slice(0, 2).map((u) => u.id), ['a', 'l']);
});

test('sharing leaves out owner, administrators and disabled users without a grant', () => {
  assert.deepEqual(shareable(users, { owner: 'm', grants: {} }).map((u) => u.id), ['j']);
  assert.deepEqual(shareable(users, { owner: '', grants: { t: 'read' } }).map((u) => u.id), ['m', 'j', 't']);
});

test('the summary of a share', () => {
  assert.equal(shareSummary({ owner: '', grants: {} }, users), 'Not shared');
  assert.equal(shareSummary({ owner: '', grants: { m: 'use', j: 'read' } }, users), 'Shared with Mira and Jonas');
  assert.equal(shareSummary({ owner: '', grants: { '*': 'read' } }, users), 'Shared with everyone');
  assert.equal(shareSummary({ owner: '', grants: { '*': 'read', m: 'use' } }, users), 'Shared with everyone, and with Mira');
  assert.equal(shareSummary({ owner: '', grants: { m: 'use', j: 'read', t: 'use' } }, users), 'Shared with Mira, Jonas and 1 more');
  assert.equal(shareSummary(null, users), 'Not shared');
});

test('invitation links', () => {
  assert.equal(inviteToken('#/invite/abc234'), 'abc234');
  for (const v of ['', '#', '#/invite/', '#/invite/a/b', '#needs', '#/invite/%E0%A4%A']) assert.equal(inviteToken(v), '', v);
});

test('initials', () => {
  assert.equal(initials('Mira'), 'M');
  assert.equal(initials('ada  van lovelace'), 'AL');
  assert.equal(initials(''), '?');
});
