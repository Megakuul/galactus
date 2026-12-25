// The domains of a service and how they are, without a page.

/**
 * [text, tone] of the certificate for an address. That of a domain of the
 * user's own is known to its server only, until somebody checks it.
 */
export function certificateStatus(c) {
  switch (c?.state) {
    case 'valid': return c.error ? ['renewal failed', 'warning'] : ['valid', 'ok'];
    case 'ordering': return ['getting certificate', 'live'];
    case 'waiting': return ['not connected', 'warning'];
    case 'failed': return ['no certificate', 'danger'];
    default: return null;
  }
}

const hostOf = (url) => String(url || '').replace(/^https?:\/\//, '').replace(/\/.*$/, '');

/**
 * Every name a service has: [{domain, url, status, problem, address, check}].
 * `address` is the one Galactus keeps a certificate for, `check` whether there
 * is something to look at: not for the preview domain, which Galactus answers.
 */
export function domainsOf(v) {
  const c = v.certificate;
  const now = hostOf(v.url);
  const out = [];
  if (c) out.push({ domain: c.domain, url: `https://${c.domain}`, status: certificateStatus(c), problem: c.error || '', address: true, check: true });
  if (now && now !== c?.domain) out.push({ domain: now, url: v.url, status: c ? ['works meanwhile', 'muted'] : null, problem: '', address: false, check: false });
  for (const d of v.spec?.domains || []) out.push({ domain: d, url: `https://${d}`, status: null, problem: '', address: false, check: true });
  return out;
}

const STEPS = { dns: 'DNS record', reach: 'Connection', certificate: 'Certificate' };
export const stepTitle = (name) => STEPS[name] || name;

/** [icon, tone] of a step's state. */
export function stepMark(state) {
  return {
    ok: ['circle-check', 'ok'], warning: ['alert', 'warning'], failed: ['circle-x', 'danger'], waiting: ['hourglass', 'live'],
  }[state] || ['circle', 'muted'];
}

/** [text, tone] of a whole check. */
export function checkStatus(check) {
  const has = (state) => check.steps.some((s) => s.state === state);
  if (has('failed')) return ['needs attention', 'danger'];
  if (has('waiting')) return ['almost there', 'live'];
  // What visitors get counts: a record too many is worth a word, no more.
  return has('warning') ? ['works, with a remark', 'warning'] : ['works', 'ok'];
}

/** Whether the records to create help with what a check found. */
export const needsRecords = (check) => ['failed', 'warning'].includes(check.steps.find((s) => s.name === 'dns')?.state);
