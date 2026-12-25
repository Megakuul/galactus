// What the DNS of a cluster's domains should say, without a page.

/** The records to create for a domain: those of every server, so that it works on without one of them; private ones only if there are no others. */
export function everyServer(machines, records) {
  const known = records.filter((r) => machines.some((m) => m.id === r.machine_id));
  const open = known.filter((r) => !r.private);
  return open.length ? open : known;
}

const listed = (xs) => [...new Set(xs)].join(', ');

/**
 * How a domain is: {pill: [text, tone], why, records}. `records` are the ones
 * it should have: what is right already stays as it is. What counts is whether
 * the check of the certificate authority arrives here, not whose addresses the
 * domain has: `others` that pass it on are those of a proxy.
 */
export function domainStatus(d, machines, records) {
  const of = (r) => machines.find((m) => m.id === r.machine_id);
  const name = (r) => of(r)?.name || 'a removed server';
  const bad = (value) => d.problems.find((p) => p.address === value);
  const wild = d.domain?.startsWith('*.');
  const should = everyServer(machines, records);
  const proxies = d.others.filter((a) => !bad(a));
  const problems = d.problems.map((p) => {
    const own = d.records.find((r) => r.value === p.address);
    return `${p.address}${own ? ` (${name(own)})` : ''}: ${p.why}.`;
  }).join(' ');
  // Any server answers, so one without a record is no fault, only of no use when others fail.
  const absent = d.records.length ? should.filter((r) => !d.records.some((o) => o.value === r.value)) : [];
  if (absent.length && !proxies.length && d.state === 'ok') {
    return { pill: ['partly here', 'warning'], why: `Works, but ${listed(absent.map(name))} is missing. With all servers listed, ${wild ? 'the addresses go' : 'it goes'} on working when one is gone.`, records: should };
  }
  switch (d.state) {
    case 'ok':
      if (proxies.length) {
        return { pill: ['leads here', 'ok'], why: `Through a proxy (${listed(proxies)}), which passes the certificate check on to this cluster. It should use HTTPS to the server too (Cloudflare: Full), or pages redirect forever.`, records: d.records.length ? d.records : should };
      }
      return { pill: ['points here', 'ok'], why: `Leads to ${listed(d.records.map(name))}.`, records: d.records };
    case 'partly':
      return { pill: ['partly here', 'warning'], why: `The certificate check does not arrive at every address. ${problems}${d.others.some(bad) ? ' Remove what is not listed here.' : ''}`, records: should };
    case 'blocked':
      return { pill: ['not reachable', 'danger'], why: `Points here, but the certificate check does not arrive. ${problems}`, records: should };
    case 'down':
      return { pill: ['server down', 'danger'], why: `Points to ${listed(d.records.map(name))}, which does not answer. Change it if that server does not come back.`, records: should };
    case 'elsewhere':
      return { pill: ['points elsewhere', 'warning'], why: `The certificate check does not arrive at this cluster. ${problems} If that is a proxy, have it pass requests on to the server below.`, records: should };
    case 'missing':
      return { pill: ['no record', 'danger'], why: wild ? 'Addresses of projects stay where they are until the records exist.' : 'Nobody can open it until the record exists.', records: should };
    default:
      return { pill: ['not known', 'muted'], why: `It could not be checked${d.error ? `: ${d.error}` : ''}.`, records: should };
  }
}

/** The DNS providers whose records Galactus can keep, as internal/dnsapi. */
export const DNS_PROVIDERS = [
  { id: 'cloudflare', name: 'Cloudflare', how: 'In Cloudflare: My Profile, API Tokens, Create Token, template "Edit zone DNS", for the zone of your domain only.' },
  { id: 'hetzner', name: 'Hetzner', how: 'In the Hetzner Console, open the project that has the DNS zone: Security, API tokens, a token with read and write access. It opens everything in that project, so a project of its own for the zone is safer.' },
];

/** How the records are kept: {text, tone, lines}, from Cluster.dns. */
export function keeperState(dns) {
  if (!dns) return { text: 'You change these records yourself. When a server dies, visitors who get its address have to try again until you take it out.', tone: 'muted', lines: [] };
  const name = DNS_PROVIDERS.find((p) => p.id === dns.provider)?.name || dns.provider;
  const lines = (dns.trouble || []).map((t) => (t.domain ? `${t.domain}: ${t.error}` : t.error));
  if (lines.length) return { text: `Galactus keeps these records up to date at ${name}, except for:`, tone: 'warning', lines };
  return { text: dns.working ? `Galactus keeps these records up to date at ${name}: a server that dies is taken out.` : `Galactus is comparing these records at ${name}.`, tone: 'ok', lines };
}
