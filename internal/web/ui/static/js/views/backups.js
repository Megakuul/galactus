// Settings > Backups: where Galactus itself and the data of projects are
// backed up to, whether that works, and the buttons to try it.
//
// Passwords and keys go one way, like the tokens in views/integrations.js.
// The exception is a new password, which the server tells once.

import { h, icon, mount as fill } from '../core/dom.js';
import * as api from '../core/api.js';
import * as data from '../core/data.js';
import { KINDS, SCHEDULES, backupState, recoveryGuide, trialView, keysFor, lastText, needsConfirmation, scheduleText, schemeOf } from '../lib/backups.js';
import { outputBlock } from '../ui/content.js';
import { isZeroTime } from '../lib/format.js';
import { busy, button, confirm, copyField, errorBox, field, note, pill, progress, section, select, setting, sheet, skeleton, timeEl, toast, toggle } from '../ui/kit.js';

const secretInput = (attrs) => h('input', { class: 'input mono', type: 'password', autocomplete: 'new-password', autocapitalize: 'off', autocorrect: 'off', spellcheck: 'false', maxlength: 4096, ...attrs });
const textInput = (attrs) => h('input', { class: 'input mono', type: 'text', autocomplete: 'off', autocapitalize: 'off', autocorrect: 'off', spellcheck: 'false', maxlength: 1024, ...attrs });

const busyNow = (b) => b.running || trialView(b)?.state === 'running';

export function backups(s) {
  const sec = section('Backups', { id: 'backups' });
  const body = h('div', { class: 'st-cards' });
  sec.append(
    h('p', { class: 'st-lead' }, 'Encrypted copies on a storage of yours, made with restic. Each backup needs a storage address of its own. Set here, it applies at once.'),
    body);

  let timer = null;
  s.add(() => clearTimeout(timer));
  const paint = (v) => {
    if (!s.alive) return;
    fill(body, v.backups.map((b) => card(b, paint)));
    clearTimeout(timer);
    // A backup runs on the server, which does not announce its end.
    if (v.backups.some(busyNow)) timer = setTimeout(() => s.alive && api.backups.get().then((x) => { paint(x); if (!x.backups.some(busyNow)) data.refresh('meta'); }).catch(() => {}), 2500);
  };
  const load = async () => {
    fill(body, h('div', { class: 'list boxed' }, skeleton({ rows: 3 })));
    try {
      paint(await api.backups.get());
    } catch (err) {
      if (!s.alive) return;
      fill(body, api.isMissing(err) ? note('This server does not offer backup settings in the console. They are in its configuration file.') : errorBox(err, load, 'The backups could not be loaded'));
    }
  };
  load();
  return sec;
}

