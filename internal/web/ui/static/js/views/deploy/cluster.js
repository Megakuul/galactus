// The Cluster tab: the servers that together run the projects' services, and
// what runs where. Projects declare their services in galactus.json; from
// here the owner adds servers, moves services and looks after them.

import { h, icon, mount, reconcile } from '../../core/dom.js';
import * as api from '../../core/api.js';
import * as data from '../../core/data.js';
import { scope } from '../../core/store.js';
import { sheet, confirm, menu, busy, button, iconButton, select, setting, field, note, tag, pill, meter, toast, toastError, statePill, timeEl, copyField, section, skeleton, empty, errorBox, gate } from '../../ui/kit.js';
import { outputBlock } from '../../ui/content.js';
import { fmtBytes, fmtTime, plural, shortCommit } from '../../lib/format.js';
import { CLUSTER, reserved, byProject, rollbackCommit, machineState, serviceState, nameProblem } from '../../lib/cluster.js';
import { hostProblem, loginOf } from '../../lib/machine.js';
import { installNotice, machineInstall } from '../machine.js';
import { deploymentPath, inProgress, loadError, openDeploySheet, passkeyHint, rollback, textInput } from './shared.js';

const MB = 1024 * 1024;
const mem = (mb) => fmtBytes(mb * MB);
const machineName = (id) => data.cluster.value.machines.find((m) => m.id === id)?.name || 'a removed machine';

