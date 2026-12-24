import { test } from 'node:test';
import assert from 'node:assert/strict';
import { safeName, pastedName, imageType } from '../ui/static/js/lib/attach.js';

test('names of attached files', () => {
  assert.equal(safeName('a/b\\c\n.txt'), 'a_b_c_.txt');
  assert.equal(safeName('..'), '');
  assert.equal(safeName(undefined), '');
  assert.equal(pastedName('image/png', 7), 'pasted-7.png');
  assert.equal(pastedName('', 7), 'pasted-7.bin');
});

test('which files are pictures', () => {
  assert.equal(imageType('Shot.PNG'), 'image/png');
  assert.equal(imageType('a.b.jpeg'), 'image/jpeg');
  for (const name of ['a.html', 'png', 'a.constructor', '', undefined]) assert.equal(imageType(name), '');
});