function card(b, paint) {
  const k = KINDS[b.kind] || { title: b.kind, icon: 'database', text: '' };
  const st = backupState(b);
  const isSet = b.source !== 'none';
  const mine = b.source === 'console';
  const said = h('div');
  const err = h('div');
  const after = (res) => { data.refresh('meta'); paint(res); };

  const set = isSet ? button('Change', { icon: 'edit' }) : button('Set up', { kind: 'primary' });
  set.addEventListener('click', () => setup(b, after));
  const test = button('Test connection', { icon: 'link' });
  test.addEventListener('click', () => busy(test, async () => {
    fill(said);
    const r = await api.backups.test(b.kind);
    fill(said, note(r.message, r.ok ? { icon: 'check' } : { tone: 'danger', icon: 'alert' }));
  }, err));
  const run = button('Back up now', { icon: 'database', disabled: b.running || !b.enabled || needsConfirmation(b) || !!b.problem });
  run.addEventListener('click', () => busy(run, async () => { after(await api.backups.run(b.kind)); toast('The backup has started.', { tone: 'ok' }); }, err));
  const remove = button('Remove', { icon: 'trash', kind: 'danger-quiet' });
  remove.addEventListener('click', async () => {
    const ok = await confirm({ title: `Remove the backup settings of ${k.title.toLowerCase()}?`, message: 'Address, password and keys are deleted from this server and no more backups are made. What is on the storage stays there, but Galactus can no longer restore from it. To pause, switch the backup off instead.', confirmLabel: 'Remove settings', danger: true });
    if (ok) busy(remove, async () => { after(await api.backups.remove(b.kind)); toast('Backup settings removed.', { tone: 'ok' }); }, err);
  });

  const row = (name, value) => h('div', { class: 'st-kv' }, h('dt', { class: 'label' }, name), h('dd', null, value));
  return h('div', { class: 'card st-card', dataset: { backup: b.kind } },
    h('div', { class: 'card-head' }, h('span', { class: 'st-ic' }, icon(k.icon)), h('div', { class: 'card-title grow' }, k.title), pill(st.text, st.tone)),
    h('p', { class: 'card-sub' }, k.text),
    b.source === 'config' ? note(['Set in the NixOS configuration of the server (', h('span', { class: 'mono' }, b.set_in), '), so it can only be changed there.'], { icon: 'lock' }) : null,
    !isSet && b.unavailable ? note(b.unavailable, { tone: 'warning', icon: 'alert' }) : null,
    b.problem ? note(b.problem, { tone: 'danger', icon: 'alert' }) : null,
    needsConfirmation(b) ? note(['This backup does not run yet: nobody has confirmed that the recovery password is kept somewhere else. ',
      button('I have it', { size: 'sm', onclick: () => confirmKept(after) }), ' ',
      button('Make a new one', { size: 'sm', kind: 'ghost', onclick: (e) => busy(e.currentTarget, async () => change(b.kind, { enabled: b.enabled, repository: b.repository, schedule: b.schedule, new_password: true }, after), err) })], { tone: 'warning', icon: 'key' }) : null,
    isSet ? h('dl', { class: 'list boxed st-group st-kvs' },
      row('Storage', h('span', { class: 'mono' }, b.repository)),
      row('Schedule', b.enabled ? scheduleText(b.schedule) : 'Switched off'),
      row('Newest backup', isZeroTime(b.last_success) ? lastText(b) : timeEl(b.last_success)),
      b.keys?.length ? row('Access keys', h('span', { class: 'mono' }, b.keys.join(', '))) : null) : null,
    b.overdue && !b.problem ? note('This backup is overdue: the last one that succeeded is older than the schedule allows.', { tone: 'warning', icon: 'clock' }) : null,
    b.last_error ? note(['The last backup failed: ', b.last_error], { tone: 'danger', icon: 'alert' }) : null,
    b.warning ? note(b.warning, { tone: 'warning', icon: 'alert' }) : null,
    b.items?.length ? h('div', { class: 'list boxed' }, b.items.map(item)) : null,
    recovery(b, after),
    said, err,
    h('div', { class: 'st-card-foot' }, mine ? remove : null, isSet ? [test, run] : null, b.source === 'config' || b.unavailable ? null : set));
}

/** Whether Galactus could be set up again from its backup, and how. */
function recovery(b, after) {
  const t = trialView(b);
  if (!t) return null;
  const pills = { never: ['Not proven', 'warning'], running: ['Testing', 'accent'], ok: ['Proven', 'ok'], bad: ['Failed', 'danger'], open: ['Not proven', 'warning'] };
  return h('div', { class: 'list boxed st-recovery', dataset: { state: t.state }, role: 'status' },
    h('div', { class: 'row' }, h('div', { class: 'row-body' },
      h('div', { class: 'row-title' }, t.title), h('div', { class: 'row-sub' }, t.text),
      t.state === 'running' ? progress(t.fraction) : null), pill(...pills[t.state])),
    h('div', { class: 'st-recovery-foot' },
      button(t.state === 'never' || t.state === 'running' ? 'Test the recovery' : 'Test again', { icon: 'check', size: 'sm', kind: t.state === 'never' ? 'primary' : undefined, disabled: t.state === 'running' || b.running || needsConfirmation(b), onclick: () => openTrial(after) }),
      button('If this server is lost…', { icon: 'info', size: 'sm', kind: 'ghost', onclick: () => openGuide(b) })));
}

