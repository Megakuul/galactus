// The Clusters tab: every cluster with its servers, which together run the
// projects' services, and what runs where. Projects declare their services in galactus.json; from
// here the owner adds servers, moves services and looks after them.

import { h, mount, reconcile, uid } from '../../core/dom.js';
import * as api from '../../core/api.js';
import * as data from '../../core/data.js';
import { scope } from '../../core/store.js';
import { sheet, confirm, menu, busy, button, iconButton, select, toggle, setting, field, note, tag, pill, meter, progress, toast, toastError, statePill, timeEl, section, skeleton, empty, errorBox, gate } from '../../ui/kit.js';
import { outputBlock } from '../../ui/content.js';
import { fmtBytes, fmtDuration, fmtTime, plural, shortCommit } from '../../lib/format.js';
import { reserved, byProject, rollbackCommit, machineState, updateState, lossState, serviceState, restoreView, restoring, outlook, failoverChoice, failoverChoices, failoverRequest, ifLost, nameProblem, domainOf, domainProblem } from '../../lib/cluster.js';
import { hostProblem, loginOf } from '../../lib/machine.js';
import { installList, openMachineInstall } from '../machine.js';
import { deploymentPath, inProgress, loadError, openDeploySheet, passkeyHint, rollback, textInput, checkedField } from './shared.js';
import { openAudit } from './audit.js';
import { dnsSection } from './dns.js';
import { domainList } from './domains.js';
import { openSecrets } from './secrets.js';
import { missingSecrets, secretsOf, secretsOnly } from '../../lib/secrets.js';

const MB = 1024 * 1024;
const mem = (mb) => fmtBytes(mb * MB);
const clusterOf = (x) => data.clusters.get(x.cluster_id) || { id: x.cluster_id, name: 'the cluster', machines: [], services: [] };
const machineName = (v) => clusterOf(v).machines.find((m) => m.id === v.machine_id)?.name || 'a removed machine';

const act = async (what, done, tone = 'ok') => {
  try {
    await what();
    if (done) toast(done, { tone });
    await data.refresh('clusters');
  } catch (err) {
    toastError(err);
  }
};

// -------------------------------------------------------------- machines

function machineCard() {
  const head = h('div', { class: 'dp-proj-head' });
  const host = h('div', { class: 'dp-host' });
  const facts = h('div', { class: 'dp-facts' });
  const use = meter('Memory reserved', { warnAt: 80, dangerAt: 101 });
  const problem = h('p', { class: 'dp-dep-err small', hidden: true });
  const why = h('p', { class: 'dp-dep-err small' });
  const when = h('span', { class: 'small faint grow' });
  const again = button('Try again', { icon: 'refresh', size: 'sm' });
  again.addEventListener('click', () => busy(again, () => act(() => api.clusters.setUpUpdates(m.id), `Setting up updates on ${m.name}`)));
  const updates = h('div', { hidden: true }, why, h('div', { class: 'dp-proj-head' }, when, again));
  const el = h('article', { class: 'card dp-proj' }, head, host, use, facts, problem, updates);
  let m = null;
  const more = iconButton('more', 'Actions for this machine', { onclick: () => menu(more, [
    m.drained
      ? { icon: 'play', label: 'Use it again', hint: 'New and moved services may be placed here', run: () => act(() => api.clusters.drain(m.id, false), `${m.name} takes services again`) }
      : { icon: 'handoff', label: 'Empty it', hint: 'Moves its services to the other machines', run: () => drain(m) },
    'sep',
    { icon: 'trash', label: 'Remove from the cluster', danger: true, run: () => removeMachine(m) },
  ], { title: m.name }) });
  el.update = (next, services) => {
    m = next;
    const used = reserved(m, services);
    const count = services.filter((v) => v.machine_id === m.id).length;
    mount(head, h('h3', { class: 'card-title truncate grow' }, m.name), pill(...machineState(m)), more);
    host.textContent = m.port && m.port !== 22 ? `${m.host}:${m.port}` : m.host;
    use.update(m.memory_mb ? (used / m.memory_mb) * 100 : -1, { valueText: `${mem(used)} of ${mem(m.memory_mb)}` });
    const update = updateState(m);
    const loss = lossState(m);
    mount(facts, tag(plural(count, 'service'), { icon: 'box' }), tag(m.address, { icon: 'lock', title: 'Its address in the private network' }),
      update && tag(update.text, { icon: 'refresh', tone: update.tone, title: update.hint }),
      loss && tag(loss.text, { icon: 'alert', tone: 'warning', title: loss.hint }),
      m.reachable ? null : h('span', { class: 'small faint' }, timeEl(m.last_seen, { prefix: 'last answer ' })));
    problem.hidden = !m.error;
    problem.textContent = m.error || '';
    updates.hidden = !update?.problem;
    why.textContent = update?.problem || '';
    mount(when, m.update_retry_at ? timeEl(m.update_retry_at, { prefix: 'tried again by itself ' }) : null);
  };
  return el;
}

