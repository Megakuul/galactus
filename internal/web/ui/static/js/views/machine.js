// "Let this server install it": the control plane turns a machine it reaches
// over SSH into a fleet machine, or into one of the production cluster. Look first, show what will be erased, then
// install and follow the output. Part of the dialogs "Add a node" (nodes.js)
// and "Add a server to the cluster" (deploy/cluster.js).

import { h, mount as fill } from '../core/dom.js';
import * as data from '../core/data.js';
import * as api from '../core/api.js';
import { busy, button, confirm, copyField, errorBox, field, note, select } from '../ui/kit.js';
import { liveLog } from '../ui/content.js';
import { CLUSTER, nameProblem } from '../lib/cluster.js';
import { hostProblem, loginOf, machineName } from '../lib/machine.js';

const input = (attrs) => h('input', { class: 'input mono', type: 'text', autocomplete: 'off', autocapitalize: 'off', spellcheck: 'false', ...attrs });
const short = (path) => path.replace(/^\/dev\/(disk\/by-id\/)?/, '');

/**
 * Fills `stage` with the flow. `back` returns to the commands; `s` is a scope
 * that ends with the dialog. The dialog itself notices the new node. `role`
 * is CLUSTER for a machine of the production cluster.
 */
export function machineInstall(stage, s, back, role = '') {
  const inCluster = role === CLUSTER;
  const cancel = () => button('Back', { kind: 'ghost', size: 'sm', onclick: back });
  // What was typed survives a failed attempt.
  const last = { host: '', key: '', extra: '', name: '' };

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
    const key = select(data.keys.value.map((k) => ({ value: k.id, label: k.name })), last.key || data.keys.value[0].id);
    const showKey = () => fill(publicKey, copyField((data.keys.value.find((k) => k.id === key.value) || {}).public_key || '', { wrap: true, label: 'Copy the public key' }));
    key.addEventListener('change', showKey);
    showKey();
    const go = button('Look at the machine', { icon: 'fleet', kind: 'primary' });
    go.addEventListener('click', () => busy(go, async () => {
      last.host = host.value.trim();
      last.key = key.value;
      const problem = hostProblem(last.host);
      if (problem) throw new Error(problem);
      const who = { ...loginOf(last.host), key_id: last.key, role };
      const facts = await api.machines.look(who);
      if (s.alive) decide(who, facts);
    }, err));
    fill(stage,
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
    const name = input({ value: last.name || (inCluster ? machineName(facts.name).toLowerCase() : machineName(facts.name)), maxlength: 63 });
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
      if (inCluster && nameProblem(last.name)) throw new Error(nameProblem(last.name));
      const chosen = facts.disks.find((d) => d.path === disk.value);
      const sure = await confirm({
        title: `Erase ${who.host}?`,
        message: `Everything on ${[chosen.size, chosen.model].filter(Boolean).join(' ')} (${short(chosen.path)}) will be lost. The machine becomes ${last.name}, ${inCluster ? 'a NixOS server of the production cluster' : 'a NixOS that is only a node'}.`,
        confirmLabel: 'Erase and install', danger: true, typed: last.name,
      });
      if (!sure) return;
      const m = await api.machines.install({ ...who, name: last.name, disk: disk.value, host_key: facts.host_key, authorized_key: last.extra });
      if (s.alive) follow(m);
    }, err));
    fill(stage,
      h('div', { class: 'field' }, h('span', { class: 'field-label' }, `Host key of ${who.host}`), h('code', { class: 'machine-key' }, facts.host_key), h('span', { class: 'field-hint' }, 'Compare it with the one your provider shows, if it shows one.')),
      field('Name', name),
      field('Disk', disk, 'It is erased completely. Other disks are left alone.'),
      field('Your own SSH key (optional)', extra, 'A public key that may log in as root too, besides this server.'),
      go, err, button('Look at another machine', { kind: 'ghost', size: 'sm', onclick: login }));
  };

  const follow = (m) => {
    const log = liveLog((onChunk, signal) => api.machines.followLogs(m.id, onChunk, { signal }).then(async () => {
      if (!s.alive) return;
      const now = (await api.machines.list()).installs.find((x) => x.id === m.id);
      if (!s.alive || !now || now.state === 'installing') return;
      const failed = now.state === 'failed';
      fill(state, failed
        ? [errorBox(new Error(now.error), null, `${now.name} was not installed`), button('Try again', { icon: 'refresh', onclick: login })]
        : note(now.role === CLUSTER ? `${now.name} is installed and in the cluster.` : `${now.name} is installed.`, { tone: 'ok', icon: 'circle-check' }));
    }));
    s.add(() => log.stop());
    const state = h('div', { class: 'enrol-wait', role: 'status' }, h('span', { class: 'orbit is-live' }), h('span', null, `Installing ${m.name}. This can take ten minutes; you can close this dialog.`));
    fill(stage, state, log);
  };

  // One that is still running comes first: a second one would be refused.
  api.machines.list().then(({ installs }) => {
    if (!s.alive) return;
    const running = installs.find((m) => m.state === 'installing');
    if (running) follow(running);
    else login();
  }).catch(() => { if (s.alive) login(); });
}