function openTrial(after) {
  sheet({ title: 'Test the recovery' }, (close) => {
    const err = h('div');
    const password = secretInput({ placeholder: 'Leave empty to use the one stored here' });
    const go = button('Start the test', { kind: 'primary' });
    go.addEventListener('click', () => busy(go, async () => {
      const res = await api.backups.tryRestore(password.value.trim());
      password.value = '';
      after(res);
      close();
    }, err));
    return {
      body: h('div', { class: 'vstack gap-3' },
        h('p', null, 'The newest backup is read to its end, as a restore would, and its database is opened. Nothing of the running Galactus is changed, and no copy stays.'),
        field('Your recovery password', password, 'Type it from the place where you keep it: then you also know that it is the right one.'),
        h('p', { class: 'st-foot' }, 'All of the backup is downloaded from the storage once, so a large one takes a while.'), err),
      foot: [button('Cancel', { kind: 'ghost', onclick: () => close() }), go],
    };
  });
}

function openGuide(b) {
  const text = recoveryGuide(b, location.hostname);
  sheet({ title: 'If this server is lost', size: 'wide' }, (close) => ({
    body: h('div', { class: 'vstack gap-3' },
      h('p', null, 'You cannot open this page then, so save it next to your recovery password. The password and the keys are not in it.'),
      outputBlock(text, { maxLines: 200, tall: true })),
    foot: [button('Close', { kind: 'ghost', onclick: () => close() }),
      button('Save as a file', { icon: 'download', kind: 'primary', onclick: () => {
        const url = URL.createObjectURL(new Blob([text], { type: 'text/plain' }));
        h('a', { href: url, download: `galactus-recovery-${location.hostname}.txt` }).click();
        setTimeout(() => URL.revokeObjectURL(url), 10000);
      } })],
  }));
}

function item(i) {
  const project = data.projects.get(i.project_id);
  return h('div', { class: 'row' }, h('div', { class: 'row-body' },
    h('div', { class: 'row-title' }, `${project ? project.name : 'Project'} · ${i.name}`),
    h('div', { class: 'row-sub' }, `in ${i.cluster} · `, isZeroTime(i.last_success) ? 'no backup yet' : timeEl(i.last_success), i.last_error ? ` · ${i.last_error}` : '', i.warning ? ` · ${i.warning}` : '')),
    i.last_error ? pill('Failed', 'danger') : i.overdue ? pill('Overdue', 'warning') : i.warning ? pill('Old backups pile up', 'warning') : null);
}

/** Sends a change, then shows the password if it is a new one. */
async function change(kind, req, after) {
  const res = await api.backups.set(kind, req);
  after(res);
  for (const w of res.warnings || []) toast(w, { tone: 'warning', ms: 12000 });
  if (res.password) showPassword(kind, res.password, after);
  return res;
}

