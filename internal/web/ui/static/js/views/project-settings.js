// The settings of a project: its name, default agent and pinned account,
// who the code is written for (the audience profile) and whether the
// repository may show that agents worked on it (AI traces), and how finished
// work reaches the repository (delivery). The choices are shared by the
// settings tab of a project and the sheet that creates one; the badges by
// the project cards and the session panel.
//
// The profiles and the modes come from /meta. A server that does not list
// them does not have the settings, and nothing of them is shown.

import { h, icon, mount as render } from '../core/dom.js';
import * as api from '../core/api.js';
import * as data from '../core/data.js';
import { agentLabel } from '../lib/format.js';
import { settingsOf, changedFields, rebase, audienceOf, autoPushes, STAND_INS, standInOf, tracesOf, deliveryOf, isolationOf, isolatedTo, patchBody } from '../lib/project.js';
import { support } from '../lib/features.js';
import { markdown } from '../ui/content.js';
import { tag, choiceCards, segmented, note, skeleton, errorBox, button, busy, toast, section, field, setting, sheet, toggle, confirm } from '../ui/kit.js';
import { can, seesAll } from '../core/me.js';
import { shareSetting } from '../ui/share.js';
import { trustSetting } from './approval.js';
import { githubMissingNote } from './integrations.js';
import { projectChecks } from './checks.js';
import { accountPicker } from './session/handoff.js';

const TRACES = {
  hidden: { title: 'Hidden', text: 'Nothing in the repository or on GitHub shows that agents did the work: no co-author lines for agents or Galactus, no agent folders or instruction files committed.' },
  visible: { title: 'Visible', text: 'Commits name Galactus as co-author, whichever agent worked, pull requests say so, and folders such as .claude or .codex may be committed.' },
};

/** How finished work reaches the repository; `branch` is the project's default branch. */
const DELIVERY = {
  push: { title: 'Push to the default branch', badge: 'Pushes to', text: (branch) => `Agents put finished work straight onto ${branch}. Fast, no review step; whatever deploys from that branch deploys at once.` },
  pull_request: { title: 'Open pull requests', badge: 'Pull requests', text: () => 'Agents open a pull request per session and you merge.' },
};

/** True when a project pushes finished work to its default branch (the default). */
export const pushes = (p) => deliveryOf(p && p.delivery) === 'push';

/** True when the server has at least one of the settings (and so PATCH /projects/{id}). */
export const hasProjectSettings = () => data.audiences().length > 0 || data.traceModes().length > 0 || data.deliveryModes().length > 0;

/** What the badges of a project say, as text: changes when they would. */
export function badgeSig(p) {
  const a = audienceOf(p.audience, data.audiences());
  return [data.audiences().length, a ? a.name : p.audience, data.traceModes().length, p.ai_traces, data.deliveryModes().length, p.delivery, p.default_branch, isolationOf(p.isolated, p.accounts), p.isolated ? data.accounts.value.length : 0].join('~');
}

/**
 * The rules agents work under in a project, as tags: the audience profile by
 * its name and the AI traces mode. Empty on a server without the settings.
 */
export function projectBadges(p) {
  if (!p) return [];
  const out = [];
  if (p.isolated) {
    const names = (p.accounts || []).map((id) => data.accountLabel(id) || 'an account you cannot see');
    out.push(tag('Isolated', { icon: 'shield', title: `Only these accounts work on it: ${names.join(', ') || 'none'}` }));
  }
  const profiles = data.audiences();
  if (profiles.length) {
    const a = audienceOf(p.audience, profiles);
    if (a) out.push(tag(a.name, { icon: 'user', title: `Written for: ${a.name}. ${a.description || ''}`.trim() }));
    else out.push(tag(p.audience, { icon: 'user', title: 'An audience profile this server no longer lists. Sessions work with the default profile.' }));
  }
  if (data.traceModes().length) {
    const mode = tracesOf(p.ai_traces);
    const known = TRACES[mode];
    out.push(tag(`AI traces ${known ? known.title.toLowerCase() : mode}`, { icon: 'eye', title: known ? known.text : null }));
  }
  if (data.deliveryModes().length) {
    const mode = deliveryOf(p.delivery);
    const branch = p.default_branch || 'the default branch';
    const known = DELIVERY[mode];
    out.push(mode === 'push'
      ? tag(`Pushes to ${branch}`, { icon: 'upload', title: known.text(branch) })
      : tag(known ? known.badge : mode, { icon: 'pr', title: known ? known.text(branch) : null }));
  }
  return out;
}

