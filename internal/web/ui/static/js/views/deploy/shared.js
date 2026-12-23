// Pieces every deploy screen uses: the kind badge, the phase stepper, who
// started something, and the two actions reachable from several places
// (deploy, cancel, roll back).

import { h, icon, mount, uid } from '../../core/dom.js';
import * as api from '../../core/api.js';
import * as data from '../../core/data.js';
import { sheet, confirm, busy, field, select, toggle, setting, note, toast, toastError, errorBox } from '../../ui/kit.js';
import { fmtDuration, secondsBetween, isZeroTime, shortID, shortCommit } from '../../lib/format.js';
import { CLUSTER, rollbackCommit } from '../../lib/cluster.js';

export const ENDED = new Set(['live', 'failed', 'rolled_back', 'canceled']);
export const inProgress = (d) => !!d && !ENDED.has(d.state);
export const NAME_RE = /^[a-z0-9][a-z0-9-]*$/;
export const NAME_HINT = 'Lowercase letters, digits and dashes.';

export const targetPath = (id) => `/deploy/targets/${encodeURIComponent(id)}`;
export const deploymentPath = (id) => `/deploy/deployments/${encodeURIComponent(id)}`;

export const hostLine = (t) => `${t.user || 'root'}@${t.host}:${t.port || 22}`;

/** The store path without /nix/store/<hash>-, which is the part a person reads. */
export const storeName = (path) => String(path || '').replace(/^\/nix\/store\/[a-z0-9]{32}-/, '');

export const textInput = (attrs) => h('input', { class: 'input', type: 'text', autocomplete: 'off', autocapitalize: 'off', spellcheck: 'false', ...attrs });

/** field() with a place for a validation message under the control. */
export function checkedField(labelContent, control, hint) {
  const el = field(labelContent, control, hint);
  const err = h('span', { class: 'field-error', role: 'alert', hidden: true });
  el.append(err);
  el.setError = (msg) => {
    err.hidden = !msg;
    err.textContent = msg || '';
    if (msg) control.setAttribute('aria-invalid', 'true'); else control.removeAttribute('aria-invalid');
  };
  return el;
}

/** Test is calm, production is loud: the difference decides how careful to be. */
export function kindBadge(kind, { compact = false } = {}) {
  const prod = kind === 'production';
  const text = prod ? 'Production' : 'Test';
  // Compact drops the word on a phone, where a row has no room for it; the title keeps it available.
  return h('span', { class: ['tag dp-kind', compact && 'dp-kind-compact'], dataset: { kind: prod ? 'production' : 'test' }, title: compact ? ` target` : null },
    icon(prod ? 'production' : 'flask', compact ? { label: ` target` } : {}), h('span', null, text));
}

export function kindTile(kind) {
  const prod = kind === 'production';
  return h('span', { class: 'dp-ico', dataset: { kind: prod ? 'production' : 'test' }, 'aria-hidden': 'true' }, icon(prod ? 'production' : 'flask'));
}

export function whoEl(sessionID) {
  if (!sessionID) return h('span', { class: 'dp-who' }, icon('user'), 'you');
  const s = data.sessions.get(sessionID);
  return h('a', { class: 'dp-who', href: `/sessions/${encodeURIComponent(sessionID)}`, title: 'Open the session that did this' },
    icon('agents'), h('span', { class: 'truncate' }, s ? data.sessionTitle(s) : `Session ${shortID(sessionID)}`));
}

const elapsed = (since) => {
  const sec = Math.max(0, Math.floor(secondsBetween(since, new Date()) || 0));
  return sec < 60 ? `${sec} s` : fmtDuration(sec);
};

/** How long a deployment took, or has been running (kept current by tickDurations). */
export function durationEl(dep) {
  const el = h('span', { class: 'num' });
  el.update = (d) => {
    if (isZeroTime(d.started_at)) { delete el.dataset.dpSince; el.textContent = '–'; }
    else if (inProgress(d)) { el.dataset.dpSince = d.started_at; el.textContent = elapsed(d.started_at); }
    else { delete el.dataset.dpSince; el.textContent = fmtDuration(secondsBetween(d.started_at, d.ended_at)) || '–'; }
    return el;
  };
  return el.update(dep);
}

export function tickDurations(scope, root) {
  scope.timer(() => {
    if (document.hidden) return;
    for (const el of root.querySelectorAll('[data-dp-since]')) el.textContent = elapsed(el.dataset.dpSince);
  }, 1000);
}

