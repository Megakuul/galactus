// Projects: one card each with its live status.

import { h, mount as render, reconcile } from '../core/dom.js';
import * as api from '../core/api.js';
import * as data from '../core/data.js';
import { can, level, mayManage, seesAll, shares } from '../core/me.js';
import { ownerTag } from '../ui/share.js';
import { scope } from '../core/store.js';
import { patchBody } from '../lib/project.js';
import { agentLabel, atWork, plural, STATE_LABEL, stateTone } from '../lib/format.js';
import { githubMissingNote } from './integrations.js';
import { audienceField, tracesField, deliveryField, isolationField, deleteProject, projectBadges, badgeSig, hasProjectSettings } from './project-settings.js';
import { openImport } from './move-project.js';
import { projectMark } from '../ui/project-icon.js';
import { avatar, timeEl, gate, skeleton, empty, errMsg, button, busy, sheet, field, segmented, toggle, setting, pageHead, pill, tag, toast, pullToRefresh, note } from '../ui/kit.js';

export function openCreateProject(ctx) {
  // The two rule choices are cards with a sentence each: they need the room.
  return sheet({ title: 'New project', size: hasProjectSettings() ? 'wide' : undefined }, (close) => {
    const name = h('input', { class: 'input', type: 'text', required: true, maxlength: '80', placeholder: 'Orbit Notes', autofocus: true });
    const repo = h('input', { class: 'input mono', type: 'text', placeholder: 'owner/name', autocapitalize: 'off', spellcheck: 'false' });
    let createRemote = false;
    let agent = data.providers()[0];
    const remote = toggle(false, (on) => { createRemote = on; repo.disabled = on; if (on) { repo.value = ''; imports(); } ownerField.hidden = !on || owners.length < 2; }, 'Create a private GitHub repository');
    // Whose account the new repository goes to, where there is a choice.
    const owners = data.meta.value?.github_owners || [];
    const owner = h('select', { class: 'input' }, owners.map((o) => h('option', { value: o }, o)));
    const ownerField = field('Owner of the new repository', owner);
    ownerField.hidden = true;
    // Only for a repository that exists: a new one is made with its files.
    let writeMemory = true;
    const memoryRow = h('div', { class: 'list boxed form-box', hidden: true }, setting('Let a first session write the project memory',
      'It reads the code and the documents and writes those of the IDEA, REQUIREMENTS, STATUS and DECISIONS files that are missing. It changes no other file. If all are there, none is started. Uses allowance like any session.',
      toggle(writeMemory, (on) => { writeMemory = on; }, 'Let a first session write the project memory')));
    const imports = () => { memoryRow.hidden = !repo.value.trim(); };
    repo.addEventListener('input', imports);
    const err = h('div');
    const ok = h('button', { class: 'btn btn-primary', type: 'button' }, 'Create project');
    // Left alone, both are sent empty and the server applies its defaults,
    // which are the cards shown as chosen.
    let audience = '';
    let traces = '';
    const audienceEl = audienceField({ value: audience, onchange: (v) => { audience = v; } });
    const tracesEl = tracesField({ value: traces, onchange: (v) => { traces = v; } });
    let delivery = '';
    const deliveryEl = deliveryField({ value: delivery, onchange: (v) => { delivery = v; } });
    let isolation = '';
    const isolationEl = isolationField({ value: isolation, onchange: (v) => { isolation = v; } });
    const form = h('form', null,
      h('div', { class: 'hstack gap-1 small muted form-box' }, 'Is it in another Galactus?', button('Import it', { size: 'sm', kind: 'ghost', icon: 'upload', onclick: () => { close(); openImport(ctx); } })),
      field('Name', name),
      githubMissingNote('a project cannot be linked to a repository or get a new one', () => close()),
      seesAll() ? field('Existing GitHub repository', repo, 'Optional. Cloned and kept in sync; an empty one gets the project\'s first files. How finished work gets there is chosen below.')
        : h('p', { class: 'field-hint' }, 'For a repository that is on GitHub already, ask an administrator or maintainer to create the project and share it with you to work in.'),
      memoryRow,
      h('div', { class: 'list boxed form-box' }, setting('Create a new private repository', owners.length > 1 ? 'On GitHub, under one of the linked accounts.' : 'On GitHub, under the account Galactus is linked to.', remote)),
      ownerField,
      h('div', { class: 'field' }, h('span', { class: 'field-label' }, 'Default agent'), segmented(data.providers().map((p) => ({ value: p, label: agentLabel(p) })), agent, (v) => { agent = v; }, { label: 'Default agent', block: true })),
      isolationEl,
      audienceEl ? h('div', { class: 'field' }, h('span', { class: 'field-label' }, 'Who is this project for'), audienceEl) : null,
      deliveryEl ? h('div', { class: 'field' }, h('span', { class: 'field-label' }, 'How finished work reaches the repository'), deliveryEl) : null,
      tracesEl ? h('div', { class: 'field' }, h('span', { class: 'field-label' }, 'AI traces'), tracesEl) : null,
      audienceEl || tracesEl || deliveryEl ? h('p', { class: 'field-hint rule-later' }, 'You can change this later in the project’s settings.') : null,
      note('The project gets IDEA, REQUIREMENTS, STATUS and DECISIONS files that every agent reads and keeps current.'),
      err);
    const submit = () => busy(ok, async () => {
      if (!name.value.trim()) throw new Error('Give the project a name.');
      if (repo.value.trim() && !/^[\w.-]+\/[\w.-]+$/.test(repo.value.trim())) throw new Error('The repository is written as owner/name.');
      const body = { name: name.value.trim(), github_repo: repo.value.trim(), create_remote: createRemote, default_agent: agent };
      if (createRemote && owners.length > 1) body.github_owner = owner.value;
      if (audienceEl && audience) body.audience = audience;
      if (tracesEl && traces) body.ai_traces = traces;
      if (deliveryEl && delivery) body.delivery = delivery;
      if (isolation) Object.assign(body, patchBody({ isolation }));
      const p = await api.projects.create(body);
      data.projects.upsert(p);
      // That it is mine is only in the shares.
      await data.refresh('shares');
      let done = `${p.name} created.`;
      if (body.github_repo && writeMemory) {
        try {
          const { session } = await api.projects.writeMemory(p.id);
          data.sessions.upsert(session);
          done = `${p.name} created. A session is writing its memory.`;
        } catch (e) {
          // 409: it has all the files. Otherwise its page offers it again.
          if (e.status !== 409) toast(`The session that writes the project memory could not start: ${errMsg(e)}`, { tone: 'warning' });
        }
      }
      close();
      toast(done, { tone: 'ok' });
      ctx.navigate(`/projects/${p.id}`);
    }, err);
    form.addEventListener('submit', (e) => { e.preventDefault(); submit(); });
    ok.addEventListener('click', submit);
    return { body: form, foot: [h('button', { class: 'btn btn-ghost', type: 'button', onclick: () => close() }, 'Cancel'), ok] };
  });
}

