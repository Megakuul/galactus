// "Let this server install it": the control plane turns a machine it reaches
// over SSH into a fleet machine, or into one of a cluster. One
// dialog asks (look first, show what will be erased), and every installation
// has a dialog of its own that follows it. Several run at once: closing a
// dialog stops nothing, and installList() leads back to each of them.

import { h, mount as fill, reconcile } from '../core/dom.js';
import * as data from '../core/data.js';
import * as api from '../core/api.js';
import { scope } from '../core/store.js';
import { busy, button, confirm, copyField, errorBox, field, iconButton, note, pill, section, select, sheet, timeEl, toastError } from '../ui/kit.js';
import { liveLog } from '../ui/content.js';
import { nameProblem } from '../lib/cluster.js';
import { hostProblem, installState, loginOf, machineName, notInstalled, openInstalls, restartWaits, resumeLog } from '../lib/machine.js';

const input = (attrs) => h('input', { class: 'input mono', type: 'text', autocomplete: 'off', autocapitalize: 'off', spellcheck: 'false', ...attrs });
const short = (path) => path.replace(/^\/dev\/(disk\/by-id\/)?/, '');

// Installing many machines: the keys stay the same from one to the next.
const keep = { key: '', extra: '' };
// installation id -> the address as it was typed, with user and port.
const typed = new Map();

const sentence = (text) => (text ? text.charAt(0).toUpperCase() + text.slice(1) : '');

/**
 * Asks for a machine and installs it. `clusterID` is the cluster it joins, ''
 * for a machine of the fleet; `again` is an installation to try once more.
 */
export function openMachineInstall(clusterID = '', again = null) {
  const s = scope();
  return sheet({ title: clusterID ? `Install a new server for ${data.clusterName(clusterID)}` : 'Install a machine', onClose: () => s.dispose() }, (close) => {
    const stage = h('div', { class: 'enrol-stage' });
    ask(stage, s, close, clusterID, again);
    return stage;
  });
}

