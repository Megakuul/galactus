// The DNS section of a cluster: the records its domains need, and whether
// they are there. It is shown as soon as the cluster has a server.

import { h, mount } from '../../core/dom.js';
import * as api from '../../core/api.js';
import * as data from '../../core/data.js';
import { button, copyButton, errorBox, note, pill, section, skeleton, timeEl } from '../../ui/kit.js';
import { advised, domainStatus } from '../../lib/dns.js';

const value = (text, label) => h('span', { class: 'dns-value' }, h('code', null, text), copyButton(text, label));

function rows(name, records, status) {
  return (records.length ? records : [null]).map((r, i) => h('tr', null,
    h('td', { class: 'dns-name' }, name()),
    h('td', { class: 'dns-type' }, r ? h('code', null, r.type) : ''),
    h('td', null, r ? value(r.value, `Copy the value ${r.value}`) : h('span', { class: 'faint' }, 'no address known')),
    h('td', { class: 'dns-state' }, i === 0 ? status : null)));
}

/** `el.update(cluster)` looks again when its servers or domains changed. */
export function dnsSection(s, id) {
  const again = button('Check again', { icon: 'refresh', size: 'sm', onclick: () => load() });
  const el = section('DNS records', { actions: again });
  const out = h('div');
  el.append(out);
  let cluster = null;
  let dns = null;
  let at = '';
  let asked = '';
  let turn = 0;

  const paint = () => {
    const { machines } = cluster;
    const best = advised(machines, dns.records);
    const others = machines.filter((m) => !best.some((r) => r.machine_id === m.id))
      .map((m) => [m, dns.records.filter((r) => r.machine_id === m.id && !r.private)]).filter(([m, own]) => m.reachable && own.length);
    const noAddress = machines.filter((m) => !dns.records.some((r) => r.machine_id === m.id));
    mount(out,
      h('p', { class: 'muted small dns-intro' }, 'For host names of your own: create these records where you manage the domain. Each server answers for every domain of the cluster, so one is enough. ',
        dns.domains.some((d) => d.project_id) ? '' : ['A project gets such a domain in the Deploy dialog; you can create the record before that. '],
        cluster.domain ? ['The addresses of projects are under ', h('span', { class: 'mono' }, cluster.domain), ': its wildcard name gets the records of every server.'] : 'Addresses under the preview domain need no record.'),
      h('div', { class: 'dns-box' }, h('table', { class: 'dns' },
        h('thead', null, h('tr', null, ['Name', 'Type', 'Value', 'Now'].map((t) => h('th', { scope: 'col' }, t)))),
        h('tbody', null,
          dns.domains.map((d) => {
            const st = domainStatus(d, machines, dns.records);
            return rows(() => value(d.domain, `Copy the name ${d.domain}`), st.records,
              [pill(...st.pill), h('span', { class: 'dns-why' }, st.why, ' ', h('span', { class: 'faint' }, d.project_id ? data.projectName(d.project_id) : 'addresses of projects'))]);
          }),
          rows(() => h('span', { class: 'muted' }, dns.domains.length ? 'any other domain' : 'your domain'), best,
            others.length ? h('span', { class: 'dns-why' }, 'Or another server: ', others.map(([m, own]) => `${m.name} (${own.map((r) => r.value).join(', ')})`).join(', ')) : null)))),
      best.some((r) => r.private) ? note('This address is private: it only works for visitors in the same network. From the internet, use the public address of the server.', { tone: 'warning', icon: 'alert' }) : null,
      noAddress.length ? note(`The address of ${noAddress.map((m) => m.name).join(', ')} could not be looked up.`, { tone: 'warning', icon: 'alert' }) : null,
      h('p', { class: 'faint small dns-foot' }, 'Checked from the Galactus server ', timeEl(at), ', the way Let\'s Encrypt does before it gives out a certificate. A change can take as long as the TTL of the old record. If the server a domain points to is gone, point it to another one.'));
  };

  const load = async () => {
    const mine = ++turn;
    again.disabled = true;
    if (!dns) mount(out, skeleton({ rows: 2 }));
    try {
      const got = await api.clusters.dns(id);
      if (!s.alive || mine !== turn) return;
      dns = got;
      at = new Date().toISOString();
      paint();
    } catch (err) {
      if (!s.alive || mine !== turn) return;
      dns = null;
      mount(out, errorBox(err, load, 'The DNS records could not be checked'));
    } finally {
      if (mine === turn) again.disabled = false;
    }
  };

  el.update = (c) => {
    cluster = c;
    if (!c.machines.length) return;
    const now = JSON.stringify([c.domain, c.machines.map((m) => [m.id, m.name, m.host, m.reachable, m.drained]), c.services.map((v) => [v.project_id, v.spec.domains])]);
    if (now === asked) return;
    asked = now;
    load();
  };
  return el;
}