async function drain(m) {
  const count = clusterOf(m).services.filter((v) => v.machine_id === m.id).length;
  const ok = await confirm({
    title: `Empty ${m.name}?`,
    message: count ? `Its ${plural(count, 'service')} move to the other machines, one after the other. Services with data are stopped while their data is copied.` : 'Nothing runs on it. No service will be placed on it until you use it again.',
    confirmLabel: 'Empty it',
  });
  if (ok) await act(() => api.clusters.drain(m.id, true), count ? `Moving what runs on ${m.name}` : `${m.name} takes no services`);
}

async function removeMachine(m) {
  const left = (clusterOf(m).leftovers || []).filter((v) => v.machine_id === m.id).map((v) => v.name);
  const ok = await confirm({
    title: `Remove ${m.name}?`,
    message: 'Galactus forgets the server and stops routing to it. The server itself stays as it is; delete it at your provider to stop paying for it.',
    detail: h('div', { class: 'dp-form' }, left.length ? note(`It still has the data of removed services: ${left.join(', ')}. Afterwards only their backups are left.`, { tone: 'warning', icon: 'alert' }) : null, passkeyHint()),
    confirmLabel: 'Remove', danger: true, typed: m.name,
  });
  if (ok) await act(() => api.clusters.removeMachine(m.id), `${m.name} removed`);
}

/** Adds a server: installs it, or takes one that is a cluster machine already. */
function openAddMachine(cluster) {
  const s = scope();
  return sheet({ title: `Add a server to ${cluster.name}`, onClose: () => s.dispose() }, (close) => {
    const stage = h('div', { class: 'enrol-stage' });
    const start = () => {
      const install = button('Start', { icon: 'production', kind: 'primary', onclick: () => { close(); openMachineInstall(cluster.id); } });
      const card = h('div', { class: 'card enrol-opts' }, setting('Install a new server',
        'A server you rented, with any Linux on it. Galactus logs in with an SSH key, shows what it would erase, installs NixOS and adds it. You can install several at the same time.', install));
      mount(stage, card,
        h('div', { class: 'card enrol-opts' }, setting('It is a cluster machine already',
          'Installed with the install-cluster-machine command, or your own NixOS with the cluster-base module.', button('Add it', { icon: 'plus', onclick: join }))));
      api.machines.list().then(({ cluster_unavailable: why }) => {
        if (!s.alive || !why) return;
        install.disabled = true;
        card.append(note(why, { tone: 'warning' }));
      }).catch(() => {});
    };
    const join = async () => {
      try {
        await data.need('keys');
      } catch (err) {
        if (s.alive) mount(stage, errorBox(err, join), button('Back', { kind: 'ghost', size: 'sm', onclick: start }));
        return;
      }
      if (!s.alive) return;
      const back = button('Back', { kind: 'ghost', size: 'sm', onclick: start });
      if (!data.keys.value.length) {
        mount(stage, note('There is no SSH key yet. Create one under Deploy, SSH keys, and allow it to log in to the server as root.', { icon: 'key' }), back);
        return;
      }
      const err = h('div');
      const name = textInput({ class: 'input mono', placeholder: 'node-1', maxlength: 63 });
      const host = textInput({ class: 'input mono', placeholder: '192.0.2.10', inputmode: 'url' });
      const key = select(data.keys.value.map((k) => ({ value: k.id, label: k.name })), data.keys.value[0].id);
      const go = button('Add to the cluster', { icon: 'plus', kind: 'primary' });
      go.addEventListener('click', () => busy(go, async () => {
        const problem = nameProblem(name.value.trim()) || hostProblem(host.value);
        if (problem) throw new Error(problem);
        const { host: address, port } = loginOf(host.value);
        const m = await api.clusters.join(cluster.id, { name: name.value.trim(), host: address, port, key_id: key.value });
        toast(`${m.name} is in ${cluster.name}`, { tone: 'ok' });
        close();
        data.refresh('clusters');
      }, err));
      mount(stage, field('Name', name), field('Address', host, 'Where this server and the other machines reach it. Its host key is pinned now.'),
        field('SSH key', key, 'It must be allowed to log in as root.'), passkeyHint(), go, err, back);
    };
    start();
    return stage;
  });
}

// -------------------------------------------------------------- services

