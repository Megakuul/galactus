import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { PROFILE_SECTIONS, SETTINGS_SECTIONS, movedTo } from '../ui/static/js/lib/settings.js';

test('no section is on both screens', () => {
  const ids = [...PROFILE_SECTIONS, ...SETTINGS_SECTIONS].map((x) => x.id);
  assert.equal(new Set(ids).size, ids.length);
});

test('no section takes an id of the page around it', () => {
  const html = readFileSync(new URL('../ui/index.html', import.meta.url), 'utf8');
  for (const { id } of [...PROFILE_SECTIONS, ...SETTINGS_SECTIONS]) assert.ok(!html.includes(`id="${id}"`), id);
});

test('addresses from before the split', () => {
  assert.equal(movedTo('/settings', '#notifications', true), '/profile#notifications');
  assert.equal(movedTo('/settings', '#commits', false), '/profile#commits');
  assert.equal(movedTo('/users', '', true), '/settings#users');
});

test('administrators stay in the settings, others get their profile', () => {
  assert.equal(movedTo('/settings', '', true), null);
  assert.equal(movedTo('/settings', '#cleanup', true), null);
  assert.equal(movedTo('/settings', '#users', false), '/profile');
  assert.equal(movedTo('/profile', '#sound', false), null);
  assert.equal(movedTo('/', '', false), null);
});
