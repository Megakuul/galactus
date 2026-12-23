// The SSH keys tab: the key pairs the control plane logs in with. Only public
// halves ever come back from the server.

import { h, icon, mount, reconcile, uid } from '../../core/dom.js';
import * as api from '../../core/api.js';
import * as data from '../../core/data.js';
import { sheet, confirm, busy, button, iconButton, note, tag, toast, toastError, timeEl, copyField, gate, skeleton, empty, label } from '../../ui/kit.js';
import { NAME_RE, NAME_HINT, clusterPath, textInput, checkedField, fingerprintEl, passkeyHint } from './shared.js';

const MAX_KEY_FILE = 64 * 1024;

/** Why `text` cannot be an importable private key, or '' when it looks like one. */
export function privateKeyProblem(text) {
  const t = text.trim();
  if (!t) return 'Paste the private key.';
  if (/^(ssh-(ed25519|rsa|dss)|ecdsa-sha2-\S+|sk-\S+)\s+AAAA/.test(t)) return 'This is a public key. The private key is the file without “.pub”, and starts with “-----BEGIN … PRIVATE KEY-----”.';
  const m = /^-----BEGIN ([A-Z0-9 ]*)PRIVATE KEY-----\r?\n([\s\S]+?)\r?\n-----END \1PRIVATE KEY-----$/.exec(t);
  if (!m) return 'This does not look like a private key. It must be the whole file in OpenSSH or PEM format, from “-----BEGIN … PRIVATE KEY-----” to “-----END … PRIVATE KEY-----”.';
  const encrypted = 'This key is protected by a passphrase. The control plane needs it without one: remove it with “ssh-keygen -p -f <file>” and paste the file again.';
  if (m[1].includes('ENCRYPTED') || /^Proc-Type:.*ENCRYPTED/m.test(m[2])) return encrypted;
  if (m[1] === 'OPENSSH ') {
    // The OpenSSH container names its cipher right after the magic; "none" means no passphrase.
    try {
      const bin = atob(m[2].replace(/\s+/g, ''));
      const magic = 'openssh-key-v1\0';
      if (!bin.startsWith(magic)) return 'This is not a valid OpenSSH private key.';
      const len = (bin.charCodeAt(magic.length + 2) << 8) | bin.charCodeAt(magic.length + 3);
      if (bin.substr(magic.length + 4, len) !== 'none') return encrypted;
    } catch {
      return 'The key is damaged: its content is not valid base64. Copy the whole file again.';
    }
  }
  return '';
}

const nameProblem = (name) => (!name ? 'Give the key a name.' : !NAME_RE.test(name) ? `${NAME_HINT} It cannot start with a dash.` : data.keys.value.some((k) => k.name === name) ? 'A key with this name already exists.' : '');

export function openGenerateKey() {
  return sheet({ title: 'Generate an SSH key' }, (close) => {
    const formID = uid('key');
    const nameIn = textInput({ class: 'input mono', placeholder: 'deploy', maxlength: 63, autofocus: true });
    const nameField = checkedField('Name', nameIn, NAME_HINT);
    nameIn.addEventListener('input', () => nameField.setError(''));
    const errEl = h('div');
    const cancel = h('button', { class: 'btn btn-ghost', type: 'button', onclick: () => close() }, 'Cancel');
    const go = h('button', { class: 'btn btn-primary', type: 'submit', form: formID }, icon('key'), 'Generate');
    const done = h('button', { class: 'btn btn-primary', type: 'button', hidden: true, onclick: () => close() }, 'Done');
    const body = h('div');
    const submit = async (e) => {
      e.preventDefault();
      const name = nameIn.value.trim();
      nameField.setError(nameProblem(name));
      if (nameProblem(name)) return;
      const key = await busy(go, () => api.deploy.generateKey(name), errEl);
      if (!key) return;
      data.keys.upsert(key);
      cancel.hidden = go.hidden = true;
      done.hidden = false;
      mount(body, h('div', { class: 'dp-form' },
        h('div', { class: 'dp-ok dp-ok-lg' }, icon('circle-check'), h('span', null, 'The key “', key.name, '” is ready. This is its public half:')),
        copyField(key.public_key, { wrap: true, label: 'Copy the public key' }),
        note(['Next: add this line to ', h('code', null, '~/.ssh/authorized_keys'), ' of the deploy user on the server. Then add a target that uses this key and check the connection.'], { tone: 'accent', icon: 'terminal' }),
        h('p', { class: 'small faint' }, 'The private half was created on the control plane and stays there. The public key remains available on this page.')));
      done.focus();
    };
    mount(body, h('form', { class: 'dp-form', id: formID, onsubmit: submit, novalidate: true },
      h('p', { class: 'small muted' }, 'The control plane creates an ed25519 key pair and keeps the private half. You get the public half to put on your servers.'),
      nameField, errEl));
    return { body, foot: [cancel, go, done] };
  });
}

