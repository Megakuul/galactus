// One target: its facts, the connection check, what is deployed there (with
// backups per project) and the audit log.

import { h, icon, mount, reconcile } from '../../core/dom.js';
import * as api from '../../core/api.js';
import * as data from '../../core/data.js';
import { scope } from '../../core/store.js';
import { confirm, menu, busy, button, iconButton, toggle, setting, note, tag, toast, toastError, statePill, timeEl, copyField, gate, skeleton, empty, errorBox, section, pageHead, label } from '../../ui/kit.js';
import { shortCommit, fmtBytes, fmtTime, isZeroTime } from '../../lib/format.js';
import { ENDED, deploymentPath, hostLine, storeName, textInput, kindBadge, whoEl, stepper, inProgress, fingerprintEl, latestByProject, openDeploySheet, rollback, cancelButton, loadError, passkeyHint } from './shared.js';
import { openTargetSheet } from './targets.js';

const STALE_BACKUP_MS = 48 * 3_600_000;
const SNAPSHOTS_SHOWN = 5;
const AUDIT_ACTIONS = ['deploy', 'cancel', 'rollback', 'exec', 'backup', 'restore'];
const ACTION_TONE = { deploy: 'accent', rollback: 'warning', restore: 'danger', backup: 'ok' };

/** Reads an audit result as success, failure or neither. */
function resultTone(result) {
  const t = String(result || '').toLowerCase();
  if (/\b(fail(ed|ure)?|errors?|denied|refused|forbidden|timed out|timeout|not allowed|killed)\b|exit (code |status )?[1-9]/.test(t)) return 'danger';
  if (/^(ok|live|done|success)\b|exit (code |status )?0\b|rolled back/.test(t)) return 'ok';
  return 'muted';
}

const pathEl = (path) => (path ? h('span', { class: 'dp-path' }, path) : h('span', { class: 'faint' }, 'unknown'));

// ----------------------------------------------------------------- backups

