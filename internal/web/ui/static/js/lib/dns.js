// What the DNS of a cluster's domains should say, without a page.

/**
 * The records to create for a domain: those of one server, because only the
 * server that a domain points to gets its certificate. Best is one that answers, is
 * not being emptied and can be reached from the internet.
 */
export function advised(machines, records) {
  const best = machines
    .map((m) => ({ m, own: records.filter((r) => r.machine_id === m.id) }))
    .filter(({ own }) => own.length)
    .map(({ m, own }) => {
      const open = own.filter((r) => !r.private);
      return { own: open.length ? open : own, score: (open.length ? 4 : 0) + (m.reachable ? 2 : 0) + (m.drained ? 0 : 1) };
    })
    .sort((a, b) => b.score - a.score)[0];
  return best ? best.own : [];
}

/** The records of every server, for the cluster's own domain; private ones only if there are no others. */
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
  const good = d.records.filter((r) => of(r)?.reachable);
  const down = d.records.filter((r) => !of(r)?.reachable);
  const wild = d.domain?.startsWith('*.');
  const should = wild ? everyServer(machines, records) : advised(machines, records);
  // Any server answers, so one without a record is no fault, only of no use when others fail.
  const absent = wild && d.records.length ? should.filter((r) => !d.records.some((o) => o.value === r.value)) : [];
  if (absent.length && d.state === 'ok') {
    return { pill: ['partly here', 'warning'], why: `Works, but ${listed(absent.map(name))} is missing. With all servers listed, the addresses go on working when one is gone.`, records: should };
  }
  switch (d.state) {
    case 'ok':
      return { pill: ['points here', 'ok'], why: `Leads to ${listed(d.records.map(name))}.`, records: d.records };
    case 'partly':
      return {
        pill: ['partly here', 'warning'], records: good.length && !wild ? good : should,
        why: [d.others.length ? `Also points to ${listed(d.others)}, which is no server of this cluster.` : '',
          down.length ? `Also points to ${listed(down.map(name))}, which does not answer.` : '', 'Remove what is not listed here.'].filter(Boolean).join(' '),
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
