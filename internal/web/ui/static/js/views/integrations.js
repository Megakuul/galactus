// Settings > Integrations: the GitHub token, GitHub Apps, the owner of new repositories,
// the commit identity and the service for 3D models (docs/API.md, revision 5), and the note other
// screens show while GitHub is not connected.
//
// Tokens and keys go one way: typed here, sent once, cleared. The server never
// returns them, so there is nothing to show back.

import { h, icon, mount as fill } from '../core/dom.js';
import * as api from '../core/api.js';
import * as data from '../core/data.js';
import { can } from '../core/me.js';
import { confirm, busy, button, iconButton, pill, field, sheet, skeleton, errorBox, note, section, setting, toggle, toast, timeEl } from '../ui/kit.js';
import { newAppURL, ownerList } from '../lib/owners.js';
import { assistedNote } from '../lib/project.js';

const SECTION = '/settings#integrations';

/**
 * A warning with a link to the section, for screens whose action needs
 * GitHub; null while a token is in force or the server does not say.
 */
export function githubMissingNote(what, onFollow) {
  if (data.meta.value?.github_configured !== false) return null;
  // onFollow lets a sheet close itself before the link navigates away.
  return note([`GitHub is not connected, so ${what}. `, !can('settings.manage') ? 'An administrator can connect it' : h('a', { href: SECTION, onclick: onFollow }, 'Connect it in Settings › Integrations'), '.'], { tone: 'warning', icon: 'alert' });
}

const card = (title, ic, status, ...body) => h('div', { class: 'card st-card' },
  h('div', { class: 'card-head' }, h('span', { class: 'st-ic' }, icon(ic)), h('div', { class: 'card-title grow' }, title), status),
  body);

