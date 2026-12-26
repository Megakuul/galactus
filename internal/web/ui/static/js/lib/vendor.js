// Which maker's mark (icons/vendors.svg) stands for the operating system, the
// processor, the graphics and the computer of a node, and what a node may be called. Every
// function returns '' when there is no mark; the caller then shows the plain
// icon.

const VENDOR_NAME = {
  apple: 'Apple', windows: 'Windows', nixos: 'NixOS', debian: 'Debian', ubuntu: 'Ubuntu', fedora: 'Fedora', arch: 'Arch Linux',
  redhat: 'Red Hat', opensuse: 'openSUSE', alpine: 'Alpine Linux', rocky: 'Rocky Linux', alma: 'AlmaLinux', centos: 'CentOS', linux: 'Linux',
  nvidia: 'NVIDIA', amd: 'AMD', intel: 'Intel', arm: 'Arm', qualcomm: 'Qualcomm',
  dell: 'Dell', lenovo: 'Lenovo', hp: 'HP', asus: 'ASUS', acer: 'Acer', msi: 'MSI', samsung: 'Samsung', framework: 'Framework', supermicro: 'Supermicro',
  toshiba: 'Toshiba', fujitsu: 'Fujitsu', huawei: 'Huawei', honor: 'HONOR', razer: 'Razer', lg: 'LG', raspberrypi: 'Raspberry Pi', system76: 'System76',
  tuxedo: 'TUXEDO', panasonic: 'Panasonic', sony: 'Sony', xiaomi: 'Xiaomi',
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

// By the start of what the firmware says. HPE is a company of its own since
// 2015, with another mark; its older servers call themselves HP.
const MAKERS = [
  [/^apple\b/i, 'apple'], [/^dell\b/i, 'dell'], [/^lenovo\b/i, 'lenovo'], [/^(hp\b|hewlett-packard)/i, 'hp'], [/^asus/i, 'asus'], [/^acer\b/i, 'acer'],
  [/^(msi\b|micro-star)/i, 'msi'], [/^samsung\b/i, 'samsung'], [/^framework\b/i, 'framework'], [/^super ?micro\b/i, 'supermicro'], [/^toshiba\b/i, 'toshiba'],
  [/^fujitsu\b/i, 'fujitsu'], [/^huawei\b/i, 'huawei'], [/^honor\b/i, 'honor'], [/^razer\b/i, 'razer'], [/^lg\b/i, 'lg'], [/^raspberry pi\b/i, 'raspberrypi'],
  [/^system76\b/i, 'system76'], [/^tuxedo\b/i, 'tuxedo'], [/^panasonic\b/i, 'panasonic'], [/^sony\b/i, 'sony'], [/^xiaomi\b/i, 'xiaomi'],
];

/** The mark of who made the computer, from its capabilities. */
export function makerMark(caps) {
  const maker = String(caps?.maker || '').trim();
  const hit = MAKERS.find(([re]) => re.test(maker));
  return hit ? hit[1] : '';
}

/** What the computer is, "HP ProBook 450 G6"; '' when it does not say. */
export function computerName(caps) {
  const mark = makerMark(caps);
  const maker = mark ? vendorName(mark) : String(caps?.maker || '').trim();
  const model = String(caps?.model || '').trim();
  return model.toLowerCase().startsWith(maker.toLowerCase()) ? model : [maker, model].filter(Boolean).join(' ');
}

/** Why a node cannot be called this, '' when it can. The server has the same rule. */
export function nodeNameProblem(name) {
  if (!name) return 'Enter a name.';
  if (name.length > 63) return 'A name has at most 63 characters.';
  if (!/^[A-Za-z0-9]/.test(name)) return 'A name starts with a letter or a digit.';
  if (!/^[A-Za-z0-9._-]+$/.test(name)) return 'A name may have letters, digits, dots, dashes and underscores, no spaces.';
  return '';
}
