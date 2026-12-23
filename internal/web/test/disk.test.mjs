import { test } from 'node:test';
import assert from 'node:assert/strict';
import { diskBanner, gbChoices } from '../ui/static/js/lib/disk.js';

const GB = 2 ** 30;

test('the banner shows only while space is short, and says what follows', () => {
  assert.equal(diskBanner(null), null);
  assert.equal(diskBanner({ level: 'ok', free_bytes: 9 * GB, total_bytes: 40 * GB }), null);
  assert.equal(diskBanner({ level: 'unknown', free_bytes: 0, total_bytes: 0 }), null);
  const low = diskBanner({ level: 'low', free_bytes: 5 * GB, total_bytes: 40 * GB });
  assert.equal(low.tone, 'warning');
  assert.match(low.text, /5 GiB of 40 GiB left/);
  const full = diskBanner({ level: 'full', free_bytes: GB, total_bytes: 40 * GB });
  assert.equal(full.tone, 'danger');
  assert.match(full.text, /No new session/);
});

test('a limit that is not among the choices is added in its place', () => {
  assert.deepEqual(gbChoices(5).map((c) => c.value).slice(4, 7), ['4', '5', '6']);
  assert.equal(gbChoices(0)[0].label, 'Never');
});