// --------------------------------------------------------------- audience

/**
 * "Who is this project for": one card per profile of /meta, and what the
 * chosen one tells the agents. Returns null when the server lists none.
 * @param {{value: string, onchange: (id: string) => void, existing?: boolean}} opts
 *   existing: the project exists, so the choice changes a running project.
 */
export function audienceField({ value, onchange, existing = false }) {
  const profiles = data.audiences();
  if (!profiles.length) return null;
  let chosen = value;
  const effective = () => audienceOf(chosen, profiles);
  const unknown = h('div');
  const docHost = h('div', { class: 'audience-doc' });
  const docName = h('span', { class: 'faint' });
  const fold = h('details', { class: 'dp-fold audience-fold' }, h('summary', null, icon('chevron-right'), 'What this changes', docName), docHost);
  const cards = choiceCards(profiles.map((p) => ({ value: p.id, title: p.name, text: p.description })), effective()?.id ?? '', (id) => { chosen = id; paint(); onchange(id); },
    { label: 'Who is this project for', grid: true });

  // The instructions per profile, fetched when first shown.
  const docs = new Map();
  let token = 0;
  const showDoc = async () => {
    const p = effective();
    const mine = ++token;
    if (!p) { render(docHost, h('p', { class: 'small muted' }, 'Choose a profile to see what it tells the agents.')); return; }
    if (!docs.has(p.id)) {
      render(docHost, skeleton({ rows: 2 }));
      try {
        docs.set(p.id, await api.audiences.get(p.id));
      } catch (err) {
        if (mine !== token) return;
        render(docHost, api.isMissing(err) ? note('This server does not offer a preview of this profile.') : errorBox(err, showDoc, 'The profile could not be loaded'));
        return;
      }
    }
    if (mine !== token) return;
    const text = String(docs.get(p.id)?.instructions || '').trim();
    render(docHost, text
      ? [h('p', { class: 'xs faint audience-doc-lead' }, 'What agents working on this project are told:'), markdown(text)]
      : h('p', { class: 'small muted' }, 'This profile adds no instructions.'));
  };
  fold.addEventListener('toggle', () => { if (fold.open) showDoc(); });

  function paint() {
    const p = effective();
    cards.set(p ? p.id : '');
    docName.textContent = p ? p.name : '';
    render(unknown, !p && chosen
      ? note(['This project uses the profile ', h('code', null, chosen), ', which this server no longer lists. Its sessions work with the default profile until you choose one.'], { tone: 'warning', icon: 'alert' })
      : null);
    if (fold.open) showDoc();
  }

  const el = h('div', { class: 'rule-field' }, unknown, cards, fold,
    existing ? note('Applies to new sessions. Agents move existing code to the new style gradually, as they touch it; they do not rewrite the project unasked.') : null);
  el.set = (v) => { if (v !== chosen) { chosen = v; paint(); } };
  paint();
  return el;
}

// -------------------------------------------------------------- AI traces

/**
 * "AI traces": hidden or visible, each explained. Returns null when the
 * server does not list the modes.
 * @param {{value: string, onchange: (mode: string) => void, existing?: boolean}} opts
 */
export function tracesField({ value, onchange, existing = false }) {
  const modes = data.traceModes();
  if (!modes.length) return null;
  const cards = choiceCards(modes.map((m) => ({ value: m, title: TRACES[m] ? TRACES[m].title : m, text: TRACES[m] ? TRACES[m].text : '' })), tracesOf(value), onchange, { label: 'AI traces', grid: true });
  const el = h('div', { class: 'rule-field' }, cards,
    existing ? note('Applies to new commits. History is never rewritten: existing commits, files and pull requests stay as they are.') : null);
  el.set = (v) => cards.set(tracesOf(v));
  return el;
}

// --------------------------------------------------------------- delivery

/**
 * "How finished work reaches the repository": push to the default branch
 * (the default) or pull requests. Returns null when the server does not
 * list the modes.
 * @param {{value: string, onchange: (mode: string) => void, existing?: boolean, branch?: string}} opts
 *   branch: the project's default branch, when it is known already.
 */
