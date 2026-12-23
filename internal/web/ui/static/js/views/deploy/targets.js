// The Targets tab (one card per server) and the sheet that adds or edits one.

import { h, icon, mount, reconcile, uid } from '../../core/dom.js';
import * as api from '../../core/api.js';
import * as data from '../../core/data.js';
import { sheet, confirm, busy, button, select, toggle, setting, note, tag, toast, toastError, statePill, timeEl, gate, skeleton, empty, segmented } from '../../ui/kit.js';
import { shortCommit } from '../../lib/format.js';
import { CLUSTER } from '../../lib/cluster.js';
import { NAME_RE, NAME_HINT, targetPath, deploymentPath, hostLine, textInput, checkedField, kindBadge, kindTile, stepper, inProgress, latestByProject, openDeploySheet, passkeyHint, fingerprintEl } from './shared.js';

const MAX_PROJECTS = 4;

export function factTags(t) {
  const onNode = t.build_on && t.build_on !== 'target';
  return [
    t.host_key ? tag('host key pinned', { icon: 'shield', tone: 'ok' }) : tag('not checked yet', { icon: 'alert', tone: 'warning' }),
    tag(onNode ? `builds on ${t.build_on}` : 'builds on the target', { icon: 'cpu' }),
    t.allow_exec ? tag('exec allowed', { icon: 'terminal' }) : tag('exec off', { icon: 'lock' }),
  ];
}

/** One project's newest deployment on a target, as a link to it. */
function depRow(d) {
  const top = h('div', { class: 'dp-dep-top' });
  const meta = h('div', { class: 'dp-dep-meta' });
  const stepsHost = h('div');
  const el = h('a', { class: 'dp-dep', href: deploymentPath(d.id) }, top, meta, stepsHost);
  let steps = null;
  let sig = '';
  el.update = (dep) => {
    el.href = deploymentPath(dep.id);
    // A new deployment gets a new stepper: what it remembers belongs to one run.
    if (!steps || steps.dataset.dep !== dep.id) { steps = stepper(dep); steps.dataset.dep = dep.id; mount(stepsHost, steps); }
    steps.update(dep);
    stepsHost.hidden = !inProgress(dep);
    const name = data.projectName(dep.project_id);
    const next = `${dep.id}|${dep.state}|${name}`;
    if (next === sig) return;
    sig = next;
    mount(top, h('span', { class: 'dp-dep-name truncate grow' }, name), statePill(dep.state));
    mount(meta, dep.commit ? tag(shortCommit(dep.commit), { icon: 'branch' }) : null,
      inProgress(dep) ? timeEl(dep.started_at, { prefix: 'started ' }) : timeEl(dep.ended_at),
      dep.state === 'failed' && dep.error ? h('span', { class: 'dp-dep-err truncate' }, dep.error) : null);
  };
  el.update(d);
  return el;
}

function targetCard(ctx) {
  const head = h('a', { class: 'dp-card-head' });
  const facts = h('div', { class: 'dp-facts' });
  const deps = h('div', { class: 'dp-deps' });
  const depsNote = h('p', { class: 'small faint' });
  const more = h('a', { class: 'small', hidden: true });
  const deployBtn = button('Deploy…', { icon: 'rocket' });
  const details = h('a', { class: 'btn btn-ghost' }, 'Details', icon('chevron-right'));
  const el = h('article', { class: 'card dp-card' }, head, facts, deps, depsNote, more, h('div', { class: 'card-foot' }, deployBtn, details));
  let target = null;
  deployBtn.addEventListener('click', () => openDeploySheet(ctx, { targetID: target.id }));
  el.update = (t, all, depState) => {
    target = t;
    const prod = t.kind === 'production';
    el.classList.toggle('card-stripe', prod);
    if (prod) el.dataset.tone = 'warning'; else delete el.dataset.tone;
    head.href = details.href = targetPath(t.id);
    mount(head, kindTile(t.kind),
      h('div', { class: 'grow' }, h('h3', { class: 'card-title truncate' }, t.name), h('div', { class: 'dp-host truncate' }, hostLine(t))),
      kindBadge(t.kind));
    mount(facts, factTags(t));
    const latest = depState.status === 'ready' ? latestByProject(all, t.id) : [];
    reconcile(deps, latest.slice(0, MAX_PROJECTS), (d) => d.project_id, depRow, (row, d) => row.update(d));
    deps.hidden = !latest.length;
    depsNote.hidden = latest.length > 0;
    depsNote.textContent = depState.status === 'error' ? 'Deployments could not be loaded.' : depState.status === 'ready' ? 'Nothing is deployed here yet.' : 'Loading deployments…';
    more.hidden = latest.length <= MAX_PROJECTS;
    more.href = targetPath(t.id);
    more.textContent = `and ${latest.length - MAX_PROJECTS} more projects`;
  };
  return el;
}

