// The domains of a service: how each is, and a sheet that looks at one step by
// step (DNS, connection, certificate), says what to do, and orders the
// certificate again.

import { h, icon, mount } from '../../core/dom.js';
import * as api from '../../core/api.js';
import * as data from '../../core/data.js';
import { scope } from '../../core/store.js';
import { sheet, busy, button, copyButton, errorBox, pill, spinner, countdown, timeEl, toast } from '../../ui/kit.js';
import { fmtTime, isZeroTime } from '../../lib/format.js';
import { advised, everyServer } from '../../lib/dns.js';
import { certificateStatus, checkStatus, domainsOf, needsRecords, stepMark, stepTitle } from '../../lib/domains.js';

const serviceNow = (v) => data.clusters.get(v.cluster_id)?.services.find((o) => o.id === v.id);

/** A row per domain; `el.update(service)`. */
export function domainList() {
  const el = h('div', { class: 'dm-list' });
  let sig = '';
  el.update = (v) => {
    const all = domainsOf(v);
    el.hidden = !all.length;
    const next = JSON.stringify([v.id, all]);
    if (next === sig) return el;
    sig = next;
    mount(el, all.map((d) => h('div', { class: 'dm-row' },
      h('div', { class: 'dm-main' },
        h('a', { class: 'dm-name', href: d.url, target: '_blank', rel: 'noopener' }, d.domain),
        d.status ? pill(...d.status) : null,
        d.check ? button(d.problem ? 'Fix' : 'Check', { size: 'sm', title: `Look at ${d.domain} from outside`, onclick: () => openDomainCheck(v, d.domain) }) : null),
      d.problem ? h('p', { class: 'dm-problem' }, d.problem) : null)));
    return el;
  };
  return el;
}

const value = (text, what) => h('span', { class: 'dns-value' }, h('code', null, text), copyButton(text, what));

function recordTable(check, machines, wild) {
  const records = wild ? everyServer(machines, check.records) : advised(machines, check.records);
  if (!records.length) return null;
  return h('div', null, h('h3', { class: 'dm-title' }, records.length > 1 ? 'Records to create' : 'Record to create'),
    h('div', { class: 'dns-box' }, h('table', { class: 'dns' },
      h('thead', null, h('tr', null, ['Name', 'Type', 'Value'].map((t) => h('th', { scope: 'col' }, t)))),
      h('tbody', null, records.map((r) => h('tr', null,
        h('td', { class: 'dns-name' }, value(check.record, `Copy the name ${check.record}`)),
        h('td', { class: 'dns-type' }, h('code', null, r.type)),
        h('td', null, value(r.value, `Copy the value ${r.value}`))))))));
}

/** Looks at `domain` of a service right away and shows what it found. */
export function openDomainCheck(service, domain) {
  const s = scope();
  return sheet({ title: domain, size: 'wide', onClose: () => s.dispose() }, () => {
    const signal = s.abort();
    const state = h('span', null);
    const steps = h('ol', { class: 'dm-steps' });
    const records = h('div');
    const cert = h('div');
    const err = h('div');
    let check = null;
    let turn = 0;

    const certificate = () => {
      const c = serviceNow(service)?.certificate;
      return c?.domain === domain ? c : null;
    };
    const step = (name, mark, detail, hint) => h('li', { class: 'dm-step', dataset: { tone: mark[1] } }, mark[0] ? icon(mark[0]) : spinner(),
      h('div', null, h('b', null, stepTitle(name)), h('p', null, detail), hint ? h('p', { class: 'dm-hint' }, hint) : null));

    const paint = () => {
      const c = certificate();
      const machines = data.clusters.get(service.cluster_id)?.machines || [];
      if (check) {
        mount(state, pill(...checkStatus(check)), h('span', { class: 'faint small' }, timeEl(check.checked_at, { prefix: 'checked ' })));
        mount(steps, check.steps.map((x) => step(x.name, stepMark(x.state), x.detail, x.state === 'ok' ? '' : x.hint)));
        mount(records, needsRecords(check) ? recordTable(check, machines, check.record.startsWith('*.')) : null);
      }
      const served = check?.certificate;
      const kept = c && !isZeroTime(c.ends_at) ? c : null;
      const shown = kept || served;
      const facts = [
        c ? [h('dt', null, 'State'), h('dd', null, pill(...certificateStatus(c)))] : null,
        shown ? [h('dt', null, 'Issuer'), h('dd', null, shown.issuer), h('dt', null, 'Valid until'), h('dd', null, fmtTime(shown.ends_at))] : null,
        c?.error && c.state !== 'waiting' ? [h('dt', null, 'Last attempt'), h('dd', null, c.error)] : null,
        c && !isZeroTime(c.next_try_at) ? [h('dt', null, 'Tried again'), h('dd', null, countdown(c.next_try_at, { prefix: 'in ', done: 'now' }))] : null,
      ].filter(Boolean);
      mount(cert, facts.length ? [h('h3', { class: 'dm-title' }, 'Certificate'), h('dl', { class: 'kv' }, facts),
        h('p', { class: 'faint small dm-foot' }, c && !kept ? 'Galactus orders it by itself as soon as the domain leads to the cluster.' : c ? 'Galactus renews it by itself when a third of its life is left.' : 'The server renews it by itself.')] : null);
      reissue.hidden = !c;
      reissue.disabled = c?.state === 'ordering';
      reissue.lastChild.textContent = c?.state === 'ordering' ? 'Ordering…' : kept ? 'Reissue certificate' : 'Order certificate now';
    };

    const run = async () => {
      const mine = ++turn;
      if (!check) mount(steps, ['dns', 'reach', 'certificate'].map((n) => step(n, ['', 'muted'], 'Checking…')));
      try {
        const got = await api.clusters.check(service.id, domain, { signal });
        if (!s.alive || mine !== turn) return;
        check = got;
        err.replaceChildren();
        paint();
      } catch (e) {
        if (!s.alive || mine !== turn || e.name === 'AbortError') return;
        check = null;
        mount(steps);
        mount(state);
        mount(records);
        mount(err, errorBox(e, null, 'The domain could not be checked'));
      }
    };
    const again = button('Check again', { icon: 'refresh', onclick: () => busy(again, run) });
    const reissue = button('Reissue certificate', { icon: 'shield', onclick: () => busy(reissue, async () => {
      await api.clusters.reissue(service.id);
      toast(`Ordering a certificate for ${domain}`);
      await data.refresh('clusters');
    }, err) });

    let was = certificate()?.state;
    s.watch([data.clusters], () => {
      const now = certificate()?.state;
      paint();
      // An order has ended: what visitors get may be different now.
      if (was !== now && was === 'ordering') busy(again, run);
      was = now;
    });
    busy(again, run);
    return {
      body: h('div', { class: 'dp-form' }, h('div', { class: 'dm-state' }, state), steps, records, cert, err),
      foot: [button('Visit', { icon: 'external', kind: 'ghost', href: `https://${domain}`, external: true }), reissue, again],
    };
  });
}