export function deliveryField({ value, onchange, existing = false, branch = '' }) {
  const modes = data.deliveryModes();
  if (!modes.length) return null;
  const where = branch || 'the default branch';
  const first = modes[0];
  const cards = choiceCards(modes.map((m) => {
    const known = DELIVERY[m];
    return { value: m, title: known ? known.title + (m === first ? ' (default)' : '') : m, text: known ? known.text(where) : '' };
  }), deliveryOf(value), onchange, { label: 'How finished work reaches the repository', grid: true });
  const el = h('div', { class: 'rule-field' }, cards,
    existing ? note('Applies from the next time a session ships. Either way an agent can only fast-forward the default branch, never rewrite it, and pull requests that are open stay open.') : null);
  el.set = (v) => cards.set(deliveryOf(v));
  return el;
}

/** Who does the work that starts by itself where the project's agent may not. */
function standInField({ value, onchange }) {
  const why = h('p', { class: 'small muted rule-lead' });
  const cards = choiceCards(STAND_INS.map((x, i) => ({ value: x.id, title: x.label + (i ? '' : ' (default)'), text: x.hint })), standInOf(value), onchange, { label: 'Who does the work that starts by itself', grid: true });
  const el = section('Work that starts by itself');
  el.append(why, cards);
  el.set = (v) => cards.set(standInOf(v));
  el.paint = (agent) => {
    const s = support(data.meta.value?.agent_features, agent, 'unattended');
    // Any project can have a session of such an agent.
    if (s.state === 'yes') why.textContent = 'Google does not support work on its personal plans that nobody started, so an Antigravity session is not told to go on by itself. Choose who looks at one in this project that stopped too early, and finishes it if something is left.';
    else why.textContent = `${agentLabel(agent)} may not begin work on its own: ${s.why || ''} Choose who starts the ideas of this project instead, and who looks at a session that stopped too early and finishes it if something is left.`;
  };
  return el;
}

// -------------------------------------------------------------- isolation

/**
 * "Isolated project": a switch, and the accounts that may work on it.
 * @param {{value: string, onchange: (v: string) => void}} opts value as isolationOf returns it
 */
export function isolationField({ value, onchange }) {
  let current = value;
  const list = h('div');
  const change = (v) => { current = v; onchange(v); paint(); };
  const main = toggle(!!current, (on) => change(on ? isolationOf(true, []) : ''), 'Isolated project');
  const el = h('div', { class: 'card' },
    setting('Isolated project', 'Only the accounts you choose work on it, whoever starts the work and however: sessions, ideas that start by themselves, the project chat and moves to another account.', main), list);
  function paint() {
    main.input.checked = !!current;
    const ids = isolatedTo(current);
    if (!ids) { render(list); return; }
    const st = data.stateOf('accounts').value;
    if (st.status !== 'ready') { render(list, st.status === 'error' ? errorBox(st.error, () => data.refresh('accounts'), 'The accounts could not be loaded') : skeleton({ rows: 2 })); return; }
    const known = data.accounts.value;
    const row = (id, title, hint) => setting(title, hint, toggle(ids.includes(id), (on) => change(isolationOf(true, on ? [...ids, id] : ids.filter((x) => x !== id))), title));
    render(list,
      known.map((a) => row(a.id, a.label || agentLabel(a.provider), agentLabel(a.provider))),
      ids.filter((id) => !known.some((a) => a.id === id)).map((id) => row(id, 'An account you cannot see', 'Somebody else\'s, or removed since.')),
      ids.length ? null : note('Choose at least one account, one of them for the default agent.', { tone: 'warning', icon: 'alert' }));
  }
  el.set = (v) => { current = v; paint(); };
  el.paint = paint;
  paint();
  return el;
}

// --------------------------------------------------------------- deletion

/** Asks for confirmation and deletes a project here for good. Resolves to whether it is gone. */
export async function deleteProject(p) {
  const n = data.sessions.value.filter((s) => s.project_id === p.id && s.state !== 'closed').length;
  const ok = await confirm({
    title: `Delete ${p.name}?`,
    message: p.github_repo
      ? `Everything Raincall has about it is deleted for good. ${p.github_repo} on GitHub stays as it is.`
      : 'Everything Raincall has about it is deleted for good. It has no GitHub repository, so its code exists only here and is lost.',
    detail: h('div', { class: 'dp-form' },
      note(`Work that was not delivered to GitHub is lost${n ? `, and ${n === 1 ? 'an open session is' : `${n} open sessions are`} ended` : ''}.`, { tone: 'warning', icon: 'alert' }),
      h('ul', { class: 'small muted' },
        h('li', null, 'Deleted: working copies, sessions with their conversations and files, chats, ideas, questions, jobs and their output, artifacts, previews, records of deployments, the Discord channel, and the copies on your machines.'),
        h('li', null, 'Out of reach: what the AI providers keep of past requests under their own terms, backups of this server until they expire, its system log, and data that services left on cluster machines.')),
      h('p', { class: 'dp-hint' }, icon('fingerprint'), 'You will be asked to confirm with your passkey.')),
    confirmLabel: 'Delete for good', danger: true, typed: p.slug,
  });
  if (!ok) return false;
  toast(`Deleting ${p.name}…`);
  const { offline_nodes: offline } = await api.projects.remove(p.id, p.slug);
  data.projects.remove(p.id);
  toast(offline?.length ? `${p.name} deleted. ${offline.join(', ')} will delete the copy there when connected again.` : `${p.name} deleted.`, { tone: offline?.length ? 'info' : 'ok' });
  return true;
}