// ---------------------------------------------------------------- stepper

const PHASES = [['pending', 'Queued'], ['backing_up', 'Backup'], ['building', 'Build'], ['activating', 'Activate']];

/**
 * The course of one deployment as a segmented bar. update(dep) advances it.
 * It remembers the phases it saw, because the API only reports the current
 * one: a phase that was jumped over while watching is drawn as skipped, and
 * a failure is pinned to the phase it happened in.
 */
export function stepper(dep) {
  const el = h('ol', { class: 'dp-steps', aria: { label: 'Deployment progress' } });
  const seen = new Set();
  let lastRunning = '';
  let sig = '';
  el.update = (d) => {
    const running = inProgress(d);
    if (running) { seen.add(d.state); lastRunning = d.state; }
    const kind = data.targets.get(d.target_id)?.kind;
    const next = `${d.state}|${kind}|${lastRunning}`;
    if (next === sig) return el;
    sig = next;
    // A rollback only activates; a backup only precedes production deploys.
    const phases = PHASES.filter(([id]) => {
      if (d.state === 'rolled_back') return id === 'pending' || id === 'activating';
      if (id === 'backing_up') return kind === 'production' || seen.has('backing_up');
      return true;
    });
    const order = (id) => PHASES.findIndex(([p]) => p === id);
    const watchedFrom = Math.min(...[...seen].map(order));
    // Watching from before a phase and never seeing it means it was skipped;
    // joining later, an earlier phase is simply over.
    const passed = (id) => (seen.has(id) || watchedFrom > order(id) ? 'done' : 'skipped');
    const at = phases.findIndex(([id]) => id === lastRunning);
    const steps = phases.map(([id, text], i) => {
      let status = 'todo';
      if (d.state === 'live' || d.state === 'rolled_back') status = 'done';
      else if (at >= 0) status = i < at ? passed(id) : i > at ? 'todo' : running ? 'active' : d.state === 'canceled' ? 'warn' : 'failed';
      return h('li', { class: 'dp-step', dataset: { status }, aria: { current: status === 'active' ? 'step' : null } }, h('span', null, text));
    });
    const end = d.state === 'failed' ? ['failed', 'Failed'] : d.state === 'rolled_back' ? ['warn', 'Rolled back'] : d.state === 'canceled' ? ['warn', 'Canceled'] : [d.state === 'live' ? 'done' : 'todo', 'Live'];
    steps.push(h('li', { class: 'dp-step', dataset: { status: end[0] } }, h('span', null, end[1])));
    el.dataset.end = running ? '' : d.state;
    mount(el, steps);
    return el;
  };
  return el.update(dep);
}

// ------------------------------------------------------------ fingerprints

/** SHA256 fingerprint of a public key line, as `ssh-keygen -lf` prints it. */
export async function fingerprint(line) {
  const b64 = String(line || '').trim().split(/\s+/).find((p) => p.startsWith('AAAA'));
  if (!b64 || !globalThis.crypto || !crypto.subtle) return '';
  try {
    const raw = Uint8Array.from(atob(b64), (c) => c.charCodeAt(0));
    const hash = new Uint8Array(await crypto.subtle.digest('SHA-256', raw));
    return 'SHA256:' + btoa(String.fromCharCode(...hash)).replace(/=+$/, '');
  } catch {
    return '';
  }
}

export const keyType = (line) => String(line || '').trim().split(/\s+/)[0] || '';

/** A fingerprint that fills itself in; falls back to the key type alone. */
export function fingerprintEl(line) {
  const text = h('span', null, keyType(line));
  const el = h('span', { class: 'dp-fp' }, icon('fingerprint'), text);
  fingerprint(line).then((fp) => { if (fp) text.textContent = `${keyType(line)} ${fp}`; });
  return el;
}

// ------------------------------------------------------- deploy, roll back

/** The newest deployment per project on a target; `deps` is newest first. */
export function latestByProject(deps, targetID) {
  const out = new Map();
  for (const d of deps) if (d.target_id === targetID && !out.has(d.project_id)) out.set(d.project_id, d);
  return [...out.values()];
}

/** What occupies a target. In the cluster every project deploys on its own. */
export const runningOn = (targetID, projectID) => data.deployments.value.find((d) => d.target_id === targetID && inProgress(d) && (targetID !== CLUSTER || !projectID || d.project_id === projectID));

/** Whether a rollback of the deployment `d`, the live one, has somewhere to go. */
export const canUndo = (d) => (d.target_id === CLUSTER ? !!rollbackCommit(data.deployments.value, d.project_id) : !!d.previous_system);