function setup(b, after) {
  const first = b.source === 'none';
  sheet({ title: `Backup: ${KINDS[b.kind].title}` }, (close) => {
    const address = textInput({ value: b.repository || '', placeholder: 's3:https://s3.example.org/bucket' });
    const keys = h('div', { class: 'vstack gap-3' });
    const password = secretInput({ placeholder: first ? 'Leave empty to have one made' : 'Leave empty to keep the current one' });
    const known = SCHEDULES.some((x) => x.value === (b.schedule || '03:00'));
    const custom = textInput({ value: known ? '' : b.schedule, placeholder: 'Mon..Fri 22:00', 'aria-label': 'Schedule in words of systemd' });
    const when = select([...SCHEDULES, { value: '', label: 'Another time…' }], known ? b.schedule || '03:00' : '', { 'aria-label': 'Schedule' });
    const paintWhen = () => { custom.hidden = when.value !== ''; };
    when.addEventListener('change', paintWhen);
    paintWhen();
    let on = first ? true : b.enabled;
    let inputs = [];
    let shown = null;
    const paintKeys = () => {
      const scheme = schemeOf(address.value);
      if (scheme === shown) return;
      shown = scheme;
      const isSet = !first && scheme === schemeOf(b.repository) && b.keys?.length;
      inputs = keysFor(address.value).map((x) => ({ ...x, el: (x.secret ? secretInput : textInput)({ placeholder: isSet && b.keys.includes(x.name) ? 'Set; leave all keys empty to keep them' : '' }) }));
      fill(keys, inputs.map((x) => field(x.label, x.el)),
        scheme === 'sftp' ? note(b.kind === 'state' ? 'Over SFTP this server logs in with the SSH key of its root user, which you set up there by hand.' : 'Over SFTP each server of a cluster logs in with the SSH key of its root user, which you set up there by hand.', { icon: 'key' }) : null);
    };
    address.addEventListener('input', paintKeys);
    paintKeys();

    const err = h('div');
    const save = button(first ? 'Set up' : 'Save', { kind: 'primary' });
    save.addEventListener('click', () => busy(save, async () => {
      const req = { enabled: on, repository: address.value.trim(), schedule: when.value || custom.value.trim() };
      if (!req.repository) throw new Error('Enter the address of the storage.');
      if (!req.schedule) throw new Error('Enter a schedule.');
      if (password.value) req.password = password.value;
      const env = Object.fromEntries(inputs.filter((x) => x.el.value.trim()).map((x) => [x.name, x.el.value.trim()]));
      if (Object.keys(env).length) req.env = env;
      await change(b.kind, req, (res) => {
        // Before anything else: the secrets do not stay in the page.
        for (const el of [password, ...inputs.map((x) => x.el)]) el.value = '';
        after(res);
        close();
      });
    }, err));
    return {
      body: h('div', { class: 'vstack gap-3' },
        field('Storage address', address, 'A restic repository: s3:, rest:, b2:, azure: or sftp:. It is created if there is none. The two backups cannot share one.'),
        keys,
        field('Encryption password', password, first ? 'If the storage already holds a restic repository, enter its password.' : 'Another password only opens a repository that was made with it.'),
        field('Schedule', h('div', { class: 'vstack gap-2' }, when, custom), 'In the time zone of the server.'),
        h('div', { class: 'list boxed' }, setting('Make backups', 'Off, nothing is backed up, but earlier backups can still be restored.', toggle(on, (v) => { on = v; }, 'Make backups'))),
        h('p', { class: 'st-foot' }, 'Password and keys are stored on the server and never shown again. Saving asks you to confirm with a passkey, unless you did so in the last few minutes.'),
        err),
      foot: [button('Cancel', { kind: 'ghost', onclick: () => close() }), save],
    };
  });
}

/** The one time a password is shown. */
function showPassword(kind, password, after) {
  const state = kind === 'state';
  sheet({ title: state ? 'Recovery password' : 'Password of the backup', dismissible: false }, (close) => {
    const err = h('div');
    const done = button(state ? 'Confirm and start' : 'Done', { kind: 'primary', disabled: state });
    const kept = h('input', { type: 'checkbox', id: 'backup-kept' });
    kept.addEventListener('change', () => { done.disabled = !kept.checked; });
    done.addEventListener('click', () => busy(done, async () => {
      if (state) { after(await api.backups.confirm()); toast('Confirmed.', { tone: 'ok' }); }
      close();
    }, err));
    return {
      body: h('div', { class: 'vstack gap-3' },
        h('p', null, state
          ? 'If this server is lost, this password is the only way to open its backup. Save it somewhere else now, for example in a password manager, together with the storage address and keys.'
          : 'Galactus keeps this password and uses it to restore. Save it somewhere else if you want to open the backup without Galactus.'),
        copyField(password, { wrap: true, label: 'Copy the password' }),
        note('It is shown this once and never again.', { tone: 'warning', icon: 'alert' }),
        state ? h('label', { class: 'hstack gap-2', for: 'backup-kept' }, kept, h('span', null, 'I saved it in a place that is not this server')) : null,
        err),
      foot: [state ? button('Later', { kind: 'ghost', onclick: () => close() }) : null, done],
    };
  });
}

async function confirmKept(after) {
  const ok = await confirm({ title: 'Do you have the recovery password?', message: 'Confirm only if it is saved in a place that is not this server. Without it, nobody can open the backup after the server is lost. If you are not sure, make a new one.', confirmLabel: 'I have it' });
  if (!ok) return;
  try { after(await api.backups.confirm()); toast('Confirmed.', { tone: 'ok' }); } catch (e) { toast(e.message, { tone: 'danger' }); }
}
