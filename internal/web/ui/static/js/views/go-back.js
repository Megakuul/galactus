// Going back to an earlier state of a project's code: pick one, see what that
// undoes, do it. It is a new commit; data is not touched, which is said here,
// with the backup beside it.

import { h, icon, mount as render } from '../core/dom.js';
import * as api from '../core/api.js';
import * as data from '../core/data.js';
import { can } from '../core/me.js';
import { plural, shortCommit, isZeroTime } from '../lib/format.js';
import { sheet, button, busy, errorBox, note, pill, skeleton, timeEl, toast, toastError } from '../ui/kit.js';
import { clusterPath } from './deploy/shared.js';

const PAGE = 30;

const line = (st) => [h('div', { class: 'row-title' }, st.subject || 'No title'),
  h('div', { class: 'row-sub' }, h('span', { class: 'mono' }, shortCommit(st.commit)), ' · ', timeEl(st.at), ' · ', st.author, st.delivered ? [' ', pill('delivered', 'ok', { dot: false })] : null)];

export function openGoBack(project) {
  return sheet({ title: 'Go back to an earlier state' }, (close) => {
    const body = h('div', { class: 'go-back' });
    const foot = h('div', { class: 'go-back-foot' });
    let states = null;
    let more = true;
    const load = () => api.projects.states(project.id, { before: states ? states[states.length - 1].commit : '', limit: PAGE }).then((list) => {
      states = [...(states || []), ...list];
      more = list.length === PAGE;
    });

    function pick() {
      const older = button('Show older ones', { size: 'sm', kind: 'ghost', icon: 'history', onclick: () => busy(older, async () => { await load(); pick(); }) });
      render(body, h('p', { class: 'muted' }, 'Pick how the code should be again. Nothing is deleted: Galactus adds a new commit, and you can go forward again the same way.'),
        states.some((st) => st.delivered) ? h('p', { class: 'muted small' }, 'Galactus delivered those marked “delivered” exactly as they are. Others can be steps in between, without what was made elsewhere at that time.') : null,
        states.length < 2 ? h('p', null, 'There is no earlier state yet.') : null,
        h('div', { class: 'list boxed' }, states.map((st, i) => (i === 0
          ? h('div', { class: 'row' }, h('div', { class: 'row-body' }, line(st)), h('span', { class: 'xs faint' }, 'now'))
          : h('button', { class: 'row', type: 'button', onclick: () => look(st) }, h('div', { class: 'row-body' }, line(st)), icon('chevron-right'))))),
        more ? older : null);
      render(foot);
    }

    async function look(st) {
      render(body, skeleton({ rows: 5 }));
      render(foot);
      try {
        show(await api.projects.lookBack(project.id, st.commit));
      } catch (err) {
        render(body, errorBox(err, () => look(st)));
        render(foot, button('Other state', { onclick: pick }));
      }
    }

    function show(plan) {
      const go = button(plan.pull_request ? 'Open the pull request' : 'Go back', { kind: 'primary', icon: 'history', disabled: !plan.files });
      go.addEventListener('click', () => busy(go, async () => {
        try {
          const d = await api.projects.goBack(project.id, plan.to.commit, plan.tip.commit);
          close(d);
          toast(d.pr ? `Pull request #${d.pr.number} is open. The code goes back when you merge it.` : `The code is as it was: ${plan.to.subject}`, { tone: 'ok' });
        } catch (err) {
          if (err.status !== 409) { toastError(err); return; }
          // Something new was delivered meanwhile: show what that changes.
          toastError(err);
          states = null;
          await load();
          await look(plan.to);
        }
      }));
      render(body,
        h('div', null, h('h3', { class: 'section-title' }, 'Back to'), h('div', { class: 'list boxed' }, h('div', { class: 'row' }, h('div', { class: 'row-body' }, line(plan.to))))),
        !plan.files ? h('p', null, 'The code is like that already.') : h('div', null, h('h3', { class: 'section-title' }, `Undoes ${plural(plan.count, 'change')} in ${plural(plan.files, 'file')}`),
          h('div', { class: 'list boxed' }, plan.undone.map((u) => h('div', { class: 'row' }, h('div', { class: 'row-body' }, line(u)))),
            plan.count > plan.undone.length ? h('div', { class: 'row muted small' }, `and ${plan.count - plan.undone.length} earlier`) : null)),
        note(h('div', null, h('b', null, 'Only the code goes back, no data. '),
          'What the application has stored, such as its database and uploaded files, stays as it is now. The older code may not understand data that a newer version has changed.'), { tone: 'warning', icon: 'database' }),
        dataBox(project, plan.pull_request),
        h('p', { class: 'muted small' }, 'Open sessions keep their work.'));
      render(foot, button('Other state', { onclick: pick }), go);
    }

    render(body, skeleton({ rows: 6 }));
    const start = () => load().then(pick).catch((err) => render(body, errorBox(err, start)));
    start();
    return { body, foot };
  });
}

/** Where the project runs, with its last backup and the button for one more. */
function dataBox(project, pullRequest) {
  const box = h('div', { class: 'go-back', hidden: true });
  if (!can('instance.manage')) return box;
  data.need('clusters', 'deployments').then(() => {
    const runs = data.clusters.value.filter((c) => data.deployments.value.some((d) => d.project_id === project.id && d.cluster_id === c.id));
    box.hidden = !runs.length;
    render(box, runs.map((c) => {
      const el = h('div', { class: 'card' });
      paint(c, el);
      return el;
    }));
  }).catch((err) => {
    box.hidden = false;
    render(box, errorBox(err, null, 'Where the project runs could not be read'));
  });
  return box;

  function paint(c, el) {
    const title = h('div', { class: 'card-title' }, `Runs on ${c.name}`);
    const when = `The older code is deployed there by itself ${pullRequest ? 'once the pull request is merged' : 'afterwards'}.`;
    render(el, title, h('p', { class: 'small muted' }, when, ' Checking backups…'));
    api.deploy.backups(project.id, c.id).then((b) => {
      const st = b && b.status;
      if (!st || !st.configured) {
        render(el, title, h('p', { class: 'small muted' }, when, ' No backups of its data are set up.', can('settings.manage') ? [' ', h('a', { href: '/settings#backups' }, 'Set them up')] : null));
        return;
      }
      const now = button('Back up now', { size: 'sm', icon: 'database' });
      now.addEventListener('click', () => busy(now, async () => { await api.deploy.backupNow(project.id, c.id); toast('Backup taken.', { tone: 'ok' }); paint(c, el); }));
      render(el, title, h('p', { class: 'small muted' }, when, ' ', isZeroTime(st.last_success) ? 'There is no backup of its data yet.' : ['Last backup of its data ', timeEl(st.last_success), '.']),
        h('div', { class: 'card-foot' }, now, button('Restore data…', { size: 'sm', kind: 'ghost', href: clusterPath(c.id) })));
    }).catch(() => render(el, title, h('p', { class: 'small muted' }, when, ' Its backups could not be read.')));
  }
}
