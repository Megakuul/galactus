import { test } from 'node:test';
import assert from 'node:assert/strict';
import { waitText, autoText, autoSummary, ideaDest, ideaChanged, editFailed } from '../ui/static/js/lib/auto-ideas.js';

test('waits read like a person would say them', () => {
  assert.deepEqual([0, 15, 60, 240, 1440, 10080, 90].map(waitText), ['at once', '15 minutes', '1 hour', '4 hours', '1 day', '7 days', '90 minutes']);
});

test('every state of an idea has a line', () => {
  const now = Date.parse('2026-12-22T12:00:00Z');
  const at = '2026-12-22T12:30:00Z';
  assert.equal(autoText(null), '');
  for (const state of ['held', 'editing', 'after', 'unsorted', 'resting', 'capacity', 'queued', 'next', 'blocked']) {
    const text = autoText({ state, reason: 'a reason', at }, now);
    assert.ok(text && !/undefined|null/.test(text), `${state}: ${text}`);
  }
  assert.equal(autoText({ state: 'capacity', reason: 'no claude allowance to spare' }, now), 'no claude allowance to spare');
  assert.equal(autoText({ state: 'queued' }, now), 'starts by itself when the ones before it are done');
  assert.match(autoText({ state: 'queued', reason: 'no machine is free' }, now), /done: no machine is free$/);
  assert.equal(autoText({ state: 'next', stand_in: 'with Claude, because x' }, now), 'starts by itself in a moment, with Claude, because x');
  assert.match(autoText({ state: 'blocked', reason: 'it failed', at }, now), /it failed \(next try .+\)$/);
});

test('the summary names the wait, the reserve and what works', () => {
  const settings = { enabled: false, wait_minutes: 60, max_parallel: 1, reserve_percent: 30 };
  assert.equal(autoSummary({ settings, working: 0 }), 'Ideas wait until you start them.');
  assert.match(autoSummary({ settings: { ...settings, enabled: true }, working: 2 }), /after 1 hour.*30%.*2 working now/);
});

test('the idea box says what will really happen', () => {
  const at = (enabled, wait, project) => ideaDest({ settings: { enabled, wait_minutes: wait } }, project).join('');
  assert.match(at(false, 60, 'p'), /^Kept for later\. No agent works on it until you start/);
  assert.match(at(true, 60, 'p'), /^Starts by itself after 1 hour/);
  assert.match(at(true, 0, 'p'), /^Starts by itself soon/);
  assert.match(at(true, 60, ''), /^Kept for later\. It does not start by itself/);
  assert.doesNotMatch(ideaDest(null, 'p').join(''), /later|by itself/, 'nothing is promised before it is known');
});

test('an editor knows whether anything was changed', () => {
  const idea = { id: 'i1', text: 'a', files: [{ name: 'x.png' }] };
  assert.equal(ideaChanged(idea, ' a\n', ['idea:i1/x.png']), false);
  assert.equal(ideaChanged(idea, 'b', ['idea:i1/x.png']), true);
  assert.equal(ideaChanged(idea, 'a', []), true);
  assert.equal(ideaChanged(idea, 'a', ['up1']), true);
  assert.equal(ideaChanged({ id: 'i2', text: 'a' }, 'a', []), false);
  assert.equal(ideaChanged({ id: 'i2', text: 'a', after: ['x'] }, 'a', [], ['x']), false);
  assert.equal(ideaChanged({ id: 'i2', text: 'a', after: ['x'] }, 'a', [], []), true);
});

test('a failed edit says what became of the idea', () => {
  assert.match(editFailed({ status: 409, message: '' }), /started.*not saved/);
  assert.doesNotMatch(editFailed({ status: 409, message: '' }, true), /not saved/);
  assert.match(editFailed({ status: 404, message: 'idea i1: not found' }), /removed/);
  assert.equal(editFailed({ status: 404, message: 'not found: the file x.png is no longer kept' }), 'not found: the file x.png is no longer kept');
});