function backupsBlock(s, projectID, target, onChange) {
  const el = h('div', { class: 'dp-backups' });
  let result = null;
  let showAll = false;
  const signal = s.abort();
  const pair = () => [projectID, target().id];

  const load = async () => {
    if (!result) mount(el, label('Backups'), skeleton({ rows: 1 }));
    try {
      result = await api.deploy.backups(...pair(), { signal });
      render();
    } catch (err) {
      if (err.name === 'AbortError' || !s.alive) return;
      if (result) toastError(err);
      else mount(el, label('Backups'), loadError(err, load, 'Backups could not be loaded'));
    }
  };

  const backupNow = (btn, errEl) => busy(btn, async () => {
    await api.deploy.backupNow(...pair());
    toast('Backup taken', { tone: 'ok' });
    await load();
    onChange();
  }, errEl);

  const restore = async (snap, btn) => {
    const t = target();
    const when = fmtTime(snap.time);
    const taken = h('div');
    const first = button('Back up now', { icon: 'database' });
    first.addEventListener('click', async () => {
      await backupNow(first, taken);
      if (!taken.firstChild) mount(taken, h('p', { class: 'small dp-ok' }, icon('circle-check'), 'The current data was backed up just now.'));
    });
    const ok = await confirm({
      title: 'Restore this snapshot?',
      message: `The live data of ${data.projectName(projectID)} on ${t.name} will be replaced with the snapshot from ${when}.`,
      detail: h('div', { class: 'dp-form' },
        note(h('span', null, h('strong', null, 'This cannot be undone. '), 'Everything written since that snapshot is lost. The project’s services are stopped while the data is replaced.'), { tone: 'danger', icon: 'alert' }),
        note(h('div', { class: 'vstack' }, 'Galactus tries to back up the current data before it restores, but carries on if that fails. Take a backup yourself first to be sure there is a way back.', h('div', null, first), taken)), passkeyHint()),
      confirmLabel: 'Replace live data',
      danger: true,
      typed: t.name,
    });
    if (!ok) return;
    await busy(btn, async () => {
      await api.deploy.restore(...pair(), snap.id);
      toast({ title: 'Snapshot restored', body: `${data.projectName(projectID)} on ${t.name} now has the data from ${when}.` }, { tone: 'ok' });
      await load();
      onChange();
    });
  };

  const render = () => {
    const { status = {}, snapshots = [] } = result;
    const t = target();
    const storage = data.meta.value?.backup_configured !== false;
    const configured = storage && status.configured !== false;
    const never = isZeroTime(status.last_success);
    const stale = configured && (never || Date.now() - new Date(status.last_success).getTime() > STALE_BACKUP_MS);
    const now = button('Back up now', { icon: 'database', size: 'sm', disabled: !storage });
    now.classList.add('dp-touch');
    now.addEventListener('click', () => backupNow(now));

    const list = [...snapshots].sort((a, b) => String(b.time).localeCompare(String(a.time)));
    const shown = showAll ? list : list.slice(0, SNAPSHOTS_SHOWN);
    const rows = shown.map((snap) => {
      const btn = button('Restore', { icon: 'history', size: 'sm' });
      btn.classList.add('dp-touch');
      btn.addEventListener('click', () => restore(snap, btn));
      return h('div', { class: 'dp-snap' },
        h('div', { class: 'grow' },
          h('div', { class: 'dp-snap-time' }, fmtTime(snap.time)),
          h('div', { class: 'dp-dep-meta' }, timeEl(snap.time), h('span', { class: 'num' }, fmtBytes(snap.size_bytes)), snap.commit ? tag(shortCommit(snap.commit), { icon: 'branch' }) : null)),
        btn);
    });

    mount(el,
      h('div', { class: 'dp-backups-head' },
        h('div', { class: 'grow' }, label('Backups'),
          h('div', { class: ['dp-backup-state', stale && 'is-stale'] }, configured
            ? [stale ? icon('alert') : icon('circle-check'), never ? 'No successful backup yet' : ['Last success ', timeEl(status.last_success)], stale && !never ? h('span', null, ', more than 48 h ago') : null]
            : [icon('alert'), 'Not configured'])),
        now),
      !storage ? note(['No backup storage is configured on the control plane, so nothing here is backed up. Set a restic repository in the galactusd configuration: section ', h('code', null, t.kind === 'production' ? 'backup_production' : 'backup'), ` for ${t.kind} targets.`], { tone: 'warning', icon: 'alert' })
        : !configured ? note(`Backups are not set up for this project on ${t.name}. Either no repository is configured for ${t.kind} targets, or the running deployment declares no persistent data (directories, databases) to back up.`, { tone: 'warning', icon: 'alert' }) : null,
      status.last_error ? note(['Last error: ', h('span', { class: 'dp-path' }, status.last_error)], { tone: 'danger', icon: 'alert-circle' }) : null,
      list.length
        ? h('details', { class: 'dp-fold', open: el.querySelector('details')?.open || null },
          h('summary', null, icon('chevron-right'), `${list.length} ${list.length === 1 ? 'snapshot' : 'snapshots'}`, h('span', { class: 'faint' }, `newest ${fmtBytes(list[0].size_bytes)}`)),
          h('div', { class: 'dp-snaps' }, rows,
            list.length > shown.length ? h('button', { class: 'btn btn-ghost btn-block', type: 'button', onclick: () => { showAll = true; render(); } }, `Show all ${list.length}`) : null))
        : configured ? h('p', { class: 'small faint' }, 'No snapshots yet.') : null);
  };

  load();
  return { el, reload: load };
}

// ------------------------------------------------------- deployed projects