// ----------------------------------------------------------- settings tab

/** The Settings tab of a project. Follows the project as it changes on the server. */
export function settingsPanel(panel, id, s, ctx) {
  let base = settingsOf(data.projects.get(id));
  let draft = { ...base };

  const nameIn = h('input', { class: 'input', type: 'text', required: true, maxlength: '80', autocomplete: 'off' });
  nameIn.addEventListener('input', () => { draft.name = nameIn.value.trim(); paintBar(); });

  // The project's own agent stays selectable even if /meta does not offer it.
  const providers = [...new Set([...data.providers(), base.default_agent].filter(Boolean))];
  const agentSeg = segmented(providers.map((p) => ({ value: p, label: agentLabel(p) })), draft.default_agent, (v) => {
    draft.default_agent = v;
    // A pin belongs to one agent's accounts.
    const pinned = data.accounts.get(draft.account_id);
    if (draft.account_id && (!pinned || pinned.provider !== v)) draft.account_id = '';
    if (!draft.account_id && v === base.default_agent) draft.account_id = base.account_id;
    paintAccounts(); standIn?.paint(v); paintBar();
  }, { label: 'Default agent', block: true });

  const accountHost = h('div');
  function paintAccounts() {
    const st = data.stateOf('accounts').value;
    if (st.status === 'error') { render(accountHost, errorBox(st.error, () => data.refresh('accounts'), 'The accounts could not be loaded')); return; }
    if (st.status !== 'ready') { render(accountHost, skeleton({ rows: 2 })); return; }
    const only = isolatedTo(draft.isolation);
    const accts = data.accounts.value.filter((a) => a.provider === draft.default_agent && (!only || only.includes(a.id)));
    const gone = draft.account_id && !accts.some((a) => a.id === draft.account_id);
    render(accountHost,
      gone ? note('The pinned account no longer exists or is not one of the project\'s. Choose another one, or let the pool pick.', { tone: 'warning', icon: 'alert' }) : null,
      accountPicker(accts, { value: draft.account_id, auto: 'No pin: the pool gives each session the account with the most usage left', onchange: (v) => { draft.account_id = v; paintBar(); } }),
      accts.length ? null
        : only ? h('p', { class: 'field-hint' }, 'None of the accounts chosen under Isolation is for ', agentLabel(draft.default_agent), '.')
          : h('p', { class: 'field-hint' }, 'No ', agentLabel(draft.default_agent), ' account is registered. ', h('a', { href: '/accounts' }, 'Add one'), ' to pin it.'));
  }

  const audience = audienceField({ value: draft.audience, existing: true, onchange: (v) => { draft.audience = v; paintBar(); } });
  const traces = tracesField({ value: draft.ai_traces, existing: true, onchange: (v) => { draft.ai_traces = v; paintBar(); } });
  const delivery = deliveryField({ value: draft.delivery, existing: true, branch: data.projects.get(id)?.default_branch, onchange: (v) => { draft.delivery = v; paintBar(); } });

  // A server without the setting sends no value for it.
  const known = data.projects.get(id);
  const isolation = known && known.isolated !== undefined
    ? isolationField({ value: draft.isolation, onchange: (v) => { draft.isolation = v; paintAccounts(); paintBar(); } }) : null;
  const push = known && known.auto_push && known.github_repo
    ? toggle(autoPushes(draft.auto_push), (on) => { draft.auto_push = on ? 'on' : 'off'; paintBar(); }, 'Push commits automatically') : null;

  const repoHint = h('span');
  const repoBtn = button('', { size: 'sm', onclick: () => openRepository(data.projects.get(id)) });
  function paintRepo() {
    const p = data.projects.get(id);
    if (!p) return;
    repoHint.textContent = p.github_repo ? `${p.github_repo}, default branch ${p.default_branch || 'main'}` : 'Not linked. The project is only on this server, without pull requests.';
    repoBtn.textContent = p.github_repo ? 'Change…' : 'Link…';
  }

  // Matters only where the project's agent may not work unattended.
  const standIn = known && known.stand_in ? standInField({ value: draft.stand_in, onchange: (v) => { draft.stand_in = v; paintBar(); } }) : null;

  const err = h('div');
  const status = h('span', { class: 'small muted grow' });
  const discard = button('Discard', { kind: 'ghost', onclick: () => { draft = { ...base }; err.replaceChildren(); paintAll(); } });
  const save = h('button', { class: 'btn btn-primary', type: 'submit' }, icon('check'), 'Save changes');
  function paintBar() {
    const n = Object.keys(changedFields(base, draft)).length;
    save.disabled = !n;
    discard.hidden = !n;
    status.textContent = n ? (n === 1 ? '1 unsaved change' : `${n} unsaved changes`) : 'Everything is saved.';
  }
  function paintAll() {
    if (nameIn.value.trim() !== draft.name) nameIn.value = draft.name;
    agentSeg.set(draft.default_agent);
    paintAccounts();
    audience?.set(draft.audience);
    traces?.set(draft.ai_traces);
    delivery?.set(draft.delivery);
    standIn?.set(draft.stand_in);
    standIn?.paint(draft.default_agent);
    isolation?.set(draft.isolation);
    if (push) push.input.checked = autoPushes(draft.auto_push);
    paintBar();
  }

  const form = h('form', { class: 'project-settings', novalidate: true });
  form.addEventListener('submit', (e) => {
    e.preventDefault();
    busy(save, async () => {
      const fields = changedFields(base, draft);
      if (!Object.keys(fields).length) return;
      if ('name' in fields && !fields.name) { nameIn.focus(); throw new Error('Give the project a name.'); }
      // The subscription below takes the answer in as the new saved state.
      data.projects.upsert(await api.projects.update(id, patchBody(fields)));
      toast('Project settings saved.', { tone: 'ok' });
    }, err);
  });

  const group = (title, hint, ...kids) => {
    const sec = section(title);
    if (hint) sec.append(h('p', { class: 'small muted rule-lead' }, hint));
    sec.append(...kids.filter(Boolean));
    return sec;
  };
  const removeBtn = button('Delete…', { kind: 'danger-quiet', icon: 'trash', onclick: () => busy(removeBtn, async () => {
    if (await deleteProject(data.projects.get(id))) ctx.navigate('/projects', { replace: true });
  }) });
  const access = shareSetting(s, 'project', id, () => data.projects.get(id)?.name || 'the project');
  render(form,
    group('General', null, h('div', { class: 'card project-general' },
      field('Name', nameIn),
      h('div', { class: 'field' }, h('span', { class: 'field-label' }, 'Default agent'), agentSeg, h('span', { class: 'field-hint' }, 'New sessions start with this agent unless you pick another.')),
      h('div', { class: 'field' }, h('span', { class: 'field-label' }, 'Account'), accountHost))),
    isolation ? group('Isolation', null, isolation) : null,
    access ? group('Access', null, h('div', { class: 'card' }, access)) : null,
    group('Who decides what is delivered', null, trustSetting(s, id)),
    audience ? group('Who is this project for', 'The profile changes how agents write and maintain the code: testing depth, comments, structure, documentation and what done means.', audience) : null,
    delivery ? group('How finished work reaches the repository', 'What happens when a session ships its commits.', delivery) : null,
    group('Checks before delivery', 'Commands that have to pass on one of your machines before a session delivers.', projectChecks(s, id)),
    standIn,
    group('GitHub', null, h('div', { class: 'card' }, setting('Repository', repoHint, can('projects.create') ? repoBtn : null), push ? setting('Push commits automatically',
      'After each turn, what the agent committed goes to the session\'s own branch, never to the default branch. While the session\'s pull request is open, only the agent\'s own update of it moves the branch.', push) : null)),
    traces ? group('AI traces', 'Whether the repository and GitHub may show that agents did the work.', traces) : null,
    isolation ? group('Delete', null, h('div', { class: 'card' }, setting('Delete project', 'Deletes everything Raincall has about it, here and on your machines. The repository on GitHub stays.', removeBtn))) : null,
    // The error sits in the bar, which stays in view however long the form is.
    h('div', { class: 'project-save' }, err, h('div', { class: 'project-save-row' }, status, discard, save)));
  render(panel, form);

  s.on(data.projects, () => {
    const p = data.projects.get(id);
    if (!p) return;
    paintRepo();
    const next = settingsOf(p);
    if (!Object.keys(changedFields(base, next)).length) return;
    draft = rebase(draft, base, next);
    base = next;
    paintAll();
  });
  const accountsChanged = () => { paintAccounts(); isolation?.paint(); };
  s.on(data.accounts, accountsChanged);
  s.on(data.stateOf('accounts'), accountsChanged);
  data.need('accounts').catch(() => {});
  paintRepo();
  paintAll();
}

