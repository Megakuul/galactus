import { test } from 'node:test';
import assert from 'node:assert/strict';
import * as data from '../ui/static/js/core/data.js';
import { me } from '../ui/static/js/core/me.js';
import { isFor, ownerFor, othersText, passTo, waitsFor, answerLabel } from '../ui/static/js/lib/concerns.js';

const people = [{ id: 'linus', name: 'Linus', role: 'admin' }, { id: 'anna', name: 'Anna', role: 'admin' }, { id: 'ben', name: 'Ben', role: 'member', disabled: true }];

test('what is for somebody else is not the user\'s, what is for everyone is', () => {
  const linus = people[0];
  assert.deepEqual(['linus', '*', '', 'anna'].map((x) => isFor(x, linus)), [true, true, true, false]);
  assert.ok(isFor('anna', null), 'a server without users');
  assert.equal(ownerFor('anna', people), 'anna');
  assert.equal(ownerFor('ben', people), '*', 'who cannot log in');
  assert.equal(othersText([{ for: 'anna' }, { for: 'x' }, { for: 'anna' }], people), '2 for Anna, 1 for somebody else');
  assert.deepEqual(passTo(people, { for: 'anna' }).map((u) => u.id), ['linus', 'ben']);
});

test('a question leaves the list with the press that passes it on, and returns when that fails', async () => {
  me.set({ ...people[0], permissions: ['instance.manage'] });
  data.users.replace(people);
  const q = { id: 'q', session_id: 's', project_id: 'p', text: '?', for: 'linus', asked_at: '2027-01-01T10:00:00Z' };
  data.questions.replace([q]);
  const settled = () => new Promise((r) => setTimeout(r));
  await settled();
  const keys = (c) => c.value.map((n) => n.key);
  assert.deepEqual([keys(data.needs), keys(data.othersNeeds)], [['q:q'], []]);
  globalThis.fetch = async () => (await new Promise((r) => setTimeout(r, 20)), new Response('{"error":"no"}', { status: 500, headers: { 'Content-Type': 'application/json' } }));
  const sent = data.passQuestion(q, 'anna', 'you know');
  sent.catch(() => {});
  await settled();
  assert.deepEqual([keys(data.needs), keys(data.othersNeeds)], [[], ['q:q']]);
  await assert.rejects(sent);
  await settled();
  assert.deepEqual(keys(data.needs), ['q:q']);
  me.set(null);
});

test('a waiting session waits for who has its question, not for who started it', () => {
  const s = { id: 's', state: 'waiting', for: 'linus' };
  const open = (...who) => who.map((w, i) => ({ id: String(i), session_id: 's', for: w }));
  assert.equal(waitsFor(s, open('anna'), people[0]), 'anna');
  assert.equal(waitsFor(s, open('anna', 'linus'), people[0]), 'linus');
  assert.equal(waitsFor(s, [], people[0]), 'linus');
  assert.equal(waitsFor({ ...s, state: 'running' }, open('anna'), people[0]), '');
});

test('an answer names who gave it, also one from before the page was open', () => {
  assert.deepEqual(['linus', 'anna', 'gone', ''].map((w) => answerLabel(w, people[0], people)), ['You answered', 'Anna answered', 'Somebody else answered', 'Answer']);
  data.rememberAnswers([
    { id: 'old', text: 'Which?', answered: true, answer: 'A', answered_by: 'anna', asked_at: '2027-01-01T08:00:00Z' },
    { id: 'new', text: 'Which?', answered: true, answer: 'B', answered_by: 'linus', asked_at: '2027-01-01T12:00:00Z' },
  ]);
  const near = (t) => data.answerTo((q) => q.text === 'Which?', Date.parse(t)).text;
  assert.deepEqual([near('2027-01-01T08:00:01Z'), near('2027-01-01T12:00:01Z')], ['A', 'B'], 'asked twice in the same words');
});