/** The deployment a rollback would undo: the newest live one of the pair. */
export const liveDeployment = (projectID, targetID) =>
  data.deployments.value.find((d) => d.project_id === projectID && d.target_id === targetID && d.state === 'live');

const alreadyRunning = (target) => {
  const running = runningOn(target.id);
  return h('p', { class: 'inline-error', role: 'alert' },
    `A deployment to ${target.name} is already running, and only one runs per target at a time. `,
    running ? h('a', { href: deploymentPath(running.id) }, 'Open it') : 'Wait for it to finish', running ? ' or try again when it has finished.' : ', then try again.');
};

export async function openDeploySheet(ctx, { projectID = '', targetID = '', ref = '', flakeAttr = '' } = {}) {
  try {
    await data.need('projects', 'targets');
  } catch (err) {
    toastError(err);
    return;
  }
  const projects = data.projects.value.filter((p) => !p.archived);
  const targets = data.targets.value;
  if (!targets.length || !projects.length) {
    toast(targets.length ? 'There is no project to deploy yet.' : 'Add a target before deploying.', { tone: 'warning' });
    return;
  }
  await sheet({ title: 'Deploy a project' }, (close) => {
    const formID = uid('deploy');
    const hasProject = projects.some((p) => p.id === projectID);
    const projectSel = select([...(hasProject ? [] : [{ value: '', label: 'Choose a project…', disabled: true }]), ...projects.map((p) => ({ value: p.id, label: p.name }))], hasProject ? projectID : '', { required: true });
    const targetSel = select(targets.map((t) => ({ value: t.id, label: `${t.name} (${t.kind})` })), targets.some((t) => t.id === targetID) ? targetID : targets[0].id);
    const refIn = textInput({ class: 'input mono', value: ref, placeholder: 'default branch tip' });
    const attrIn = textInput({ class: 'input mono', value: flakeAttr });
    const attrField = field('Flake attribute', attrIn, 'The nixosConfigurations attribute to build. Empty takes it from the project.');
    const projectField = checkedField('Project', projectSel);

    const skipNote = note('Without it there is no snapshot of the data from right before this deploy. If the new version damages data, the newest backup you can restore is the last scheduled one.', { tone: 'warning', icon: 'alert' });
    skipNote.hidden = true;
    const skip = toggle(false, (on) => { skipNote.hidden = !on; }, 'Skip the backup before this deploy');
    const prodBox = h('div', { class: 'dp-form' },
      note('This goes to production. The declared data is backed up first; if that backup fails, the deploy stops.', { tone: 'warning', icon: 'production' }),
      h('div', { class: 'dp-box' }, setting('Skip the backup', 'Deploy at once, without the snapshot.', skip)),
      skipNote);
    const target = () => data.targets.get(targetSel.value);
    const sync = () => {
      const t = target();
      prodBox.hidden = !t || t.kind !== 'production';
      // The cluster runs the services a project declares, not a whole system.
      attrField.hidden = targetSel.value === CLUSTER;
      attrIn.placeholder = t ? `project's declaration, else ${t.name}` : '';
    };
    targetSel.addEventListener('change', sync);
    projectSel.addEventListener('change', () => projectField.setError(''));
    sync();

    const errEl = h('div');
    const go = h('button', { class: 'btn btn-primary', type: 'submit', form: formID }, icon('rocket'), 'Deploy');
    const submit = async (e) => {
      e.preventDefault();
      const t = target();
      if (!projectSel.value) { projectField.setError('Choose the project to deploy.'); return; }
      if (!t) return;
      const d = await busy(go, async () => {
        errEl.replaceChildren();
        try {
          return await api.deploy.start({ project_id: projectSel.value, target: t.id, ref: refIn.value.trim(), flake_attr: t.id === CLUSTER ? '' : attrIn.value.trim(), skip_backup: t.kind === 'production' && skip.input.checked });
        } catch (err) {
          if (err.status !== 409) throw err;
          mount(errEl, alreadyRunning(t));
          return undefined;
        }
      }, null);
      if (!d) return;
      data.deployments.upsert(d);
      close();
      ctx.navigate(deploymentPath(d.id));
    };
    return {
      body: h('form', { class: 'dp-form', id: formID, onsubmit: submit },
        projectField, field('Target', targetSel),
        field('Commit or ref', refIn, 'A commit hash, branch or tag. Empty deploys the tip of the default branch.'),
        attrField,
        prodBox, errEl),
      foot: [h('button', { class: 'btn btn-ghost', type: 'button', onclick: () => close() }, 'Cancel'), go],
    };
  });
}