function ask(stage, s, close, clusterID, again) {
  const cancel = () => button('Cancel', { kind: 'ghost', size: 'sm', onclick: () => close() });
  // What was typed survives a failed attempt.
  const last = { host: again ? typed.get(again.id) || again.host : '', key: again?.key_id || keep.key, extra: keep.extra, name: again?.name || '' };

  const login = async () => {
    fill(stage, h('p', { class: 'small muted', role: 'status' }, 'Loading…'));
    try {
      await data.need('keys');
    } catch (err) {
      fill(stage, errorBox(err, login), cancel());
      return;
    }
    if (!s.alive) return;
    const err = h('div');
    if (!data.keys.value.length) {
      const make = button('Create an SSH key', { icon: 'key', kind: 'primary' });
      make.addEventListener('click', () => busy(make, async () => {
        data.keys.upsert(await api.deploy.generateKey('machines'));
        if (s.alive) login();
      }, err));
      fill(stage, note('This server needs an SSH key to log in to the machine. It creates one and keeps the private half; you put the public half on the machine.', { icon: 'key' }), make, err, cancel());
      return;
    }
    const host = input({ value: last.host, placeholder: '192.0.2.10 or root@192.0.2.10:22', inputmode: 'url' });
    const publicKey = h('div');
    const key = select(data.keys.value.map((k) => ({ value: k.id, label: k.name })), data.keys.get(last.key) ? last.key : data.keys.value[0].id);
    const showKey = () => fill(publicKey, copyField((data.keys.value.find((k) => k.id === key.value) || {}).public_key || '', { wrap: true, label: 'Copy the public key' }));
    key.addEventListener('change', showKey);
    showKey();
    const go = button('Look at the machine', { icon: 'fleet', kind: 'primary' });
    go.addEventListener('click', () => busy(go, async () => {
      last.host = host.value.trim();
      last.key = key.value;
      const problem = hostProblem(last.host);
      if (problem) throw new Error(problem);
      const who = { ...loginOf(last.host), key_id: last.key, role: clusterID ? 'cluster' : '' };
      const facts = await api.machines.look(who);
      if (s.alive) decide(who, facts);
    }, err));
    fill(stage,
      again?.state === 'interrupted' ? note(`${again.name} may be half installed. If it does not answer, start it in your provider’s rescue system first; the key below must be allowed to log in there.`, { tone: 'warning' }) : null,
      field('Address', host, 'Any Linux with 1.5 GB of memory or more that this server reaches over SSH: a rescue system, a NixOS installer, or what is on it now. The user is root, or may use sudo without a password.'),
      field('SSH key', key, 'It must be allowed to log in there now, and is what this server logs in with afterwards.'),
      h('div', { class: 'field' }, h('span', { class: 'field-label' }, 'Its public half, for ~/.ssh/authorized_keys on the machine'), publicKey),
      go, err, cancel());
  };

  const decide = (who, facts) => {
    const err = h('div');
    if (!facts.disks.length) {
      fill(stage, errorBox(new Error('It has no disk that an installation could use.'), login, `${who.host} cannot be installed`), cancel());
      return;
    }
    const name = input({ value: last.name || (clusterID ? machineName(facts.name).toLowerCase() : machineName(facts.name)), maxlength: 63 });
    // Several disks: nothing is preselected, the user has to say which.
    const several = facts.disks.length > 1;
    const disk = select([...(several ? [{ value: '', label: 'Choose the disk to erase', disabled: true }] : []),
      ...facts.disks.map((d) => ({ value: d.path, label: [d.size, d.model, short(d.path)].filter(Boolean).join(' · ') }))], several ? '' : facts.disks[0].path);
    const extra = input({ value: last.extra, placeholder: 'ssh-ed25519 AAAA…' });
    const go = button('Erase and install', { icon: 'fleet', kind: 'danger' });
    go.addEventListener('click', () => busy(go, async () => {
      last.name = name.value.trim();
      last.extra = extra.value.trim();
      if (!disk.value) throw new Error('Choose the disk to erase.');
      if (machineName(last.name) !== last.name || !last.name) throw new Error('The name may have letters, digits and dashes.');
      if (clusterID && nameProblem(last.name)) throw new Error(nameProblem(last.name));
      const chosen = facts.disks.find((d) => d.path === disk.value);
      const sure = await confirm({
        title: `Erase ${who.host}?`,
        message: `Everything on ${[chosen.size, chosen.model].filter(Boolean).join(' ')} (${short(chosen.path)}) will be lost. The machine becomes ${last.name}, ${clusterID ? `a NixOS server of the cluster ${data.clusterName(clusterID)}` : 'a NixOS that is only a node'}.`,
        confirmLabel: 'Erase and install', danger: true, typed: last.name,
      });
      if (!sure) return;
      const m = await api.machines.install({ ...who, cluster_id: clusterID || undefined, name: last.name, disk: disk.value, host_key: facts.host_key, authorized_key: last.extra });
      typed.set(m.id, last.host);
      Object.assign(keep, { key: last.key, extra: last.extra });
      data.installs.upsert(m);
      close();
      openInstall(m);
    }, err));
    fill(stage,
      h('div', { class: 'field' }, h('span', { class: 'field-label' }, `Host key of ${who.host}`), h('code', { class: 'machine-key' }, facts.host_key), h('span', { class: 'field-hint' }, 'Compare it with the one your provider shows, if it shows one.')),
      field('Name', name),
      field('Disk', disk, 'It is erased completely. Other disks are left alone.'),
      field('Your own SSH key (optional)', extra, 'A public key that may log in as root too, besides this server.'),
      go, err, button('Look at another machine', { kind: 'ghost', size: 'sm', onclick: login }));
  };

  login();
}

