// Settings > Integrations: the GitHub token, the owner of new repositories
// and the commit identity (docs/API.md, revision 5), and the note other
// screens show while GitHub is not connected.
//
// The token goes one way: typed here, sent once, cleared. The server never
// returns it, so there is nothing to show back.

import { h, icon, mount as fill } from '../core/dom.js';
import * as api from '../core/api.js';
import * as data from '../core/data.js';
import { can } from '../core/me.js';
import { confirm, busy, pill, field, skeleton, errorBox, note, section, setting, toggle, toast, timeEl } from '../ui/kit.js';

const SECTION = '/settings#integrations';

/**
 * A warning with a link to the section, for screens whose action needs
 * GitHub; null while a token is in force or the server does not say.
 */
export function githubMissingNote(what, onFollow) {
  if (data.meta.value?.github_configured !== false) return null;
  // onFollow lets a sheet close itself before the link navigates away.
  return note([`GitHub is not connected, so ${what}. `, !can('instance.manage') ? 'An administrator can connect it' : h('a', { href: SECTION, onclick: onFollow }, 'Connect it in Settings › Integrations'), '.'], { tone: 'warning', icon: 'alert' });
}

const card = (title, ic, status, ...body) => h('div', { class: 'card st-card' },
  h('div', { class: 'card-head' }, h('span', { class: 'st-ic' }, icon(ic)), h('div', { class: 'card-title grow' }, title), status),
  body);

export function integrations(s) {
  const sec = section('Integrations', { id: 'integrations' });
  const body = h('div', { class: 'st-cards' });
  sec.append(
    h('p', { class: 'st-lead' }, 'What Galactus uses to reach GitHub and to sign its commits. Set here, it is stored on the server and applies at once, without a restart.'),
    body);

  const paint = (v) => { if (s.alive) fill(body, github(v, paint), identity(v, paint)); };
  const load = async () => {
    fill(body, h('div', { class: 'list boxed' }, skeleton({ rows: 3 })));
    try {
      paint(await api.integrations.get());
    } catch (err) {
      if (!s.alive) return;
      fill(body, api.isMissing(err)
        ? note('This server does not offer integration settings in the console. The GitHub token and the commit identity come from its configuration file.')
        : errorBox(err, load, 'The integrations could not be loaded'));
    }
  };
  load();
  return sec;
}