function openMove(v) {
  const { name, machines, services } = clusterOf(v);
  const others = machines.filter((m) => m.id !== v.machine_id);
  const from = machines.find((m) => m.id === v.machine_id);
  if (!others.length) {
    toast(`There is no other machine in ${name}.`, { tone: 'warning' });
    return undefined;
  }
  return sheet({ title: `Move ${v.name}` }, (close) => {
    const to = select([{ value: '', label: 'Wherever most memory is free' }, ...others.map((m) => ({
      value: m.id, label: `${m.name} · ${mem(Math.max(0, m.memory_mb - reserved(m, services)))} free${m.reachable ? '' : ' · no answer'}`, disabled: !m.reachable,
    }))], '');
    // Only a machine that is gone leaves no better source than the backup.
    const gone = v.spec.persistent && !from?.reachable;
    const err = h('div');
    const go = gone ? button('Start from the backup', { icon: 'history', kind: 'danger' }) : button('Move', { icon: 'handoff', kind: 'primary' });
    go.addEventListener('click', () => busy(go, async () => {
      await api.clusters.move(v.id, { machine_id: to.value, from_backup: gone });
      close();
      data.refresh('clusters');
    }, err));
    return {
      body: h('div', { class: 'dp-form' },
        h('p', { class: 'muted' }, gone ? `${machineName(v)} does not answer, so the data on it cannot be copied. ${v.name} starts on another machine with the data of its latest backup.` : v.spec.persistent
          ? `${v.name} is stopped on ${machineName(v)}, its data is copied, and it starts on the other machine.`
          : `${v.name} starts on the other machine first; requests go there once it is healthy.`),
        field('To', to),
        gone ? [note('Everything written since that backup is lost. If the server may come back, wait for it instead.', { tone: 'danger', icon: 'alert' }), passkeyHint()] : null,
        err),
      foot: [button('Cancel', { kind: 'ghost', onclick: () => close() }), go],
    };
  });
}

function openLog(v) {
  const s = scope();
  return sheet({ title: `Log of ${v.name}`, size: 'wide', onClose: () => s.dispose() }, () => {
    const out = h('div');
    const signal = s.abort();
    const load = async () => {
      mount(out, skeleton({ rows: 3 }));
      try {
        const text = await api.clusters.logs(v.id, 500, { signal });
        if (s.alive) mount(out, text.trim() ? outputBlock(text, { maxLines: 500, tall: true }) : h('p', { class: 'muted' }, 'It has not printed anything.'));
      } catch (err) {
        if (s.alive && err.name !== 'AbortError') mount(out, errorBox(err, load, 'The log could not be read'));
      }
    };
    load();
    return h('div', { class: 'dp-form' }, h('div', { class: 'dp-bar' }, h('p', { class: 'muted small grow' }, `The last 500 lines on ${machineName(v)}.`), button('Reload', { icon: 'refresh', size: 'sm', onclick: load })), out);
  });
}

function openSnapshots(v) {
  const s = scope();
  return sheet({ title: `Backups of ${v.name}`, onClose: () => s.dispose() }, (close) => {
    const out = h('div');
    const signal = s.abort();
    const restore = async (snap) => {
      const ok = await confirm({
        title: 'Restore this snapshot?',
        message: `The live data of ${v.name} will be replaced with the snapshot from ${fmtTime(snap.time)}. Everything written since is lost.`,
        detail: passkeyHint(), confirmLabel: 'Replace live data', danger: true, typed: v.name,
      });
      if (!ok) return;
      try {
        await api.clusters.restore(v.id, snap.id);
        await data.refresh('clusters');
      } catch (err) {
        toastError(err);
        return;
      }
      close();
      openRestore(v.id);
    };
    const load = async () => {
      mount(out, skeleton({ rows: 2 }));
      try {
        const snaps = (await api.clusters.snapshots(v.id, { signal })).sort((a, b) => String(b.time).localeCompare(String(a.time)));
        if (!s.alive) return;
        mount(out, snaps.length ? h('div', { class: 'dp-snaps' }, snaps.map((snap) => h('div', { class: 'dp-snap' },
          h('div', { class: 'grow' }, h('div', { class: 'dp-snap-time' }, fmtTime(snap.time)),
            h('div', { class: 'dp-dep-meta' }, timeEl(snap.time), h('span', { class: 'num' }, fmtBytes(snap.size_bytes)), snap.commit ? tag(shortCommit(snap.commit), { icon: 'branch' }) : null, snap.left_behind ? tag('old server', { icon: 'alert', tone: 'warning', title: 'Made by a server the service had left, of the data it had there' }) : null)),
          button('Restore', { icon: 'history', size: 'sm', onclick: () => restore(snap) }))))
          : h('p', { class: 'muted' }, 'There is no snapshot yet.'));
      } catch (err) {
        if (s.alive && err.name !== 'AbortError') mount(out, loadError(err, load, 'The backups could not be listed'));
      }
    };
    load();
    return h('div', { class: 'dp-form' }, h('p', { class: 'muted small' }, 'Its data is backed up before every deployment and on the backup schedule.'), out);
  });
}

const findService = (id) => data.clusters.value.flatMap((c) => c.services).find((v) => v.id === id);

