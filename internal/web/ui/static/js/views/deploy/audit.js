// The audit log of one cluster: everything that was done there, and by whom.

import { h, icon, mount } from '../../core/dom.js';
import * as api from '../../core/api.js';
import * as data from '../../core/data.js';
import { scope } from '../../core/store.js';
import { sheet, iconButton, tag, toastError, timeEl, skeleton, empty } from '../../ui/kit.js';
import { auditActions, matchAudit, resultTone } from '../../lib/audit.js';
import { textInput, whoEl, loadError } from './shared.js';

const SHOWN = 200;
const ACTION_TONE = { deploy: 'accent', rollback: 'warning', restore: 'danger', backup: 'ok' };

function row(e) {
  const tone = resultTone(e.result);
  return h('div', { class: 'row dp-audit' },
    h('div', { class: 'dp-audit-top' }, tag(e.action || 'action', { tone: ACTION_TONE[e.action] }), whoEl(e.session_id, e.automatic),
      e.project_id ? h('span', { class: 'truncate faint' }, data.projectName(e.project_id)) : null, h('span', { class: 'row-meta' }, timeEl(e.time))),
    e.detail ? h('div', { class: 'dp-audit-detail' }, e.detail) : null,
    e.result ? h('div', { class: 'dp-audit-result', dataset: { tone } }, tone === 'danger' ? icon('alert-circle') : tone === 'ok' ? icon('check') : null, h('span', null, e.result)) : null);
}

export function openAudit(cluster) {
  const s = scope();
  return sheet({ title: `Audit log of ${cluster.name}`, size: 'wide', onClose: () => s.dispose() }, () => {
    const signal = s.abort();
    const filterIn = textInput({ type: 'search', placeholder: 'Filter by action, result, project…', aria: { label: 'Filter the audit log' } });
    const chips = h('div', { class: 'dp-chips', role: 'group', aria: { label: 'Action' } });
    const list = h('div');
    let action = '';
    let entries = null;
    const render = () => {
      if (!entries) return;
      const actions = auditActions(entries);
      if (!actions.includes(action)) action = '';
      mount(chips, actions.length > 1 ? ['', ...actions].map((a) => h('button', {
        class: 'chip', type: 'button', aria: { pressed: String(a === action) }, onclick: () => { action = a; render(); },
      }, a ? a[0].toUpperCase() + a.slice(1) : 'All')) : null);
      const shown = entries.filter((e) => matchAudit(e, action, filterIn.value, data.projectName(e.project_id)));
      if (!entries.length) mount(list, empty('shield', 'Nothing recorded yet', 'Every deployment, rollback, move, backup and restore in this cluster is listed here, with who did it.', null, { compact: true }));
      else if (!shown.length) mount(list, empty('filter', 'No entry matches', 'Change the filter to see more of the log.', null, { compact: true }));
      else mount(list, h('div', { class: 'list boxed' }, shown.map(row)));
    };
    const load = async () => {
      if (!entries) mount(list, skeleton({ rows: 4 }));
      try {
        const got = await api.clusters.audit(cluster.id, SHOWN, { signal });
        entries = got.sort((a, b) => String(b.time).localeCompare(String(a.time)));
        if (s.alive) render();
      } catch (err) {
        if (err.name === 'AbortError' || !s.alive) return;
        if (entries) toastError(err);
        else mount(list, loadError(err, load, 'The audit log could not be loaded'));
      }
    };
    filterIn.addEventListener('input', render);
    data.need('sessions').catch(() => {});
    load();
    return h('div', null, h('div', { class: 'dp-toolbar' }, filterIn, iconButton('refresh', 'Reload the audit log', { onclick: load }), chips), list);
  });
}