export function integrations(s) {
  const sec = section('Integrations', { id: 'integrations' });
  const body = h('div', { class: 'st-cards' });
  sec.append(
    h('p', { class: 'st-lead' }, 'What Galactus uses to reach GitHub, to sign its commits and to have 3D models made. Set here, it is stored on the server and applies at once, without a restart.'),
    body);

  const paint = (v) => { if (s.alive) fill(body, github(v, paint), apps(v, paint), accounts(v, paint), identity(v, paint), models3d(v, paint)); };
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
  const others = g.accounts?.some((a) => a.owners.length);
  const status = !g.token_set ? pill(others ? 'No main token' : 'Not connected', 'muted')
    : g.login ? pill(`Connected as ${g.login}`, 'ok')
      : pill('Token not accepted', 'danger');
  const facts = !g.token_set && others ? 'No main token is set, so only the repositories of the apps and accounts below can be reached. That is fine if they cover everything.'
    : !g.token_set ? 'No token is set, so projects cannot be cloned from, pushed to or created on GitHub.'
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

const external = (href, ...text) => h('a', { href, target: '_blank', rel: 'noopener noreferrer' }, text);

// GitHub Apps: installed by users and organisations on GitHub, which is also
// what says whose repositories they are used for.
function apps(v, paint) {
  if (!v.github?.accounts) return null;
  const list = v.github.accounts.filter((a) => a.app);
  const done = (res, message) => {
    toast(message, { tone: 'ok' });
    data.refresh('meta');
    paint(res);
  };
  const edit = (a) => sheet({ title: a ? `New key for ${a.login}` : 'Add a GitHub App' }, (close) => {
    const id = h('input', { class: 'input mono', type: 'text', maxlength: 64, autocomplete: 'off', autocapitalize: 'off', spellcheck: 'false', placeholder: '1234567' });
    const key = h('textarea', { class: 'textarea mono', rows: 4, autocomplete: 'off', autocapitalize: 'off', spellcheck: 'false', placeholder: '-----BEGIN RSA PRIVATE KEY-----' });
    const file = h('input', { type: 'file', accept: '.pem', hidden: true });
    file.addEventListener('change', async () => {
      if (file.files[0]) key.value = await file.files[0].text();
      file.value = '';
    });
    const org = h('input', { class: 'input mono', type: 'text', maxlength: 39, autocomplete: 'off', autocapitalize: 'off', spellcheck: 'false', placeholder: 'organisation, or empty for your own account' });
    const create = external(newAppURL(''), icon('external'), 'Create an app on GitHub');
    create.className = 'btn';
    org.addEventListener('input', () => { create.href = newAppURL(ownerList(org.value)[0]); });
    const err = h('div');
    const save = h('button', { class: 'btn btn-primary', type: 'button' }, a ? 'Replace key' : 'Add app');
    save.addEventListener('click', () => busy(save, async () => {
      const body = { private_key: key.value.trim() };
      if (!a) body.app_id = id.value.trim();
      if (!a && !body.app_id) throw new Error('Enter the App ID.');
      if (!body.private_key) throw new Error('Paste the private key or choose its file.');
      const res = a ? await api.integrations.setApp(a.id, body) : await api.integrations.addApp(body);
      key.value = '';
      close();
      done(res, a ? 'Key replaced' : 'GitHub App added');
    }, err));
    return {
      body: [
        a ? null : [
          note([
            'If you have no app yet: GitHub opens a form with everything Galactus needs filled in. Give the app a name and create it, then ',
            h('strong', null, 'generate a private key'), ' on its page. GitHub downloads it as a .pem file. If agents may change GitHub Actions, also give it the permission Workflows.',
          ], { icon: 'key' }),
          field('Owner of the new app', org, 'A private app can only be installed by the account that owns it. For several, make it public in its settings, or add one app for each.'),
          h('div', { class: 'st-field-action' }, create),
          field('App ID', id, 'On the page of the app, under About. The client ID works as well.'),
        ],
        field('Private key', key, 'Stored on the server and never shown again.'),
        h('div', { class: 'st-field-action' }, button('Choose the .pem file', { icon: 'file', onclick: () => file.click() }), file),
        err,
        h('p', { class: 'st-foot' }, 'You are asked to confirm with a passkey, unless you did so in the last few minutes.'),
      ],
      foot: [h('button', { class: 'btn btn-ghost', type: 'button', onclick: () => close() }, 'Cancel'), save],
    };
  });
  const refresh = async (a, btn) => {
    btn.disabled = true;
    try {
      done(await api.integrations.setApp(a.id), 'Asked GitHub again');
    } catch (err) {
      toast(err.message || 'GitHub could not be asked', { tone: 'danger' });
    } finally {
      btn.disabled = false;
    }
  };
  const remove = async (a) => {
    const ok = await confirm({ title: `Remove the GitHub App ${a.login}?`, message: 'Its repositories are then reached with a token, if there is one that may. The app stays on GitHub; delete it or its key there if you no longer need it.', confirmLabel: 'Remove app', danger: true });
    if (!ok) return;
    try {
      done(await api.integrations.removeAccount(a.id), 'GitHub App removed');
    } catch (err) {
      toast(err.message || 'The app could not be removed', { tone: 'danger' });
    }
  };
  const row = (a) => {
    const install = a.app.url ? `${a.app.url}/installations/new` : null;
    const suspended = a.app.installations.filter((i) => i.suspended);
    const lacking = a.app.installations.filter((i) => i.missing?.length);
    const extra = [
      install ? h('p', { class: 'st-foot' }, external(install, 'Install it or choose repositories on GitHub')) : null,
      a.error ? note(['GitHub answered: ', a.error], { tone: 'danger', icon: 'alert' }) : null,
      !a.owners.length && !a.error ? note('Install the app for your account or organisation on GitHub, then refresh.', { tone: 'warning', icon: 'alert' }) : null,
      suspended.length ? note(`Suspended on GitHub for ${suspended.map((i) => i.owner).join(', ')}.`, { tone: 'warning', icon: 'alert' }) : null,
      lacking.map((i) => note(`For ${i.owner} it lacks the permission ${i.missing.join('; ')}. Change that in the app's settings on GitHub, then accept it for ${i.owner}.`, { tone: 'warning', icon: 'alert' })),
    ];
    return [h('div', { class: 'row' },
      h('div', { class: 'row-body' },
        h('div', { class: 'row-title' }, a.login),
        h('div', { class: 'row-sub' }, a.owners.length ? ['For ', h('span', { class: 'mono' }, a.owners.join(', '))] : 'Not installed anywhere',
          !a.error && a.checked_at ? [' · checked ', timeEl(a.checked_at)] : null)),
      iconButton('refresh', `Ask GitHub again about ${a.login}`, { onclick: (e) => refresh(a, e.currentTarget) }),
      iconButton('key', `Replace the key of ${a.login}`, { onclick: () => edit(a) }),
      iconButton('trash', `Remove ${a.login}`, { onclick: () => remove(a) })), h('div', { class: 'st-app-extra' }, extra)];
  };
  return card('GitHub Apps', 'key', list.length ? pill(String(list.length), 'muted') : null,
    h('p', { class: 'card-sub' }, 'Instead of a personal access token, or beside one. An app belongs to no person, its access tokens last an hour, and you choose on GitHub which repositories it may use. It is used wherever it is installed. Pushes and pull requests then show the app as who made them.'),
    list.length ? h('div', { class: 'list boxed' }, list.map(row)) : null,
    h('p', { class: 'st-foot' }, 'GitHub lets apps create repositories in organisations, not in personal accounts. For those Galactus uses the main token, or you create the repository yourself and link it.'),
    h('div', { class: 'st-card-foot' }, button('Add app', { icon: 'plus', onclick: () => edit(null) })));
}

const PERMISSIONS = 'It needs the same permissions as the main token: Contents and Pull requests read and write, Metadata read, and Administration if new repositories are created there.';

function accounts(v, paint) {
  const list = v.github?.accounts?.filter((a) => !a.app);
  if (!list) return null;
  const done = (res, message) => {
    toast(message, { tone: 'ok' });
    data.refresh('meta');
    paint(res);
  };
  const edit = (a) => sheet({ title: a ? `GitHub account ${a.login}` : 'Add a GitHub account' }, (close) => {
    const token = h('input', {
      class: 'input mono', type: 'password', autocomplete: 'off', autocapitalize: 'off', autocorrect: 'off', spellcheck: 'false',
      maxlength: 512, placeholder: a ? 'Paste a new token to replace the current one' : 'github_pat_…',
    });
    const owners = h('input', { class: 'input mono', type: 'text', value: a ? a.owners.join(', ') : '', autocomplete: 'off', autocapitalize: 'off', spellcheck: 'false', placeholder: 'acme, ada-lovelace' });
    const err = h('div');
    const save = h('button', { class: 'btn btn-primary', type: 'button' }, a ? 'Save' : 'Add account');
    const submit = () => busy(save, async () => {
      const body = { owners: ownerList(owners.value) };
      if (token.value.trim()) body.token = token.value.trim();
      if (!a && !body.token) throw new Error('Paste the token of the account.');
      if (a && !body.owners.length) throw new Error('Name at least one user or organisation.');
      const res = a ? await api.integrations.setAccount(a.id, body) : await api.integrations.addAccount(body);
      token.value = '';
      close();
      done(res, a ? 'GitHub account saved' : 'GitHub account added');
    }, err);
    save.addEventListener('click', submit);
    for (const el of [token, owners]) el.addEventListener('keydown', (ev) => { if (ev.key === 'Enter') { ev.preventDefault(); submit(); } });
    return {
      body: [
        field('Personal access token', token, a ? 'Leave empty to keep the current one.' : 'Stored on the server and never shown again. ' + PERMISSIONS),
        field('Used for the repositories of', owners, a ? 'Users and organisations, separated by commas.' : 'Users and organisations, separated by commas. Left empty, it is the account the token belongs to.'),
        err,
        h('p', { class: 'st-foot' }, 'You are asked to confirm with a passkey, unless you did so in the last few minutes.'),
      ],
      foot: [h('button', { class: 'btn btn-ghost', type: 'button', onclick: () => close() }, 'Cancel'), save],
    };
  });
  const remove = async (a) => {
    const ok = await confirm({ title: `Remove the GitHub account ${a.login}?`, message: `Repositories of ${a.owners.join(', ')} are then reached with an app installed there or the main token, if those may.`, confirmLabel: 'Remove account', danger: true });
    if (!ok) return;
    try {
      done(await api.integrations.removeAccount(a.id), 'GitHub account removed');
    } catch (err) {
      toast(err.message || 'The account could not be removed', { tone: 'danger' });
    }
  };
  return card('More GitHub accounts', 'accounts', list.length ? pill(String(list.length), 'muted') : null,
    h('p', { class: 'card-sub' }, 'Tokens of other users and of organisations. Each is used for the repositories of the owners named with it, before any app; every other repository uses an app installed there, or the main token.'),
    list.length ? h('div', { class: 'list boxed' }, list.map((a) => h('div', { class: 'row' },
      h('span', { class: 'st-ic' }, icon('branch')),
      h('div', { class: 'row-body' },
        h('div', { class: 'row-title' }, a.login),
        h('div', { class: 'row-sub' }, 'For ', h('span', { class: 'mono' }, a.owners.join(', ')), a.error ? null : a.checked_at ? [' · checked ', timeEl(a.checked_at)] : null),
        a.error ? note(['GitHub answered: ', a.error], { tone: 'danger', icon: 'alert' }) : null),
      iconButton('edit', `Change ${a.login}`, { onclick: () => edit(a) }),
      iconButton('trash', `Remove ${a.login}`, { onclick: () => remove(a) })))) : null,
    h('div', { class: 'st-card-foot' }, button('Add account', { icon: 'plus', onclick: () => edit(null) })));
}

function identity(v, paint) {
  const git = v.git || {};
  const name = h('input', { class: 'input', type: 'text', value: git.name || '', maxlength: 100, autocomplete: 'off', placeholder: 'Ada Lovelace' });
  const email = h('input', { class: 'input', type: 'email', value: git.email || '', maxlength: 254, autocomplete: 'off', autocapitalize: 'off', spellcheck: 'false', placeholder: 'ada@example.org' });
  let assisted = !!git.assisted_by;
  // Most projects hide AI traces, and then the switch alone changes nothing.
  const ignored = h('div');
  const paintIgnored = () => {
    const n = assistedNote(data.projects.value);
    const some = n ? n.hiding.slice(0, 5) : [];
    fill(ignored, n ? note([n.text, ' It concerns ', some.map((p, i) => [i ? ', ' : '', h('a', { href: `/projects/${p.id}?tab=settings` }, p.name)]),
      n.hiding.length > some.length ? [' and ', h('a', { href: '/projects' }, `${n.hiding.length - some.length} more`)] : null, '.'], assisted ? { tone: 'warning', icon: 'alert' } : { icon: 'eye' }) : null);
  };
  data.need('projects').then(paintIgnored).catch(() => {});
  paintIgnored();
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

  return card('Default commit identity', 'user', null,
    h('p', { class: 'card-sub' }, ['The author of commits asked for by somebody who set no name of their own under ', h('a', { href: '/profile#commits' }, 'Your commits'), ', or by nobody in particular. It applies to commits made from now on; existing commits are not changed.']),
    h('div', { class: 'field-row' }, field('Name', name), field('Email', email)),
    setting('Assisted by Galactus', ['Ends each commit with the line ', h('code', null, 'Assisted-by: Galactus'), ', so the person who asked is the author and Galactus is named as the helper. Applies to new sessions.'],
      toggle(assisted, (on) => { assisted = on; paintIgnored(); }, 'Assisted by Galactus')),
    ignored,
    note('Projects with hidden AI traces should use your own name and address here: the author is what GitHub shows, and an address GitHub knows links the commits to your account.', { icon: 'eye' }),
    note(['GitHub shows the picture of the account an address belongs to. To see Galactus there instead, make a GitHub account for it, enter that account\'s address above and give it ', h('a', { href: new URL('../../icons/icon-512.png', import.meta.url).href, download: 'galactus.png' }, 'this icon'), ' as its picture. Whoever has a name of their own under ', h('a', { href: '/profile#commits' }, 'Your commits'), ' stays the author of what they ask for; leave it empty there to use this one.'], { icon: 'user' }),
    err,
    h('div', { class: 'st-card-foot' }, save));
}

const usd = (cents) => `$${(cents / 100).toFixed(2)}`;

// The paid service that turns pictures into 3D models (galactus make3d).
function models3d(v, paint) {
  const m = v.models3d;
  if (!m) return null;
  const key = h('input', {
    class: 'input mono', type: 'password', autocomplete: 'off', autocapitalize: 'off', autocorrect: 'off', spellcheck: 'false',
    maxlength: 512, placeholder: m.key_set ? 'Paste a new key to replace the current one' : 'Paste the key',
  });
  const limit = h('input', { class: 'input', type: 'number', min: '1', max: '1000', step: '1', inputmode: 'decimal', value: String(m.limit_cents / 100) });
  const err = h('div');
  const save = h('button', { class: 'btn btn-primary', type: 'button' }, 'Save');
  const submit = () => busy(save, async () => {
    const req = {};
    if (key.value.trim()) req.key = key.value.trim();
    const cents = Math.round(Number(limit.value) * 100);
    if (cents !== m.limit_cents) req.limit_cents = cents;
    if (!('key' in req) && !('limit_cents' in req)) throw new Error('Paste a key or change the limit first.');
    if (!(cents >= 1)) throw new Error('Enter how many dollars a month may cost.');
    const res = await api.integrations.setModels3D(req);
    key.value = '';
    const now = res.models3d;
    const empty = 'key' in req && now.balance_cents !== null && now.balance_cents < now.price_cents;
    if (empty) toast(`The key works, but ${m.service} has no credit left for a model`, { tone: 'warning' });
    else toast('key' in req ? `${m.service} connected` : 'Limit saved', { tone: 'ok' });
    paint(res);
  }, err);
  save.addEventListener('click', submit);
  for (const el of [key, limit]) el.addEventListener('keydown', (e) => { if (e.key === 'Enter') { e.preventDefault(); submit(); } });
  const remove = m.key_set ? h('button', { class: 'btn btn-danger-quiet', type: 'button' }, icon('trash'), 'Remove key') : null;
  remove?.addEventListener('click', async () => {
    if (!await confirm({ title: `Remove the ${m.service} key?`, message: 'Agents then build 3D objects in code again. Models that are made already stay in their projects.', confirmLabel: 'Remove key', danger: true })) return;
    busy(remove, async () => { paint(await api.integrations.setModels3D({ key: '' })); toast('Key removed', { tone: 'ok' }); }, err);
  });
  // The key alone makes no model: credit is bought at the service.
  const broke = m.key_set && m.balance_cents !== null && m.balance_cents < m.price_cents;
  const topUp = external('https://developers.tripo3d.ai/en/pricing', 'developers.tripo3d.ai');
  const status = !m.key_set ? pill('Off', 'muted') : broke ? pill('No credit', 'warning') : m.error ? pill('Not answering', 'warning') : pill('On', 'ok');
  return card('3D models', 'image', status,
    h('p', { class: 'card-sub' }, `Agents have ${m.service} turn the picture you picked into a detailed 3D model with textures, for the main objects of games and scenes. Without a key they build them in code, which looks plainer.`),
    m.key_set ? h('p', { class: 'card-sub' }, [m.balance_cents === null ? null : `${usd(m.balance_cents)} of credit left · `, `${usd(m.spent_cents)} of ${usd(m.limit_cents)} spent this month · about ${usd(m.price_cents)} a model`]) : null,
    m.error ? note([`${m.service}: `, m.error], { tone: 'warning', icon: 'alert' }) : null,
    broke ? note([`The key works, but the credit left is not enough for a model. Until you buy some at `, topUp, ', agents build 3D objects in code.'], { tone: 'warning', icon: 'alert' }) : null,
    m.key_set ? null : note(['Make an account at ', external('https://developers.tripo3d.ai/en/keys', 'developers.tripo3d.ai'), `, buy credit there (it is prepaid, there is no subscription) and create a key. A model costs about ${usd(m.price_cents)}.`], { icon: 'key' }),
    field('Key', key, 'Stored on the server, never shown again and never given to an agent.'),
    field('Limit a month, in US dollars', limit, 'Galactus orders nothing beyond it. It counts what administrators and maintainers have made; other users cannot spend it.'),
    err,
    h('div', { class: 'st-card-foot' }, remove, save),
    h('p', { class: 'st-foot' }, 'Changing this asks you to confirm with a passkey, unless you did so in the last few minutes.'));
}
