// Attaching files to a text: picked, pasted or dropped, uploaded at once and
// shown as chips above the box; and the chips of what is attached already.

import { h, icon, mount } from '../core/dom.js';
import * as api from '../core/api.js';
import { fmtBytes } from '../lib/format.js';
import { safeName, pastedName, imageType } from '../lib/attach.js';
import { iconButton, sheet, toast, toastError } from './kit.js';

/** How many files the server takes with one idea, question or first message. */
const MAX_FILES = 20;

/**
 * The files being attached to a text box.
 * @param {{upload?: (file: File, name: string) => Promise<string>, discard?: (ref: string) => void, max?: number, small?: boolean, onchange: () => void}} opts
 *   upload stores a file and resolves to what the message names it by; without
 *   it files wait at the server for the request that takes them (refs()).
 */
export function attachments({ upload = api.attachments.add, discard = upload === api.attachments.add ? api.attachments.discard : () => {}, max = MAX_FILES, small = false, onchange }) {
  /** {name, size, ref, url, error, pending} */
  let files = [];
  const el = h('div', { class: 'composer-files', hidden: true });
  const input = h('input', { type: 'file', multiple: true, hidden: true, aria: { label: 'Attach files' } });
  const btn = iconButton('attach', 'Attach files or images', { small, onclick: () => input.click() });

  function forget(list, keep = false) {
    for (const f of list) {
      if (f.url) URL.revokeObjectURL(f.url);
      if (f.ref && !keep) discard(f.ref);
      f.gone = true;
    }
  }

  function paint() {
    el.hidden = files.length === 0;
    mount(el, files.map((f) => h('span', { class: ['chip file-chip', f.error && 'is-error', f.pending && 'is-pending'], title: f.error || f.name },
      f.url ? h('img', { class: 'file-thumb', src: f.url, alt: '' }) : icon(f.error ? 'alert' : imageType(f.name) ? 'image' : 'attach'),
      h('span', { class: 'truncate' }, f.name), h('span', { class: 'faint' }, f.error ? 'failed' : f.pending ? 'uploading…' : fmtBytes(f.size)),
      h('button', { class: 'chip-x', type: 'button', aria: { label: `Remove ${f.name}` }, onclick: () => { files = files.filter((x) => x !== f); forget([f]); paint(); } }, icon('x')))));
    onchange();
  }

  function add(list) {
    let picked = [...list].filter(Boolean);
    const room = max - files.length;
    if (picked.length > room) {
      toast(`At most ${max} files can be attached at once.`, { tone: 'warning' });
      picked = picked.slice(0, Math.max(0, room));
    }
    for (const file of picked) {
      const f = { name: safeName(file.name) || pastedName(file.type), size: file.size, ref: '', error: '', pending: true, url: file.type.startsWith('image/') ? URL.createObjectURL(file) : '' };
      files.push(f);
      upload(file, f.name).then((ref) => {
        f.ref = ref;
        // Removed while it was on its way.
        if (f.gone) discard(ref);
      }).catch((err) => {
        f.error = api.isMissing(err) ? 'This server does not accept uploads yet.' : err.message;
        if (!f.gone) toast(`${f.name}: ${f.error}`, { tone: 'danger' });
      }).finally(() => {
        f.pending = false;
        if (!f.gone) paint();
      });
    }
    if (picked.length) paint();
  }

  input.addEventListener('change', () => { add(input.files); input.value = ''; });
  return {
    el, input, button: btn, add,
    /** Takes files pasted into a text box. */
    pasteFrom(box) {
      box.addEventListener('paste', (e) => {
        const list = e.clipboardData ? [...e.clipboardData.files] : [];
        if (list.length) { e.preventDefault(); add(list); }
      });
    },
    pending: () => files.some((f) => f.pending),
    /** What the message names the files by. */
    refs: () => files.filter((f) => f.ref).map((f) => f.ref),
    /** The files are used: they leave the box. keep: something else still needs the uploads. */
    clear({ keep = false } = {}) { forget(files, keep); files = []; paint(); },
    /** Hands the files on, to put() of another box or of this one. */
    take() { const list = files.filter((f) => f.ref).map(({ name, size, ref, url }) => ({ name, size, ref, url })); forget(files.filter((f) => !f.ref)); files = []; paint(); return list; },
    put(list) { files.push(...list.map((f) => ({ url: '', error: '', pending: false, ...f }))); if (list.length) paint(); },
  };
}

/** The files of a question that was just asked, from what the browser still has. */
export const sentFiles = (list) => (list.length ? h('div', { class: 'msg-files' }, list.map((f) => h('span', { class: 'chip' },
  f.url ? h('img', { class: 'file-thumb', src: f.url, alt: '' }) : icon('attach'), h('span', { class: 'truncate' }, f.name)))) : null);

/** The server has what take() handed on: its uploads are not needed any more. */
export function settleFiles(list) {
  for (const f of list) {
    if (f.ref) api.attachments.discard(f.ref);
    if (f.url) URL.revokeObjectURL(f.url);
  }
}

