// The DNS section of a cluster: the records its domains need, and whether
// they are there. It is shown as soon as the cluster has a server.

import { h, mount } from '../../core/dom.js';
import * as api from '../../core/api.js';
import * as data from '../../core/data.js';
import { button, busy, copyButton, errorBox, field, note, pill, section, select, sheet, skeleton, timeEl, toast } from '../../ui/kit.js';
import { DNS_PROVIDERS, domainStatus, everyServer, keeperState } from '../../lib/dns.js';
import { passkeyHint, textInput } from './shared.js';

const value = (text, label) => h('span', { class: 'dns-value' }, h('code', null, text), copyButton(text, label));

function rows(name, records, status) {
  return (records.length ? records : [null]).map((r, i) => h('tr', null,
    h('td', { class: 'dns-name' }, name()),
    h('td', { class: 'dns-type' }, r ? h('code', null, r.type) : ''),
    h('td', null, r ? value(r.value, `Copy the value ${r.value}`) : h('span', { class: 'faint' }, 'no address known')),
    h('td', { class: 'dns-state' }, i === 0 ? status : null)));
}

/** Asks for access to the DNS provider, or takes it back. */
function openKeeper(cluster) {
  return sheet({ title: 'Keep the DNS records up to date' }, (close) => {
    const provider = select(DNS_PROVIDERS.map((p) => ({ value: p.id, label: p.name })), cluster.dns?.provider || DNS_PROVIDERS[0].id, { onchange: () => say() });
    const token = textInput({ class: 'input mono', type: 'password', autocomplete: 'off', placeholder: cluster.dns ? 'a new token' : '' });
    const how = h('p', { class: 'muted small' });
    const say = () => { how.textContent = DNS_PROVIDERS.find((p) => p.id === provider.value).how; };
    say();
    const err = h('div');
    const go = button('Save', { kind: 'primary' });
    const save = (id, value, done) => async () => {
      await api.clusters.setDNS(cluster.id, id, value);
      await data.refresh('clusters');
      toast(done, { tone: 'ok' });
      close();
    };
    go.addEventListener('click', () => busy(go, save(provider.value, token.value.trim(), 'Galactus keeps the DNS records up to date'), err));
    const off = cluster.dns ? button('Stop', { kind: 'ghost', onclick: () => busy(off, save('', '', 'You look after the DNS records yourself'), err) }) : null;
    return {
      body: h('div', { class: 'dp-form' },
        h('p', { class: 'muted' }, 'When a server of the cluster dies, its address is taken out of the records of your domains, and put back when it answers again. While Galactus is away, the servers do that themselves.'),
        field('Where the domain is managed', provider), field('API token', token), how,
        h('p', { class: 'muted small' }, 'The token is kept on the Galactus server and on the servers of this cluster, readable for root only. Names that lead anywhere else are never touched, and none is created.'),
        cluster.dns ? null : passkeyHint(), err),
      foot: [off, button('Cancel', { kind: 'ghost', onclick: () => close() }), go],
    };
  });
}

/** `el.update(cluster)` looks again when its servers or domains changed. */
export function dnsSection(s, id) {
  const again = button('Check again', { icon: 'refresh', size: 'sm', onclick: () => load() });
  const keep = button('Keep them up to date…', { icon: 'refresh', size: 'sm', onclick: () => openKeeper(cluster) });
  const el = section('DNS records', { actions: [keep, again] });
  el.classList.add('dp-dns');
  const kept = h('div');
  const out = h('div');
  el.append(kept, out);
  let cluster = null;
  let dns = null;
  let at = '';
  let asked = '';
  let turn = 0;

  const paint = () => {
    const { machines } = cluster;
    const all = everyServer(machines, dns.records);
    const noAddress = machines.filter((m) => !dns.records.some((r) => r.machine_id === m.id));
    mount(out,
      h('p', { class: 'muted small dns-intro' }, 'For host names of your own: create these records where you manage the domain. Each server answers for every domain of the cluster. With the records of all of them, a domain goes on working when one is gone. ',
        dns.domains.some((d) => d.project_id) ? '' : ['A project gets such a domain in the Deploy dialog; you can create the record before that. '],
        cluster.domain ? ['The addresses of projects are under ', h('span', { class: 'mono' }, cluster.domain), ': its wildcard name gets the same records.'] : 'Addresses under the preview domain need no record.'),
      h('div', { class: 'dns-box' }, h('table', { class: 'dns' },
        h('thead', null, h('tr', null, ['Name', 'Type', 'Value', 'Now'].map((t) => h('th', { scope: 'col' }, t)))),
        h('tbody', null,
          dns.domains.map((d) => {
            const st = domainStatus(d, machines, dns.records);
            return rows(() => value(d.domain, `Copy the name ${d.domain}`), st.records,
              [pill(...st.pill), h('span', { class: 'dns-why' }, st.why, ' ', h('span', { class: 'faint' }, d.project_id ? data.projectName(d.project_id) : 'addresses of projects'))]);
          }),
          rows(() => h('span', { class: 'muted' }, dns.domains.length ? 'any other domain' : 'your domain'), all, null)))),
      all.some((r) => r.private) ? note('This address is private: it only works for visitors in the same network. From the internet, use the public address of the server.', { tone: 'warning', icon: 'alert' }) : null,
      noAddress.length ? note(`The address of ${noAddress.map((m) => m.name).join(', ')} could not be looked up.`, { tone: 'warning', icon: 'alert' }) : null,
      h('p', { class: 'faint small dns-foot' }, 'Checked from the Galactus server ', timeEl(at), ', the way Let\'s Encrypt does before it gives out a certificate. A change can take as long as the TTL of the old record.'));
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
    const st = keeperState(c.dns);
    mount(kept, h('p', { class: 'muted small dns-kept', dataset: { tone: st.tone } }, st.text), st.lines.length ? note(h('div', { class: 'dp-form' }, st.lines.map((l) => h('span', null, l))), { tone: 'warning', icon: 'alert' }) : null);
    const now = JSON.stringify([c.domain, c.machines.map((m) => [m.id, m.name, m.host, m.reachable, m.drained]), c.services.map((v) => [v.project_id, v.spec.domains])]);
    if (now === asked) return;
    asked = now;
    load();
  };
  return el;
}
