// The domains of a service and how they are, without a page.

/** [text, tone] of a certificate Galactus keeps. */
export function certificateStatus(c) {
  switch (c?.state) {
    case 'valid': return c.error ? ['renewal failed', 'warning'] : ['valid', 'ok'];
    case 'ordering': return ['getting certificate', 'live'];
    case 'waiting': return ['not connected', 'warning'];
    case 'failed': return ['no certificate', 'danger'];
    default: return null;
  }
}

/** The certificate Galactus keeps for a domain of a service, or null. */
export const certificateOf = (v, domain) => [v?.certificate, ...(v?.domain_certificates || [])].find((c) => c?.domain === domain) || null;

/** Whether there is a valid one, whatever became of the last attempt. */
const hasOne = (c) => !!c?.ends_at && !c.ends_at.startsWith('0001');

const hostOf = (url) => String(url || '').replace(/^https?:\/\//, '').replace(/\/.*$/, '');

/**
 * Every name a service has: [{domain, url, status, problem, address, check}].
 * `address` is the one under the cluster's domain, `check` whether there is
 * something to look at: not for the preview domain, which Galactus answers.
 * A domain of the user's own can work with a certificate of its server, so
 * nothing is said about it until Galactus has one.
 */
export function domainsOf(v) {
  const c = v.certificate;
  const now = hostOf(v.url);
  const out = [];
  if (c) out.push({ domain: c.domain, url: `https://${c.domain}`, status: certificateStatus(c), problem: c.error || '', address: true, check: true });
  if (now && now !== c?.domain) out.push({ domain: now, url: v.url, status: c ? ['works meanwhile', 'muted'] : null, problem: '', address: false, check: false });
  for (const d of v.spec?.domains || []) {
    const own = certificateOf(v, d);
    out.push({ domain: d, url: `https://${d}`, status: hasOne(own) ? certificateStatus(own) : null, problem: '', address: false, check: true });
  }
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
