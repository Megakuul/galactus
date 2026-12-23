// Which maker's mark (icons/vendors.svg) stands for the operating system, the
// processor and the graphics of a node, and what a node may be called. Every
// function returns '' when there is no mark; the caller then shows the plain
// icon.

const VENDOR_NAME = {
  apple: 'Apple', windows: 'Windows', nixos: 'NixOS', debian: 'Debian', ubuntu: 'Ubuntu', fedora: 'Fedora', arch: 'Arch Linux',
  redhat: 'Red Hat', opensuse: 'openSUSE', alpine: 'Alpine Linux', rocky: 'Rocky Linux', alma: 'AlmaLinux', centos: 'CentOS', linux: 'Linux',
  nvidia: 'NVIDIA', amd: 'AMD', intel: 'Intel', arm: 'Arm', qualcomm: 'Qualcomm',
};

/** The marks there are; each is a symbol in icons/vendors.svg. */
export const VENDOR_MARKS = Object.keys(VENDOR_NAME);
export const vendorName = (mark) => VENDOR_NAME[mark] || '';

// By the start of the name the distribution gives itself in os-release.
const DISTROS = [
  [/^nixos\b/i, 'nixos'], [/^debian\b/i, 'debian'], [/^ubuntu\b/i, 'ubuntu'], [/^fedora\b/i, 'fedora'], [/^arch\b/i, 'arch'],
  [/^red ?hat\b/i, 'redhat'], [/^opensuse\b/i, 'opensuse'], [/^alpine\b/i, 'alpine'], [/^rocky\b/i, 'rocky'], [/^almalinux\b/i, 'alma'], [/^centos\b/i, 'centos'],
];

/** The mark of a node's operating system, from its capabilities. */
export function osMark(caps) {
  const c = caps || {};
  if (c.os === 'darwin') return 'apple';
  if (c.os === 'windows') return 'windows';
  if (c.os !== 'linux') return '';
  const hit = DISTROS.find(([re]) => re.test(String(c.os_version || '').trim()));
  return hit ? hit[1] : 'linux';
}

// "AuthenticAMD" and "GenuineIntel" are what the processors call themselves.
const CHIPS = [
  [/nvidia/i, 'nvidia'], [/amd\b|radeon|advanced micro devices/i, 'amd'], [/intel/i, 'intel'], [/\bapple\b/i, 'apple'],
  [/qualcomm|snapdragon|adreno/i, 'qualcomm'], [/\barm\b/i, 'arm'],
];

/** The mark of a processor or graphics unit: its vendor, else what its model name says. */
export function chipMark(chip) {
  for (const text of [chip?.vendor, chip?.model]) {
    const hit = CHIPS.find(([re]) => re.test(String(text || '')));
    if (hit) return hit[1];
  }
  return '';
}

/** Why a node cannot be called this, '' when it can. The server has the same rule. */
export function nodeNameProblem(name) {
  if (!name) return 'Enter a name.';
  if (name.length > 63) return 'A name has at most 63 characters.';
  if (!/^[A-Za-z0-9]/.test(name)) return 'A name starts with a letter or a digit.';
  if (!/^[A-Za-z0-9._-]+$/.test(name)) return 'A name may have letters, digits, dots, dashes and underscores, no spaces.';
  return '';
}
