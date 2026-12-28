import { test } from 'node:test';
import assert from 'node:assert/strict';
import { waitsFor, waitsText, canWaitFor, waitingOn, ideaTitle } from '../ui/static/js/lib/after.js';

const idea = (id, after = [], more = {}) => ({ id, project_id: 'p', text: `do ${id}\nmore`, session_id: '', after, ...more });
const done = (...ids) => ({ ideas: new Map(ids.map((i) => [i, 'shipped'])), stopped: new Map([['halted', 'stopped'], ['pr', 'pull-request']]) });

test('an idea names what it waits for and how far that is', () => {
  const all = [idea('a'), idea('held', [], { hold: true }), idea('w', [], { session_id: 's' }), idea('halted', [], { session_id: 's' }), idea('pr', [], { session_id: 's' })];
  const text = (after, f = done()) => waitsText(waitsFor(idea('x', after), all, f));
  assert.equal(text(['a', 'w']), 'Waits for “do a” (not started) and “do w” (being worked on)');
  assert.equal(text(['held', 'halted']), 'Waits for “do held” (kept for later) and “do halted” (stopped, not finished)');
  assert.match(text(['pr']), /pull request not known to be merged/);
  assert.equal(text(['a'], done('a')), '');
  assert.equal(text(['gone']), 'Waits for an idea you do not see');
  assert.equal(waitsText(waitsFor(idea('x', ['a'], { session_id: 's' }), all, done())), '', 'started already');
  assert.equal(waitsText(waitsFor({ id: 'y', text: 'y' }, all, done())), '');
});

test('only what cannot make a circle is offered', () => {
  const all = [idea('a'), idea('b', ['a']), idea('c', ['b']), idea('d'), idea('far', [], { project_id: 'q' }), idea('old')];
  const ids = (id) => canWaitFor(all, done('old'), 'p', id).map((i) => i.id).join();
  assert.equal(ids('a'), 'd');
  assert.equal(ids('c'), 'a,b,d');
  assert.equal(ids(''), 'a,b,c,d');
});

test('removing an idea says who waited for it', () => {
  assert.deepEqual(waitingOn('a', [idea('b', ['a']), idea('c', ['a'], { session_id: 's' }), idea('d')]).map((i) => i.id), ['b']);
});

test('a title is one short line', () => {
  assert.equal(ideaTitle({ text: '  one\ntwo' }), 'one');
  assert.equal([...ideaTitle({ text: 'x'.repeat(100) })].length, 60);
});
