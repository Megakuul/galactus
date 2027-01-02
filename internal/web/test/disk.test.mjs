import { test } from 'node:test';
import assert from 'node:assert/strict';
import { cleanedText, diskBanner, freeText, gbChoices, limitRows, lossText, moveChoices, packNote, roomChoices, storeText, usageRows, workText } from '../ui/static/js/lib/disk.js';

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

test('the banner says what Raincall is doing about it, once', () => {
  const b = { level: 'low', free_bytes: 5 * GB, total_bytes: 40 * GB, doing: 'Raincall is moving files.' };
  assert.match(diskBanner(b).text, /left\. Raincall is moving files\.$/);
  assert.equal(diskBanner({ ...b, further: [{ ...b, name: 'sdb' }] }).text.split('is moving files').length, 2);
});

test('something can be moved to each disk it is not on, if it fits', () => {
  const disk = (id, free, bytes) => ({ id, name: id, free_bytes: free * GB, projects: [{ project_id: 'p', bytes: bytes * GB, sessions: [{ session_id: 's', bytes: bytes * GB / 2 }] }] });
  const disks = [disk('main', 1, 4), { ...disk('b', 9, 0), projects: [] }, { ...disk('c', 3, 0), projects: [] }];
  const project = moveChoices(disks, { project_id: 'p' });
  assert.deepEqual(project.map((c) => [c.disk.id, c.bytes / GB, c.fits]), [['b', 4, true], ['c', 4, false]]);
  assert.match(project[1].hint, /Too little room/);
  assert.deepEqual(moveChoices(disks, { project_id: 'p', session_id: 's' }).map((c) => c.fits), [true, true]);
});

test('before anything is deleted it says how much it frees and what is lost', () => {
  assert.match(freeText({ cache_bytes: 2 * GB, finished_bytes: GB }).message, /up to 3 GiB/);
  assert.equal(lossText({ bytes: GB, state: 'closed' }).lost, '');
  const t = lossText({ bytes: GB, state: 'running', lost: '2 commits' });
  assert.match(t.gives, /1 GiB.*closed first/);
  assert.match(t.lost, /2 commits.*for good/);
});

test('each way to make room in a session says before what it frees', () => {
  const r = { state: 'idle', clean_bytes: GB, asset_bytes: 0, pack_bytes: 4 * GB, archive_bytes: GB };
  assert.deepEqual(roomChoices(r).map((c) => [c.action, c.frees, c.disabled]), [['clean', GB, false], ['assets', 0, true], ['pack', 3 * GB, false]]);
  assert.deepEqual(roomChoices({ ...r, state: 'closed' }).map((c) => c.action), ['clean', 'assets']);
  assert.deepEqual(roomChoices({ ...r, pack: 'packed' }).map((c) => c.action), ['start']);
  assert.deepEqual(roomChoices({ ...r, pack: 'packing' }), []);
  assert.match(packNote({ ...r, pack: 'partly', pack_error: 'no room' }).text, /no room/);
  assert.equal(packNote(r), null);
});

test('work under way shows how far it is, and then what it gave', () => {
  const w = { kind: 'move', state: 'running', session_id: 's', title: 'Fix', from: 'Main disk', to: 'sdb', bytes: 4 * GB, done_bytes: GB };
  assert.equal(workText(w).fraction, 0.25);
  assert.match(workText(w).text, /1 GiB of 4 GiB · Main disk to sdb/);
  assert.match(workText({ ...w, state: 'done', freed_bytes: 4 * GB, auto: true }).text, /^Freed 4 GiB.*by itself/);
  assert.equal(workText({ ...w, state: 'waiting', detail: 'Copied.' }).fraction, null);
});

test('what is cleaned by itself is said, also by a server that does not know it', () => {
  assert.deepEqual(limitRows({}), []);
  assert.deepEqual(limitRows({ limits: [{ name: 'Output of jobs', limit: 'after 30 days' }] }), [{ title: 'Output of jobs', text: 'After 30 days' }]);
  assert.equal(storeText(undefined), null);
  assert.equal(storeText({ freed_bytes: 0, below_bytes: 12 * GB }).last, 'Not needed yet');
  assert.match(storeText({ freed_bytes: 0, below_bytes: 12 * GB }).rule, /less than 12 GiB is free/);
  assert.match(storeText({ at: '2027-01-02T10:00:00Z', freed_bytes: 4 * GB }).last, /freed 4 GiB/);
  assert.match(storeText({ at: '2027-01-02T10:00:00Z', freed_bytes: 0 }).last, /nothing to delete/);
  assert.equal(storeText({ at: '2027-01-02T10:00:00Z', freed_bytes: 0, error: 'not allowed' }).failed, true);
});
