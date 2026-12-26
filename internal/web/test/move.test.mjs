import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readExport, staysBehind } from '../ui/static/js/lib/move.js';

function tarOf(name, text, { size } = {}) {
  const body = new TextEncoder().encode(text);
  const head = new Uint8Array(512);
  head.set(new TextEncoder().encode(name), 0);
  head.set(new TextEncoder().encode((size ?? body.length).toString(8).padStart(11, '0')), 124);
  return new Blob([head, body, new Uint8Array(1024)]);
}

const manifest = (over = {}) => JSON.stringify({ format: 1, exported_at: '2026-12-26T00:00:00Z', project: { name: 'Vögel', github_repo: 'o/r', isolated: true }, branches: ['main', 'x'],
  ideas: [{ text: 'a' }, { text: 'b', hold: true }, { text: 'c', started: 's' }, { text: 'd', done: true }], questions: [{ text: 'q' }], ...over });

test('an exported project says what is in it', async () => {
  assert.deepEqual(await readExport(tarOf('project.json', manifest())),
    { name: 'Vögel', repo: 'o/r', isolated: true, at: '2026-12-26T00:00:00Z', branches: 2, ideas: 4, questions: 1, waiting: 1 });
  const bare = await readExport(tarOf('project.json', manifest({ ideas: null, questions: null, branches: null })));
  assert.equal(bare.ideas + bare.questions + bare.branches + bare.waiting, 0);
});

test('another file is refused before it is sent', async () => {
  for (const f of [new Blob([]), new Blob(['hello']), tarOf('photo.png', 'x'), tarOf('project.json', '{'), tarOf('project.json', 'null'), tarOf('project.json', '{}'), tarOf('project.json', manifest(), { size: 1 << 20 })]) {
    await assert.rejects(readExport(f), /no exported project/);
  }
  await assert.rejects(readExport(tarOf('project.json', manifest({ format: 2, galactus: '9.0' }))), /newer Galactus \(9\.0\)/);
});

test('what stays behind is said', () => {
  const all = staysBehind({ sessions: 1, unsaved: [{ session_id: 's', title: 'Songs', files: 2 }], secrets: ['API_KEY'], clusters: ['home'] }).join('\n');
  for (const part of ['conversations of 1 session.', '2 uncommitted files of the session “Songs”', 'API_KEY', 'on home']) assert.ok(all.includes(part), part);
  assert.equal(staysBehind({ sessions: 0, unsaved: [], secrets: [], clusters: [] }).length, 1);
});
