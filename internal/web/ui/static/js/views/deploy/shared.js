// Pieces every deploy screen uses: the phase stepper, who
// started something, and the two actions reachable from several places
// (deploy, cancel, roll back).

import { h, icon, mount, uid } from '../../core/dom.js';
import * as api from '../../core/api.js';
import * as data from '../../core/data.js';
import { sheet, confirm, busy, field, select, toggle, setting, note, toast, toastError, errorBox } from '../../ui/kit.js';
import { fmtDuration, secondsBetween, isZeroTime, shortID, shortCommit } from '../../lib/format.js';
import { rollbackCommit, projectURL, addressName, addressProblem, ownDomains, readDomains, domainsProblem } from '../../lib/cluster.js';
import { secretsLine } from '../../lib/secrets.js';
import { openSecrets } from './secrets.js';
export { clusterPath } from '../../lib/cluster.js';

export const ENDED = new Set(['live', 'failed', 'rolled_back', 'canceled']);
export const inProgress = (d) => !!d && !ENDED.has(d.state);
export const NAME_RE = /^[a-z0-9][a-z0-9-]*$/;
export const NAME_HINT = 'Lowercase letters, digits and dashes.';

export const deploymentPath = (id) => `/deploy/deployments/${encodeURIComponent(id)}`;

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

