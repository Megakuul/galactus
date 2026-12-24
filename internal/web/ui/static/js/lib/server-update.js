// How the server's own update of Galactus is doing (core.ServerUpdate), in
// words. The server looks for new versions and installs them by itself.

export const shortRev = (c) => String(c || '').replace(/^sha256-/, '').slice(0, 7);

/** The address of a commit, '' where the repository has none. */
export const commitURL = (v) => (v && v.repository && /^[0-9a-f]{40}$/.test(v.commit) ? `${v.repository}/commit/${v.commit}` : '');

/** The commit in "0.1.0-f17cd2a", '' for a build that is not of one. */
export const versionRev = (version) => (/-([0-9a-f]{7,40})$/.exec(version || '') || [])[1] || '';

const FAILED = {
  build: 'could not be built. The version before keeps running',
  switch: 'could not be activated. The server went back to the version before',
  health: 'did not answer after it was installed. The server went back to the version before',
};

/** {text, tone, line}: a pill and a sentence for the state of the update. */
export function updateState(st) {
  const u = st.update;
  if (!u) return { text: 'Not automatic', tone: 'muted', line: 'This server does not update itself.' };
  const target = shortRev((u.target || {}).commit) || 'a new version';
  // Looking takes seconds and happens all the time: not worth a state.
  if (u.phase === 'building') return { text: 'Building', tone: 'live', line: `Building ${target}. Galactus keeps running meanwhile.` };
  if (u.phase === 'switching') return { text: 'Installing', tone: 'live', line: `Installing ${target}. Galactus restarts and has to answer again.` };
  if (u.phase === 'reverting') return { text: 'Going back', tone: 'warning', line: `${target} does not work here. Going back to the version before.` };
  const f = u.failed;
  if (f && f.stuck) return { text: 'Needs attention', tone: 'danger', line: `${shortRev(f.commit)} did not work, and the version before did not come up again either.` };
  if (f) return { text: 'Update failed', tone: 'warning', line: `${shortRev(f.commit)} ${FAILED[f.step] || 'could not be installed'}. It is not tried again; the next commit is.` };
  if (u.check_error) return { text: 'Cannot look', tone: 'warning', line: 'The last look for a new version failed. The next one comes by itself.' };
  if (!u.current || !u.checked_at) return { text: 'Not looked yet', tone: 'muted', line: 'The server has not looked for a new version yet.' };
  const runs = versionRev(st.version);
  if (runs && !u.current.commit.startsWith(runs)) return { text: 'Not active', tone: 'warning', line: `The server’s configuration has ${shortRev(u.current.commit)}, but ${shortRev(runs)} is running. nixos-rebuild switch on the server activates it.` };
  return { text: 'Up to date', tone: 'ok', line: 'The newest version is running.' };
}

/** What runs, for the server's card. */
export const runningText = (st) => `Galactus ${shortRev(versionRev(st.version)) || st.version || ''}`.trim();