/** Watches a restore, or shows how the last one went. It goes on without this page. */
function openRestore(id) {
  const s = scope();
  const first = findService(id);
  if (!first?.restore) return undefined;
  return sheet({ title: `Restore of ${first.name}`, onClose: () => s.dispose() }, (close) => {
    const steps = h('ol', { class: 'dp-steps', aria: { label: 'Progress of the restore' } });
    const said = h('div', { class: 'dp-form', role: 'status' });
    const facts = h('p', { class: 'muted small' });
    const again = button('Backups…', { icon: 'database', onclick: () => { close(); openSnapshots(findService(id)); } });
    const link = h('a', { class: 'btn', target: '_blank', rel: 'noopener' }, 'Open it');
    let sig = '';
    s.watch([data.clusters], () => {
      const v = findService(id);
      const r = v && restoreView(v);
      if (!r) return; // a deployment replaced it: what is shown stays true
      const next = JSON.stringify([r, v.url]);
      if (next === sig) return;
      sig = next;
      steps.dataset.end = r.running ? '' : r.failed ? 'failed' : 'live';
      mount(steps, r.steps.map((x) => h('li', { class: 'dp-step', dataset: { status: x.status }, aria: { current: x.status === 'active' ? 'step' : null } }, h('span', null, x.text))));
      mount(said, r.running ? [h('p', null, h('b', null, r.text)), progress(null), h('p', { class: 'muted' }, r.more)]
        : note(h('div', { class: 'dp-restore-end' }, h('b', null, r.text), r.more && h('span', null, r.more)), { tone: r.failed ? 'danger' : 'ok', icon: r.failed ? 'alert' : 'check' }));
      again.hidden = !r.failed;
      link.hidden = r.running || r.failed || !v.url;
      if (v.url) link.href = v.url;
    });
    const tick = () => {
      const r = findService(id)?.restore;
      if (!r) return;
      const end = restoring(findService(id)) ? Date.now() : Date.parse(r.ended_at);
      facts.textContent = `${r.size_bytes ? `${fmtBytes(r.size_bytes)} · ` : ''}${fmtDuration(Math.max(0, Math.round((end - Date.parse(r.started_at)) / 1000)))}${restoring(findService(id)) ? ' · You can close this window; it goes on.' : ''}`;
    };
    tick();
    s.timer(tick, 1000);
    return { body: h('div', { class: 'dp-form' }, steps, said, facts), foot: [again, link, button('Close', { kind: 'ghost', onclick: () => close() })] };
  });
}

async function removeService(v) {
  const ok = await confirm({
    title: `Remove ${v.name}?`,
    message: `It is stopped and its domains stop answering. The next deployment of ${data.projectName(v.project_id)} brings it back as long as galactus.json declares it.`,
    detail: h('div', { class: 'dp-form' }, v.spec.persistent ? note(`Its data stays on ${machineName(v)}, without further backups, until you delete it on this page. A service of the same name gets it back.`, { icon: 'database' }) : null, passkeyHint()),
    confirmLabel: 'Remove', danger: true, typed: v.name,
  });
  if (ok) await act(() => api.clusters.removeService(v.id), `${v.name} removed`);
}

async function deleteLeftover(v) {
  const here = clusterOf(v).machines.some((m) => m.id === v.machine_id);
  const ok = await confirm({
    title: `Delete the data of ${v.name}?`,
    message: here ? `Everything ${v.name} of ${data.projectName(v.project_id)} has written is deleted from ${machineName(v)} for good. This cannot be undone.`
      : `The server that had the data is not in the cluster any more. Galactus forgets that ${v.name} was here.`,
    detail: h('div', { class: 'dp-form' }, note('Its backups stay in the backup repository, but the console does not list them any more. A service of this name starts empty.', { tone: 'warning', icon: 'alert' }), passkeyHint()),
    confirmLabel: 'Delete for good', danger: true, typed: v.name,
  });
  if (ok) await act(() => api.clusters.deleteLeftover(v.id), `The data of ${v.name} is deleted`);
}

/** Data of a service that is not run any more. */
function leftoverRow(v) {
  const here = clusterOf(v).machines.some((m) => m.id === v.machine_id);
  return h('div', { class: 'dp-dep' },
    h('div', { class: 'dp-dep-top' }, h('span', { class: 'dp-dep-name truncate grow' }, v.name),
      iconButton('trash', `Delete the data of ${v.name}`, { small: true, onclick: () => deleteLeftover(v) })),
    h('div', { class: 'dp-dep-meta' }, h('span', null, data.projectName(v.project_id)),
      tag(here ? machineName(v) : 'only in backups', { icon: here ? 'production' : 'database', title: here ? 'The machine its data is on' : 'The server that had its data was removed' }),
      timeEl(v.removed_at, { prefix: 'removed ' })));
}