export function openImportKey() {
  return sheet({ title: 'Import an SSH key' }, (close) => {
    const formID = uid('key');
    const nameIn = textInput({ class: 'input mono', placeholder: 'deploy', maxlength: 63 });
    const nameField = checkedField('Name', nameIn, NAME_HINT);
    const keyIn = h('textarea', { class: 'textarea mono dp-keyarea', rows: 8, spellcheck: 'false', autocomplete: 'off', autocapitalize: 'off', placeholder: '-----BEGIN OPENSSH PRIVATE KEY-----\n…\n-----END OPENSSH PRIVATE KEY-----' });
    const keyField = checkedField('Private key', keyIn, 'OpenSSH or PEM format, without a passphrase.');
    nameIn.addEventListener('input', () => nameField.setError(''));
    keyIn.addEventListener('input', () => keyField.setError(''));
    const file = h('input', { type: 'file', class: 'sr-only', tabindex: '-1', aria: { hidden: 'true' } });
    file.addEventListener('change', async () => {
      const f = file.files[0];
      file.value = '';
      if (!f) return;
      if (f.size > MAX_KEY_FILE) { keyField.setError('This file is too large to be a private key.'); return; }
      keyIn.value = await f.text();
      keyField.setError(privateKeyProblem(keyIn.value));
      const guess = f.name.toLowerCase().replace(/^id_/, '').replace(/[^a-z0-9-]+/g, '-').replace(/^-+|-+$/g, '');
      if (!nameIn.value && NAME_RE.test(guess)) nameIn.value = guess;
    });
    const errEl = h('div');
    const go = h('button', { class: 'btn btn-primary', type: 'submit', form: formID }, icon('upload'), 'Import');
    const submit = async (e) => {
      e.preventDefault();
      const name = nameIn.value.trim();
      nameField.setError(nameProblem(name));
      keyField.setError(privateKeyProblem(keyIn.value));
      if (nameProblem(name) || privateKeyProblem(keyIn.value)) return;
      const key = await busy(go, () => api.deploy.importKey(name, keyIn.value.trim() + '\n'), errEl);
      if (!key) return;
      // The secret has no reason to stay in the page once it is stored.
      keyIn.value = '';
      data.keys.upsert(key);
      toast({ title: `Key “${key.name}” imported`, body: 'Its public half is listed under SSH keys.' }, { tone: 'ok' });
      close(key);
    };
    return {
      body: h('form', { class: 'dp-form', id: formID, onsubmit: submit, novalidate: true },
        note(h('span', null, h('strong', null, 'The private key is sent to the control plane and stored there. '), 'It is never shown again, cannot be downloaded, and never enters an agent session. Generating a new key instead keeps the private half from ever travelling.'), { tone: 'warning', icon: 'lock' }),
        nameField, keyField,
        h('div', null, file, button('Choose a file…', { icon: 'file', onclick: () => file.click() })),
        errEl),
      foot: [h('button', { class: 'btn btn-ghost', type: 'button', onclick: () => close() }, 'Cancel'), go],
    };
  });
}

/** The cluster machines this key logs in to, each with its cluster. */
const usersOf = (keyID) => data.clusters.value.flatMap((c) => c.machines.filter((m) => m.key_id === keyID).map((m) => ({ m, c })));

