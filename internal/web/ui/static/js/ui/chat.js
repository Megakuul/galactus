// The project chat: one window over whatever screen is open, for questions
// about where a project stands. Every user has one chat per project; it is
// kept at the server, so it is the same on every device, and an answer goes
// on when the window or the browser is closed.

import { h, icon } from '../core/dom.js';
import * as api from '../core/api.js';
import * as data from '../core/data.js';
import * as prefs from '../core/prefs.js';
import { scope } from '../core/store.js';
import { chatProject } from '../lib/chat.js';
import { agentLabel, shortCommit } from '../lib/format.js';
import { iconButton, autoGrow, confirm, select, timeEl, errorBox, skeleton, toastError } from './kit.js';
import * as ambience from './ambience.js';
import { attachments, attachedFiles, dropZone } from './attach.js';
import { answerView, answerDone, questionBubble } from './answer.js';

const STARTERS = ['What is going on right now?', 'What is waiting for me?', 'What was finished last?', 'What is still missing?'];

let win = null;

/** Opens the chat, about `projectID` or whatever the screen is about. */
export function openChat(projectID) {
  if (!win) { win = build(); document.body.append(win.el); }
  win.show(projectID);
}
export function toggleChat() {
  if (win && win.isOpen()) win.hide(); else openChat();
}
/** On logout: nothing of the chat may stay on the page. */
export function disposeChat() {
  win?.dispose();
  win = null;
}

/** The files of a question that was just asked, from what the browser still has. */
const sentFiles = (list) => (list.length ? h('div', { class: 'msg-files' }, list.map((f) => h('span', { class: 'chip' },
  f.url ? h('img', { class: 'file-thumb', src: f.url, alt: '' }) : icon('attach'), h('span', { class: 'truncate' }, f.name)))) : null);