function github(v, paint) {
  const g = v.github || {};
  const status = !g.token_set ? pill('Not connected', 'muted')
    : g.login ? pill(`Connected as ${g.login}`, 'ok')
      : pill('Token not accepted', 'danger');
  const facts = !g.token_set ? 'No token is set, so projects cannot be cloned from, pushed to or created on GitHub.'
    : [
      g.owner ? ['New repositories go to ', h('span', { class: 'mono' }, g.owner)] : 'No owner for new repositories is set',
      g.token_source === 'config' ? ' · token from the server’s configuration file' : ' · token set here',
      g.checked_at ? [' · checked ', timeEl(g.checked_at)] : null,
    ];

  const token = h('input', {
    class: 'input mono', type: 'password', autocomplete: 'off', autocapitalize: 'off', autocorrect: 'off', spellcheck: 'false',
    maxlength: 512, placeholder: g.token_set ? 'Paste a new token to replace the current one' : 'github_pat_…',
  });
  const owner = h('input', { class: 'input mono', type: 'text', value: g.owner || '', maxlength: 39, autocomplete: 'off', autocapitalize: 'off', spellcheck: 'false', placeholder: g.login || 'user or organisation' });
  const err = h('div');
  const save = h('button', { class: 'btn btn-primary', type: 'button' }, 'Save');
  const remove = g.token_source === 'console' ? h('button', { class: 'btn btn-danger-quiet', type: 'button' }, icon('trash'), 'Remove token') : null;

  const done = (res, message) => {
    // Before anything else: the token does not stay in the page.
    token.value = '';
    toast(message, { tone: 'ok' });
    data.refresh('meta');
    paint(res);
  };
  const submit = () => busy(save, async () => {
    const req = {};
    if (token.value.trim()) req.token = token.value.trim();
    if (owner.value.trim() !== (g.owner || '')) req.owner = owner.value.trim();
    if (!('token' in req) && !('owner' in req)) throw new Error('Paste a token or change the owner first.');
    const res = await api.integrations.setGitHub(req);
    done(res, 'token' in req ? `GitHub connected as ${res.github.login}` : 'Owner saved');
  }, err);
  save.addEventListener('click', submit);
  for (const el of [token, owner]) el.addEventListener('keydown', (e) => { if (e.key === 'Enter') { e.preventDefault(); submit(); } });
  if (remove) {
    remove.addEventListener('click', async () => {
      const ok = await confirm({ title: 'Remove the GitHub token?', message: 'Galactus can no longer clone, push or open pull requests until a token is set again. Sessions keep running; their work stays on the server.', confirmLabel: 'Remove token', danger: true });
      if (!ok) return;
      busy(remove, async () => {
        const res = await api.integrations.setGitHub({ token: '' });
        done(res, res.github.token_set ? 'Token removed. The one from the configuration file applies again.' : 'GitHub token removed');
      }, err);
    });
  }

  return card('GitHub', 'branch', status,
    h('p', { class: 'card-sub' }, facts),
    g.error ? note(['GitHub was asked about the token and answered: ', g.error], { tone: 'danger', icon: 'alert' }) : null,
    field('Personal access token', token, 'Stored on the server and never shown again. Leave empty to keep the current one.'),
    field('Owner of new repositories', owner, 'The user or organisation new repositories are created under. Defaults to the account of the token.'),
    note([
      'Create a fine-grained personal access token with access to the repositories Galactus should work on, and these repository permissions:',
      h('ul', { class: 'st-perms' },
        h('li', null, h('strong', null, 'Contents'), ': read and write'),
        h('li', null, h('strong', null, 'Pull requests'), ': read and write'),
        h('li', null, h('strong', null, 'Metadata'), ': read'),
        h('li', null, h('strong', null, 'Administration'), ': read and write, only if Galactus should create new repositories')),
    ], { icon: 'key' }),
    err,
    h('div', { class: 'st-card-foot' }, remove, save),
    h('p', { class: 'st-foot' }, 'Changing this asks you to confirm with a passkey, unless you did so in the last few minutes.'));
}

function identity(v, paint) {
  const git = v.git || {};
  const name = h('input', { class: 'input', type: 'text', value: git.name || '', maxlength: 100, autocomplete: 'off', placeholder: 'Ada Lovelace' });
  const email = h('input', { class: 'input', type: 'email', value: git.email || '', maxlength: 254, autocomplete: 'off', autocapitalize: 'off', spellcheck: 'false', placeholder: 'ada@example.org' });
  let assisted = !!git.assisted_by;
  const err = h('div');
  const save = h('button', { class: 'btn btn-primary', type: 'button' }, 'Save');
  const submit = () => busy(save, async () => {
    if (!name.value.trim()) throw new Error('Enter the name commits should carry.');
    const res = await api.integrations.setGit({ name: name.value.trim(), email: email.value.trim(), assisted_by: assisted });
    toast('Commit identity saved', { tone: 'ok' });
    paint(res);
  }, err);
  save.addEventListener('click', submit);
  for (const el of [name, email]) el.addEventListener('keydown', (e) => { if (e.key === 'Enter') { e.preventDefault(); submit(); } });

  return card('Commit identity', 'user', null,
    h('p', { class: 'card-sub' }, 'This is what appears as the author of commits made in sessions. It applies to commits made from now on; existing commits are not changed.'),
    h('div', { class: 'field-row' }, field('Name', name), field('Email', email)),
    setting('Assisted by Galactus', ['Ends each commit with the line ', h('code', null, 'Assisted-by: Galactus'), ', so you are the author and Galactus is named as the helper. Applies to new sessions. Projects that hide AI traces leave it out.'],
      toggle(assisted, (on) => { assisted = on; }, 'Assisted by Galactus')),
    note('Projects with hidden AI traces should use your own name and address here: the author is what GitHub shows, and an address GitHub knows links the commits to your account.', { icon: 'eye' }),
    note(['GitHub shows the picture of the account an address belongs to. To see Galactus there instead, make a GitHub account for it, enter that account\'s address above and give it ', h('a', { href: new URL('../../icons/icon-512.png', import.meta.url).href, download: 'galactus.png' }, 'this icon'), ' as its picture.'], { icon: 'user' }),
    err,
    h('div', { class: 'st-card-foot' }, save));
}