/** Opens the address of a service to everyone, or closes it again. */
async function publish(v, on, input) {
  const host = new URL(v.url).host;
  input.checked = !on; // until it is so
  if (on && !(await confirm({
    title: `Make ${v.name} public?`,
    message: `Everyone on the internet can open ${host}, without a Galactus login. This also holds for whatever is deployed to ${v.name} later, until you switch it off.`,
    detail: h('div', { class: 'dp-form' }, note('If the app has no login of its own, everything in it can be seen and used by everyone.', { tone: 'warning', icon: 'alert' }), passkeyHint()),
    confirmLabel: 'Make public',
  }))) return;
  input.disabled = true;
  await act(async () => {
    await api.clusters.publish(v.id, on);
    input.checked = on;
  }, on ? `Everyone can open ${host}` : `${host} needs a login again`);
  input.disabled = false;
}

/** Chooses what becomes of a service with data when its server is lost. */
async function setFailover(v, input) {
  const choice = input.value;
  const label = input.selectedOptions[0].label;
  input.value = failoverChoice(v); // until it is so
  const [how] = choice.split(':');
  if (how !== 'wait' && failoverChoice(v).split(':')[0] !== how && !(await confirm(how === 'copy' ? {
    title: `Keep a copy of ${v.name} on a second server?`,
    message: `Its data is copied to another server all the time. If ${machineName(v)} dies, ${v.name} goes on there after about 4 minutes, without you.`,
    detail: h('div', { class: 'dp-form' }, note('What was written after the last copy is lost then, also if the server comes back. If the copy is older than you allow, it waits for you instead.', { tone: 'warning', icon: 'alert' }),
      note('A server that is cut off from the others stops the service, because another one may have it. With two servers that also happens when one of them and Galactus are away at the same time; with three, when two servers go at once.', { icon: 'alert' }),
      h('p', { class: 'muted small' }, 'The copy needs as much disk space again on the second server, while it is made for the first time twice that, and about every 20 seconds, while its data changes, a short pause of the service: far below a second for files up to about a gigabyte. A service whose big files change all the time and would have to stand still for more than a second gets no copy; it says so here.'), passkeyHint()),
    confirmLabel: 'Keep a copy',
  } : {
    title: `Start ${v.name} from a backup by itself?`,
    message: `If ${machineName(v)} does not answer for the time you chose, ${v.name} starts on another server with the data of its latest backup. Galactus has to be up for that.`,
    detail: h('div', { class: 'dp-form' }, note('Everything written since that backup is lost, also if the server comes back later. If the server is only cut off from Galactus, both run until it is reached again.', { tone: 'warning', icon: 'alert' }),
      h('p', { class: 'muted small' }, 'Frequent backups keep the loss small: Settings, Backups.'), passkeyHint()),
    confirmLabel: 'Start by itself',
  }))) return;
  input.disabled = true;
  await act(() => api.clusters.setFailover(v.id, failoverRequest(choice)), `${v.name}: ${label}`);
  input.disabled = false;
}

