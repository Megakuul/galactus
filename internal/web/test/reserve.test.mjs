import test from 'node:test';
import assert from 'node:assert/strict';
import { grantedOf, reserveOf, shortCare, shortOf } from '../ui/static/js/lib/reserve.js';

const GiB = 1024 ** 3;

// The cases of internal/proto/reserve_test.go.
test('a grant never covers what the machine keeps', () => {
  assert.deepEqual(grantedOf({}, 16, 32 * GiB), { cores: 8, memory: 16 * GiB });
  assert.deepEqual(grantedOf({ cores: 2.5, memory_bytes: GiB }, 16, 32 * GiB), { cores: 2.5, memory: GiB });
  assert.deepEqual(grantedOf({ cores: 32, memory_bytes: 64 * GiB }, 32, 64 * GiB), { cores: 30, memory: 60 * GiB });
  assert.deepEqual(grantedOf({ cores: 2, memory_bytes: 2 * GiB }, 2, 2 * GiB), { cores: 1.5, memory: 1.5 * GiB });
  assert.deepEqual(grantedOf({ cores: 4, memory_bytes: GiB }, 0, 0), { cores: 4, memory: GiB });
  assert.deepEqual(reserveOf(8, 20 * GiB), { cores: 1, memory: 2 * GiB });
});

test('a machine says what it is short of', () => {
  const node = (load) => ({ load, capabilities: { cpu: { threads: 16 }, memory_bytes: 32 * GiB } });
  assert.equal(shortOf(node({})), '');
  assert.equal(shortOf(node({ memory_available_bytes: 8 * GiB })), '');
  assert.equal(shortOf(node({ memory_available_bytes: 2 * GiB })), 'memory');
  assert.equal(shortOf(node({ memory_available_bytes: 8 * GiB, disk_low: true })), 'disk space');
});

test('a machine that takes no jobs says what to do', () => {
  assert.match(shortCare('disk space'), /no jobs start here.*free some space/);
  assert.match(shortCare('memory'), /Short of memory: no new jobs/);
});
