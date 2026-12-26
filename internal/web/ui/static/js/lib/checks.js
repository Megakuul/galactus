// Checks before a delivery: what a row says about one, and the ones most
// projects want.

export const COMMON = [
  { name: 'go-test', run: 'go test ./...', if: 'go.mod' },
  { name: 'web', run: 'npm ci && npm test', if: 'package.json' },
  { name: 'rust', run: 'cargo test', if: 'Cargo.toml' },
  { name: 'build', run: 'nix build', if: 'flake.nix' },
];

export const SYSTEMS = [['', 'Linux, or a Mac when no Linux machine is on'], ['linux', 'Linux only'], ['darwin', 'macOS only'], ['windows', 'Windows only']];
const NAMES = { linux: 'Linux', darwin: 'macOS', windows: 'Windows' };

/** "projects with go.mod · on Windows" */
export function whereText(c) {
  return [c.if ? `projects with ${c.if}` : 'every project', c.os ? `on ${NAMES[c.os] || c.os}` : ''].filter(Boolean).join(' · ');
}

/** What a project makes of a check: {text, tone}. */
export function projectState(c) {
  if (c.off) return { text: 'Switched off here', tone: 'warning' };
  if (!c.applies) return { text: `Not for this project: no ${c.if}`, tone: 'muted' };
  return c.from === 'project' ? { text: 'From this project', tone: 'info' } : { text: 'For all projects', tone: 'ok' };
}

/** The list with check in place of the one called old ('' for a new one). */
export function withCheck(list, old, check) {
  const clean = { name: check.name.trim(), run: check.run.trim() };
  if (check.if?.trim()) clean.if = check.if.trim();
  if (check.os) clean.os = check.os;
  if (!/^[A-Za-z0-9][A-Za-z0-9._-]{0,39}$/.test(clean.name)) throw new Error('The name has letters, digits, dots, - or _, and no spaces.');
  if (!clean.run) throw new Error('Enter the command to run.');
  if (clean.name !== old && list.some((c) => c.name === clean.name)) throw new Error(`There is a check called ${clean.name} already.`);
  return [...list.filter((c) => c.name !== old), clean].sort((a, b) => (a.name < b.name ? -1 : 1));
}