/** The button that cancels the deployment `get()`; update() after each change of it. */
export function cancelButton(get, attrs = {}) {
  const text = h('span');
  const el = h('button', { class: ['btn', attrs.small && 'btn-sm'], type: 'button', onclick: () => cancelDeployment(get()) }, icon('stop'), text);
  el.update = (d) => {
    el.hidden = !inProgress(d);
    el.disabled = !!d?.canceling;
    text.textContent = d?.canceling ? 'Canceling…' : 'Cancel';
    return el;
  };
  return el.update(get());
}

/** Asks, then stops a deployment that is in progress. */
export async function cancelDeployment(d) {
  const where = data.targetName(d.target_id);
  const ok = await confirm({
    title: `Cancel this ${d.rollback ? 'rollback' : 'deployment'}?`,
    message: `${data.projectName(d.project_id)} on ${where} keeps running the version from before.`,
    detail: d.state === 'activating' ? 'The new version is already being activated. It is taken back, which can interrupt the service for a moment.' : 'Nothing has been activated yet, so nothing changes there.',
    confirmLabel: d.rollback ? 'Cancel rollback' : 'Cancel deployment',
    cancelLabel: 'Keep going',
    danger: true,
  });
  if (!ok) return;
  try {
    const next = await api.deploy.cancel(d.id);
    // The end may have arrived before this answer.
    if (inProgress(data.deployments.get(d.id) || next)) data.deployments.upsert(next);
  } catch (err) {
    toastError(err);
  }
}

/** Asks, then rolls the project on the target back to the system before its latest live deployment. */
export async function rollback(ctx, projectID, target) {
  const name = data.projectName(projectID);
  if (runningOn(target.id, projectID)) {
    toast(`A deployment to ${target.name} is running. Roll back when it has finished.`, { tone: 'warning' });
    return;
  }
  const live = liveDeployment(projectID, target.id);
  if (!live || !canUndo(live)) {
    toast(target.id === CLUSTER ? `${name} has no earlier version in the cluster to roll back to.` : `There is no earlier system generation of ${name} on ${target.name} to roll back to.`, { tone: 'warning' });
    return;
  }
  const prod = target.kind === 'production';
  const gen = (labelText, path) => h('div', { class: 'dp-gen' }, h('span', { class: 'label' }, labelText), h('strong', null, storeName(path) || 'unknown'), h('code', { class: 'dp-path' }, path || ''));
  const whole = target.id !== CLUSTER;
  const version = (labelText, commit) => h('div', { class: 'dp-gen' }, h('span', { class: 'label' }, labelText), h('strong', { class: 'mono' }, shortCommit(commit)));
  const ok = await confirm({
    title: `Roll back ${name} on ${target.name}?`,
    message: whole ? `${target.name} switches back to the system generation that ran before the latest deployment.` : 'All services of the project go back to the version that ran before.',
    detail: h('div', { class: 'dp-form' },
      h('div', { class: 'dp-box dp-gens' }, whole ? [gen('Returns to', live.previous_system), gen('Replaces', live.system)] : [version('Returns to', rollbackCommit(data.deployments.value, projectID)), version('Replaces', live.commit)]),
      note(`Only the ${whole ? 'system is' : 'services are'} rolled back. Data stays as it is now; restoring a backup is a separate decision.`, prod ? { tone: 'warning', icon: 'production' } : {})),
    confirmLabel: 'Roll back',
    danger: true,
    typed: prod ? target.name : undefined,
  });
  if (!ok) return;
  try {
    const d = await api.deploy.rollback(projectID, target.id);
    data.deployments.upsert(d);
    ctx.navigate(deploymentPath(d.id));
  } catch (err) {
    toastError(err);
  }
}

// ------------------------------------------------------- shared wording

/** One line where an action will make core/api.js ask for the passkey. */
export const passkeyHint = () => h('p', { class: 'dp-hint' }, icon('fingerprint'), 'You will be asked to confirm with your passkey.');

/**
 * A failed load. A route the server has not wired (501) is a fact about
 * this installation, not a failure, so it gets a calm note without a retry.
 */
export function loadError(err, retry, title) {
  if (err && err.status === 501) return note(err.message || 'This is not available on this server.');
  return errorBox(err, retry, title);
}
