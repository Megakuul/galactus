import { test } from 'node:test';
import assert from 'node:assert/strict';
import * as data from '../ui/static/js/core/data.js';
import * as sse from '../ui/static/js/core/sse.js';

const q = (id) => ({ id, session_id: 's', project_id: 'p', text: `Question ${id}?`, answered: false, asked_at: '2026-12-23T10:00:00Z' });
const open = () => data.questions.value.map((x) => x.id);

/** The next request waits until the returned function answers it. */
function hold() {
  let reply;
  globalThis.fetch = () => new Promise((resolve, reject) => { reply = (status, body = {}) => (status ? resolve(new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })) : reject(new TypeError('offline'))); });
  return async (...a) => { while (!reply) await new Promise((r) => setTimeout(r, 0)); reply(...a); };
}

test('an answered question is closed before the server replies', async () => {
  data.questions.replace([q('a'), q('b')]);
  const reply = hold();
  const sent = data.answerQuestion(q('a'), 'Yes');
  assert.deepEqual(open(), ['b']);
  assert.equal(data.answerTo((x) => x.id === 'a').text, 'Yes');
  await reply(200);
  await sent;
  assert.deepEqual(open(), ['b']);
});

test('a list read before the answer arrived does not bring the question back', async () => {
  data.questions.replace([q('c')]);
  const reply = hold();
  const sent = data.answerQuestion(q('c'), 'Yes');
  await reply(200);
  await sent;
  globalThis.fetch = async () => new Response(JSON.stringify([q('c'), q('d')]), { status: 200, headers: { 'Content-Type': 'application/json' } });
  await data.refresh('questions');
  assert.deepEqual(open(), ['d']);
});

test('a question opens again when its answer did not arrive', async () => {
  data.questions.replace([q('e')]);
  const reply = hold();
  const sent = data.answerQuestion(q('e'), 'Yes');
  assert.deepEqual(open(), []);
  await Promise.all([assert.rejects(sent), reply(500, { error: 'no' })]);
  assert.deepEqual(open(), ['e']);
  assert.equal(data.answerTo((x) => x.id === 'e'), null);
});

test('an answer that met no server is sent again', async () => {
  data.questions.replace([q('n')]);
  const keys = [];
  globalThis.fetch = async (_, init) => {
    keys.push(init.headers['Idempotency-Key']);
    if (keys.length === 1) throw new TypeError('offline');
    return new Response('{}', { status: 200, headers: { 'Content-Type': 'application/json' } });
  };
  await data.answerQuestion(q('n'), 'Yes');
  assert.equal(keys.length, 2);
  assert.ok(keys[0] && keys[0] === keys[1]);
  assert.deepEqual(open(), []);
});

test('a question somebody else answered stays closed', async () => {
  data.questions.replace([q('f')]);
  const reply = hold();
  const sent = data.answerQuestion(q('f'), 'Yes');
  await Promise.all([assert.rejects(sent), reply(409, { error: 'the question was already answered' })]);
  assert.deepEqual(open(), []);
});

test('questions are read again when their session closes or their user is blocked', async () => {
  const heard = new Map();
  globalThis.EventSource = class { addEventListener(topic, fn) { heard.set(topic, fn); } close() {} };
  sse.start();
  const emit = (topic, v) => heard.get(topic)({ data: JSON.stringify(v) });
  let left = [q('g'), q('h')];
  let asked = 0;
  globalThis.fetch = async () => { asked++; return new Response(JSON.stringify(left), { status: 200, headers: { 'Content-Type': 'application/json' } }); };
  await data.refresh('questions');
  assert.deepEqual(open(), ['g', 'h']);
  const settle = () => new Promise((r) => setTimeout(r, 400));

  emit('session.state', { id: 's', state: 'idle' });
  emit('session.state', { id: 'other', state: 'idle' });
  emit('session.state', { id: 'other', state: 'running' });
  await settle();
  assert.equal(asked, 1);

  left = [q('h')];
  emit('session.state', { id: 's', state: 'closed' });
  await settle();
  assert.deepEqual(open(), ['h']);

  data.users.replace([{ id: 'u' }]);
  await settle();
  left = [];
  data.users.replace([{ id: 'u', blocked: true }]);
  await settle();
  assert.deepEqual(open(), []);
  sse.stop();
});