/** Lets files be dropped anywhere on el, which gets the class is-drop meanwhile. */
export function dropZone(el, onfiles) {
  let depth = 0;
  const leave = () => { depth = 0; el.classList.remove('is-drop'); };
  el.addEventListener('dragenter', (e) => { if (e.dataTransfer && [...e.dataTransfer.types].includes('Files')) { depth++; el.classList.add('is-drop'); e.preventDefault(); } });
  el.addEventListener('dragover', (e) => { if (depth) e.preventDefault(); });
  el.addEventListener('dragleave', () => { if (depth && --depth === 0) leave(); });
  el.addEventListener('drop', (e) => {
    if (!depth) return;
    e.preventDefault();
    leave();
    if (e.dataTransfer.files.length) onfiles(e.dataTransfer.files);
  });
}

/** What files of an idea are named by when a session is started from it. */
export const ideaFiles = (idea) => (idea.files || []).map((f) => ({ name: f.name, size: f.size, ref: `idea:${idea.id}/${f.name}` }));

// The server sends every file as plain bytes; it is only ever shown in <img>.
const fileURL = async (f, load) => URL.createObjectURL(new Blob([await load(f.name)], { type: imageType(f.name) || 'application/octet-stream' }));

/** What stands on the button of option i: label, recommendation, note. */
export function optionLabel(q, i) {
  const label = q.options[i];
  const note = (q.option_notes || [])[i];
  return h('span', { class: 'opt' },
    h('span', { class: 'opt-label' }, label, q.recommended === label ? h('span', { class: 'tag', dataset: { tone: 'accent' } }, 'Recommended') : null),
    note ? h('span', { class: 'opt-note' }, note) : null);
}

/**
 * The pictures of a question, to choose from: one for each option, a press on
 * the picture shows it large, a press on the option below answers. Without
 * options, or without onpick, they are only shown.
 * @param {{id: string, images?: Array<{name: string}>, options?: string[]}} q
 * @param {((option: string) => void) | null} onpick
 */
export function pictureChoice(q, onpick) {
  const images = q.images || [];
  if (!images.length) return null;
  const options = q.options || [];
  return h('div', { class: 'picks', dataset: { n: images.length } }, images.map((f, i) => {
    const label = options[i] || '';
    const name = label || `Picture ${i + 1}`;
    const view = h('button', { class: 'pick-view', type: 'button', aria: { label: `Show ${name} large` } }, h('span', { class: 'pick-wait' }, icon('image')));
    const load = (n) => api.questionImage(q.id, n);
    fileURL(f, load).then((src) => {
      const img = h('img', { alt: name, src });
      img.addEventListener('load', () => { view.replaceChildren(img); URL.revokeObjectURL(src); }, { once: true });
    }, () => { view.disabled = true; view.replaceChildren(h('span', { class: 'pick-wait' }, 'Not kept any more')); });
    view.addEventListener('click', async () => {
      let src;
      try { src = await fileURL(f, load); } catch (err) { toastError(err); return; }
      const picked = await sheet({ title: name, size: 'wide' }, (close) => h('div', { class: 'pick-large' },
        h('img', { class: 'file-view', src, alt: name }),
        label && onpick ? h('button', { class: 'btn btn-primary', type: 'button', onclick: () => close(true) }, 'Choose this') : null));
      URL.revokeObjectURL(src);
      if (picked === true) onpick(label);
    });
    return h('figure', { class: 'pick' }, view,
      label && onpick ? h('button', { class: 'btn', type: 'button', onclick: () => onpick(label) }, optionLabel(q, i)) : h('figcaption', { class: 'small muted' }, name));
  }));
}

/**
 * The files attached to something that was sent: pictures with a small view
 * of them, opened by a press; others are downloaded.
 * @param {Array<{name: string, size: number}>} files
 * @param {(name: string) => Promise<Blob>} load
 */
export function attachedFiles(files, load) {
  if (!files || !files.length) return null;
  const url = (f) => fileURL(f, load);
  return h('div', { class: 'msg-files' }, files.map((f) => {
    const picture = !!imageType(f.name);
    const mark = h('span', { class: 'file-mark' }, icon(picture ? 'image' : 'attach'));
    const chip = h('button', { class: 'chip', type: 'button', title: `${f.name} · ${fmtBytes(f.size)}` }, mark, h('span', { class: 'truncate' }, f.name));
    chip.addEventListener('click', async () => {
      try {
        const src = await url(f);
        if (picture) await sheet({ title: f.name, size: 'wide' }, () => h('img', { class: 'file-view', src, alt: f.name }));
        else h('a', { href: src, download: f.name }).click();
        setTimeout(() => URL.revokeObjectURL(src), 10000);
      } catch (err) { toastError(err); }
    });
    if (picture) {
      url(f).then((src) => {
        const img = h('img', { class: 'file-thumb', alt: '' });
        const done = () => URL.revokeObjectURL(src);
        img.addEventListener('load', () => { mark.replaceChildren(img); done(); }, { once: true });
        img.addEventListener('error', done, { once: true });
        img.src = src;
      }, () => { /* no longer kept: the name stays */ });
    }
    return chip;
  }));
}
