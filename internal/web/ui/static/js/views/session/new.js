// Starting sessions: project, agent, model and effort, account, and the
// prompt. Picking several projects or agents starts one session for each
// combination from the same prompt.

import { h, icon, mount } from '../../core/dom.js';
import * as api from '../../core/api.js';
import * as data from '../../core/data.js';
import * as prefs from '../../core/prefs.js';
import { agentLabel, fmtCountdown, plural } from '../../lib/format.js';
import { sheet, busy, toast, avatar, field, note, autoGrow, errMsg, empty, button } from '../../ui/kit.js';
import { accountPicker } from './handoff.js';

/**
 * @param {{projectID?: string, agent?: string, prompt?: string, ideaID?: string}} [init]
 */
export function openNewSession(init = {}, ctx) {
  const loading = data.need('projects', 'accounts', 'meta').catch(() => {});
  return sheet({ title: init.ideaID ? 'Start a session from this idea' : 'New session', size: 'wide', focus: false }, (close) => {
    const host = h('div', { class: 'newsess' }, h('div', { class: 'pane-empty' }, h('span', { class: 'spinner' })));
    const err = h('div');
    const ok = h('button', { class: 'btn btn-primary', type: 'submit', form: 'newsess-form', disabled: true }, icon('play'), 'Start session');
    loading.then(() => build());

    function build() {
      const projects = data.projects.value.filter((p) => !p.archived);
      if (!projects.length) {
        mount(host, empty('projects', 'No project yet', 'A session works on a project. Create one first.', button('Projects', { href: '/projects', kind: 'primary' }), { compact: true }));
        return;
      }
      const providers = data.providers();
      const last = prefs.ui.get('new', {});
      const pickedProjects = new Set([projects.find((p) => p.id === (init.projectID || last.project))?.id || projects[0].id]);
      const firstProject = () => data.projects.get([...pickedProjects][0]);
      const pickedAgents = new Set([init.agent && providers.includes(init.agent) ? init.agent : firstProject()?.default_agent && providers.includes(firstProject().default_agent) ? firstProject().default_agent : providers[0]]);
      let account = '';
      let agentTouched = !!init.agent;

      const prompt = h('textarea', { class: 'textarea newsess-prompt', rows: 4, placeholder: 'What should the agent do? Be as specific as you would be with a colleague.', aria: { label: 'Prompt' } });
      prompt.value = init.prompt || '';
      autoGrow(prompt, 320);
      const title = h('input', { class: 'input', type: 'text', maxlength: '120', placeholder: 'Optional; taken from the prompt otherwise' });
      const model = h('input', { class: 'input mono', type: 'text', maxlength: '100', placeholder: 'CLI default', autocapitalize: 'off', spellcheck: 'false' });
      const effort = h('input', { class: 'input mono', type: 'text', maxlength: '100', placeholder: 'CLI default', autocapitalize: 'off', spellcheck: 'false' });
      const modelHints = h('div', { class: 'chips hints' });
      const effortHints = h('div', { class: 'chips hints' });
      const projectChips = h('div', { class: 'chips', role: 'group', aria: { label: 'Projects' } });
      const agentChips = h('div', { class: 'agent-opts', role: 'group', aria: { label: 'Agents' } });
      const accountHost = h('div');
      const summary = h('p', { class: 'small muted newsess-sum' });

      const combos = () => [...pickedProjects].flatMap((p) => [...pickedAgents].map((a) => ({ project: p, agent: a })));

      const paintProjects = () => mount(projectChips, projects.map((p) => {
        const b = h('button', { class: 'chip', type: 'button', aria: { pressed: String(pickedProjects.has(p.id)) } }, icon('projects'), h('span', { class: 'truncate' }, p.name));
        b.addEventListener('click', () => {
          if (pickedProjects.has(p.id)) { if (pickedProjects.size > 1) pickedProjects.delete(p.id); } else pickedProjects.add(p.id);
          // Follow the project's default agent until the user chose one.
          if (!agentTouched && pickedProjects.size === 1 && providers.includes(firstProject().default_agent)) { pickedAgents.clear(); pickedAgents.add(firstProject().default_agent); paintAgents(); }
          paintProjects(); paintRest();
        });
        return b;
      }));

      const paintAgents = () => mount(agentChips, providers.map((a) => {
        const accts = data.accounts.value.filter((x) => x.provider === a);
        const usable = accts.filter((x) => !x.disabled && !(fmtCountdown(x.usage && x.usage.limited_until)));
        const b = h('button', { class: 'agent-opt', type: 'button', aria: { pressed: String(pickedAgents.has(a)) } }, avatar(a),
          h('div', { class: 'grow' }, h('div', { class: 'agent-opt-name' }, agentLabel(a)),
            h('div', { class: 'xs', dataset: { tone: usable.length ? '' : 'warn' } }, accts.length ? `${usable.length} of ${plural(accts.length, 'account')} free` : 'No account yet')),
          h('span', { class: 'pick-check' }, icon('check')));
        b.addEventListener('click', () => {
          agentTouched = true;
          if (pickedAgents.has(a)) { if (pickedAgents.size > 1) pickedAgents.delete(a); } else pickedAgents.add(a);
          paintAgents(); paintRest();
        });
        return b;
      }));

      const hintChips = (box, input, values) => mount(box, values.map((v) => {
        const b = h('button', { class: 'chip', type: 'button', aria: { pressed: String(input.value === v) } }, v);
        b.addEventListener('click', () => { input.value = input.value === v ? '' : v; paintRest(); });
        return b;
      }));

      function paintRest() {
        const one = pickedAgents.size === 1 ? [...pickedAgents][0] : null;
        // Model, effort and account belong to one provider; with several
        // agents each uses its own defaults.
        model.disabled = effort.disabled = !one;
        if (!one) { model.value = ''; effort.value = ''; account = ''; }
        hintChips(modelHints, model, one ? data.modelHints(one) : []);
        hintChips(effortHints, effort, one ? data.effortHints(one) : []);
        if (one) {
          const accts = data.accounts.value.filter((x) => x.provider === one);
          if (!accts.some((x) => x.id === account)) account = '';
          mount(accountHost, accts.length
            ? accountPicker(accts, { value: account, auto: 'The account with the most usage left', onchange: (id) => { account = id; } })
            : note(['No ', agentLabel(one), ' account is registered. ', h('a', { href: '/accounts' }, 'Add one'), ' before starting.'], { tone: 'warning', icon: 'alert' }));
        } else {
          mount(accountHost, note('With several agents each session uses its agent\'s default model and the account with the most usage left.'));
        }
        const n = combos().length;
        ok.disabled = !prompt.value.trim();
        ok.lastChild.textContent = n > 1 ? `Start ${n} sessions` : 'Start session';
        summary.textContent = n > 1 ? `${pickedProjects.size > 1 ? plural(pickedProjects.size, 'project') : '1 project'} × ${plural(pickedAgents.size, 'agent')}: ${n} sessions run in parallel from the same prompt, each on its own branch.` : '';
      }
      prompt.addEventListener('input', () => { ok.disabled = !prompt.value.trim(); });

      const form = h('form', { id: 'newsess-form' },
        field('Prompt', prompt),
        h('div', { class: 'field' }, h('span', { class: 'field-label' }, 'Project'), projectChips, h('span', { class: 'field-hint' }, 'Pick more than one to run the same prompt in each.')),
        h('div', { class: 'field' }, h('span', { class: 'field-label' }, 'Agent'), agentChips),
        h('details', { class: 'newsess-more', open: !!(last.model || last.effort) },
          h('summary', null, icon('chevron-right', { cls: 'twist' }), 'Model, effort, account, title'),
          h('div', { class: 'field-row' }, h('div', null, field('Model', model), modelHints), h('div', null, field('Effort', effort), effortHints)),
          h('div', { class: 'field' }, h('span', { class: 'field-label' }, 'Account'), accountHost),
          field('Title', title)),
        summary, err);

      form.addEventListener('submit', (e) => {
        e.preventDefault();
        if (!prompt.value.trim()) return;
        busy(ok, async () => {
          const list = combos();
          const body = (c) => ({ project_id: c.project, agent: c.agent, account_id: account, title: title.value.trim(), prompt: prompt.value.trim(), model: model.value.trim(), effort: effort.value.trim() });
          // Starting through the idea marks it as started, but that route only
          // takes the project: with any other choice the session is started
          // directly and the idea stays in the list.
          const plain = !account && !title.value.trim() && !model.value.trim() && !effort.value.trim();
          const results = await Promise.allSettled(list.map((c, i) => (init.ideaID && i === 0 && plain && c.agent === (data.projects.get(c.project)?.default_agent || c.agent)
            ? api.ideas.start(init.ideaID, { project_id: c.project })
            : api.sessions.start(body(c)))));
          const started = results.filter((r) => r.status === 'fulfilled').map((r) => r.value);
          const failed = results.map((r, i) => ({ r, c: list[i] })).filter((x) => x.r.status === 'rejected');
          for (const sess of started) data.sessions.upsert(sess);
          if (started.length) prefs.ui.set('new', { project: list[0].project, model: model.value.trim(), effort: effort.value.trim() });
          if (failed.length) {
            const lines = failed.map(({ r, c }) => {
              const until = r.reason && r.reason.until ? ` (an account frees up in ${fmtCountdown(r.reason.until) || 'a moment'})` : '';
              return `${data.projectName(c.project)} · ${agentLabel(c.agent)}: ${errMsg(r.reason)}${until}`;
            });
            if (!started.length) throw new Error(lines.join('\n'));
            toast({ title: `${failed.length} of ${list.length} could not start`, body: lines.join(' — ') }, { tone: 'danger' });
          }
          close(started);
          if (started.length === 1) ctx.navigate(`/sessions/${started[0].id}`);
          else { toast(`${started.length} sessions started.`, { tone: 'ok' }); ctx.navigate('/sessions'); }
        }, err);
      });

      mount(host, form);
      paintProjects(); paintAgents(); paintRest();
      model.value = last.model && pickedAgents.size === 1 ? last.model : '';
      effort.value = last.effort && pickedAgents.size === 1 ? last.effort : '';
      model.addEventListener('input', paintRest);
      effort.addEventListener('input', paintRest);
      paintRest();
      if (!init.prompt) prompt.focus();
    }
    return { body: host, foot: [h('button', { class: 'btn btn-ghost', type: 'button', onclick: () => close() }, 'Cancel'), ok] };
  });
}
