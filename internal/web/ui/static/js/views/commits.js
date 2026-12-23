// Profile > Your commits: who the commits made on my request name, and the
// key they are signed with. Everybody has this section; what applies to those
// who leave it empty is under Settings > Integrations.

import { h, icon, mount as fill } from '../core/dom.js';
import * as api from '../core/api.js';
import { confirm, busy, pill, field, skeleton, errorBox, note, section, setting, toggle, toast, copyField } from '../ui/kit.js';

export function commits(s) {
  const sec = section('Your commits', { id: 'commits' });
  const body = h('div', { class: 'st-cards' });
  sec.append(
    h('p', { class: 'st-lead' }, 'Whoever asks an agent for something answers for the result, so the commits it makes for you carry your name. In a session several people write to, each turn’s commits name the one who asked.'),
    body);
  const paint = (v) => { if (s.alive) fill(body, identity(v, paint), signing(v, paint)); };
  const load = async () => {
    fill(body, h('div', { class: 'list boxed' }, skeleton({ rows: 2 })));
    try {
      paint(await api.myGit.get());
    } catch (err) {
      if (!s.alive) return;
      fill(body, api.isMissing(err)
        ? note('This server gives all commits the same author.')
        : errorBox(err, load, 'Your commit identity could not be loaded'));
    }
  };
  load();
  return sec;
}

const card = (title, ic, status, ...body) => h('div', { class: 'card st-card' },
  h('div', { class: 'card-head' }, h('span', { class: 'st-ic' }, icon(ic)), h('div', { class: 'card-title grow' }, title), status),
  body);

function identity(v, paint) {
  const name = h('input', { class: 'input', type: 'text', value: v.name || '', maxlength: 100, autocomplete: 'name', placeholder: v.default?.name || 'Ada Lovelace' });
  const email = h('input', { class: 'input', type: 'email', value: v.email || '', maxlength: 254, autocomplete: 'email', autocapitalize: 'off', spellcheck: 'false', placeholder: v.default?.email || 'ada@example.org' });
  const err = h('div');
  const save = h('button', { class: 'btn btn-primary', type: 'button' }, 'Save');
  const submit = () => busy(save, async () => {
    const n = name.value.trim();
    const m = email.value.trim();
    if (!n !== !m) throw new Error('Enter both a name and an address, or leave both empty.');
    // Without an identity of one's own there is nothing to sign for.
    paint(await api.myGit.set({ name: n, email: m, sign: !!v.sign && !!m }));
    toast(m ? 'Your commits carry your name' : 'Your commits carry the default name', { tone: 'ok' });
  }, err);
  save.addEventListener('click', submit);
  for (const el of [name, email]) el.addEventListener('keydown', (e) => { if (e.key === 'Enter') { e.preventDefault(); submit(); } });
  return card('Name and address', 'user', v.email ? pill('Set', 'ok') : pill('Default', 'muted'),
    h('p', { class: 'card-sub' }, v.email ? 'Commits made for you name you as author and committer.'
      : ['Not set: commits made for you name ', h('b', null, v.default?.name || 'Galactus'), ` <${v.default?.email || ''}>.`]),
    h('div', { class: 'field-row' }, field('Name', name), field('Email', email)),
    note('Use an address your GitHub account knows, such as its noreply address: GitHub then links the commits to you.', { icon: 'branch' }),
    err,
    h('div', { class: 'st-card-foot' }, save));
}

function signing(v, paint) {
  const err = h('div');
  const has = !!v.public_key;
  const make = h('button', { class: ['btn', !has && 'btn-primary'], type: 'button' }, has ? 'New key' : 'Create signing key');
  make.addEventListener('click', async () => {
    if (has && !await confirm({ title: 'Replace the signing key?', message: 'Commits are signed with the new key from now on. Add it to GitHub as well, and leave the old one there: without it GitHub shows your earlier commits as unverified.', confirmLabel: 'New key' })) return;
    busy(make, async () => {
      let next = await api.myGit.newKey();
      // Making the first one is the wish to sign.
      if (!has && next.email) next = await api.myGit.set({ name: next.name, email: next.email, sign: true });
      paint(next);
      toast('Signing key created. Add it to GitHub.', { tone: 'ok' });
    }, err);
  });
  const remove = has ? h('button', { class: 'btn btn-danger-quiet', type: 'button' }, icon('trash'), 'Remove key') : null;
  remove?.addEventListener('click', async () => {
    if (!await confirm({ title: 'Remove the signing key?', message: 'It is deleted from the server and commits are no longer signed.', confirmLabel: 'Remove key', danger: true })) return;
    busy(remove, async () => { paint(await api.myGit.removeKey()); toast('Signing key removed', { tone: 'ok' }); }, err);
  });
  const sign = toggle(!!v.sign, async (on, input) => {
    input.disabled = true;
    try {
      paint(await api.myGit.set({ name: v.name, email: v.email, sign: on }));
      toast(on ? 'Commits are signed' : 'Commits are no longer signed', { tone: 'ok' });
    } catch (e) {
      input.checked = !on;
      input.disabled = false;
      toast(e.message || 'That could not be saved', { tone: 'danger' });
    }
  }, 'Sign my commits');
  if (!has || !v.email) sign.input.disabled = true;
  return card('Signature', 'key', v.sign ? pill('Signing', 'ok') : pill('Not signing', 'muted'),
    h('p', { class: 'card-sub' }, 'A signature proves that a commit was made for you. The key is created on the server and stays there; agents can only have commits signed that name you, while they work for you.'),
    has ? field('Public key', copyField(v.public_key, { wrap: true, label: 'Copy the public key' }),
      ['Add it at ', h('a', { href: 'https://github.com/settings/ssh/new', target: '_blank', rel: 'noopener' }, 'github.com/settings/ssh/new'), ' with the key type ', h('b', null, 'Signing Key'), '. GitHub then shows the commits as verified.']) : null,
    has ? setting('Sign my commits', v.email ? 'Applies at once, also to sessions that are running.' : 'Set your name and address first.', sign) : null,
    err,
    h('div', { class: 'st-card-foot' }, remove, make),
    h('p', { class: 'st-foot' }, 'Creating or removing a key asks you to confirm with a passkey, unless you did so in the last few minutes.'));
}
