import test from 'node:test';
import assert from 'node:assert/strict';
import { chatProject } from '../ui/static/js/lib/chat.js';

const projects = [{ id: 'a' }, { id: 'b' }, { id: 'c' }];
const sessions = [{ id: 's1', project_id: 'b' }];
const pick = (o) => chatProject({ path: '/', sessions, projects, last: '', ...o });

test('the chat opens on what is asked for, then the screen, then the last one', () => {
  assert.equal(pick({ wanted: 'c', path: '/projects/a', last: 'b' }), 'c');
  assert.equal(pick({ path: '/projects/a', last: 'b' }), 'a');
  assert.equal(pick({ path: '/sessions/s1/terminal', last: 'a' }), 'b');
  assert.equal(pick({ path: '/nodes/a', last: 'c' }), 'c');
  assert.equal(pick({}), 'a');
});

test('unknown and archived projects are passed over', () => {
  assert.equal(pick({ wanted: 'gone', path: '/sessions/unknown', last: 'gone' }), 'a');
  assert.equal(chatProject({ path: '/', sessions: [], projects: [], last: 'a' }), '');
});