export function targetsTab(panel, s, ctx, onAdd) {
  const host = h('div');
  panel.append(host);
  gate(s, host, data.stateOf('targets'), {
    loading: () => skeleton({ cards: 3 }),
    retry: () => data.need('targets').catch(() => {}),
    content: (el) => {
      const grid = h('div', { class: 'grid wide-cards' });
      const none = empty('rocket', 'No targets yet',
        'A target is a NixOS server Galactus deploys your projects to over SSH, for testing or for production. Add the first one to deploy, roll back and back up from here.',
        button('Add target', { icon: 'plus', kind: 'primary', onclick: onAdd }));
      el.append(grid, none);
      s.watch([data.targets, data.deployments, data.stateOf('deployments')], (all, deps, depState) => {
        const targets = all.filter((t) => t.id !== CLUSTER);
        none.hidden = targets.length > 0;
        grid.hidden = !targets.length;
        const paint = (card, t) => card.update(t, deps, depState);
        // Production first: it is what one checks on most.
        const ordered = [...targets].sort((a, b) => Number(b.kind === 'production') - Number(a.kind === 'production'));
        reconcile(grid, ordered, (t) => t.id, (t) => { const card = targetCard(ctx); paint(card, t); return card; }, paint);
      });
    },
  });
}

// ------------------------------------------------------------ add / edit

const NEW_KEY = '__new';