function serviceRow() {
  const top = h('div', { class: 'dp-dep-top' });
  const meta = h('div', { class: 'dp-dep-meta' });
  const problem = h('p', { class: 'dp-dep-err small', hidden: true });
  const access = h('div', { class: 'dp-access', hidden: true });
  const failover = h('div', { class: 'dp-access dp-failover', hidden: true });
  const state = h('p', { class: 'muted small', hidden: true });
  const restore = h('div', { class: 'dp-restore', hidden: true });
  const domains = domainList();
  const el = h('div', { class: 'dp-dep' }, top, meta, domains, access, failover, restore, state, problem);
  let v = null;
  const open = toggle(false, (on, input) => publish(v, on, input), 'Public');
  const more = iconButton('more', 'Actions for this service', { small: true, onclick: () => menu(more, [
    { icon: 'handoff', label: 'Move…', disabled: v.moving || restoring(v), run: () => openMove(v) },
    { icon: 'terminal', label: 'Log', run: () => openLog(v) },
    v.spec.persistent ? { icon: 'database', label: 'Backups…', run: () => openSnapshots(v) } : null,
    'sep',
    { icon: 'trash', label: 'Remove', danger: true, run: () => removeService(v) },
  ], { title: v.name }) });
  let sig = '';
  el.update = (next) => {
    v = next;
    domains.update(v);
    const s = JSON.stringify([v.name, v.state, v.moving, v.machine_id, machineName(v), v.spec, v.url, v.published, v.move_error, v.waiting, v.failover_minutes, v.failover_loss_minutes, v.if_lost, v.copy_problem, v.halted, v.failover_at, v.last_backup, v.restored, v.restore]);
    if (s === sig) return;
    sig = s;
    mount(top, h('span', { class: 'dp-dep-name truncate grow' }, v.name), pill(...serviceState(v)), more);
    mount(meta, tag(machineName(v), { icon: 'production', title: 'The machine it runs on' }), h('span', { class: 'num' }, mem(v.spec.memory_mb)),
      v.spec.persistent ? tag('keeps data', { icon: 'database' }) : null);
    access.hidden = !v.url;
    open.input.checked = !!v.published;
    open.input.setAttribute('aria-label', `Public: everyone can open ${v.name}`);
    mount(access, h('div', { class: 'grow' }, h('b', null, 'Public'), h('span', { class: 'muted' }, v.published ? 'Everyone can open the address' : 'The address needs a Galactus login')), open);
    const lost = ifLost(v);
    failover.hidden = !v.spec.persistent && !lost;
    const choice = failoverChoice(v);
    const pick = v.spec.persistent ? select(failoverChoices(v), choice, { 'aria-label': `If the server of ${v.name} dies`, onchange: () => setFailover(v, pick) }) : null;
    mount(failover, h('div', { class: 'grow' }, h('b', null, 'If its server dies'),
      v.spec.persistent && !choice.startsWith('copy') ? h('span', { class: 'muted' }, v.last_backup ? timeEl(v.last_backup, { prefix: 'latest backup ' }) : 'there is no backup yet') : null), pick,
    lost ? h('p', { class: 'dp-lost', dataset: { tone: lost.tone } }, lost.text) : null);
    const back = restoreView(v);
    restore.hidden = !back;
    if (back) {
      restore.dataset.tone = back.tone;
      mount(restore, h('div', { class: 'dp-access' }, h('div', { class: 'grow' }, h('b', null, back.text),
        back.running ? h('span', { class: 'muted' }, back.steps.find((x) => x.status === 'active')?.text) : timeEl(v.restore.ended_at)),
      button(back.running ? 'Watch' : 'Details', { size: 'sm', kind: 'ghost', onclick: () => openRestore(v.id) })), back.running ? progress(null) : null);
    }
    const r = v.restored;
    const waits = v.failover_at || (v.waiting && v.copy_problem);
    state.hidden = !(waits || v.halted || r);
    state.textContent = v.halted ? `Not a fault of ${v.name}: ${v.halted}.` : waits ? `${machineName(v)} does not answer. ${v.name} ${outlook(v)}.`
      : r ? `${r.machine} was lost. Since ${fmtTime(r.at)} this runs with the ${r.copy ? 'copy of its data' : 'backup'} of ${fmtTime(r.backup)}; what was written there after it is lost.` : '';
    problem.hidden = !v.move_error;
    problem.textContent = v.move_error ? `It could not be moved: ${v.move_error}` : '';
  };
  return el;
}

function projectCard(ctx, clusterID) {
  const head = h('div', { class: 'dp-proj-head' });
  const meta = h('div', { class: 'dp-dep-meta' });
  const rows = h('div', { class: 'dp-deps' });
  let id = '';
  const secrets = button('Secrets', { icon: 'key', onclick: () => openSecrets({ projectID: id, clusterID }) });
  const roll = button('Roll back', { icon: 'history', onclick: () => rollback(ctx, id, data.clusters.get(clusterID)) });
  const el = h('article', { class: 'card dp-proj' }, head, meta, rows,
    h('div', { class: 'dp-actions' }, button('Deploy…', { icon: 'rocket', onclick: () => openDeploySheet(ctx, { projectID: id, clusterID }) }), secrets, roll));
  el.update = ([projectID, services], deps) => {
    id = projectID;
    const last = deps.find((d) => d.project_id === id && d.cluster_id === clusterID);
    mount(head, h('a', { class: 'card-title truncate grow', href: `/projects/${encodeURIComponent(id)}` }, data.projectName(id)), last ? h('a', { href: deploymentPath(last.id), title: 'The latest deployment' }, statePill(last.state)) : null);
    const lacks = missingSecrets(data.clusters.get(clusterID), id);
    const count = secretsOf(data.clusters.get(clusterID), id).length;
    secrets.lastChild.textContent = count ? `Secrets (${count})` : 'Secrets';
    rows.hidden = !services.length;
    roll.hidden = !services.length;
    mount(meta, services.length ? tag(shortCommit(services[0].commit), { icon: 'branch' }) : h('span', null, 'Not deployed here'),
      lacks.length ? tag(`needs ${lacks.join(', ')}`, { icon: 'key', tone: 'warning', title: 'A deployment was refused because these secrets have no value' }) : null, last ? (inProgress(last) ? timeEl(last.started_at, { prefix: 'started ' }) : timeEl(last.ended_at)) : null);
    reconcile(rows, services, (v) => v.id, (v) => { const r = serviceRow(); r.update(v); return r; }, (r, v) => r.update(v));
    roll.disabled = !rollbackCommit(deps, id, clusterID);
  };
  return el;
}

// -------------------------------------------------------------- clusters

