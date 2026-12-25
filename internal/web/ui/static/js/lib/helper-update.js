// What a node's helper says about new versions of itself, in words
// (proto.HelperUpdate). The control plane has no part in updates: helpers
// fetch and verify signed builds themselves, so there is nothing to press.

const of = (n) => (n.capabilities || {}).update || null;

/** One line for the node's page. */
export function updateLine(n) {
  const u = of(n);
  if (!u) return n.helper_version ? 'None: this version is too old to update itself' : '';
  const failed = u.error ? ` The last look failed: ${u.error}.` : '';
  switch (u.mode) {
    case 'auto':
      if ((n.load || {}).updating) return `Changing to ${u.available || 'a new version'} now`;
      if (u.waiting && u.held) return `${u.available} waits for jobs that do not end`;
      if (u.waiting) return `${u.available} waits for the running jobs to end`;
      if (u.available) return `${u.available} is available.${failed}`;
      return failed ? `Automatic.${failed}` : 'Automatic, up to date';
    case 'off': return 'Turned off on the machine';
    case 'nixos': return u.available ? `${u.available} is available. This machine gets it with its NixOS configuration` : `With the machine’s NixOS configuration${failed ? `.${failed}` : ', up to date'}`;
    case 'nixos-timer': return u.available ? `${u.available} is available. The machine’s update timer installs it` : `By the machine’s update timer${failed ? `.${failed}` : ', up to date'}`;
    default: return 'None: this build is not from a signed release';
  }
}

/** What deserves a look, or null: {key, text}. */
export function updateCare(n) {
  const u = of(n);
  // Helpers that update themselves say so: this one is older than that.
  if (!u) return n.helper_version ? { key: 'too-old', text: 'This helper is too old to update itself: update it once by hand, then it does so alone' } : null;
  if (u.reverted) return { key: `reverted/${u.reverted}`, text: `Version ${u.reverted} did not work here; the helper went back to the one before` };
  if (u.waiting && u.held) return { key: `held/${u.available}`, text: `Helper ${u.available} has waited over a day for running jobs to end: stop those nobody needs` };
  if (u.mode === 'nixos' && u.available) return { key: `available/${u.available}`, text: `Helper ${u.available} is available: update the machine’s NixOS configuration` };
  return null;
}
