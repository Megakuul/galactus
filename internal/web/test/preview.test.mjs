import test from 'node:test';
import assert from 'node:assert/strict';
import { liveScreen, previewName } from '../ui/static/js/lib/preview.js';
import { describe } from '../ui/static/js/lib/tools.js';

test('a screen is not called a port', () => {
  assert.equal(previewName({ port: 3000, job_id: 'j' }, 'atlas'), 'Port 3000 on atlas');
  assert.equal(previewName({ port: 1, job_id: 'j' }, 'atlas'), 'Live screen of a program on atlas');
  assert.equal(previewName({ port: 1 }, 'atlas'), 'Screen of atlas');
});

test('a machine says whether its screen may be watched, and how to allow it', () => {
  assert.equal(liveScreen({}).state, 'old');
  assert.match(liveScreen({ live_screen: 'off' }).command, /--live-screen=view/);
  assert.equal(liveScreen({ live_screen: 'view' }).command, undefined);
  assert.match(liveScreen({ live_screen: 'control' }).text, /operate/);
});

test('galactus screen is shown as a screen', () => {
  const v = describe('Bash', { command: 'galactus screen --job j1' });
  assert.equal(v.sub, 'preview');
  assert.equal(v.port, 1);
  assert.equal(v.job, 'j1');
});