/** Follows one installation. */
export function openInstall(m) {
  const s = scope();
  return sheet({ title: `Installation of ${m.name}`, size: 'wide', onClose: () => s.dispose() }, (close) => {
    const state = h('div', { role: 'status' });
    const foot = h('div', { class: 'hstack' });
    // Galactus may restart meanwhile. The installation goes on without it, and
    // so does this.
    const log = liveLog(async (onChunk, signal) => {
      const text = resumeLog(onChunk);
      for (;;) {
        try {
          await api.machines.followLogs(m.id, text.push, { signal });
        } catch (err) {
          if (err.name === 'AbortError' || err.status) throw err;
        }
        const [res] = await data.refresh('installs');
        const now = data.installs.get(m.id);
        if (!s.alive || (res.status === 'fulfilled' && (!now || now.state === 'installed' || notInstalled(now)))) return;
        await new Promise((next) => { setTimeout(next, 3000); });
        if (!s.alive) return;
        text.restart();
      }
    });
    s.add(() => log.stop());
    const next = (label, icon, again) => button(label, { icon, onclick: () => { close(); openMachineInstall(m.cluster_id, again); } });
    const wait = (text) => h('div', { class: 'enrol-wait' }, h('span', { class: 'orbit is-live' }), h('span', null, text));
    let shown = '';
    s.watch([data.installs, data.nodes], (installs, nodes) => {
      const now = installs.find((x) => x.id === m.id) || m;
      const node = now.state === 'installed' && now.role !== 'cluster' ? nodes.find((n) => n.name === now.name) : null;
      const sig = `${now.state} ${node?.id || ''}`;
      if (sig === shown) return;
      shown = sig;
      if (notInstalled(now)) fill(state, errorBox(new Error(sentence(now.error)), null, now.state === 'interrupted' ? `The installation of ${now.name} was interrupted` : `${now.name} was not installed`));
      else if (now.state === 'installed') fill(state, note(now.role === 'cluster' ? `${now.name} is installed and in the cluster ${data.clusterName(now.cluster_id)}.` : `${now.name} is installed.`, { tone: 'ok', icon: 'circle-check' }));
      else if (now.state === 'queued') fill(state, wait(`${now.name} waits until this server has memory for one more installation, then it starts by itself. You can close this dialog and add the next one.`));
      else fill(state, wait(`Installing ${now.name}. This can take ten minutes; you can close this dialog and add the next one. A restart of Galactus does not stop it.`));
      fill(foot, notInstalled(now) ? next('Try again', 'refresh', now) : null,
        node ? h('a', { class: 'btn', href: `/nodes/${encodeURIComponent(node.id)}`, onclick: () => close() }, 'Open ', node.name) : null,
        next(now.role === 'cluster' ? 'Install another server' : 'Install another machine', 'plus'));
    });
    return { body: h('div', { class: 'enrol-stage' }, state, log), foot };
  });
}

/** The installations for a cluster ('' is the fleet) that are under way or did not end well; hidden while there are none. */
export function installList(s, clusterID = '') {
  const sec = section('Being installed');
  const rows = h('div', { class: 'list boxed' });
  const holds = h('div');
  sec.classList.add('installs');
  sec.append(holds, rows);
  sec.hidden = true;
  const row = () => {
    let m = null;
    const title = h('div', { class: 'row-title' });
    const sub = h('div', { class: 'row-sub' });
    const state = h('div');
    const open = h('button', { class: 'install-open', type: 'button', onclick: () => openInstall(m) }, h('div', { class: 'row-body' }, title, sub), state);
    const drop = iconButton('x', 'Remove', { small: true, onclick: () => busy(drop, async () => {
      try {
        await api.machines.remove(m.id);
      } catch (err) {
        toastError(err);
      }
      await data.refresh('installs');
    }) });
    const again = button('Try again', { icon: 'refresh', size: 'sm', onclick: () => openMachineInstall(clusterID, m) });
    const el = h('div', { class: 'row install-row' }, open, again, drop);
    el.update = (next) => {
      m = next;
      title.textContent = m.name;
      fill(sub, m.host, ' · ', notInstalled(m) ? sentence(m.error) : timeEl(m.started_at, { prefix: m.state === 'queued' ? 'asked for ' : 'started ' }));
      fill(state, pill(...installState(m)));
      again.hidden = !notInstalled(m);
      drop.hidden = m.state === 'installing';
      const what = m.state === 'queued' ? `Do not install ${m.name}` : `Dismiss the installation of ${m.name}`;
      drop.title = what;
      drop.setAttribute('aria-label', what);
    };
    return el;
  };
  let said = '';
  s.watch([data.installs], (all) => {
    const list = openInstalls(all, clusterID);
    sec.hidden = !list.length;
    sec.setCount(list.length || null);
    const waits = restartWaits(list);
    if (waits !== said) {
      said = waits;
      fill(holds, waits ? note(waits, { tone: 'warning', icon: 'clock' }) : null);
    }
    reconcile(rows, list, (m) => m.id, (m) => { const el = row(); el.update(m); return el; }, (el, m) => el.update(m));
  });
  data.need('installs').catch(() => {});
  return sec;
}
