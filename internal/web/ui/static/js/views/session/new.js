// A session that does not exist yet. It opens as the agent's own window: the
// conversation area holds the choices (project, agent, model and effort,
// account), the message box sits where it always sits, and the first message
// starts the session and turns this window into it. Picking several projects
// or agents starts one session for each combination from the same message.

import { h, icon, mount, isTouch } from '../../core/dom.js';
import * as api from '../../core/api.js';
import * as data from '../../core/data.js';
import * as prefs from '../../core/prefs.js';
import { can } from '../../core/me.js';
import { scope } from '../../core/store.js';
import { agentLabel, agentShort, fmtCountdown, plural, debounce } from '../../lib/format.js';
import { toast, avatar, note, empty, button, errMsg, skeleton, tag } from '../../ui/kit.js';
import { allowsAccount } from '../../lib/project.js';
import { canWork, needsLogin } from '../../lib/usage.js';
import { attachments, dropZone, ideaFiles } from '../../ui/attach.js';
import { mayStartEarly } from '../idea-after.js';
import { accountPicker, loginButton } from './handoff.js';
import { projectMark } from '../../ui/project-icon.js';

/** Where the unsent first message is kept (prefs.drafts). */
const DRAFT = 'new';
/** What is attached to it while the window is not open; lost with the page. null: not known, ask the idea. */
let draftFiles = null;

/**
 * Opens the window for a new session.
 * @param {{projectID?: string, agent?: string, prompt?: string, files?: Array, ideaID?: string}} [init]
 *   projectID '' leaves the choice of the project to the user; files as attachments().take() gives them
 */
export function openNewSession(init = {}, ctx) {
  if (init.prompt) {
    prefs.drafts.set(DRAFT, init.prompt);
    draftFiles = init.files || [];
  }
  const q = new URLSearchParams();
  if (init.projectID !== undefined) q.set('project', init.projectID);
  if (init.agent) q.set('agent', init.agent);
  if (init.ideaID) q.set('idea', init.ideaID);
  const qs = q.toString();
  ctx.navigate(`/sessions/new${qs ? `?${qs}` : ''}`);
}

/** What the browser remembers of the last start: {project, agent, models: {agent: id}, efforts: {agent: level}}. */
function remembered() {
  const v = prefs.ui.get('new', {}) || {};
  return { project: v.project || '', agent: v.agent || '', models: v.models || {}, efforts: v.efforts || {} };
}

/**
 * Mounts the window into `root`. Returns {dispose()}.
 * @param {{project?: string, agent?: string, idea?: string}} query
 * @param {{back?: string}} opts back: where the phone's back arrow goes
 */
