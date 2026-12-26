// Taking a project to another Galactus: saving it as a file, and making a
// project from such a file.

import { h, icon, mount as render } from '../core/dom.js';
import * as api from '../core/api.js';
import * as data from '../core/data.js';
import { seesAll } from '../core/me.js';
import { plural } from '../lib/format.js';
import { readExport, staysBehind } from '../lib/move.js';
import { isolationOf, isolatedTo } from '../lib/project.js';
import { isolationField } from './project-settings.js';
import { sheet, button, busy, errorBox, field, note, setting, skeleton, timeEl, toast, toggle } from '../ui/kit.js';

const points = (list) => h('ul', { class: 'move-list' }, list.map((t) => h('li', null, t)));

export function openExport(project) {
  return sheet({ title: `Export ${project.name}` }, (close) => {
    const body = h('div', { class: 'go-back' });
    const foot = h('div', { class: 'go-back-foot' });
    const load = async () => {
      render(body, skeleton({ rows: 5 }));
      render(foot);
      try {
        const look = await api.projects.exportLook(project.id);
        const unsaved = (look.unsaved || []).length > 0;
        render(body,
          h('p', { class: 'muted' }, 'The project as one file, to import it in another Galactus. Nothing changes here.'),
          h('div', null, h('h3', { class: 'section-title' }, 'In the file'),
            points(['The code with its whole history and all branches', 'The settings', `${plural(look.ideas, 'idea')} and ${plural(look.questions, 'open question')}, with what is attached`])),
          h('div', null, h('h3', { class: 'section-title' }, 'Not in it'), points(staysBehind(look))),
          unsaved ? note('To take uncommitted files along, let the sessions commit them first.', { tone: 'warning', icon: 'alert' }) : null,
          note('Archive the project here once it runs over there. Otherwise both work on it.'),
          h('p', { class: 'muted small' }, 'Whoever has the file can read the code. It is not encrypted.'));
        render(foot, button('Cancel', { kind: 'ghost', onclick: () => close() }),
          h('a', { class: 'btn btn-primary', href: api.projects.exportURL(project.id), download: '', onclick: () => { toast('The file is being put together. The download starts by itself.'); setTimeout(close, 0); } }, icon('download'), 'Save the file'));
      } catch (err) {
        render(body, errorBox(err, load));
      }
    };
    load();
    return { body, foot };
  });
}

export function openImport(ctx) {
  return sheet({ title: 'Import a project' }, (close) => {
    const body = h('div', { class: 'go-back' });
    const err = h('div');
    const input = h('input', { type: 'file', accept: '.tar', hidden: true, onchange: () => { const f = input.files[0]; input.value = ''; if (f) look(f); } });
    const choose = (label, kind) => button(label, { kind, icon: 'attach', onclick: () => input.click() });
    const foot = h('div', { class: 'go-back-foot' });

    function start(problem) {
      render(body, h('p', { class: 'muted' }, 'Choose the file another Galactus saved: open the project there, then its menu, then “Export…”. It becomes a new project, nothing that is here changes.'),
        h('div', null, choose('Choose the file', 'primary')), problem ? errorBox(problem) : null, input);
      render(foot);
    }

    async function look(file) {
      let m;
      try { m = await readExport(file); } catch (e) { start(e); return; }
      const name = h('input', { class: 'input', type: 'text', maxlength: '80', value: m.name });
      let link = false;
      let begin = false;
      let isolation = isolationOf(true, []);
      if (m.isolated) data.need('accounts').then(() => only.paint()).catch(() => {});
      const only = m.isolated ? isolationField({ value: isolation, onchange: (v) => { isolation = v; } }) : null;
      const go = button('Import', { kind: 'primary' });
      go.addEventListener('click', () => busy(go, async () => {
        const accounts = m.isolated ? isolatedTo(isolation) || [] : [];
        if (!name.value.trim()) throw new Error('Give the project a name.');
        if (m.isolated && !accounts.length) throw new Error('Choose which accounts may work on it.');
        const done = await api.projects.import(file, { name: name.value.trim(), link, start: begin, accounts });
        data.projects.upsert(done.project);
        await Promise.allSettled([data.refresh('shares'), data.refresh('ideas'), data.refresh('questions')]);
        finished(done);
      }, err));
      const rows = [
        m.repo && seesAll() ? setting(`Link it to ${m.repo}`, 'The GitHub repository it had. Only after the old Galactus has stopped working on it.', toggle(false, (on) => { link = on; }, `Link it to ${m.repo}`)) : null,
        m.waiting ? setting('Let ideas start by themselves', `${plural(m.waiting, 'idea')} could start on ${m.waiting === 1 ? 'its' : 'their'} own over there. If you leave this off, they are kept for later here.`, toggle(false, (on) => { begin = on; }, 'Let ideas start by themselves')) : null,
      ].filter(Boolean);
      render(err);
      render(body,
        h('div', null, h('h3', { class: 'section-title' }, 'In the file'), points([`The code, with ${plural(m.branches, 'branch', 'branches')}`, `${plural(m.ideas, 'idea')} and ${plural(m.questions, 'open question')}`]),
          m.at ? h('p', { class: 'muted small' }, 'Saved ', timeEl(m.at)) : null),
        field('Name', name), only, rows.length ? h('div', { class: 'list boxed form-box' }, rows) : null, err, input);
      render(foot, choose('Other file', 'ghost'), go);
    }

    function finished(done) {
      const open = () => { close(); ctx.navigate(`/projects/${done.project.id}`); };
      if (!done.notes.length) { toast(`${done.project.name} is here, with ${plural(done.ideas, 'idea')} and ${plural(done.questions, 'question')}.`, { tone: 'ok' }); open(); return; }
      render(body, h('p', null, `${done.project.name} is here, with ${plural(done.ideas, 'idea')} and ${plural(done.questions, 'question')}.`),
        h('div', null, h('h3', { class: 'section-title' }, 'Good to know'), points(done.notes)));
      render(foot, button('Open the project', { kind: 'primary', onclick: open }));
    }

    start();
    return { body, foot };
  });
}