function projectCard(s, ctx, target, onChange) {
  const head = h('div', { class: 'dp-proj-head' });
  const meta = h('div', { class: 'dp-dep-meta' });
  const error = h('p', { class: 'dp-dep-err clamp-2 small', hidden: true });
  let steps = null;
  const stepsHost = h('div', { hidden: true });
  let dep = null;
  const cancelBtn = cancelButton(() => dep);
  const deployBtn = button('Deploy…', { icon: 'rocket' });
  const rollBtn = button('Roll back', { icon: 'history' });
  const logLink = h('a', { class: 'btn btn-ghost' }, 'Log');
  const el = h('article', { class: 'card dp-proj' }, head, meta, stepsHost, error, h('div', { class: 'dp-actions' }, cancelBtn, deployBtn, rollBtn, logLink));
  let backups = null;
  deployBtn.addEventListener('click', () => openDeploySheet(ctx, { projectID: dep.project_id, targetID: target().id, flakeAttr: dep.flake_attr }));
  rollBtn.addEventListener('click', () => rollback(ctx, dep.project_id, target()));
  el.reloadBackups = () => backups.reload();
  el.update = (d) => {
    dep = d;
    if (!backups) { backups = backupsBlock(s, d.project_id, target, onChange); el.append(backups.el); }
    // A new deployment gets a new stepper: what it remembers belongs to one run.
    if (!steps || steps.dataset.dep !== d.id) { steps = stepper(d); steps.dataset.dep = d.id; mount(stepsHost, steps); }
    steps.update(d);
    stepsHost.hidden = !inProgress(d);
    cancelBtn.update(d);
    logLink.href = deploymentPath(d.id);
    mount(head, h('a', { class: 'card-title truncate grow', href: `/projects/${encodeURIComponent(d.project_id)}` }, data.projectName(d.project_id)), statePill(d.state));
    mount(meta, d.commit ? tag(shortCommit(d.commit), { icon: 'branch' }) : null,
      inProgress(d) ? timeEl(d.started_at, { prefix: 'started ' }) : timeEl(d.ended_at), h('span', null, 'by'), whoEl(d.session_id));
    error.hidden = !(d.state === 'failed' && d.error);
    error.textContent = d.error || '';
    return el;
  };
  return el;
}

// --------------------------------------------------------------- audit log

function auditSection(s, id) {
  const sec = section('Audit log');
  const filterIn = textInput({ type: 'search', placeholder: 'Filter by command, result, project…', aria: { label: 'Filter the audit log' } });
  let action = '';
  let entries = null;
  const signal = s.abort();
  const chips = h('div', { class: 'dp-chips', role: 'group', aria: { label: 'Action' } }, ['', ...AUDIT_ACTIONS].map((a) => {
    const b = h('button', { class: 'chip', type: 'button', aria: { pressed: String(a === '') } }, a ? a[0].toUpperCase() + a.slice(1) : 'All');
    b.addEventListener('click', () => {
      action = a;
      for (const c of chips.children) c.setAttribute('aria-pressed', String(c === b));
      render();
    });
    return b;
  }));
  const list = h('div');
  const refresh = iconButton('refresh', 'Reload the audit log', { onclick: () => load() });
  sec.querySelector('.section-head').append(h('div', { class: 'section-actions' }, refresh));
  sec.append(h('div', { class: 'dp-toolbar' }, filterIn, chips), list);

  const row = (e) => {
    const tone = resultTone(e.result);
    return h('div', { class: 'row dp-audit' },
      h('div', { class: 'dp-audit-top' }, tag(e.action || 'action', { tone: ACTION_TONE[e.action] }), whoEl(e.session_id),
        e.project_id ? h('span', { class: 'truncate faint' }, data.projectName(e.project_id)) : null, h('span', { class: 'row-meta' }, timeEl(e.time))),
      e.detail ? h('div', { class: 'dp-audit-detail' }, e.detail) : null,
      e.result ? h('div', { class: 'dp-audit-result', dataset: { tone } }, tone === 'danger' ? icon('alert-circle') : tone === 'ok' ? icon('check') : null, h('span', null, e.result)) : null);
  };
  const render = () => {
    if (!entries) return;
    const q = filterIn.value.trim().toLowerCase();
    const shown = entries.filter((e) => (!action || e.action === action)
      && (!q || [e.action, e.detail, e.result, data.projectName(e.project_id), e.session_id ? '' : 'you'].some((v) => String(v || '').toLowerCase().includes(q))));
    sec.setCount(entries.length || null);
    if (!entries.length) mount(list, empty('shield', 'Nothing recorded yet', 'Every deploy, rollback, command, backup and restore on this target is listed here, with who did it.', null, { compact: true }));
    else if (!shown.length) mount(list, empty('filter', 'No entry matches', 'Change the filter to see more of the log.', null, { compact: true }));
    else mount(list, h('div', { class: 'list boxed' }, shown.map(row)));
  };
  const load = async () => {
    if (!entries) mount(list, skeleton({ rows: 4 }));
    try {
      const got = await api.deploy.audit(id, 100, { signal });
      entries = got.sort((a, b) => String(b.time).localeCompare(String(a.time)));
      render();
    } catch (err) {
      if (err.name === 'AbortError' || !s.alive) return;
      if (entries) toastError(err);
      else mount(list, loadError(err, load, 'The audit log could not be loaded'));
    }
  };
  filterIn.addEventListener('input', render);
  load();
  return { el: sec, reload: load };
}

