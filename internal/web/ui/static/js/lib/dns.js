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
 * it should have: what is right already stays as it is.
 */
export function domainStatus(d, machines, records) {
  const of = (r) => machines.find((m) => m.id === r.machine_id);
  const name = (r) => of(r)?.name || 'a removed server';
  const down = d.records.filter((r) => !of(r)?.reachable);
  const wild = d.domain?.startsWith('*.');
  const should = everyServer(machines, records);
  // Any server answers, so one without a record is no fault, only of no use when others fail.
  const absent = d.records.length ? should.filter((r) => !d.records.some((o) => o.value === r.value)) : [];
  if (absent.length && d.state === 'ok') {
    return { pill: ['partly here', 'warning'], why: `Works, but ${listed(absent.map(name))} is missing. With all servers listed, ${wild ? 'the addresses go' : 'it goes'} on working when one is gone.`, records: should };
  }
  switch (d.state) {
    case 'ok':
      return { pill: ['points here', 'ok'], why: `Leads to ${listed(d.records.map(name))}.`, records: d.records };
    case 'partly':
      return {
        pill: ['partly here', 'warning'], records: should,
        why: [d.others.length ? `Also points to ${listed(d.others)}, which is no server of this cluster.` : '',
          down.length ? `Also points to ${listed(down.map(name))}, which does not answer.` : d.others.length ? 'Remove what is not listed here.' : ''].filter(Boolean).join(' '),
      };
    case 'down':
      return { pill: ['server down', 'danger'], why: `Points to ${listed(d.records.map(name))}, which does not answer. Change it if that server does not come back.`, records: should };
    case 'elsewhere':
      return { pill: ['points elsewhere', 'warning'], why: `Points to ${listed(d.others)}. That is fine if it is a proxy or load balancer in front of these servers.`, records: should };
    case 'missing':
      return { pill: ['no record', 'danger'], why: wild ? 'Addresses of projects stay where they are until the records exist.' : 'Nobody can open it until the record exists.', records: should };
    default:
      return { pill: ['not known', 'muted'], why: `It could not be checked${d.error ? `: ${d.error}` : ''}.`, records: should };
  }
}