/** Asks for a name: of a new cluster, or a new one for `cluster`. */
function openName(cluster = null) {
  return sheet({ title: cluster ? `Rename ${cluster.name}` : 'New cluster' }, (close) => {
    const formID = uid('cluster');
    const name = textInput({ class: 'input mono', value: cluster ? cluster.name : '', placeholder: 'production', maxlength: 63, autofocus: true });
    const nameField = checkedField('Name', name, 'Lowercase letters, digits and dashes. Agents deploy to it by this name.');
    const err = h('div');
    const go = h('button', { class: 'btn btn-primary', type: 'submit', form: formID }, cluster ? 'Rename' : 'Create');
    name.addEventListener('input', () => nameField.setError(''));
    const submit = (e) => {
      e.preventDefault();
      const want = name.value.trim();
      const problem = nameProblem(want) || (data.clusters.value.some((c) => c.name === want && c.id !== cluster?.id) ? 'There is a cluster with this name already.' : '');
      nameField.setError(problem);
      if (problem) return;
      busy(go, async () => {
        const c = cluster ? await api.clusters.rename(cluster.id, want) : await api.clusters.create(want);
        await data.refresh('clusters');
        close(c);
      }, err);
    };
    return {
      body: h('form', { class: 'dp-form', id: formID, onsubmit: submit, novalidate: true },
        cluster ? null : h('p', { class: 'muted small' }, 'Clusters share nothing: each has its own servers, its own private network and its own services. A second one is for keeping things apart, such as trying out from what others rely on.'),
        nameField,
        cluster ? h('p', { class: 'muted small' }, 'What runs there is not touched. Scripts and notes that name the cluster have to use the new name.') : null, err),
      foot: [button('Cancel', { kind: 'ghost', onclick: () => close() }), go],
    };
  });
}

/** Asks for the domain that the projects of a cluster have their addresses under. */
function openDomain(cluster) {
  return sheet({ title: `Domain of ${cluster.name}` }, (close) => {
    const formID = uid('domain');
    const preview = data.meta.value?.preview_domain || '';
    const domain = textInput({ class: 'input mono', value: cluster.domain || '', placeholder: 'apps.example.org', maxlength: 180, inputmode: 'url', autofocus: true });
    const domainField = checkedField('Domain', domain, `Every project in the cluster is reachable at a name under it, such as shop.${cluster.domain || 'apps.example.org'}.`);
    const err = h('div');
    const go = h('button', { class: 'btn btn-primary', type: 'submit', form: formID }, 'Save');
    domain.addEventListener('input', () => domainField.setError(''));
    const submit = (e) => {
      e.preventDefault();
      const want = domainOf(domain.value);
      const problem = domainProblem(want);
      domainField.setError(problem);
      if (problem) return;
      busy(go, async () => {
        await api.clusters.setDomain(cluster.id, want);
        await data.refresh('clusters');
        close();
      }, err);
    };
    return {
      body: h('form', { class: 'dp-form', id: formID, onsubmit: submit, novalidate: true }, domainField,
        h('p', { class: 'muted small' }, 'In the DNS, point the wildcard name ', h('span', { class: 'mono' }, `*.${cluster.domain || 'apps.example.org'}`), ' to all servers of the cluster. The records are listed under DNS records. The servers then answer for the projects themselves, and only ask Galactus whether somebody is logged in.'),
        h('p', { class: 'muted small' }, preview
          ? `Each address opens once its certificate is there. Links under ${preview} lead to the new one from then on. Leave the field empty to go back.`
          : 'An address works once its certificate is there.'),
        cluster.domain ? note(`Addresses under ${cluster.domain} stop working when you change it.`, { tone: 'warning', icon: 'alert' }) : null,
        passkeyHint(), err),
      foot: [button('Cancel', { kind: 'ghost', onclick: () => close() }), go],
    };
  });
}

/** Asks for a name, creates the cluster and shows it. */
export async function newCluster() {
  const c = await openName();
  if (c) showCluster(c.id);
}

async function removeCluster(c) {
  const ok = await confirm({
    title: `Delete ${c.name}?`, message: 'It has no servers, so nothing stops running. This cannot be undone.',
    confirmLabel: 'Delete', danger: true,
  });
  if (ok) await act(() => api.clusters.remove(c.id), `${c.name} deleted`);
}

const blockID = (id) => `cluster-${id}`;

/** Brings a cluster of the tab into view. */
export function showCluster(id) {
  const el = document.getElementById(blockID(id));
  if (el && el.previousElementSibling) el.scrollIntoView({ block: 'start' });
}