// ------------------------------------------------------------------ screen

function buildTarget(host, s, ctx, id) {
  const target = () => data.targets.get(id);
  const deployBtn = button('Deploy…', { icon: 'rocket', kind: 'primary', onclick: () => openDeploySheet(ctx, { targetID: id }) });
  const moreBtn = iconButton('more', 'More actions');
  const head = pageHead('', { back: { href: '/deploy', label: 'Deploy' }, actions: [deployBtn, moreBtn] });
  head.classList.add('dp-head');

  // --- facts
  const facts = h('dl', { class: 'kv' });
  const execHint = h('span');
  const exec = toggle(false, async (on, input) => {
    const cur = target();
    if (!cur) return;
    input.disabled = true;
    try {
      data.targets.upsert(await api.deploy.updateTarget(id, { ...cur, allow_exec: on }));
      toast(on ? 'Agents may now run commands here' : 'Agents can no longer run commands here', { tone: 'ok' });
    } catch (err) {
      input.checked = !on;
      toastError(err);
    } finally {
      input.disabled = false;
    }
  }, 'Agents may run commands on this target');
  const factsCard = h('div', { class: 'card dp-flush' }, h('div', { class: 'dp-pad' }, facts), setting('Agents may run commands', execHint, exec));

  // --- connection
  const pinned = h('div');
  const result = h('div');
  const checkBtn = button('Check connection', { icon: 'refresh' });
  const authorise = h('details', { class: 'dp-fold' });
  const authBody = h('div', { class: 'dp-form' });
  authorise.append(h('summary', null, icon('chevron-right'), 'Authorise this key on the server'), authBody);
  let checking = false;
  const runCheck = async () => {
    const cur = target();
    if (checking || !cur) return;
    checking = true;
    checkBtn.disabled = true;
    const before = cur.host_key || '';
    mount(result, h('div', { class: 'dp-check', role: 'status' },
      h('div', { class: 'dp-check-head' }, h('span', { class: 'orbit is-live' }), h('span', null, 'Connecting to ', h('span', { class: 'mono' }, hostLine(cur)), '…')),
      h('div', { class: 'vstack', 'aria-hidden': 'true' }, [72, 48, 88].map((w) => h('span', { class: 'skel', style: { width: `${w}%`, height: '11px' } })))));
    try {
      const info = await api.deploy.checkTarget(id);
      if (!s.alive) return;
      mount(result, checkResult(info, before));
      data.refresh('targets');
    } catch (err) {
      if (s.alive) mount(result, loadError(err, runCheck, 'The check could not run'));
    } finally {
      checking = false;
      checkBtn.disabled = false;
    }
  };
  checkBtn.addEventListener('click', runCheck);
  const checkResult = (info, before) => {
    if (!info.reachable) return errorBox(new Error(info.error || 'The server did not answer.'), runCheck, 'Not reachable');
    const pin = !info.host_key ? null
      : !before ? note('This host key was pinned just now. Every later connection must present the same key, or it is refused.', { tone: 'accent', icon: 'shield' })
        : before === info.host_key ? null
          : note('The server presented a different host key than the pinned one. Do not deploy until you know why.', { tone: 'danger', icon: 'alert' });
    return h('div', { class: 'dp-check', dataset: { state: 'ok' } },
      h('div', { class: 'dp-check-head' }, icon('circle-check'), h('strong', null, 'Reachable'), h('span', { class: 'row-meta' }, timeEl(new Date().toISOString(), { prefix: 'checked ' }))),
      h('dl', { class: 'kv' },
        h('dt', null, 'NixOS'), h('dd', null, info.nixos_version || h('span', { class: 'faint' }, 'unknown')),
        h('dt', null, 'System'), h('dd', { class: 'mono' }, info.system || h('span', { class: 'faint' }, 'unknown')),
        h('dt', null, 'Running'), h('dd', null, info.current_system ? [h('div', null, storeName(info.current_system)), pathEl(info.current_system)] : pathEl('')),
        h('dt', null, 'Host key'), h('dd', null, info.host_key
          ? [fingerprintEl(info.host_key), h('div', { class: 'dp-facts' }, !before ? tag('newly pinned', { icon: 'shield', tone: 'accent' }) : before === info.host_key ? tag('matches the pin', { icon: 'check', tone: 'ok' }) : tag('differs from the pin', { icon: 'alert', tone: 'danger' }))]
          : h('span', { class: 'faint' }, 'not reported'))),
      pin,
      info.host_key ? copyField(info.host_key, { wrap: true, label: 'Copy the host key' }) : null);
  };
  const connCard = h('div', { class: 'card dp-form' }, pinned, h('div', null, checkBtn), result, authorise);

  // --- projects
  const projects = section('Deployed here');
  const projState = h('div');
  const projList = h('div', { class: 'dp-form' });
  projects.append(projState, projList);
  const audit = auditSection(s, id);
  const seen = new Map();

  s.watch([data.deployments, data.stateOf('deployments'), data.projects, data.sessions], (all, st) => {
    const mine = st.status === 'ready' ? latestByProject(all, id) : [];
    if (st.status === 'error') mount(projState, errorBox(st.error, () => data.need('deployments').catch(() => {}), 'Deployments could not be loaded'));
    else if (st.status !== 'ready') mount(projState, skeleton({ rows: 2 }));
    else if (!mine.length) mount(projState, empty('rocket', 'Nothing is deployed here yet', 'Deploy a project to this target; its state, backups and rollback then appear here.', button('Deploy…', { icon: 'rocket', onclick: () => openDeploySheet(ctx, { targetID: id }) }), { compact: true }));
    else projState.replaceChildren();
    projects.setCount(mine.length || null);
    const paint = (card, d) => card.update(d);
    reconcile(projList, mine, (d) => d.project_id, (d) => paint(projectCard(s, ctx, target, audit.reload), d), paint);
    // A deployment that just ended wrote to the audit log and may have taken a backup.
    for (const d of all) {
      if (d.target_id !== id) continue;
      const prev = seen.get(d.id);
      seen.set(d.id, d.state);
      if (prev && prev !== d.state && ENDED.has(d.state)) {
        audit.reload();
        [...projList.children].find((c) => c.dataset.key === d.project_id)?.reloadBackups();
      }
    }
  });

  const edit = async () => { await openTargetSheet(target()); };
  const remove = async () => {
    const t = target();
    const ok = await confirm({
      title: `Delete ${t.name}?`,
      message: 'Galactus forgets this target, its pinned host key and its audit log, and nothing can be deployed to it any more.',
      detail: h('div', { class: 'dp-form' }, h('p', { class: 'muted small' }, 'The server itself is not touched: whatever runs there keeps running.'), passkeyHint()),
      confirmLabel: 'Delete target',
      danger: true,
      typed: t.kind === 'production' ? t.name : undefined,
    });
    if (!ok) return;
    try {
      await api.deploy.removeTarget(id);
    } catch (err) {
      toastError(err);
      return;
    }
    toast(`${t.name} deleted`, { tone: 'ok' });
    // Leave first: this screen would otherwise flash "does not exist".
    ctx.navigate('/deploy', { replace: true });
    data.targets.remove(id);
  };
  moreBtn.addEventListener('click', () => menu(moreBtn, [
    { icon: 'edit', label: 'Edit target', run: edit },
    { icon: 'refresh', label: 'Check connection', run: () => { connCard.scrollIntoView({ block: 'nearest' }); runCheck(); } },
    { icon: 'history', label: 'Deployment history', href: `/deploy?tab=history&target=${encodeURIComponent(id)}` },
    'sep',
    { icon: 'trash', label: 'Delete target', danger: true, run: remove },
  ], { title: target()?.name || 'Target' }));

  const conn = section('Connection');
  conn.append(connCard);
  const about = section('Target', { actions: button('Edit', { icon: 'edit', size: 'sm', onclick: edit }) });
  about.querySelector('.btn').classList.add('dp-touch');
  about.append(factsCard);
  const cols = h('div', { class: 'dp-cols' },
    h('div', { class: 'dp-main' }, projects, audit.el),
    h('div', { class: 'dp-side' }, about, conn));
  mount(host, head, cols);

  let keyShown = null;
  return (t) => {
    ctx.setTitle(t.name);
    head.setTitle(t.name);
    // On a phone the daily part (what runs here) comes first, unless the target still has to be set up.
    cols.classList.toggle('dp-setup', !t.host_key);
    head.setSub(h('span', { class: 'dp-sub' }, kindBadge(t.kind), h('span', { class: 'dp-host' }, hostLine(t))));
    const key = data.keys.get(t.key_id);
    const onNode = t.build_on && t.build_on !== 'target';
    mount(facts,
      h('dt', null, 'Kind'), h('dd', null, kindBadge(t.kind)),
      h('dt', null, 'Host'), h('dd', { class: 'mono' }, t.host),
      h('dt', null, 'Port'), h('dd', { class: 'mono' }, String(t.port || 22)),
      h('dt', null, 'User'), h('dd', { class: 'mono' }, t.user || 'root'),
      h('dt', null, 'SSH key'), h('dd', null, key ? h('a', { href: '/deploy?tab=keys' }, key.name) : h('span', { class: 'faint' }, data.stateOf('keys').value.status === 'ready' ? 'missing' : '…')),
      h('dt', null, 'Builds'), h('dd', null, onNode ? ['on node ', h('span', { class: 'mono' }, t.build_on)] : 'on the target itself'),
      h('dt', null, 'Added'), h('dd', null, timeEl(t.created_at)));
    if (!exec.input.disabled) exec.input.checked = !!t.allow_exec;
    execHint.textContent = t.allow_exec
      ? 'Sessions can run commands and read logs here through the control plane. Each one is in the audit log.'
      : 'Sessions can deploy here but cannot run commands or read logs.';
    execHint.append(' Changing this asks for your passkey.');
    mount(pinned, t.host_key
      ? h('div', { class: 'dp-pinned' }, icon('shield'), h('div', { class: 'grow' }, h('strong', null, 'Host key pinned'), fingerprintEl(t.host_key)))
      : note('Not checked yet. Authorise the key on the server, then check the connection: the first successful check pins the server’s host key.', { tone: 'warning', icon: 'alert' }));
    // Rebuilt only when the key changes, so an open helper stays open and a selection survives live updates.
    const keySig = `${key?.id}|${t.user}|${t.host}`;
    if (keySig !== keyShown) {
      keyShown = keySig;
      mount(authBody, key
        ? [h('p', { class: 'small muted' }, 'Add this line to ', h('code', null, '~/.ssh/authorized_keys'), ' of ', h('code', null, t.user || 'root'), ' on ', h('code', null, t.host), '. It is the public half of the key “', key.name, '”.'),
          copyField(key.public_key, { wrap: true, label: 'Copy the public key' })]
        : h('p', { class: 'small faint' }, 'The key of this target is not available. Choose another one under Edit.'));
      if (!t.host_key) authorise.open = true;
    }
  };
}