export function mountDraft(root, query = {}, ctx, opts = {}) {
  const s = scope();
  ctx.setTitle('New session');

  const mark = h('span', { class: 'sess-mark' });
  const subEl = h('div', { class: 'sess-sub truncate' }, 'Starts with your first message');
  const header = h('header', { class: 'sess-head' },
    h('a', { class: 'icon-btn sess-back', href: opts.back || '/sessions', aria: { label: 'Back to sessions' } }, icon('chevron-left')),
    mark,
    h('div', { class: 'grow sess-heading' }, h('h1', { class: 'sess-title truncate' }, query.idea ? 'New session from an idea' : 'New session'), subEl));
  const setup = h('div', { class: 'draft' }, skeleton({ rows: 5 }));
  const body = h('div', { class: 'sess-body' }, h('div', { class: 'draft-scroll' }, setup));

  const input = h('textarea', { class: 'composer-input', rows: 1, placeholder: 'What should the agent do? Be as specific as you would be with a colleague.', aria: { label: 'First message to the agent' }, enterkeyhint: isTouch() ? 'enter' : 'send' });
  const sendBtn = h('button', { class: 'composer-send composer-start', type: 'submit', title: 'Start the session (Ctrl+Enter)', dataset: { sound: 'none' } }, h('span', null, 'Start'), icon('send'));
  const summary = h('span', { class: 'composer-hint xs faint truncate' });
  const files = attachments({ onchange: () => paintSend() });
  files.pasteFrom(input);
  const errEl = h('div', { class: 'composer-banner', hidden: true });
  const form = h('form', { class: 'composer-box' }, files.el,
    h('div', { class: 'composer-field' }, input),
    h('div', { class: 'composer-bar draft-bar' }, files.button, files.input, summary, h('span', { class: 'grow' }), sendBtn));
  const composer = h('div', { class: 'composer' }, errEl, form);

  const page = h('div', { class: 'sess' }, h('section', { class: 'sess-main' }, header, body, composer));
  dropZone(page, files.add);
  mount(root, page);

  input.value = prefs.drafts.get(DRAFT) || '';
  const fit = () => {
    input.style.height = 'auto';
    const max = Math.min(280, Math.round(window.innerHeight * 0.4));
    input.style.height = `${Math.min(input.scrollHeight, max)}px`;
    input.style.overflowY = input.scrollHeight > max ? 'auto' : 'hidden';
  };
  const saveDraft = debounce(() => prefs.drafts.set(DRAFT, input.value), 300);
  s.add(() => saveDraft.flush?.());

  let starting = false;
  // What still keeps the chosen sessions from starting: {text, at} or null.
  let blocked = () => ({ text: 'The projects and accounts are still loading.' });
  let submit = async () => {};
  // The button stays usable and says what is missing: greyed out it looked as
  // if no session could be started at all.
  const missing = () => blocked()
    || (files.pending() ? { text: 'A file is still uploading. Start when it is there.' } : null)
    || (input.value.trim() || files.refs().length ? null : { text: 'Write what the agent should do, then start.', at: input });
  let said = '';
  const paintSend = () => {
    sendBtn.disabled = starting;
    // What was missing goes away once it is there; an error stays.
    if (said && missing()?.text !== said) { said = ''; errEl.hidden = true; }
  };
  const given = draftFiles;
  draftFiles = null;
  if (given) files.put(given);
  else if (query.idea) data.need('ideas').then(() => { const idea = data.ideas.get(query.idea); if (s.alive && idea) files.put(ideaFiles(idea)); }).catch(() => {});
  // Unless another draft was opened from this one.
  s.add(() => { draftFiles ??= files.take(); });
  input.addEventListener('input', () => { fit(); saveDraft(); paintSend(); });
  input.addEventListener('keydown', (e) => {
    if (e.key !== 'Enter' || e.isComposing) return;
    // As in a running session: a hardware keyboard sends with Enter, a touch
    // keyboard makes a new line, Ctrl/Cmd+Enter always sends.
    if (e.ctrlKey || e.metaKey || (!e.shiftKey && !isTouch())) { e.preventDefault(); form.requestSubmit(); }
  });
  form.addEventListener('submit', async (e) => {
    e.preventDefault();
    if (starting) return;
    const lack = missing();
    if (lack) {
      said = lack.text;
      errEl.hidden = false;
      mount(errEl, note(said, { icon: 'info' }));
      if (lack.at === input) input.focus();
      else lack.at?.scrollIntoView({ block: 'center', behavior: 'smooth' });
      return;
    }
    starting = true;
    paintSend();
    errEl.hidden = true;
    try {
      await submit(input.value.trim());
    } catch (err) {
      errEl.hidden = false;
      mount(errEl, note(errMsg(err), { tone: 'danger', icon: 'alert' }));
    } finally {
      starting = false;
      paintSend();
    }
  });
  requestAnimationFrame(fit);
  if (!isTouch()) input.focus();

  Promise.all([data.need('projects', 'accounts', 'meta'), data.needUsed()]).then(() => { if (s.alive) build(); }).catch((err) => {
    if (!s.alive) return;
    blocked = () => ({ text: 'The projects and accounts could not be loaded. Reload the page to try again.', at: setup });
    mount(setup, note(`The projects and accounts could not be loaded: ${errMsg(err)}`, { tone: 'danger', icon: 'alert' }));
  });

  function build() {
    const projects = data.workable();
    if (!projects.length && !can('projects.create')) {
      blocked = () => ({ text: 'Nothing is shared with you to work in, so no session can start yet.', at: setup });
      mount(setup, empty('projects', 'No project to work in', 'Nothing is shared with you to work in. The owner of a project or an administrator can change that.', null, { compact: true }));
      return;
    }
    if (!projects.length) {
      blocked = () => ({ text: 'Create a project first. A session works on one.', at: setup });
      mount(setup, empty('projects', 'No project yet', 'A session works on a project. Create one first.', button('Projects', { href: '/projects', kind: 'primary' }), { compact: true }));
      return;
    }
    const providers = data.providers();
    const last = remembered();
    // What belongs to no project yet must not start in one nobody chose.
    const unchosen = query.project === '' && projects.length > 1;
    const pickedProjects = new Set(unchosen ? [] : [projects.find((p) => p.id === (query.project || last.project))?.id || projects[0].id]);
    const firstProject = () => data.projects.get([...pickedProjects][0]);
    const startAgent = [query.agent, firstProject()?.default_agent, last.agent].find((a) => a && providers.includes(a)) || providers[0];
    const pickedAgents = new Set([startAgent]);
    let agentTouched = !!query.agent;
    // Per agent, so that switching between agents keeps each one's choice.
    const models = { ...last.models };
    const efforts = { ...last.efforts };
    let account = '';
    let showEarlier = false;

    const title = h('input', { class: 'input', type: 'text', maxlength: '120', placeholder: 'Optional; taken from the message otherwise', aria: { label: 'Title' } });
    const projectChips = h('div', { class: 'chips', role: 'group', aria: { label: 'Projects' } });
    const agentOpts = h('div', { class: 'agent-opts', role: 'group', aria: { label: 'Agents' } });
    const loginHost = h('div', { class: 'agent-logins' });
    const modelHost = h('div', { class: 'draft-models' });
    const effortHost = h('div');
    const accountHost = h('div');
    const several = h('p', { class: 'small muted draft-several' });

    const one = () => (pickedAgents.size === 1 ? [...pickedAgents][0] : null);
    const combos = () => [...pickedProjects].flatMap((p) => [...pickedAgents].map((a) => ({ project: p, agent: a })));
    // Isolated projects take only some accounts.
    const usableIn = (projectID, a) => allowsAccount(data.projects.get(projectID), a.id);
    const accountsOf = (agent) => data.accounts.value.filter((x) => x.provider === agent && [...pickedProjects].every((p) => usableIn(p, x)));
    const section = (label, hint, ...content) => h('section', { class: 'draft-sec' },
      h('div', { class: 'draft-sec-head' }, h('h2', { class: 'label' }, label), hint ? h('span', { class: 'xs faint' }, hint) : null), content);

    function paintProjects() {
      mount(projectChips, projects.map((p) => {
        const b = h('button', { class: 'chip project-pick', type: 'button', aria: { pressed: String(pickedProjects.has(p.id)) } }, projectMark(p, { size: 20 }), h('span', { class: 'truncate' }, p.name), h('span', { class: 'project-pick-check' }, icon('check')));
        b.addEventListener('click', (e) => {
          // A plain click switches the project; with Shift or Ctrl it joins
          // or leaves the selection.
          if (e.shiftKey || e.ctrlKey || e.metaKey) {
            if (pickedProjects.has(p.id)) { if (pickedProjects.size > 1) pickedProjects.delete(p.id); } else pickedProjects.add(p.id);
          } else { pickedProjects.clear(); pickedProjects.add(p.id); }
          // Follow the project's default agent until the user chose one.
          if (!agentTouched && pickedProjects.size === 1 && providers.includes(firstProject().default_agent)) { pickedAgents.clear(); pickedAgents.add(firstProject().default_agent); }
          paint();
        });
        return b;
      }));
    }

    function paintAgents() {
      mount(agentOpts, providers.map((a) => {
        const accts = accountsOf(a);
        const usable = accts.filter((x) => canWork(x, Date.now(), models[a] || ''));
        const plans = [...new Set(accts.map((x) => x.info && x.info.plan).filter(Boolean))];
        const b = h('button', { class: 'agent-opt', type: 'button', aria: { pressed: String(pickedAgents.has(a)) } }, avatar(a),
          h('div', { class: 'grow' }, h('div', { class: 'agent-opt-name' }, agentLabel(a)),
            h('div', { class: 'xs', dataset: { tone: usable.length ? '' : 'warn' } },
              accts.length ? `${usable.length} of ${plural(accts.length, 'account')} free${plans.length ? ` · ${plans.join(', ')}` : ''}` : 'No account yet')),
          h('span', { class: 'pick-check' }, icon('check')));
        b.addEventListener('click', (e) => {
          agentTouched = true;
          if (e.shiftKey || e.ctrlKey || e.metaKey) {
            if (pickedAgents.has(a)) { if (pickedAgents.size > 1) pickedAgents.delete(a); } else pickedAgents.add(a);
          } else { pickedAgents.clear(); pickedAgents.add(a); }
          paint();
        });
        return b;
      }));
      mount(loginHost, data.accounts.value.filter((x) => pickedAgents.has(x.provider) && needsLogin(x)).map((x) => note(
        h('span', { class: 'hstack' }, h('span', { class: 'grow' }, 'The ', agentLabel(x.provider), ' account ', h('b', null, x.label), ' needs a login and gets no work until then.'), loginButton(x)),
        { tone: 'warning', icon: 'key' })));
    }

    function modelItem(agent, m, value, label) {
      const on = (models[agent] || '') === value;
      const b = h('button', { class: 'pick-item model-item', type: 'button', role: 'radio', aria: { checked: String(on) } },
        h('div', { class: 'grow' },
          h('div', { class: 'pick-title' }, label || m.name || m.id, m.default ? tag('CLI default') : null),
          h('div', { class: 'pick-sub' }, h('span', { class: 'mono' }, m.resolved || m.id), m.description ? ` · ${m.description}` : '')),
        h('span', { class: 'pick-check' }, icon('check')));
      b.addEventListener('click', () => {
        models[agent] = value;
        // An effort the new model does not take would be refused by the CLI.
        if (efforts[agent] && !data.modelEfforts(agent, value, account).includes(efforts[agent])) efforts[agent] = '';
        paint();
      });
      return b;
    }

    function paintModels() {
      const agent = one();
      if (!agent) { mount(modelHost, note('With several agents each session uses its agent\'s default model and the account with the most usage left.')); return; }
      const cat = data.modelCatalog(agent, account);
      const chosen = models[agent] || '';
      if (!cat.length) {
        // Nothing read from the CLI yet: the name goes to the CLI as typed.
        const free = h('input', { class: 'input mono', type: 'text', maxlength: '100', placeholder: 'CLI default', autocapitalize: 'off', spellcheck: 'false', aria: { label: 'Model' } });
        free.value = chosen;
        free.addEventListener('input', () => { models[agent] = free.value.trim(); paintSummary(); });
        const accts = data.accounts.value.filter((x) => x.provider === agent);
        mount(modelHost, free, h('p', { class: 'field-hint' },
          accts.length ? ['The models of ', agentShort(agent), ' have not been read from its CLI yet. Open ', h('a', { href: '/accounts' }, 'Accounts'), ' and choose Check now, or type a model name.']
            : ['The models appear here once an account is logged in.']));
        return;
      }
      const current = cat.filter((m) => !m.legacy);
      const earlier = cat.filter((m) => m.legacy);
      const known = !chosen || cat.some((m) => m.id === chosen);
      // The CLI's own "default" entry is the choice "say nothing", which is
      // what an empty model means everywhere else.
      const item = (m) => (m.default ? modelItem(agent, m, '') : modelItem(agent, m, m.id));
      const rows = current.some((m) => m.default) ? current.map(item) : [modelItem(agent, { id: 'CLI default', description: 'Whatever the CLI picks for this account' }, '', 'CLI default'), ...current.map(item)];
      const open = showEarlier || earlier.some((m) => m.id === chosen) || !known;
      const custom = h('input', { class: 'input mono', type: 'text', maxlength: '100', placeholder: 'Another model name, passed to the CLI as typed', autocapitalize: 'off', spellcheck: 'false', aria: { label: 'Another model' } });
      custom.value = known ? '' : chosen;
      custom.addEventListener('input', () => { models[agent] = custom.value.trim(); paintEffort(); paintSummary(); });
      const more = h('details', { class: 'newsess-more', open },
        h('summary', null, icon('chevron-right', { cls: 'twist' }), earlier.length ? `Earlier models (${earlier.length}) and other names` : 'Another model name'),
        earlier.length ? h('div', { class: 'pick-grid', role: 'radiogroup', aria: { label: 'Earlier models' } }, earlier.map(item)) : null,
        custom);
      more.addEventListener('toggle', () => { showEarlier = more.open; });
      mount(modelHost, h('div', { class: 'pick-grid', role: 'radiogroup', aria: { label: 'Model' } }, rows), more);
    }

    function paintEffort() {
      const agent = one();
      const list = agent ? data.modelEfforts(agent, models[agent] || '', account) : [];
      if (!agent || !list.length) { mount(effortHost, h('p', { class: 'field-hint' }, agent ? 'This model has no effort setting.' : 'Each agent uses its default.')); return; }
      const chip = (value, label) => {
        const b = h('button', { class: 'chip', type: 'button', role: 'radio', aria: { checked: String((efforts[agent] || '') === value) } }, label);
        b.addEventListener('click', () => { efforts[agent] = value; paintEffort(); paintSummary(); });
        return b;
      };
      mount(effortHost, h('div', { class: 'chips', role: 'radiogroup', aria: { label: 'Effort' } }, chip('', 'CLI default'), list.map((e) => chip(e, e))));
    }

    function paintAccount() {
      const agent = one();
      if (!agent) { account = ''; mount(accountHost, h('p', { class: 'field-hint' }, 'Each session gets the account with the most usage left.')); return; }
      const accts = accountsOf(agent);
      if (!accts.some((x) => x.id === account)) account = '';
      mount(accountHost, accts.length
        ? accountPicker(accts, { value: account, model: models[agent] || '', auto: 'The account with the most usage left', onchange: (id) => { account = id; paintModels(); paintEffort(); paintSummary(); } })
        : note([...pickedProjects].some((p) => data.projects.get(p)?.isolated) ? `None of the project's accounts is a ${agentLabel(agent)} account: the project is isolated.` : ['No ', agentLabel(agent), ' account is ', can('accounts.add') ? ['registered. ', h('a', { href: '/accounts' }, 'Add one'), ' before starting.'] : 'shared with you. Ask an administrator for one.'], { tone: 'warning', icon: 'alert' }));
    }

    function paintSummary() {
      const agent = one();
      const n = combos().length;
      mount(mark, avatar(agent || [...pickedAgents][0]));
      const names = pickedProjects.size ? [...pickedProjects].map((p) => data.projectName(p)) : ['Choose a project'];
      const parts = [names.length > 2 ? plural(names.length, 'project') : names.join(' + '), [...pickedAgents].map(agentShort).join(' + ')];
      if (agent) {
        parts.push(models[agent] ? data.modelName(agent, models[agent]) : 'default model');
        if (efforts[agent]) parts.push(`${efforts[agent]} effort`);
      }
      summary.textContent = parts.join(' · ');
      subEl.textContent = !n ? 'Choose the project first' : n > 1 ? `Starts ${n} sessions with your first message` : 'Starts with your first message';
      sendBtn.title = n > 1 ? `Start ${n} sessions (Ctrl+Enter)` : 'Start the session (Ctrl+Enter)';
      sendBtn.firstChild.textContent = n > 1 ? `Start ${n}` : 'Start';
      several.textContent = n > 1 ? `${plural(pickedProjects.size, 'project')} × ${plural(pickedAgents.size, 'agent')}: ${n} sessions run in parallel from the same message, each on its own branch.` : '';
      several.hidden = n < 2;
      paintSend();
    }

    function paint() { paintProjects(); paintAgents(); paintAccount(); paintModels(); paintEffort(); paintSummary(); }

    blocked = () => {
      if (!pickedProjects.size) return { text: 'Choose the project first.', at: projectChips };
      const c = combos().find((x) => !data.accounts.value.some((a) => a.provider === x.agent && usableIn(x.project, a)));
      if (!c) return null;
      return { text: `${data.projectName(c.project)} has no ${agentLabel(c.agent)} account to work with. Choose another agent or add an account.`, at: agentOpts };
    };
    submit = async (text) => {
      if (query.idea && !(await mayStartEarly(query.idea))) return;
      const agent = one();
      const list = combos();
      const model = agent ? (models[agent] || '') : '';
      const effort = agent ? (efforts[agent] || '') : '';
      const body = (c) => ({ project_id: c.project, agent: c.agent, account_id: account, title: title.value.trim(), prompt: text, files: files.refs(), model, effort });
      // Starting through the idea marks it as started; one session does.
      const results = await Promise.allSettled(list.map((c, i) => (query.idea && i === 0
        ? api.ideas.start(query.idea, { ...body(c), early: true })
        : api.sessions.start(body(c)))));
      const started = results.filter((r) => r.status === 'fulfilled').map((r) => r.value);
      const failed = results.map((r, i) => ({ r, c: list[i] })).filter((x) => x.r.status === 'rejected');
      for (const sess of started) data.sessions.upsert(sess);
      if (started.length) {
        prefs.ui.set('new', { project: list[0].project, agent: list[0].agent, models, efforts });
        saveDraft.cancel?.();
        prefs.drafts.set(DRAFT, '');
        input.value = '';
        files.clear();
      }
      if (failed.length) {
        const lines = failed.map(({ r, c }) => {
          const until = r.reason && r.reason.until ? ` (an account frees up in ${fmtCountdown(r.reason.until) || 'a moment'})` : '';
          return `${data.projectName(c.project)} · ${agentLabel(c.agent)}: ${errMsg(r.reason)}${until}`;
        });
        if (!started.length) throw new Error(lines.join('\n'));
        toast({ title: `${failed.length} of ${list.length} could not start`, body: lines.join(' — ') }, { tone: 'danger' });
      }
      // This window becomes the session: Back does not return to the draft.
      if (started.length === 1) ctx.navigate(`/sessions/${started[0].id}`, { replace: true });
      else { toast(`${started.length} sessions started.`, { tone: 'ok' }); ctx.navigate('/sessions', { replace: true }); }
    };

    mount(setup,
      section('Project', !isTouch() && projects.length > 1 ? 'Shift-click to run the same message in several' : '', projectChips),
      section('Agent', !isTouch() && providers.length > 1 ? 'Shift-click to compare several' : '', agentOpts, loginHost),
      section('Model', 'As the agent\'s CLI lists them for your accounts', modelHost),
      section('Effort', '', effortHost),
      h('details', { class: 'newsess-more' },
        h('summary', null, icon('chevron-right', { cls: 'twist' }), 'Account and title'),
        section('Account', '', accountHost),
        section('Title', '', title)),
      several);
    paint();
    // Accounts change while the window is open: a check finishes, a limit lifts.
    s.on(data.accounts, () => { paintAgents(); paintAccount(); paintModels(); paintEffort(); paintSummary(); });
  }

  return { dispose: () => s.dispose() };
}
