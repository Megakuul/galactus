// The secrets of a project in a cluster: names, and fields to enter values.
// What is entered goes to the server and never comes back.

import { h, mount, uid } from '../../core/dom.js';
import * as api from '../../core/api.js';
import * as data from '../../core/data.js';
import { sheet, confirm, busy, button, iconButton, note, pill, timeEl, toast } from '../../ui/kit.js';
import { secretsOf, secretUsers, secretNameProblem, secretValue } from '../../lib/secrets.js';
import { checkedField, passkeyHint, textInput } from './shared.js';

const and = (names) => (names.length > 1 ? `${names.slice(0, -1).join(', ')} and ${names.at(-1)}` : names[0]);

/** A field for a value of one or more lines. */
const valueInput = (name) => h('textarea', { class: 'textarea mono dp-secret-in', rows: 2, spellcheck: 'false', autocomplete: 'off', autocapitalize: 'off', autocorrect: 'off', 'aria-label': `Value of ${name}`, placeholder: 'Paste the value' });

/**
 * Shows the secrets of a project and lets the user enter, replace and delete
 * them. With `missing`, a deployment waits for these names: the promise is
 * true once they are entered.
 */
export function openSecrets({ projectID, clusterID, missing = [] }) {
  const cluster = () => data.clusters.get(clusterID);
  const project = data.projectName(projectID);
  const waits = missing.length > 0;
  return sheet({ title: `Secrets of ${project}` }, (close) => {
    const formID = uid('secrets');
    const list = h('div');
    const drafts = new Map(); // name -> checked field, of those being entered
    const added = []; // {el, name, value, nameField, valueField}
    const addHost = h('div', { class: 'dp-form' });
    const err = h('div');
    const go = h('button', { class: 'btn btn-primary', type: 'submit', form: formID }, waits ? 'Save and deploy' : 'Save');

    const enter = (name) => {
      const input = valueInput(name);
      const f = checkedField('Value', input);
      input.addEventListener('input', () => f.setError(''));
      f.input = input;
      drafts.set(name, f);
      return f;
    };
    const remove = async (x, btn) => {
      const used = secretUsers(cluster(), projectID, x.name);
      const ok = x.missing || await confirm({
        title: `Delete ${x.name}?`,
        message: used.length ? `${and(used)} ${used.length > 1 ? 'restart' : 'restarts'} without it at once. This cannot be undone.` : 'The value is erased. This cannot be undone.',
        detail: passkeyHint(), confirmLabel: 'Delete', danger: true,
      });
      if (!ok) return;
      await busy(btn, async () => {
        await api.clusters.deleteSecret(clusterID, projectID, x.name);
        drafts.delete(x.name);
        await data.refresh('clusters');
        paint();
      }, err);
    };
    function paint() {
      const all = secretsOf(cluster(), projectID);
      for (const name of missing) if (!all.some((x) => x.name === name)) all.unshift({ name, missing: true });
      for (const x of all) if (x.missing && !drafts.has(x.name)) enter(x.name);
      mount(list, all.length ? h('div', { class: 'dp-deps' }, all.map((x) => {
        const used = secretUsers(cluster(), projectID, x.name);
        const draft = drafts.get(x.name);
        const swap = button(draft ? 'Keep' : 'Replace', { size: 'sm', onclick: () => { if (draft) drafts.delete(x.name); else enter(x.name); paint(); if (!draft) drafts.get(x.name).input.focus(); } });
        const bin = iconButton('trash', x.missing ? `Forget ${x.name}` : `Delete ${x.name}`, { small: true, onclick: () => remove(x, bin) });
        return h('div', { class: 'dp-dep' },
          h('div', { class: 'dp-dep-top' }, h('span', { class: 'dp-dep-name mono truncate grow' }, x.name), x.missing ? pill('needs a value', 'warning') : swap,
            bin),
          x.missing ? null : h('div', { class: 'dp-dep-meta' }, timeEl(x.set_at, { prefix: 'entered ' }), h('span', null, used.length ? `used by ${used.join(', ')}` : 'no service here gets it')),
          draft || null);
      })) : null);
    }
    const add = () => {
      const name = textInput({ class: 'input mono', placeholder: 'STRIPE_KEY', maxlength: 128 });
      const value = valueInput('the new secret');
      const row = { name, value, nameField: checkedField('Name', name, 'The environment variable the app reads.'), valueField: checkedField('Value', value) };
      name.addEventListener('input', () => row.nameField.setError(''));
      value.addEventListener('input', () => row.valueField.setError(''));
      row.el = h('div', { class: 'dp-deps' }, h('div', { class: 'dp-dep' }, row.nameField, row.valueField));
      added.push(row);
      addHost.append(row.el);
      return row;
    };
    const submit = (e) => {
      e.preventDefault();
      const values = {};
      let wrong = null;
      const bad = (f, input, msg) => { f.setError(msg); wrong ||= input; };
      for (const [name, f] of drafts) {
        const v = secretValue(f.input.value);
        const needed = waits && missing.includes(name);
        // One that nobody waits for may stay open for another day.
        if (v) values[name] = v; else if (needed || secretsOf(cluster(), projectID).some((x) => x.name === name && !x.missing)) bad(f, f.input, 'Enter the value.');
      }
      for (const row of added) {
        const name = row.name.value.trim();
        const v = secretValue(row.value.value);
        if (!name && !v) continue;
        const problem = secretNameProblem(name) || (name in values || secretsOf(cluster(), projectID).some((x) => x.name === name) ? `${name} is in the list already. Enter its value there.` : '');
        if (problem) bad(row.nameField, row.name, problem);
        if (!v) bad(row.valueField, row.value, 'Enter the value.');
        if (!problem && v) values[name] = v;
      }
      if (wrong) { wrong.focus(); return; }
      const names = Object.keys(values);
      if (!names.length) { close(false); return; }
      busy(go, async () => {
        await api.clusters.setSecrets(clusterID, projectID, values);
        // The values have no reason to stay in the page.
        for (const f of drafts.values()) f.input.value = '';
        for (const row of added) row.value.value = '';
        await data.refresh('clusters').catch(() => {});
        const used = [...new Set(names.flatMap((n) => secretUsers(cluster(), projectID, n)))];
        if (!waits) toast(used.length ? `Saved. ${and(used)} ${used.length > 1 ? 'restart' : 'restarts'} with ${names.length > 1 ? 'them' : 'it'}.` : 'Saved. The next deployment gets it.', { tone: 'ok' });
        close(true);
      }, err);
    };
    paint();
    if (!secretsOf(cluster(), projectID).length && !waits) add();
    return {
      body: h('form', { class: 'dp-form', id: formID, onsubmit: submit, novalidate: true },
        waits ? note(`${project} cannot run in ${data.clusterName(clusterID)} without ${and(missing)}. Enter ${missing.length > 1 ? 'them' : 'it'} and the deployment starts.`, { tone: 'warning', icon: 'key' }) : null,
        h('p', { class: 'muted small' }, `API keys and passwords that the app reads as environment variables in ${data.clusterName(clusterID)}. Only the running service gets a value; nobody can read it here again, and agents see only its name.`),
        list, addHost,
        h('div', null, button('Add a secret', { icon: 'plus', size: 'sm', onclick: () => add().name.focus() })),
        passkeyHint(), err),
      foot: [button('Cancel', { kind: 'ghost', onclick: () => close(false) }), go],
    };
  });
}