const act = async (what, done) => {
  try {
    await what();
    if (done) toast(done, { tone: 'ok' });
    await data.refresh('cluster');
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
  const el = h('article', { class: 'card dp-proj' }, head, host, use, facts, problem);
  let m = null;
  const more = iconButton('more', 'Actions for this machine', { onclick: () => menu(more, [
    m.drained
      ? { icon: 'play', label: 'Use it again', hint: 'New and moved services may be placed here', run: () => act(() => api.cluster.drain(m.id, false), `${m.name} takes services again`) }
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
    mount(facts, tag(plural(count, 'service'), { icon: 'box' }), tag(m.address, { icon: 'lock', title: 'Its address in the private network' }),
      m.reachable ? null : h('span', { class: 'small faint' }, timeEl(m.last_seen, { prefix: 'last answer ' })));
    problem.hidden = !m.error;
    problem.textContent = m.error || '';
  };
  return el;
}

async function drain(m) {
  const count = data.cluster.value.services.filter((v) => v.machine_id === m.id).length;
  const ok = await confirm({
    title: `Empty ${m.name}?`,
    message: count ? `Its ${plural(count, 'service')} move to the other machines, one after the other. Services with data are stopped while their data is copied.` : 'Nothing runs on it. No service will be placed on it until you use it again.',
    confirmLabel: 'Empty it',
  });
  if (ok) await act(() => api.cluster.drain(m.id, true), count ? `Moving what runs on ${m.name}` : `${m.name} takes no services`);
}

async function removeMachine(m) {
  const ok = await confirm({
    title: `Remove ${m.name}?`,
    message: 'Galactus forgets the server and stops routing to it. The server itself stays as it is; delete it at your provider to stop paying for it.',
    detail: passkeyHint(), confirmLabel: 'Remove', danger: true, typed: m.name,
  });
  if (ok) await act(() => api.cluster.removeMachine(m.id), `${m.name} removed`);
}

/** Adds a server: installs it, or takes one that is a cluster machine already. */
function openAddMachine() {
  const s = scope();
  return sheet({ title: 'Add a server to the cluster', onClose: () => s.dispose() }, (close) => {
    const stage = h('div', { class: 'enrol-stage' });
    const start = () => {
      const install = button('Start', { icon: 'production', kind: 'primary', onclick: () => machineInstall(stage, s, start, CLUSTER) });
      const card = h('div', { class: 'card enrol-opts' }, setting('Install a new server',
        'A server you rented, with any Linux on it. Galactus logs in with an SSH key, shows what it would erase, installs NixOS and adds it.', install));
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
        const m = await api.cluster.join({ name: name.value.trim(), host: address, port, key_id: key.value });
        toast(`${m.name} is in the cluster`, { tone: 'ok' });
        close();
        data.refresh('cluster', 'targets');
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
  const others = data.cluster.value.machines.filter((m) => m.id !== v.machine_id);
  const from = data.cluster.value.machines.find((m) => m.id === v.machine_id);
  if (!others.length) {
    toast('There is no other machine in the cluster.', { tone: 'warning' });
    return undefined;
  }
  return sheet({ title: `Move ${v.name}` }, (close) => {
    const services = data.cluster.value.services;
    const to = select([{ value: '', label: 'Wherever most memory is free' }, ...others.map((m) => ({
      value: m.id, label: `${m.name} · ${mem(Math.max(0, m.memory_mb - reserved(m, services)))} free${m.reachable ? '' : ' · no answer'}`, disabled: !m.reachable,
    }))], '');
    // Only a machine that is gone leaves no better source than the backup.
    const gone = v.spec.persistent && !from?.reachable;
    const err = h('div');
    const go = gone ? button('Start from the backup', { icon: 'history', kind: 'danger' }) : button('Move', { icon: 'handoff', kind: 'primary' });
    go.addEventListener('click', () => busy(go, async () => {
      await api.cluster.move(v.id, { machine_id: to.value, from_backup: gone });
      close();
      data.refresh('cluster');
    }, err));
    return {
      body: h('div', { class: 'dp-form' },
        h('p', { class: 'muted' }, gone ? `${machineName(v.machine_id)} does not answer, so the data on it cannot be copied. ${v.name} starts on another machine with the data of its latest backup.` : v.spec.persistent
          ? `${v.name} is stopped on ${machineName(v.machine_id)}, its data is copied, and it starts on the other machine.`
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
        const text = await api.cluster.logs(v.id, 500, { signal });
        if (s.alive) mount(out, text.trim() ? outputBlock(text, { maxLines: 500, tall: true }) : h('p', { class: 'muted' }, 'It has not printed anything.'));
      } catch (err) {
        if (s.alive && err.name !== 'AbortError') mount(out, errorBox(err, load, 'The log could not be read'));
      }
    };
    load();
    return h('div', { class: 'dp-form' }, h('div', { class: 'dp-bar' }, h('p', { class: 'muted small grow' }, `The last 500 lines on ${machineName(v.machine_id)}.`), button('Reload', { icon: 'refresh', size: 'sm', onclick: load })), out);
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
      close();
      toast(`Restoring ${v.name}…`);
      await act(() => api.cluster.restore(v.id, snap.id), `${v.name} has the data from ${fmtTime(snap.time)}`);
    };
    const load = async () => {
      mount(out, skeleton({ rows: 2 }));
      try {
        const snaps = (await api.cluster.snapshots(v.id, { signal })).sort((a, b) => String(b.time).localeCompare(String(a.time)));
        if (!s.alive) return;
        mount(out, snaps.length ? h('div', { class: 'dp-snaps' }, snaps.map((snap) => h('div', { class: 'dp-snap' },
          h('div', { class: 'grow' }, h('div', { class: 'dp-snap-time' }, fmtTime(snap.time)),
            h('div', { class: 'dp-dep-meta' }, timeEl(snap.time), h('span', { class: 'num' }, fmtBytes(snap.size_bytes)), snap.commit ? tag(shortCommit(snap.commit), { icon: 'branch' }) : null)),
          button('Restore', { icon: 'history', size: 'sm', onclick: () => restore(snap) }))))
          : h('p', { class: 'muted' }, 'There is no snapshot yet.'));
      } catch (err) {
        if (s.alive && err.name !== 'AbortError') mount(out, loadError(err, load, 'The backups could not be listed'));
      }
    };
    load();
    return h('div', { class: 'dp-form' }, h('p', { class: 'muted small' }, 'Its data is backed up before every deployment and on the schedule of the production backups.'), out);
  });
}

async function removeService(v) {
  const ok = await confirm({
    title: `Remove ${v.name}?`,
    message: `It is stopped and its domains stop answering. The next deployment of ${data.projectName(v.project_id)} brings it back as long as galactus.json declares it.`,
    detail: h('div', { class: 'dp-form' }, v.spec.persistent ? note(`Its data stays on ${machineName(v.machine_id)}, but a new deployment does not pick it up again.`, { tone: 'warning', icon: 'alert' }) : null, passkeyHint()),
    confirmLabel: 'Remove', danger: true, typed: v.name,
  });
  if (ok) await act(() => api.cluster.removeService(v.id), `${v.name} removed`);
}

function serviceRow() {
  const top = h('div', { class: 'dp-dep-top' });
  const meta = h('div', { class: 'dp-dep-meta' });
  const problem = h('p', { class: 'dp-dep-err small', hidden: true });
  const el = h('div', { class: 'dp-dep' }, top, meta, problem);
  let v = null;
  const more = iconButton('more', 'Actions for this service', { small: true, onclick: () => menu(more, [
    { icon: 'handoff', label: 'Move…', disabled: v.moving, run: () => openMove(v) },
    { icon: 'terminal', label: 'Log', run: () => openLog(v) },
    v.spec.persistent ? { icon: 'database', label: 'Backups…', run: () => openSnapshots(v) } : null,
    'sep',
    { icon: 'trash', label: 'Remove', danger: true, run: () => removeService(v) },
  ], { title: v.name }) });
  let sig = '';
  el.update = (next) => {
    v = next;
    const s = JSON.stringify([v.name, v.state, v.moving, v.machine_id, machineName(v.machine_id), v.spec, v.move_error]);
    if (s === sig) return;
    sig = s;
    mount(top, h('span', { class: 'dp-dep-name truncate grow' }, v.name), pill(...serviceState(v)), more);
    mount(meta, tag(machineName(v.machine_id), { icon: 'production', title: 'The machine it runs on' }), h('span', { class: 'num' }, mem(v.spec.memory_mb)),
      v.spec.persistent ? tag('keeps data', { icon: 'database' }) : null,
      (v.spec.domains || []).map((d) => h('a', { href: `https://${d}`, target: '_blank', rel: 'noopener' }, d)));
    problem.hidden = !v.move_error;
    problem.textContent = v.move_error ? `It could not be moved: ${v.move_error}` : '';
  };
  return el;
}

function projectCard(ctx) {
  const head = h('div', { class: 'dp-proj-head' });
  const meta = h('div', { class: 'dp-dep-meta' });
  const rows = h('div', { class: 'dp-deps' });
  let id = '';
  const roll = button('Roll back', { icon: 'history', onclick: () => rollback(ctx, id, data.targets.get(CLUSTER) || { id: CLUSTER, name: CLUSTER, kind: 'production' }) });
  const el = h('article', { class: 'card dp-proj' }, head, meta, rows,
    h('div', { class: 'dp-actions' }, button('Deploy…', { icon: 'rocket', onclick: () => openDeploySheet(ctx, { projectID: id, targetID: CLUSTER }) }), roll));
  el.update = ([projectID, services], deps) => {
    id = projectID;
    const last = deps.find((d) => d.project_id === id && d.target_id === CLUSTER);
    mount(head, h('a', { class: 'card-title truncate grow', href: `/projects/${encodeURIComponent(id)}` }, data.projectName(id)), last ? h('a', { href: deploymentPath(last.id), title: 'The latest deployment' }, statePill(last.state)) : null);
    mount(meta, tag(shortCommit(services[0].commit), { icon: 'branch' }), last ? (inProgress(last) ? timeEl(last.started_at, { prefix: 'started ' }) : timeEl(last.ended_at)) : null);
    reconcile(rows, services, (v) => v.id, (v) => { const r = serviceRow(); r.update(v); return r; }, (r, v) => r.update(v));
    roll.disabled = !rollbackCommit(deps, id);
  };
  return el;
}

// ------------------------------------------------------------------- tab

export function clusterTab(panel, s, ctx) {
  const host = h('div');
  panel.append(host);
  gate(s, host, data.stateOf('cluster'), {
    loading: () => skeleton({ cards: 3 }),
    retry: () => data.need('cluster').catch(() => {}),
    content: (el) => {
      const add = () => button('Add a server', { icon: 'plus', kind: 'primary', onclick: openAddMachine });
      const none = empty('layers', 'No cluster yet',
        'A few servers that together run what your projects deploy, so that not every project needs its own. Galactus installs them, decides which service runs where, and moves services when a server is gone.', add());
      const machines = h('div', { class: 'grid wide-cards' });
      const projects = h('div', { class: 'grid wide-cards' });
      const machineSec = section('Servers', { actions: button('Add a server', { icon: 'plus', size: 'sm', onclick: openAddMachine }) });
      machineSec.append(machines);
      const dns = h('div', { class: 'section', hidden: true });
      const nothing = empty('rocket', 'Nothing runs here yet', 'A project says in galactus.json, under "cluster", which services it has. Then deploy it here.',
        button('Deploy…', { icon: 'rocket', onclick: () => openDeploySheet(ctx, { targetID: CLUSTER }) }), { compact: true });
      const projectSec = section('Services');
      projectSec.append(projects, nothing);
      const full = h('div', null, machineSec, projectSec, dns);
      el.append(installNotice(s, CLUSTER, data.cluster, () => data.cluster.value.machines.flatMap((m) => [m.name, m.host])), none, full);
      let hosts = '';
      s.watch([data.cluster, data.deployments, data.projects], ({ machines: ms, services }, deps) => {
        none.hidden = ms.length > 0;
        full.hidden = !ms.length;
        machineSec.setCount(ms.length);
        projectSec.setCount(services.length || null);
        nothing.hidden = services.length > 0;
        const paintM = (card, m) => card.update(m, services);
        reconcile(machines, ms, (m) => m.id, (m) => { const c = machineCard(); paintM(c, m); return c; }, paintM);
        const paintP = (card, g) => card.update(g, deps);
        reconcile(projects, byProject(services, data.projectName), (g) => g[0], (g) => { const c = projectCard(ctx); paintP(c, g); return c; }, paintP);
        const now = services.some((v) => v.spec.domains?.length) ? ms.filter((m) => m.reachable).map((m) => m.host).join(', ') : '';
        if (now === hosts) return;
        hosts = now;
        dns.hidden = !now;
        mount(dns, now ? note(h('div', { class: 'vstack' },
          h('span', null, 'Every server answers for every domain, wherever the service runs. Point the DNS records of your domains to one of them, and to another one if that server is gone:'), copyField(now)), { icon: 'globe' }) : null);
      });
    },
  });
}