/** The archived projects, to delete them. */
function openArchived() {
  return sheet({ title: 'Archived projects' }, () => {
    const host = h('div', { class: 'card' });
    const paint = () => {
      const list = data.projects.value.filter((p) => p.archived);
      render(host, list.length ? list.map((p) => {
        const b = button('Delete…', { size: 'sm', kind: 'danger-quiet', icon: 'trash', onclick: () => busy(b, async () => { if (await deleteProject(p)) paint(); }) });
        return setting(p.name, p.github_repo || 'Not on GitHub', mayManage('project', p.id) ? b : null);
      }) : h('p', { class: 'small muted' }, 'No project is archived.'));
    };
    paint();
    return { body: host };
  });
}

function cardFor(p) {
  return h('a', { class: 'card project-card', href: `/projects/${p.id}` },
    h('div', { class: 'card-head' }, h('span', { class: 'project-mark' }), h('div', { class: 'grow', style: { 'min-width': '0' } }, h('div', { class: 'card-title truncate' }), h('div', { class: 'card-sub mono truncate project-repo' })), h('span', { class: 'project-agent' })),
    h('div', { class: 'project-status' }),
    h('div', { class: 'project-rules' }),
    h('div', { class: 'card-foot project-foot' }));
}

function paintCard(el, p) {
  const sessions = data.sessions.value.filter((s) => s.project_id === p.id);
  const live = sessions.filter((s) => !data.finished.value.sessions.has(s.id));
  const running = live.filter(atWork).length;
  const asked = data.questions.value.filter((q) => q.project_id === p.id);
  const questions = asked.filter((q) => !data.forName(q.for)).length;
  const theirs = asked.length - questions;
  const trouble = live.filter((s) => s.state === 'failed' || s.state === 'limited').length;
  const ideas = data.waitingIdeas(p.id).length;
  const used = data.used.value.get(p.id);
  const last = live.reduce((t, s) => (s.updated_at > t ? s.updated_at : t), '');
  const deps = new Map();
  for (const d of data.deployments.value) if (d.project_id === p.id && !deps.has(d.cluster_id)) deps.set(d.cluster_id, d);
  const whose = ownerTag('project', p.id);
  const sig = [p.name, p.github_repo, p.default_agent, running, questions, theirs, trouble, ideas, last, used, live.length, [...deps.values()].map((d) => d.id + d.state).join(), badgeSig(p), p.icon, level('project', p.id), whose && whose.textContent].join('|');
  if (el.dataset.sig === sig) return;
  el.dataset.sig = sig;
  // Under which rules agents work here: audience profile and AI traces.
  const rules = el.querySelector('.project-rules');
  render(rules, whose, level('project', p.id) === 'read' ? tag('view only', { icon: 'eye', title: 'You can look at its sessions but not steer them' }) : null, projectBadges(p));
  rules.hidden = !rules.firstChild;
  render(el.querySelector('.project-mark'), projectMark(p, { size: 40 }));
  el.querySelector('.card-title').textContent = p.name;
  el.querySelector('.project-repo').textContent = p.github_repo || 'not linked to GitHub';
  render(el.querySelector('.project-agent'), avatar(p.default_agent, { small: true, live: running > 0, label: true }));
  const facts = [];
  if (questions) facts.push(pill(plural(questions, 'question'), 'attention'));
  if (theirs) facts.push(pill(`${plural(theirs, 'question')} for others`, 'muted'));
  if (running) facts.push(pill(`${running} working`, 'live'));
  if (trouble) facts.push(pill(`${trouble} stuck`, 'danger'));
  if (!asked.length && !running && !trouble) facts.push(h('span', { class: 'small muted' }, live.length ? [`${plural(live.length, 'session')} idle, last active `, timeEl(last)] : 'No open sessions'));
  render(el.querySelector('.project-status'), facts);
  render(el.querySelector('.project-foot'),
    [...deps.values()].slice(0, 3).map((d) => tag(`${data.clusterName(d.cluster_id)}: ${(STATE_LABEL[d.state] || d.state).toLowerCase()}`, { icon: 'rocket', tone: stateTone(d.state) === 'muted' ? null : stateTone(d.state) })),
    ideas ? tag(plural(ideas, 'idea'), { icon: 'bulb' }) : null,
    h('span', { class: 'grow' }), // What the cards are sorted by.
    h('span', { class: 'xs faint', title: used ? 'When you last had to do with it, whatever agents did since' : null }, used ? 'used ' : 'created ', timeEl(used || p.created_at)));
}