/** Opens the add/edit sheet. Resolves to the saved target, or undefined. */
export async function openTargetSheet(target = null) {
  try {
    await data.need('keys');
  } catch (err) {
    toastError(err);
    return undefined;
  }
  return sheet({ title: target ? `Edit ${target.name}` : 'Add a target' }, (close) => {
    const formID = uid('target');
    const nameIn = textInput({ class: 'input mono', value: target?.name || '', placeholder: 'staging', maxlength: 63, autofocus: !target });
    const nameField = checkedField('Name', nameIn, `${NAME_HINT} Agents and the galactus CLI refer to the target by this name.`);
    const hostIn = textInput({ class: 'input mono', value: target?.host || '', placeholder: 'server.example.org', inputmode: 'url' });
    const hostField = checkedField('Host', hostIn, 'A host name or IP address the control plane can reach over SSH.');
    const userIn = textInput({ class: 'input mono', value: target?.user || 'root' });
    const userField = checkedField('User', userIn, 'Must be able to activate a system: root, or sudo without a password.');
    const portIn = h('input', { class: 'input mono', type: 'number', inputmode: 'numeric', min: 1, max: 65535, value: String(target?.port || 22) });
    const portField = checkedField('Port', portIn);

    let kind = target?.kind || 'test';
    let execTouched = false;
    const exec = toggle(target ? target.allow_exec : true, () => { execTouched = true; }, 'Agents may run commands on this target');
    const prodNote = note('Production changes three things: the declared data is backed up before every deploy, agents cannot run commands here unless you allow it below, and rolling back or deleting asks you to type the target’s name.', { tone: 'warning', icon: 'production' });
    const kindSeg = segmented([{ value: 'test', label: 'Test', icon: 'flask' }, { value: 'production', label: 'Production', icon: 'production' }], kind, (v) => {
      kind = v;
      prodNote.hidden = v !== 'production';
      // The safe default follows the kind until the user decides for themselves.
      if (!execTouched) exec.input.checked = v === 'test';
    }, { label: 'Kind', block: true });
    prodNote.hidden = kind !== 'production';

    const keySel = select([], '');
    const fillKeys = (selected) => {
      mount(keySel, data.keys.value.map((k) => h('option', { value: k.id }, k.name)), h('option', { value: NEW_KEY }, 'Generate a new key…'));
      keySel.value = selected;
    };
    fillKeys(data.keys.get(target?.key_id) ? target.key_id : data.keys.value[0]?.id || NEW_KEY);
    const keyField = checkedField('SSH key', keySel, 'The control plane logs in with this key. The private half never leaves it.');
    const keyNameIn = textInput({ class: 'input mono', placeholder: 'deploy' });
    let keyNameTouched = false;
    keyNameIn.addEventListener('input', () => { keyNameTouched = true; });
    const keyNameField = checkedField('Name of the new key', keyNameIn, 'Generated on the control plane when you save. Its public key is shown on the target’s page, ready to copy to the server.');
    const syncKey = () => { keyNameField.hidden = keySel.value !== NEW_KEY; };
    keySel.addEventListener('change', syncKey);
    syncKey();

    // The pinned host key as the server has it now (a check may have pinned
    // one while this sheet was open); saving sends it back unchanged.
    const saved = () => (target && data.targets.get(target.id)) || target;
    const pinHost = h('div');
    const forgetHostKey = async (btn) => {
      const cur = saved();
      const ok = await confirm({
        title: `Forget the host key of ${cur.name}?`,
        message: 'Galactus stops expecting the pinned key. The next connection check pins the key the server presents then, so run that check only when you are sure it reaches the right machine.',
        detail: h('div', { class: 'dp-form' }, h('p', { class: 'muted small' }, 'Until that check nothing can be deployed to this target. The other fields of this form are not saved by this.'), passkeyHint()),
        confirmLabel: 'Forget host key',
        danger: true,
        typed: cur.kind === 'production' ? cur.name : undefined,
      });
      if (!ok) return;
      await busy(btn, async () => {
        // The whole target as it is saved, with an empty host_key: that un-pins it.
        data.targets.upsert(await api.deploy.updateTarget(cur.id, { ...cur, host_key: '' }));
        toast('Host key forgotten. Check the connection to pin the new one.', { tone: 'ok' });
        paintPin();
      });
    };
    function paintPin() {
      const cur = saved();
      if (!cur) return;
      if (!cur.host_key) {
        mount(pinHost, note('No host key is pinned. The next successful connection check on the target’s page pins the key the server presents.', { icon: 'shield' }));
        return;
      }
      const btn = button('Forget host key', { size: 'sm', kind: 'danger-quiet' });
      btn.classList.add('dp-touch');
      btn.addEventListener('click', () => forgetHostKey(btn));
      mount(pinHost, h('div', { class: 'dp-box dp-pin' },
        h('div', { class: 'setting-title' }, 'Pinned host key'),
        fingerprintEl(cur.host_key),
        h('p', { class: 'setting-hint' }, 'Forget it when the server was reinstalled or replaced and now presents another key. The next connection check then pins the new key.'),
        h('div', null, btn)));
    }
    paintPin();

    nameIn.addEventListener('input', () => {
      const v = nameIn.value.trim();
      nameField.setError(v && !NAME_RE.test(v) ? `${NAME_HINT} It cannot start with a dash.` : '');
      if (!keyNameTouched) keyNameIn.value = NAME_RE.test(v) ? v : '';
    });
    for (const [f, input] of [[hostField, hostIn], [userField, userIn], [portField, portIn], [keyNameField, keyNameIn]]) input.addEventListener('input', () => f.setError(''));

    const validate = () => {
      const name = nameIn.value.trim();
      const port = Number(portIn.value || 22);
      const keyName = keyNameIn.value.trim();
      const problems = [
        [nameField, !name ? 'Give the target a name.' : !NAME_RE.test(name) ? `${NAME_HINT} It cannot start with a dash.` : ''],
        [hostField, hostIn.value.trim() ? '' : 'Enter the server’s host name or IP address.'],
        [portField, Number.isInteger(port) && port >= 1 && port <= 65535 ? '' : 'A port is a number from 1 to 65535.'],
        [keyNameField, keySel.value !== NEW_KEY || NAME_RE.test(keyName) ? '' : keyName ? NAME_HINT : 'Name the new key.'],
      ];
      for (const [f, msg] of problems) f.setError(msg);
      const bad = problems.find(([, msg]) => msg);
      if (bad) { bad[0].querySelector('input, select').focus(); return null; }
      // Targets are always built on the target itself: the only value the server takes.
      return { ...(saved() || {}), name, kind, host: hostIn.value.trim(), port, user: userIn.value.trim() || 'root', build_on: 'target', allow_exec: exec.input.checked };
    };

    const errEl = h('div');
    const save = h('button', { class: 'btn btn-primary', type: 'submit', form: formID }, target ? 'Save' : 'Add target');
    const submit = async (e) => {
      e.preventDefault();
      const body = validate();
      if (!body) return;
      const result = await busy(save, async () => {
        if (keySel.value === NEW_KEY) {
          // Selected at once, so a failure further down does not generate a second key on retry.
          const k = await api.deploy.generateKey(keyNameIn.value.trim());
          data.keys.upsert(k);
          fillKeys(k.id);
          syncKey();
        }
        body.key_id = keySel.value;
        return target ? api.deploy.updateTarget(target.id, body) : api.deploy.addTarget(body);
      }, errEl);
      if (!result) return;
      data.targets.upsert(result);
      toast(target ? `${result.name} saved` : `${result.name} added`, { tone: 'ok' });
      close(result);
    };
    return {
      body: h('form', { class: 'dp-form', id: formID, onsubmit: submit, novalidate: true },
        nameField,
        h('div', { class: 'field' }, h('span', { class: 'field-label' }, 'Kind'), kindSeg),
        prodNote,
        hostField,
        h('div', { class: 'field-row' }, userField, portField),
        keyField, keyNameField,
        h('div', { class: 'dp-box' }, setting('Agents may run commands', 'Sessions can run commands and read logs here through the control plane. Every action is written to the audit log.', exec)),
        target ? pinHost : null,
        target ? passkeyHint() : null,
        errEl),
      foot: [h('button', { class: 'btn btn-ghost', type: 'button', onclick: () => close() }, 'Cancel'), save],
    };
  });
}