function build() {
  const s = scope();
  let project = '';
  let open = false;
  let abort = null;   // set while an answer is followed
  let asking = false; // an answer is being written
  let turn = 0;       // counts loads, so that a late one is dropped

  const thread = h('div', { class: 'aside-thread', role: 'log', aria: { label: 'Project chat', live: 'polite' } });
  const input = h('textarea', { class: 'aside-input', rows: '1', placeholder: 'Ask about this project…', aria: { label: 'Question about the project' }, enterkeyhint: 'send' });
  autoGrow(input, 140);
  const files = attachments({ small: true, onchange: () => { sendBtn.disabled = files.pending(); } });
  files.pasteFrom(input);
  const sendBtn = h('button', { class: 'icon-btn aside-send', type: 'button', title: 'Ask', aria: { label: 'Ask' }, onclick: () => ask() }, icon('send'));
  const stopBtn = h('button', { class: 'icon-btn aside-stop', type: 'button', title: 'Stop this answer', aria: { label: 'Stop this answer' }, hidden: true, onclick: () => api.projects.stopChat(project).catch(toastError) }, icon('stop'));
  const clearBtn = iconButton('trash', 'Forget this chat', { small: true, onclick: () => clear() });
  const pickSlot = h('div', { class: 'grow chat-pick' });
  const el = h('section', { class: 'aside-win chat-win', hidden: true, aria: { label: 'Project chat' } },
    h('header', { class: 'aside-head' }, h('span', { class: 'aside-ic' }, icon('question')), pickSlot, clearBtn, iconButton('x', 'Close (the chat is kept)', { small: true, onclick: () => hide() })),
    thread,
    files.el,
    h('div', { class: 'aside-box' }, files.button, files.input, input, stopBtn, sendBtn));
  dropZone(el, files.add);

  const toEnd = () => { thread.scrollTop = thread.scrollHeight; };
  // Follows the text unless the user has scrolled up to read.
  const follow = () => { if (thread.scrollHeight - thread.scrollTop - thread.clientHeight < 160) toEnd(); };
  const busy = (on) => {
    asking = on;
    ambience.working('chat', on);
    sendBtn.hidden = on;
    stopBtn.hidden = !on;
    clearBtn.disabled = on;
  };

  const projects = () => data.workable();

  let pickSig = '';
  function paintPick() {
    const list = projects();
    const sig = project + '|' + list.map((p) => p.id + p.name).join('|');
    if (sig === pickSig) return;
    pickSig = sig;
    const sel = select(list.map((p) => ({ value: p.id, label: p.name })), project, { aria: { label: 'Project' } });
    sel.addEventListener('change', () => { switchTo(sel.value); input.focus(); });
    pickSlot.replaceChildren(sel);
  }

  function intro() {
    return h('div', { class: 'aside-intro' },
      h('p', null, 'Ask where this project stands: what the agents are doing, what was finished, what is left, why something was decided.'),
      h('p', { class: 'faint' }, 'The answer comes from an agent that reads the default branch and all that was said and done in the sessions. It changes nothing in the project, and the sessions never notice. Tell it to write something down and it adds an idea. It uses one of your accounts.'),
      h('div', { class: 'chat-starters' }, STARTERS.map((q) => h('button', { class: 'btn btn-sm', type: 'button', onclick: () => { input.value = q; ask(); } }, q))));
  }

  const question = (text, attached, id = project) => questionBubble(text, attachedFiles(attached, (name) => api.projects.chatFile(id, name)));

  function message(m) {
    if (m.role === 'user') return question(m.text, m.files);
    const a = answerDone(m.text, m.error, m.ideas, project);
    a.append(h('div', { class: 'xs faint chat-by' }, timeEl(m.time), m.agent ? ` · ${agentLabel(m.agent)}` : '', m.commit ? [' · ', h('span', { class: 'mono' }, shortCommit(m.commit))] : null));
    return a;
  }

  function leaveAnswer() {
    turn++;
    if (abort) abort.abort();
    abort = null;
    busy(false);
  }

  function switchTo(id) {
    if (id === project) return;
    if (project) prefs.drafts.set(`chat.${project}`, input.value);
    project = id;
    prefs.ui.set('chat.project', id);
    input.value = prefs.drafts.get(`chat.${id}`);
    input.dispatchEvent(new Event('input'));
    paintPick();
    load();
  }

  async function load() {
    leaveAnswer();
    const mine = turn;
    if (!project) { thread.replaceChildren(h('p', { class: 'muted small' }, 'There is no project to ask about yet.')); return; }
    if (!thread.childElementCount || thread.dataset.project !== project) thread.replaceChildren(skeleton({ rows: 3 }));
    thread.dataset.project = project;
    let chat;
    try {
      chat = await api.projects.chat(project);
    } catch (err) {
      if (mine === turn) thread.replaceChildren(errorBox(err, () => load(), 'The chat could not be loaded'));
      return;
    }
    // Asked meanwhile, or another project was picked.
    if (mine !== turn) return;
    thread.replaceChildren(...(chat.messages.length ? chat.messages.map(message) : [intro()]));
    const last = chat.messages[chat.messages.length - 1];
    if (chat.busy) stream('Thinking…', (onEvent, o) => api.projects.followChat(project, onEvent, o));
    else if (last && last.role === 'user') thread.append(answerDone('', 'This was not answered: Galactus was restarted. Ask again.'));
    toEnd();
  }

  async function stream(waiting, request) {
    const ctl = new AbortController();
    abort = ctl;
    const mine = turn;
    const view = answerView(waiting, follow, project);
    thread.append(view.el);
    toEnd();
    busy(true);
    let err = null;
    let ended = false;
    try {
      await request((ev) => { if (ev.done || ev.error) ended = true; view.event(ev); }, { signal: ctl.signal });
    } catch (e) { err = e; }
    if (mine !== turn) return err; // another chat is shown by now
    abort = null;
    busy(false);
    if (!ended && !(err && err.status)) {
      // The connection was lost, not the answer.
      setTimeout(() => { if (mine === turn && open) load(); }, 1500);
      return err;
    }
    view.finish(err, 'The question could not be asked.');
    if (open && !matchMedia('(pointer: coarse)').matches) input.focus();
    return err;
  }

  async function ask() {
    const text = input.value.trim();
    if (!text || asking || !project || files.pending()) return;
    const sent = files.take();
    input.value = '';
    input.dispatchEvent(new Event('input'));
    prefs.drafts.set(`chat.${project}`, '');
    turn++;
    thread.querySelector('.aside-intro')?.remove();
    const id = project;
    // The pictures are still here; the server's copies come with the next load.
    thread.append(questionBubble(text, sentFiles(sent)));
    const err = await stream('Reading the project…', (onEvent, o) => api.projects.askChat(id, text, sent.map((f) => f.ref), onEvent, o));
    if (err && err.status) {
      // Refused: nothing was asked, so what was attached goes back to the box.
      files.put(sent);
      if (!input.value && project === id) { input.value = text; input.dispatchEvent(new Event('input')); }
      return;
    }
    // Leaving the chat ends only the listening, perhaps before the server took
    // the files; it drops them itself then.
    if (!err) for (const f of sent) { api.attachments.discard(f.ref); if (f.url) URL.revokeObjectURL(f.url); }
  }

  async function clear() {
    const p = data.projects.get(project);
    if (!await confirm({ title: 'Forget this chat?', message: `Your questions about ${p ? p.name : 'this project'} and their answers are deleted. The next question starts afresh.`, confirmLabel: 'Forget', danger: true })) return;
    try { await api.projects.clearChat(project); load(); } catch (err) { toastError(err); }
  }

  input.addEventListener('keydown', (e) => {
    if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) { e.preventDefault(); ask(); }
  });
  el.addEventListener('keydown', (e) => { if (e.key === 'Escape') { e.stopPropagation(); hide(); } });
  s.on(data.projects, () => { if (open) paintPick(); });

  async function show(wanted) {
    const was = open;
    open = true;
    document.body.classList.add('chat-open');
    el.hidden = false;
    input.focus();
    try { await data.need('projects'); } catch { /* the list says so where it is shown */ }
    if (!open) return;
    const id = chatProject({ wanted, path: location.pathname, sessions: data.sessions.value, projects: projects(), last: prefs.ui.get('chat.project', '') });
    paintPick();
    // An open window stays with its project unless one was asked for.
    if (was && !wanted && project) return;
    if (id !== project) switchTo(id);
    else if (!was) load();
  }

  function hide() {
    if (!open) return;
    open = false;
    document.body.classList.remove('chat-open');
    el.hidden = true;
    if (project) prefs.drafts.set(`chat.${project}`, input.value);
    leaveAnswer();
  }

  return { el, show, hide, isOpen: () => open, dispose() { hide(); s.dispose(); el.remove(); } };
}