export function targetScreen(root, id, ctx) {
  const s = scope();
  const inner = h('div', { class: 'page-inner' });
  root.append(h('div', { class: 'page' }, inner));
  ctx.setTitle('Target');
  data.need('deployments', 'projects').catch(() => {});
  data.need('keys').catch(() => {});
  data.need('sessions').catch(() => {});
  data.need('meta').catch(() => {});
  data.need('targets').catch(() => {});
  gate(s, inner, data.stateOf('targets'), {
    loading: () => [pageHead('Target', { back: { href: '/deploy', label: 'Deploy' } }), skeleton({ rows: 5 })],
    retry: () => data.need('targets').catch(() => {}),
    content: (host) => {
      let update = null;
      let inner_ = null;
      s.watch([data.targets, data.keys], () => {
        const t = data.targets.get(id);
        if (!t) {
          inner_?.dispose();
          inner_ = update = null;
          mount(host, pageHead('Target', { back: { href: '/deploy', label: 'Deploy' } }),
            empty('search', 'This target does not exist', 'It may have been deleted.', h('a', { class: 'btn', href: '/deploy' }, 'All targets')));
          return;
        }
        if (!update) { inner_ = s.child(); update = buildTarget(host, inner_, ctx, id); }
        update(t);
      });
    },
  });
  return { dispose: () => s.dispose() };
}
