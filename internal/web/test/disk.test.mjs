import { test } from 'node:test';
import assert from 'node:assert/strict';
import { cleanedText, diskBanner, gbChoices, usageRows } from '../ui/static/js/lib/disk.js';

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

test('a further disk is warned about by its name', () => {
  const main = { level: 'ok', free_bytes: 20 * GB, total_bytes: 40 * GB };
  const b = (level, free) => ({ name: '/dev/sdb', level, free_bytes: free * GB, total_bytes: 40 * GB });
  assert.equal(diskBanner({ ...main, further: [b('ok', 20), b('unknown', 0)] }), null);
  const low = diskBanner({ ...main, further: [b('low', 5)] });
  assert.equal(low.tone, 'warning');
  assert.match(low.text, /^The server's disk \/dev\/sdb is filling up: 5 GiB/);
  const full = diskBanner({ ...main, further: [b('full', 1)] });
  assert.equal(full.tone, 'danger');
  assert.doesNotMatch(full.text, /No new session/);
  assert.match(diskBanner({ ...main, level: 'low', further: [b('full', 1)] }).text, /disk is filling up.*sdb is nearly full/);
});

test('a limit that is not among the choices is added in its place', () => {
  assert.deepEqual(gbChoices(5).map((c) => c.value).slice(4, 7), ['4', '5', '6']);
  assert.equal(gbChoices(0)[0].label, 'Never');
});

test('every kind of data has a name, and an unknown one is shown as it is', () => {
  assert.deepEqual(usageRows(null), []);
  const rows = usageRows({ kinds: [{ kind: 'caches', bytes: 3 * GB }, { kind: 'new', bytes: 0 }] });
  assert.equal(rows[0].title, 'Caches');
  assert.equal(rows[0].size, '3 GiB');
  assert.equal(rows[1].title, 'new');
});

test('cleaning says what it freed and who kept theirs', () => {
  assert.equal(cleanedText({ freed_bytes: 2 * GB, at_work: 0 }), 'Freed 2 GiB.');
  assert.equal(cleanedText({ freed_bytes: 0, at_work: 1 }), 'There was nothing to delete. One session is at work and kept theirs.');
  assert.match(cleanedText({ freed_bytes: GB, at_work: 3 }), /3 sessions are at work/);
});