// ------------------------------------------------------------- repository

/** Asks for the GitHub repository a project is linked to from now on. */
function openRepository(p) {
  if (!p) return null;
  const linked = !!p.github_repo;
  return sheet({ title: linked ? 'Change the repository' : 'Link a repository' }, (close) => {
    const input = h('input', { class: 'input mono', type: 'text', required: true, placeholder: 'owner/name', autocomplete: 'off', autocapitalize: 'off', spellcheck: 'false', autofocus: true });
    const err = h('div');
    const ok = h('button', { class: 'btn btn-primary', type: 'button', onclick: () => form.requestSubmit() });
    // A repository that exists already is for those who see everything.
    let create = !seesAll();
    const existing = h('div', null,
      h('p', { class: 'small muted repo-lead' }, 'What happens depends on what is in it:'),
      h('ul', { class: 'small muted repo-cases' },
        h('li', null, h('b', null, 'The same history'), ' (renamed, moved or forked): the link changes, sessions go on and push there. Commits that are only here are pushed to its default branch. If it has commits of its own as well, nothing is changed and you are told which.'),
        h('li', null, h('b', null, 'Empty'), ': the default branch is pushed to it first.'),
        h('li', null, h('b', null, 'Another history'), linked
          ? ': it replaces the project\'s code here. All sessions must be closed first; the old copy stays on the server.'
          : ', even if only a README or a licence: nothing is changed, because this project\'s code exists only here. Use an empty repository or a new one.')));
    const fresh = h('p', { class: 'small muted repo-lead' }, 'It is created on GitHub, private, and the default branch is pushed to it.');
    const paint = () => {
      existing.hidden = create;
      fresh.hidden = !create;
      ok.textContent = create ? 'Create repository' : linked ? 'Change repository' : 'Link repository';
    };
    const owner = data.meta.value?.github_owners?.[0];
    const suggested = owner ? `${owner}/${p.slug}` : '';
    const which = segmented([{ value: 'existing', label: 'Existing repository' }, { value: 'new', label: 'New private repository' }], create ? 'new' : 'existing', (v) => {
      create = v === 'new';
      if (create && !input.value.trim()) input.value = suggested;
      else if (!create && input.value === suggested) input.value = '';
      err.replaceChildren();
      paint();
    }, { label: 'Which repository', block: true });
    const form = h('form', { novalidate: true },
      githubMissingNote('a project cannot be linked to a repository', () => close()),
      linked ? h('p', { class: 'repo-now' }, 'Now linked to ', h('code', null, p.github_repo), '.') : null,
      seesAll() ? h('div', { class: 'field' }, which) : h('p', { class: 'field-hint' }, 'To link a repository that is on GitHub already, ask an administrator or maintainer.'),
      field('GitHub repository', input),
      existing, fresh,
      linked ? note('The old repository and its pull requests stay as they are.') : null,
      err);
    form.addEventListener('submit', (e) => {
      e.preventDefault();
      busy(ok, async () => {
        const repo = input.value.trim().replace(/^(https?:\/\/|git@)github\.com[/:]/i, '').replace(/(\.git)?\/?$/, '');
        if (!repo) { input.focus(); throw new Error('Enter the repository as owner/name.'); }
        const next = await (create ? api.projects.createRepository(p.id, repo) : api.projects.setRepository(p.id, repo));
        data.projects.upsert(next);
        toast(create ? `Created ${next.github_repo} and linked it.` : `Linked to ${next.github_repo}.`, { tone: 'ok' });
        close(true);
      }, err);
    });
    if (create) input.value = suggested;
    paint();
    return { body: form, foot: [button('Cancel', { kind: 'ghost', onclick: () => close() }), ok] };
  });
}