/** One cluster: its servers, what runs on them, and where its domains point. */
function clusterBlock(s, ctx, id) {
  const cluster = () => data.clusters.get(id);
  const add = () => openAddMachine(cluster());
  const title = h('h2', { class: 'cl-name truncate' });
  const domain = button('', { icon: 'globe', kind: 'ghost', size: 'sm', title: 'The domain of its projects', onclick: () => openDomain(cluster()) });
  const domainText = h('span', { class: 'truncate' });
  domain.append(domainText);
  const more = iconButton('more', 'Actions for this cluster', { onclick: () => {
    const c = cluster();
    return menu(more, [
      { icon: 'plus', label: 'Add a server', run: add },
      { icon: 'edit', label: 'Rename…', run: () => openName(c) },
      { icon: 'globe', label: 'Domain…', hint: c.domain || 'Where its projects are reachable', run: () => openDomain(c) },
      { icon: 'shield', label: 'Audit log', hint: 'Who did what here', run: () => openAudit(c) },
      { icon: 'history', label: 'Deployment history', href: `/deploy?tab=history&cluster=${encodeURIComponent(id)}` },
      'sep',
      { icon: 'trash', label: 'Delete', danger: true, disabled: c.machines.length > 0, hint: c.machines.length ? 'Remove its servers first' : '', run: () => removeCluster(c) },
    ], { title: c.name });
  } });
  const none = empty('production', 'No servers yet', 'Galactus installs them, decides which service runs where, and moves services when a server is gone.',
    button('Add a server', { icon: 'plus', kind: 'primary', onclick: add }), { compact: true });
  const machines = h('div', { class: 'grid wide-cards' });
  const projects = h('div', { class: 'grid wide-cards' });
  const machineSec = section('Servers', { actions: button('Add a server', { icon: 'plus', size: 'sm', onclick: add }) });
  machineSec.append(machines);
  const dns = dnsSection(s, id);
  const nothing = empty('rocket', 'Nothing runs here yet', 'Deploy a project here. If it has never been deployed, an agent prepares it first.',
    button('Deploy…', { icon: 'rocket', onclick: () => openDeploySheet(ctx, { clusterID: id }) }), { compact: true });
  const projectSec = section('Services');
  projectSec.append(projects, nothing);
  const leftSec = section('Data of removed services');
  const left = h('div', { class: 'dp-deps' });
  leftSec.append(h('p', { class: 'muted small' }, 'These services do not run any more, but their data is kept. Deploy one under the same name and it has its data again.'), left);
  let leftSig = '';
  const full = h('div', null, machineSec, dns, projectSec, leftSec);
  const el = h('section', { class: 'cl-block', id: blockID(id), aria: { label: 'Cluster' } },
    h('div', { class: 'cl-head' }, title, domain, more), installList(s, id), none, full);
  el.update = (c, deps) => {
    const { machines: ms, services } = c;
    title.textContent = c.name;
    domainText.textContent = c.domain || 'Set a domain';
    el.setAttribute('aria-label', `Cluster ${c.name}`);
    none.hidden = ms.length > 0;
    full.hidden = !ms.length;
    machineSec.setCount(ms.length);
    projectSec.setCount(services.length || null);
    const groups = [...byProject(services, data.projectName), ...secretsOnly(c).map((p) => [p, []])];
    nothing.hidden = groups.length > 0;
    const paintM = (card, m) => card.update(m, services);
    reconcile(machines, ms, (m) => m.id, (m) => { const card = machineCard(); paintM(card, m); return card; }, paintM);
    const paintP = (card, g) => card.update(g, deps);
    reconcile(projects, groups, (g) => g[0], (g) => { const card = projectCard(ctx, id); paintP(card, g); return card; }, paintP);
    const lefts = c.leftovers || [];
    leftSec.hidden = !lefts.length;
    leftSec.setCount(lefts.length || null);
    const sig = JSON.stringify(lefts.map((v) => [v.id, v.removed_at, machineName(v), data.projectName(v.project_id)]));
    if (sig !== leftSig) {
      leftSig = sig;
      mount(left, lefts.map(leftoverRow));
    }
    dns.update(c);
  };
  return el;
}

// ------------------------------------------------------------------- tab

export function clustersTab(panel, s, ctx, query) {
  const host = h('div');
  panel.append(host);
  gate(s, host, data.stateOf('clusters'), {
    loading: () => skeleton({ cards: 3 }),
    retry: () => data.need('clusters').catch(() => {}),
    content: (el) => {
      const none = empty('layers', 'No cluster yet',
        'A few servers that together run what your projects deploy, so that not every project needs its own.', button('New cluster', { icon: 'plus', kind: 'primary', onclick: newCluster }));
      const blocks = h('div', { class: 'cl-blocks' });
      el.append(none, blocks);
      const scopes = new Map();
      s.watch([data.clusters, data.deployments, data.projects], (all, deps) => {
        none.hidden = all.length > 0;
        const paint = (block, c) => block.update(c, deps);
        reconcile(blocks, all, (c) => c.id, (c) => {
          scopes.set(c.id, s.child());
          const block = clusterBlock(scopes.get(c.id), ctx, c.id);
          paint(block, c);
          return block;
        }, paint);
        for (const [id, own] of scopes) if (!all.some((c) => c.id === id)) { own.dispose(); scopes.delete(id); }
      });
      if (query.cluster) requestAnimationFrame(() => showCluster(query.cluster));
    },
  });
}