async function removeKey(key) {
  const ok = await confirm({
    title: `Delete the key “${key.name}”?`,
    message: 'The private key is erased from the control plane. This cannot be undone.',
    detail: h('div', { class: 'dp-form' }, h('p', { class: 'muted small' }, 'A server that only trusts this key can then no longer be reached by Galactus until you authorise another one there.'), passkeyHint()),
    confirmLabel: 'Delete key',
    danger: true,
  });
  if (!ok) return;
  try {
    await api.deploy.removeKey(key.id);
    data.keys.remove(key.id);
    toast(`Key “${key.name}” deleted`, { tone: 'ok' });
  } catch (err) {
    if (err.status !== 409) { toastError(err); return; }
    // Our list of machines may be older than the server's refusal.
    await data.refresh('clusters');
    const users = usersOf(key.id);
    sheet({ title: 'This key is still in use' }, (close) => ({
      body: h('div', { class: 'dp-form' },
        h('p', null, users.length
          ? `“${key.name}” cannot be deleted while Galactus logs in to ${users.length === 1 ? 'this server' : 'these servers'} with it. Remove ${users.length === 1 ? 'it' : 'them'} from the cluster first, or keep the key.`
          : `The server refused to delete “${key.name}”: ${err.message}`),
        users.length ? h('div', { class: 'list boxed' }, users.map(({ m, c }) => h('a', { class: 'row', href: clusterPath(c.id) }, h('span', { class: 'row-body' }, h('span', { class: 'row-title mono' }, m.name), h('span', { class: 'row-sub' }, c.name)), icon('chevron-right', { cls: 'chev' })))) : null),
      foot: [h('button', { class: 'btn', type: 'button', onclick: () => close() }, 'Close')],
    }));
  }
  data.refresh('keys');
}

function keyCard(key) {
  const users = h('div', { class: 'dp-facts' });
  const el = h('article', { class: 'card dp-key' },
    h('div', { class: 'card-head' },
      h('span', { class: 'dp-ico', 'aria-hidden': 'true' }, icon('key')),
      h('div', { class: 'grow' }, h('h3', { class: 'card-title truncate' }, key.name), h('div', { class: 'dp-dep-meta' }, timeEl(key.created_at, { prefix: 'created ' }))),
      iconButton('trash', `Delete the key ${key.name}`, { onclick: () => removeKey(key) })),
    h('div', null, label('Public key'), copyField(key.public_key, { wrap: true, label: 'Copy the public key' })),
    fingerprintEl(key.public_key),
    h('div', null, label('Used by'), users));
  el.update = () => {
    const list = usersOf(key.id);
    mount(users, list.length
      ? list.map(({ m, c }) => h('a', { class: 'dp-taglink', href: clusterPath(c.id), title: c.name }, tag(m.name, { icon: 'production' })))
      : h('span', { class: 'small faint' }, data.stateOf('clusters').value.status === 'ready' ? 'No server of a cluster uses this key.' : '…'));
    return el;
  };
  return el.update();
}

export function keysTab(panel, s) {
  const host = h('div');
  panel.append(host);
  gate(s, host, data.stateOf('keys'), {
    loading: () => skeleton({ cards: 2 }),
    retry: () => data.need('keys').catch(() => {}),
    content: (el) => {
      const generate = () => openGenerateKey();
      const bar = h('div', { class: 'dp-bar' },
        h('p', { class: 'small muted grow' }, icon('lock'), 'Private keys stay on the control plane. They never enter a session, and only the public halves are shown.'),
        h('div', { class: 'hstack' }, button('Import', { icon: 'upload', onclick: () => openImportKey() }), button('Generate key', { icon: 'plus', onclick: generate })));
      const grid = h('div', { class: 'grid wide-cards' });
      const none = empty('key', 'No SSH keys yet',
        'Galactus logs in to your servers with a key pair it keeps on the control plane. Generate one here and put its public half on the server, or import a key you already use.',
        h('div', { class: 'hstack wrap dp-center' }, button('Generate key', { icon: 'plus', kind: 'primary', onclick: generate }), button('Import', { icon: 'upload', onclick: () => openImportKey() })));
      el.append(bar, grid, none);
      s.watch([data.keys, data.clusters, data.stateOf('clusters')], (keys) => {
        bar.hidden = grid.hidden = !keys.length;
        none.hidden = keys.length > 0;
        reconcile(grid, keys, (k) => k.id, keyCard, (card) => card.update());
      });
    },
  });
}
