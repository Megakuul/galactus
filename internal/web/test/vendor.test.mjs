import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { VENDOR_MARKS, chipMark, computerName, makerMark, nodeNameProblem, osMark, vendorName } from '../ui/static/js/lib/vendor.js';

test('every mark is in the file and has a name', () => {
  const svg = readFileSync(new URL('../ui/static/icons/vendors.svg', import.meta.url), 'utf8');
  assert.deepEqual([...svg.matchAll(/<symbol id="([a-z0-9]+)"/g)].map((m) => m[1]).sort(), [...VENDOR_MARKS].sort());
  for (const m of VENDOR_MARKS) assert.notEqual(vendorName(m), '', m);
  assert.equal(vendorName(''), '');
});

test('the operating system', () => {
  const linux = (v) => osMark({ os: 'linux', os_version: v });
  assert.equal(osMark({ os: 'darwin', os_version: 'macOS 26.2' }), 'apple');
  assert.equal(osMark({ os: 'windows', os_version: 'Windows Server 2025' }), 'windows');
  assert.equal(linux('NixOS 26.11'), 'nixos');
  assert.equal(linux('Debian GNU/Linux 13'), 'debian');
  assert.equal(linux('Fedora Linux 43'), 'fedora');
  assert.equal(linux('Arch Linux'), 'arch');
  assert.equal(linux('Red Hat Enterprise Linux 10.1'), 'redhat');
  assert.equal(linux('openSUSE Tumbleweed 20261201'), 'opensuse');
  assert.equal(linux('Something Else 3'), 'linux');
  assert.equal(linux(''), 'linux');
  // A node that never connected has reported nothing.
  assert.equal(osMark({}), '');
  assert.equal(osMark(undefined), '');
});

test('processors and graphics', () => {
  assert.equal(chipMark({ vendor: 'AuthenticAMD', model: 'AMD Ryzen 7 3800X' }), 'amd');
  assert.equal(chipMark({ vendor: 'GenuineIntel' }), 'intel');
  assert.equal(chipMark({ vendor: 'Apple', model: 'Apple M4' }), 'apple');
  assert.equal(chipMark({ vendor: 'ARM', model: 'Neoverse-N1' }), 'arm');
  assert.equal(chipMark({ vendor: 'nvidia' }), 'nvidia');
  assert.equal(chipMark({ vendor: 'amd', model: 'Navi 32 [Radeon RX 7700 XT / 7800 XT]' }), 'amd');
  assert.equal(chipMark({ vendor: '', model: 'Intel(R) Core(TM) i5-8265U' }), 'intel');
  assert.equal(chipMark({ vendor: 'other', model: 'Microsoft Basic Display Adapter' }), '');
  assert.equal(chipMark({ vendor: 'Ampere', model: 'Altra' }), '');
  assert.equal(chipMark(undefined), '');
});

test('the computer', () => {
  const made = (maker, model) => [makerMark({ maker, model }), computerName({ maker, model })];
  assert.deepEqual(made('HP', 'HP ProBook 450 G6'), ['hp', 'HP ProBook 450 G6']);
  assert.deepEqual(made('HP', 'ProLiant ML350p Gen8'), ['hp', 'HP ProLiant ML350p Gen8']);
  assert.deepEqual(made('Hewlett-Packard', 'HP Z420'), ['hp', 'HP Z420']);
  assert.deepEqual(made('Dell Inc.', 'XPS 13 9310'), ['dell', 'Dell XPS 13 9310']);
  assert.deepEqual(made('LENOVO', 'ThinkPad T14'), ['lenovo', 'Lenovo ThinkPad T14']);
  assert.deepEqual(made('ASUSTeK COMPUTER INC.', 'PRIME X570-P'), ['asus', 'ASUS PRIME X570-P']);
  assert.deepEqual(made('Micro-Star International Co., Ltd.', 'MS-7C37'), ['msi', 'MSI MS-7C37']);
  assert.deepEqual(made('Apple', 'Mac16,10'), ['apple', 'Apple Mac16,10']);
  // No mark, but the name says what it is.
  assert.deepEqual(made('AiStone', 'X5KK4NAG'), ['', 'AiStone X5KK4NAG']);
  assert.deepEqual(made('HPE', 'ProLiant DL20'), ['', 'HPE ProLiant DL20']);
  // Helpers from before this, and firmware that says nothing.
  assert.deepEqual([makerMark({}), computerName({}), makerMark(undefined), computerName(undefined)], ['', '', '', '']);
});

test('what a node may be called', () => {
  for (const ok of ['power', 'mac-mini.home', 'WIN_1', '7', 'a'.repeat(63)]) assert.equal(nodeNameProblem(ok), '', ok);
  for (const bad of ['', '-x', '.x', 'my mac', 'büro', 'a/b', 'a'.repeat(64)]) assert.notEqual(nodeNameProblem(bad), '', bad);
});
