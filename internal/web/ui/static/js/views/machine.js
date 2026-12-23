// "Let this server install it": the control plane turns a machine it reaches
// over SSH into a fleet machine, or into one of the production cluster. Look first, show what will be erased, then
// install and follow the output. Part of the dialogs "Add a node" (nodes.js)
// and "Add a server to the cluster" (deploy/cluster.js).

import { h, icon, mount as fill } from '../core/dom.js';
import * as data from '../core/data.js';
import * as api from '../core/api.js';
import { scope } from '../core/store.js';
import { pref } from '../core/prefs.js';
import { busy, button, confirm, copyField, errorBox, field, note, select, sheet } from '../ui/kit.js';
import { liveLog } from '../ui/content.js';
import { CLUSTER, nameProblem } from '../lib/cluster.js';
import { hostProblem, loginOf, machineName, openInstall, resumeLog } from '../lib/machine.js';

const input = (attrs) => h('input', { class: 'input mono', type: 'text', autocomplete: 'off', autocapitalize: 'off', spellcheck: 'false', ...attrs });
const short = (path) => path.replace(/^\/dev\/(disk\/by-id\/)?/, '');

const unfinished = (m) => (m.state === 'interrupted' ? `The installation of ${m.name} was interrupted` : `${m.name} was not installed`);

const dismissed = pref('install.dismissed', '');

/** The flow in a dialog of its own: to follow an installation or try one again. */
function openMachine(role, before = null) {
  const s = scope();
  return sheet({ title: before ? 'Try again' : 'Installation', onClose: () => s.dispose() }, (close) => {
    const stage = h('div', { class: 'enrol-stage' });
    machineInstall(stage, s, () => close(), role, before);
    return stage;
  });
}

/**
 * The installation of a role that runs or did not end well, for the page
 * its machine will be on; and what a restart of Galactus waits for.
 * `present()` lists the names and addresses that are there already.
 */
export function installNotice(s, role, watched, present) {
  const el = h('div', { class: 'install-notice', hidden: true });
  let sig = '';
  s.watch([data.machines, dismissed, watched], ({ installs, restart_waits: waits }) => {
    const m = openInstall(installs, role, dismissed.value, present());
    const now = JSON.stringify([m, waits]);
    if (now === sig) return;
    sig = now;
    el.hidden = !m && !waits;
    fill(el,
      waits ? note(`Galactus was asked to restart. It waits until ${waits} is over.`, { tone: 'warning', icon: 'clock' }) : null,
      !m ? null : m.state === 'installing'
        ? h('div', { class: 'enrol-wait', role: 'status' }, h('span', { class: 'orbit is-live' }), h('span', { class: 'grow' }, `Installing ${m.name} (${m.host})`), button('Show', { size: 'sm', onclick: () => openMachine(role) }))
        : h('div', { class: 'error-box', role: 'alert' }, icon('alert-circle'), h('div', { class: 'grow' },
          h('div', { class: 'error-box-title' }, unfinished(m), ' · ', h('span', { class: 'mono small' }, m.host)),
          h('div', { class: 'error-box-text' }, `${m.error.charAt(0).toUpperCase()}${m.error.slice(1)}.`),
          h('div', { class: 'install-actions' }, button('Try again', { icon: 'refresh', size: 'sm', onclick: () => openMachine(role, m) }),
            button('Dismiss', { kind: 'ghost', size: 'sm', onclick: () => dismissed.set(m.id) })))));
  });
  data.need('machines').catch(() => {});
  return el;
}

/**
 * Fills `stage` with the flow. `back` returns to the commands; `s` is a scope
 * that ends with the dialog. The dialog itself notices the new node. `role`
 * is CLUSTER for a machine of the production cluster. `before` is an
 * installation that did not end well, to try again.
 */
export function machineInstall(stage, s, back, role = '', before = null) {
  const inCluster = role === CLUSTER;
  const cancel = () => button('Back', { kind: 'ghost', size: 'sm', onclick: back });
  // What was typed survives a failed attempt.
  const last = { host: before?.host || '', key: before?.key_id || '', extra: '', name: before?.name || '' };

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
    const key = select(data.keys.value.map((k) => ({ value: k.id, label: k.name })), data.keys.value.some((k) => k.id === last.key) ? last.key : data.keys.value[0].id);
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
      last.name ? note(`${last.name} may be half installed. If it does not answer, start it in your provider’s rescue system first; the key below must be allowed to log in there.`, { tone: 'warning' }) : null,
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
    // Galactus may restart meanwhile; the installation goes on without it, and
    // so does this.
    const start = async (onChunk, signal) => {
      const text = resumeLog(onChunk);
      for (;;) {
        const now = await api.machines.followLogs(m.id, text.push, { signal })
          .then(() => api.machines.list({ signal }))
          .then((v) => v.installs.find((x) => x.id === m.id), (err) => {
            if (err.name === 'AbortError' || err.status === 401 || err.status === 404) throw err;
            return m;
          });
        if (!now || !s.alive) return;
        if (now.state !== 'installing') { ended(now); return; }
        await new Promise((next) => { setTimeout(next, 3000); });
        if (!s.alive) return;
        text.restart();
      }
    };
    const ended = (now) => fill(state, now.state !== 'installed'
      ? [errorBox(new Error(now.error), null, unfinished(now)), button('Try again', { icon: 'refresh', onclick: () => { last.host = last.host || now.host; last.name = now.name; login(); } })]
      : note(now.role === CLUSTER ? `${now.name} is installed and in the cluster.` : `${now.name} is installed.`, { tone: 'ok', icon: 'circle-check' }));
    const log = liveLog(start);
    s.add(() => log.stop());
    const state = h('div', { class: 'enrol-wait', role: 'status' }, h('span', { class: 'orbit is-live' }), h('span', null, `Installing ${m.name}. This can take ten minutes; you can close this dialog, and Galactus may restart meanwhile.`));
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