export function mount(root, params, ctx) {
  const s = scope();
  ctx.setTitle('Projects');
  const host = h('div');
  const page = h('div', { class: 'page' }, h('div', { class: 'page-inner' },
    pageHead('Projects', { sub: 'Each project keeps its idea, requirements, status and decisions in its repository.', actions: can('projects.create') ? button('New project', { kind: 'primary', icon: 'plus', onclick: () => openCreateProject(ctx) }) : null }),
    host));
  render(root, page);
  pullToRefresh(page, () => data.refresh('projects', 'sessions', 'questions', 'ideas', 'deployments'));

  let grid = null;
  const archived = button('', { size: 'sm', kind: 'ghost', icon: 'archive', onclick: openArchived });
  page.firstChild.append(h('div', { class: 'hstack gap-1' }, can('projects.create') ? button('Import a project', { size: 'sm', kind: 'ghost', icon: 'upload', onclick: () => openImport(ctx) }) : null, archived));
  const paint = () => {
    if (!grid) return;
    const old = data.projects.value.filter((p) => p.archived).length;
    archived.hidden = !old;
    archived.lastChild.textContent = `${old} archived`;
    const list = data.recentProjects();
    if (!list.length) {
      if (!can('projects.create')) {
        render(host, empty('projects', 'Nothing is shared with you yet', 'Projects appear here as soon as their owner or an administrator shares them with you.'));
        return;
      }
      render(host, empty('projects', 'No project yet. Yes, you can.', 'A project is a repository with its memory files. Create one, then start an agent on it. One that is in another Galactus can be imported, below.', button('New project', { kind: 'primary', icon: 'plus', onclick: () => openCreateProject(ctx) })));
      return;
    }
    if (!grid.isConnected) render(host, grid);
    reconcile(grid, list, (p) => p.id, cardFor, paintCard);
    for (const el of grid.children) { const p = data.projects.get(el.dataset.key); if (p) paintCard(el, p); }
  };
  gate(s, host, data.stateOf('projects'), {
    loading: () => skeleton({ cards: 6 }),
    retry: () => data.refresh('projects'),
    content: () => { grid = h('div', { class: 'grid wide-cards' }); paint(); },
  });
  data.need('projects').catch(() => {});
  // The cards' live status; a failure here only leaves the counts out.
  data.need('sessions', 'questions', 'ideas', 'deployments', 'clusters', 'users', 'shares').catch(() => {});
  data.needFinished().catch(() => {});
  let timer = null;
  const soon = () => { if (!timer) timer = setTimeout(() => { timer = null; paint(); }, 300); };
  for (const c of [data.projects, data.sessions, data.finished, data.questions, data.ideas, data.deployments, data.clusters, data.meta, shares, data.users, data.used]) s.on(c, soon);
  s.add(() => clearTimeout(timer));

  return { dispose: () => s.dispose() };
}