export function whoEl(sessionID, automatic) {
  if (automatic) return h('span', { class: 'dp-who', title: 'The project\'s default branch moved' }, icon('branch'), 'default branch');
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
    const next = `${d.state}|${lastRunning}`;
    if (next === sig) return el;
    sig = next;
    // A rollback only activates.
    const back = d.rollback || d.state === 'rolled_back';
    const phases = PHASES.filter(([id]) => !back || id === 'pending' || id === 'activating');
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

/** The deployment of the project that is under way in the cluster; every project deploys on its own. */
const runningIn = (clusterID, projectID) => data.deployments.value.find((d) => d.cluster_id === clusterID && d.project_id === projectID && inProgress(d));

/** Whether a rollback of the deployment `d`, the live one, has somewhere to go. */
export const canUndo = (d) => !!rollbackCommit(data.deployments.value, d.project_id, d.cluster_id);

/** The deployment a rollback would undo: the newest live one of the project in the cluster. */
export const liveDeployment = (projectID, clusterID) =>
  data.deployments.value.find((d) => d.project_id === projectID && d.cluster_id === clusterID && d.state === 'live');

const alreadyRunning = (cluster, projectID) => {
  const running = runningIn(cluster.id, projectID);
  return h('p', { class: 'inline-error', role: 'alert' },
    `A deployment of ${data.projectName(projectID)} to ${cluster.name} is already running, and only one runs at a time. `,
    running ? h('a', { href: deploymentPath(running.id) }, 'Open it') : 'Wait for it to finish', running ? ' or try again when it has finished.' : ', then try again.');
};

/**
 * Asks what to deploy where, and starts it. With `session` it is the tip of
 * that session's branch, and the user stays where they are.
 */
export async function openDeploySheet(ctx, { projectID = '', clusterID = '', ref = '', session = null, onstart } = {}) {
  try {
    await data.need('projects', 'clusters', 'meta');
  } catch (err) {
    toastError(err);
    return;
  }
  const projects = [...data.recentProjects(), ...data.projects.value.filter((p) => p.archived && p.id === projectID)];
  const clusters = data.clusters.value;
  const ready = clusters.filter((c) => c.machines.length);
  if (!ready.length || !projects.length) {
    toast(ready.length ? 'There is no project to deploy yet.' : 'Add a server to a cluster before deploying.', { tone: 'warning', action: ready.length ? undefined : { label: 'Open Deploy', run: () => ctx.navigate('/deploy') } });
    return;
  }
  await sheet({ title: session ? 'Deploy this branch' : 'Deploy a project' }, (close) => {
    const formID = uid('deploy');
    const hasProject = projects.some((p) => p.id === projectID);
    const projectSel = select([...(hasProject ? [] : [{ value: '', label: 'Choose a project…', disabled: true }]), ...projects.map((p) => ({ value: p.id, label: p.name }))], hasProject ? projectID : '', { required: true });
    // Nothing is guessed where there is a choice.
    const chosen = ready.find((c) => c.id === clusterID) || (ready.length === 1 ? ready[0] : null);
    const clusterSel = select([...(chosen ? [] : [{ value: '', label: 'Choose a cluster…', disabled: true }]),
      ...clusters.map((c) => ({ value: c.id, label: c.machines.length ? c.name : `${c.name} (no servers)`, disabled: !c.machines.length }))], chosen ? chosen.id : '', { required: true });
    const refIn = textInput({ class: 'input mono', value: ref, placeholder: 'default branch tip' });
    const projectField = checkedField('Project', projectSel);
    const clusterField = checkedField('Cluster', clusterSel);

    // The name of the project's address; empty leaves it to the server.
    const domainNow = () => data.clusters.get(clusterSel.value)?.domain || data.meta.value?.preview_domain || '';
    const suffix = h('span', { class: 'mono muted' });
    const nameIn = textInput({ class: 'input mono grow', maxlength: '63', 'aria-label': 'Address' });
    const nameField = checkedField('Address', h('div', { class: 'dp-address' }, nameIn, suffix),
      'Where the project is reachable, behind your Galactus login unless you make its service public. It keeps the address until you change it here.');
    // Host names of the user's own, only sent when changed here.
    const domainsIn = textInput({ class: 'input mono', placeholder: 'app.example.org', inputmode: 'url', autocapitalize: 'none', spellcheck: 'false' });
    const domainsField = checkedField('Another domain (optional)', domainsIn,
      'A domain of your own that leads to the project as well. Everyone can open it, without a login. Its DNS record has to point to the cluster, whose page shows what to enter.');
    let domainsTyped = false;
    domainsIn.addEventListener('input', () => { domainsTyped = true; domainsField.setError(''); });
    let typed = false;
    const suggest = () => {
      suffix.textContent = `.${domainNow()}`;
      nameField.hidden = !domainNow();
      const p = data.projects.get(projectSel.value);
      const url = projectURL(data.clusters.get(clusterSel.value), projectSel.value);
      if (!typed) nameIn.value = url ? new URL(url).hostname.split('.')[0] : '';
      if (!domainsTyped) domainsIn.value = ownDomains(data.clusters.get(clusterSel.value), projectSel.value).join(', ');
      nameIn.placeholder = p ? addressName(p.slug || p.name) : 'name';
      secretsRow.hidden = !projectSel.value || !clusterSel.value;
      secretsHint.textContent = `API keys and passwords of the app. ${secretsLine(data.clusters.get(clusterSel.value), projectSel.value)}.`;
    };
    // Secrets can be entered before the first deployment; one that is missing is asked for.
    const secretsHint = h('div', { class: 'setting-hint' });
    const secretsRow = h('div', { class: 'setting' }, h('div', { class: 'setting-text' }, h('div', { class: 'setting-title' }, 'Secrets'), secretsHint),
      h('button', { class: 'btn btn-sm', type: 'button', onclick: async () => { await openSecrets({ projectID: projectSel.value, clusterID: clusterSel.value }); suggest(); } }, icon('key'), 'Secrets…'));
    suggest();
    nameIn.addEventListener('input', () => { typed = nameIn.value !== ''; nameField.setError(''); });

    const skipNote = note('Without it there is no snapshot of the data from right before this deploy. If the new version damages data, the newest backup you can restore is the last scheduled one.', { tone: 'warning', icon: 'alert' });
    skipNote.hidden = true;
    const skip = toggle(false, (on) => { skipNote.hidden = !on; }, 'Skip the backup before this deploy');
    projectSel.addEventListener('change', () => { projectField.setError(''); suggest(); });
    clusterSel.addEventListener('change', () => { clusterField.setError(''); suggest(); });

    const errEl = h('div');
    const go = h('button', { class: 'btn btn-primary', type: 'submit', form: formID }, icon('rocket'), 'Deploy');
    const submit = async (e) => {
      e?.preventDefault();
      let missing = [];
      const cluster = data.clusters.get(clusterSel.value);
      if (!projectSel.value) projectField.setError('Choose the project to deploy.');
      if (!cluster) clusterField.setError('Choose the cluster to deploy to.');
      const address = nameIn.value.trim().toLowerCase();
      const wrong = address && addressProblem(address);
      if (wrong) nameField.setError(wrong);
      const domains = readDomains(domainsIn.value);
      const wrongDomain = domainsTyped ? domainsProblem(domains, data.meta.value?.preview_domain, cluster?.domain) : '';
      if (wrongDomain) domainsField.setError(wrongDomain);
      if (!projectSel.value || !cluster || wrong || wrongDomain) return;
      const d = await busy(go, async () => {
        errEl.replaceChildren();
        try {
          return await api.deploy.start({ project_id: projectSel.value, session_id: session ? session.id : undefined, cluster: cluster.id, ref: refIn.value.trim(), address: (domainNow() && address) || undefined, domains: domainsTyped ? domains : undefined, skip_backup: skip.input.checked });
        } catch (err) {
          if (err.missingSecrets?.length) { missing = err.missingSecrets; return undefined; }
          if (err.status !== 409) throw err;
          // The refusal may be about something else than another deployment.
          mount(errEl, runningIn(cluster.id, projectSel.value) || !err.message ? alreadyRunning(cluster, projectSel.value) : h('p', { class: 'inline-error', role: 'alert' }, err.message));
          return undefined;
        }
      }, null);
      if (missing.length) {
        data.refresh('clusters').catch(() => {});
        if (await openSecrets({ projectID: projectSel.value, clusterID: cluster.id, missing })) await submit();
        return;
      }
      if (!d) return;
      if (d.session) {
        // The project does not say yet what it runs: an agent sees to that and deploys.
        data.sessions.upsert(d.session);
        close();
        toast(session ? 'The project cannot be deployed yet. This session was asked to change that and to deploy it.' : 'An agent makes the project deployable and then deploys it.');
        if (!session) ctx.navigate(`/sessions/${encodeURIComponent(d.session.id)}`);
        return;
      }
      data.deployments.upsert(d);
      onstart?.(d);
      close();
      if (session) toast('Deployment started.', { tone: 'ok', action: { label: 'Watch', run: () => ctx.navigate(deploymentPath(d.id)) } });
      else ctx.navigate(deploymentPath(d.id));
    };
    return {
      body: h('form', { class: 'dp-form', id: formID, onsubmit: submit, novalidate: true },
        session ? h('p', { class: 'muted small' }, 'Deploys the tip of ', h('span', { class: 'mono' }, session.branch || 'the session branch'), '.') : projectField,
        clusterField,
        nameField,
        domainsField,
        session ? null : field('Commit or ref', refIn, 'A commit hash, branch or tag. Empty deploys the tip of the default branch.'),
        h('div', { class: 'dp-box' }, secretsRow, setting('Skip the backup', 'Services that keep data are backed up first, and a failed backup stops the deploy.', skip)),
        skipNote, errEl,
        h('p', { class: 'muted small' }, 'If the project has never been deployed, an agent prepares it first. You need to do nothing for that.')),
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
  const where = data.clusterName(d.cluster_id);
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

/** Asks, then takes the project in the cluster back to the version before its latest live deployment. */
export async function rollback(ctx, projectID, cluster) {
  const name = data.projectName(projectID);
  if (runningIn(cluster.id, projectID)) {
    toast(`A deployment of ${name} to ${cluster.name} is running. Roll back when it has finished.`, { tone: 'warning' });
    return;
  }
  const live = liveDeployment(projectID, cluster.id);
  if (!live || !canUndo(live)) {
    toast(`${name} has no earlier version in ${cluster.name} to roll back to.`, { tone: 'warning' });
    return;
  }
  const version = (labelText, commit) => h('div', { class: 'dp-gen' }, h('span', { class: 'label' }, labelText), h('strong', { class: 'mono' }, shortCommit(commit)));
  const ok = await confirm({
    title: `Roll back ${name} in ${cluster.name}?`,
    message: 'All services of the project go back to the version that ran before.',
    detail: h('div', { class: 'dp-form' },
      h('div', { class: 'dp-box dp-gens' }, version('Returns to', rollbackCommit(data.deployments.value, projectID, cluster.id)), version('Replaces', live.commit)),
      note('Only the services are rolled back. Data stays as it is now; restoring a backup is a separate decision.', { tone: 'warning', icon: 'production' })),
    confirmLabel: 'Roll back',
    danger: true,
    typed: cluster.name,
  });
  if (!ok) return;
  try {
    const d = await api.deploy.rollback(projectID, cluster.id);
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
