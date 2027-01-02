// The message box of a session: multi-line text with markdown preview,
// attachments (pick, paste, drop), the queue of messages waiting for the
// current turn, quick prompts ("/name"), dictation, quick actions, and a
// draft that survives leaving the screen.

import { h, icon, mount, isTouch } from '../../core/dom.js';
import * as api from '../../core/api.js';
import * as data from '../../core/data.js';
import * as prefs from '../../core/prefs.js';
import { mayUse, shares } from '../../core/me.js';
import { plural, debounce, agentShort } from '../../lib/format.js';
import { needsLogin } from '../../lib/usage.js';
import { fuzzy } from '../../lib/fuzzy.js';
import { byPriority } from '../../lib/priority.js';
import { queueWait } from '../../lib/queue.js';
import { closedText } from '../../lib/cleanup.js';
import { accountFor, blockedUntil, freeLine } from '../../lib/usage.js';
import { markdown } from '../../ui/content.js';
import { busy, toast, toastError, menu, iconButton, countdown, button, timeEl } from '../../ui/kit.js';
import { attachments } from '../../ui/attach.js';
import { loginButton } from './handoff.js';
import { free, lookForFree, moveButton } from './elsewhere.js';
import { priorityFlag } from '../../ui/priority.js';
import * as sound from '../../ui/sound.js';

/** Why a session waits at a limit: the account's, that of its model, or what the owner keeps free. */
function limitText(sess) {
  const acct = data.accounts.get(sess.account_id) || {};
  const block = blockedUntil(accountFor(acct, sess.model));
  if (block?.headroom) return 'Only what the account\'s owner keeps free is left';
  if (block && !blockedUntil(acct)) return `${data.modelName(sess.agent, sess.model) || 'The model'} is used up on this account`;
  return 'The account hit its usage limit';
}

/** What becomes of a message sent now: [in bold, the rest]. */
function destination(state, who, room) {
  if (room) return [`Joins ${who}'s queue`, ', sent when the server has room'];
  switch (state) {
    // A question is asked in the middle of a turn, so that one is still going.
    case 'waiting':
    case 'running': return [`Joins ${who}'s queue`, ', sent when this turn ends'];
    case 'paused': return [`Joins ${who}'s queue`, ', sent when you resume'];
    case 'limited': return [`Joins ${who}'s queue`, ', sent when the limit lifts'];
    case 'closed': return [`Goes to ${who}`, ' at once and opens the session again'];
    default: return [`Goes to ${who}`, ' at once'];
  }
}

const Recognition = typeof window !== 'undefined' ? window.SpeechRecognition || window.webkitSpeechRecognition : null;

/**
 * @param {object} model the session model
 * @param {{actions: () => Array, onSent: () => void, onHandoff: () => void}} opts
 */
export function createComposer(model, opts) {
  const s = model.scope.child();
  const id = model.id;
  let preview = false;
  let sending = false;

  const banner = h('div', { class: 'composer-banner', hidden: true });
  const queueEl = h('div', { class: 'composer-queue', hidden: true });
  // Stored in the session at once; the message names the paths.
  const files = attachments({ session: id, max: Infinity, onchange: () => paintSend() });
  const slashEl = h('div', { class: 'slash', hidden: true, role: 'listbox', aria: { label: 'Quick prompts' } });
  const input = h('textarea', { class: 'composer-input', rows: 1, placeholder: 'Message the agent…', aria: { label: 'Message to the agent' }, enterkeyhint: isTouch() ? 'enter' : 'send' });
  const previewEl = h('div', { class: 'composer-preview', hidden: true });

  const slashBtn = iconButton('slash', 'Quick prompts', { onclick: () => toggleSlash(true) });
  const previewBtn = iconButton('eye', 'Preview markdown', { pressed: false, onclick: () => setPreview(!preview) });
  const micBtn = Recognition ? iconButton('mic', 'Dictate', { pressed: false, onclick: () => toggleDictation() }) : null;
  const actionsBtn = iconButton('bolt', 'Quick actions', { onclick: () => menu(actionsBtn, opts.actions(), { title: 'Quick actions' }) });
  actionsBtn.setAttribute('aria-haspopup', 'menu');
  const stopBtn = h('button', { class: 'composer-stop', type: 'button', title: 'Interrupt the agent (Esc)', aria: { label: 'Interrupt the agent' }, hidden: true }, icon('stop'));
  // Silent on the press: the message is heard when it has gone (send/queue).
  const sendBtn = h('button', { class: 'composer-send', type: 'submit', title: 'Send (Ctrl+Enter)', dataset: { sound: 'none' }, aria: { label: 'Send' } }, icon('send'));
  // Says where the text goes: the box for ideas looks alike and does something else.
  const destEl = h('div', { class: 'composer-dest' });
  const nowBtn = h('button', { class: 'btn btn-sm btn-ghost composer-now', type: 'button', hidden: true, title: 'Interrupt the current turn and deliver this message at once' }, icon('bolt'), 'Send now');
  nowBtn.addEventListener('click', () => send(true));

  const form = h('form', { class: 'composer-box' },
    destEl, files.el, slashEl,
    h('div', { class: 'composer-field' }, input, previewEl),
    h('div', { class: 'composer-bar' }, files.button, slashBtn, previewBtn, micBtn, actionsBtn, h('span', { class: 'grow' }), nowBtn, stopBtn, sendBtn),
    files.input);
  const closedEl = h('div', { class: 'composer-closed', hidden: true });
  const el = h('div', { class: 'composer' }, banner, queueEl, form, closedEl);

  // ------------------------------------------------------------- sizing

  const fit = () => {
    input.style.height = 'auto';
    const max = Math.min(280, Math.round(window.innerHeight * 0.4));
    input.style.height = `${Math.min(input.scrollHeight, max)}px`;
    input.style.overflowY = input.scrollHeight > max ? 'auto' : 'hidden';
  };

  const saveDraft = debounce(() => prefs.drafts.set(id, input.value), 300);
  const ready = () => !files.pending() && (input.value.trim() !== '' || files.refs().length > 0);
  const paintSend = () => {
    sendBtn.disabled = sending;
    const state = model.session.value ? model.session.value.state : 'idle';
    const running = state === 'running';
    const paused = state === 'paused' || model.tl.pausing;
    const limited = state === 'limited';
    stopBtn.hidden = !running || paused;
    sendBtn.title = paused ? 'Queue until the session is resumed (Ctrl+Enter)' : limited ? 'Queue until the usage limit lifts (Ctrl+Enter)' : running ? 'Queue for the end of this turn (Ctrl+Enter)' : 'Send (Ctrl+Enter)';
    sendBtn.classList.toggle('is-queue', running || paused || limited);
    nowBtn.hidden = !running || paused || !ready() || sending;
  };

  // ------------------------------------------------------------- sending

  async function send(now = false) {
    if (!ready() || sending) return;
    let text = input.value.trim();
    const paths = files.refs();
    // The agent reads files from its working tree; name them in the message.
    if (paths.length) text = `${text}${text ? '\n\n' : ''}Attached files: ${paths.join(', ')}`;
    sending = true;
    // During a turn a plain send only joins the queue; it sounds different.
    const queued = now !== true && ['running', 'paused'].includes(model.session.value?.state);
    paintSend();
    try {
      try {
        await model.send(text, now === true);
      } catch (err) {
        // A server without "now": queue it and stop the turn instead.
        if (now !== true || !api.isMissing(err)) throw err;
        await model.send(text);
        await model.interrupt();
      }
      sound.play(queued ? 'queue' : 'send');
      input.value = '';
      prefs.drafts.set(id, '');
      saveDraft.cancel();
      files.clear();
      setPreview(false);
      fit();
      opts.onSent();
    } catch (err) {
      toastError(err);
    } finally {
      sending = false;
      paintSend();
    }
  }

  form.addEventListener('submit', (e) => {
    e.preventDefault();
    if (ready() || sending) { send(); return; }
    // Nothing to send yet: lead to the field instead of looking switched off.
    setPreview(false);
    input.focus();
    toast(files.pending() ? 'A file is still uploading.' : 'Write a message first.');
  });
  stopBtn.addEventListener('click', () => busy(stopBtn, async () => { await model.interrupt(); toast('Interrupt sent.', { tone: 'ok' }); }));

  input.addEventListener('input', () => { fit(); paintSend(); saveDraft(); paintSlash(); });
  input.addEventListener('keydown', (e) => {
    if (!slashEl.hidden && slashKey(e)) return;
    if (e.key === 'Enter' && !e.isComposing) {
      // A hardware keyboard sends with Enter; on a touch keyboard Enter is a
      // new line and the button sends. Ctrl/Cmd+Enter always sends.
      if (e.ctrlKey || e.metaKey || (!e.shiftKey && !isTouch())) { e.preventDefault(); send(); }
      return;
    }
    if (e.key === 'Escape' && !input.value && model.session.value?.state === 'running') { e.preventDefault(); stopBtn.click(); }
  });

  // ------------------------------------------------------------- preview

  function setPreview(on) {
    preview = on && input.value.trim() !== '';
    previewBtn.setAttribute('aria-pressed', String(preview));
    previewEl.hidden = !preview;
    input.hidden = preview;
    if (preview) mount(previewEl, markdown(input.value));
    else previewEl.replaceChildren();
  }

  files.pasteFrom(input);

  // ---------------------------------------------------------------- queue

  // The queue is read from the session's events (a "queued" note per
  // message, removed when it is delivered or cancelled).
  function paintQueue() {
    const sess = model.session.value;
    const list = [...model.tl.queue.values()].sort(byPriority);
    const count = Math.max(list.length, sess ? sess.queued_messages || 0 : 0);
    queueEl.hidden = count === 0 || !sess || sess.state === 'closed' || !mayUse('project', sess.project_id);
    if (queueEl.hidden) return;
    const paused = sess.state === 'paused' || model.tl.pausing;
    const limited = sess.state === 'limited';
    const chips = list.map((q) => {
      const now = h('button', { class: 'chip-act', type: 'button', title: limited ? 'Try the account now, with this message first' : sess.state === 'failed' ? 'Try again, with this message first' : sess.waits_for_disk ? 'Put this message first; it is delivered when the disk has room' : sess.waits_for_room ? 'Deliver this message now, although the server is short of memory' : 'Interrupt the current turn and deliver this message now' }, 'Send now');
      now.addEventListener('click', () => busy(now, async () => { await model.sendQueuedNow(q); toast('Delivering now.', { tone: 'ok' }); }));
      const x = h('button', { class: 'chip-x', type: 'button', aria: { label: 'Remove from queue' } }, icon('x'));
      x.addEventListener('click', () => busy(x, () => model.unqueue(q.id)));
      return h('span', { class: 'chip queue-chip', title: q.text }, priorityFlag(q.priority, (p) => api.sessions.prioritize(id, q.id, p)), h('span', { class: 'truncate' }, q.text.split('\n')[0]), paused ? null : now, x);
    });
    // Messages queued before the loaded part of the history are only counted.
    if (count > list.length) chips.push(h('span', { class: 'chip queue-chip' }, icon('queue'), plural(count - list.length, 'earlier message')));
    const { pausing, terminal, silentSince, turnAt } = model.tl;
    const why = queueWait(sess.state, { pausing, terminal, silentSince, turnAt, room: sess.waits_for_room, disk: sess.waits_for_disk, login: needsLogin(data.accounts.get(sess.account_id)) });
    mount(queueEl, h('span', { class: ['queue-why xs', why.stuck && 'is-stuck'] }, why.text, why.since ? [' ', timeEl(why.since)] : null), h('div', { class: 'queue-chips' }, chips));
  }

  // --------------------------------------------------------- quick prompts

  let slashSel = 0;
  let slashList = [];
  let slashForced = false;

  function slashQuery() {
    const m = /^\/([a-z0-9-]*)$/i.exec(input.value);
    return m ? m[1].toLowerCase() : null;
  }

  function paintSlash() {
    const q = slashQuery();
    if (q === null && !slashForced) { slashEl.hidden = true; return; }
    const all = prefs.quickPrompts.value;
    slashList = q ? all.map((p) => ({ p, m: fuzzy(q, p.name) })).filter((x) => x.m).sort((a, b) => b.m.score - a.m.score).map((x) => x.p) : all;
    slashSel = Math.min(slashSel, Math.max(0, slashList.length - 1));
    slashEl.hidden = false;
    mount(slashEl,
      slashList.length ? slashList.map((p, i) => {
        const b = h('button', { class: 'slash-item', type: 'button', role: 'option', aria: { selected: String(i === slashSel) } },
          h('span', { class: 'mono slash-name' }, '/' + p.name), h('span', { class: 'truncate muted' }, p.text));
        // Keep the keyboard up on phones.
        b.addEventListener('pointerdown', (e) => e.preventDefault());
        b.addEventListener('click', () => pickSlash(p));
        return b;
      }) : h('div', { class: 'slash-empty small muted' }, 'No quick prompt matches.'),
      h('a', { class: 'slash-manage xs', href: '/profile#prompts' }, icon('settings'), 'Manage quick prompts'));
  }

  function pickSlash(p) {
    input.value = p.text;
    slashForced = false;
    slashEl.hidden = true;
    fit(); paintSend(); saveDraft();
    input.focus();
    input.setSelectionRange(input.value.length, input.value.length);
  }

  function toggleSlash(force) {
    slashForced = force && slashEl.hidden;
    slashSel = 0;
    if (slashForced) { paintSlash(); input.focus(); } else slashEl.hidden = true;
  }

  function slashKey(e) {
    if (e.key === 'ArrowDown') { slashSel = (slashSel + 1) % Math.max(1, slashList.length); paintSlash(); e.preventDefault(); return true; }
    if (e.key === 'ArrowUp') { slashSel = (slashSel - 1 + slashList.length) % Math.max(1, slashList.length); paintSlash(); e.preventDefault(); return true; }
    if ((e.key === 'Enter' || e.key === 'Tab') && slashList[slashSel]) { e.preventDefault(); pickSlash(slashList[slashSel]); return true; }
    if (e.key === 'Escape') { e.preventDefault(); slashForced = false; slashEl.hidden = true; return true; }
    return false;
  }
  s.listen(document, 'pointerdown', (e) => { if (!slashEl.hidden && !form.contains(e.target)) { slashForced = false; slashEl.hidden = true; } });

  // -------------------------------------------------------------- dictation

  let rec = null;
  function toggleDictation() {
    if (rec) { rec.stop(); return; }
    rec = new Recognition();
    rec.continuous = true;
    rec.interimResults = true;
    rec.lang = navigator.language || 'en-US';
    const base = input.value && !/\s$/.test(input.value) ? input.value + ' ' : input.value;
    let final = '';
    rec.onresult = (ev) => {
      let interim = '';
      for (let i = ev.resultIndex; i < ev.results.length; i++) {
        if (ev.results[i].isFinal) final += ev.results[i][0].transcript;
        else interim += ev.results[i][0].transcript;
      }
      input.value = base + final + interim;
      fit(); paintSend();
    };
    rec.onerror = (ev) => {
      if (ev.error === 'not-allowed' || ev.error === 'service-not-allowed') toast('The microphone is blocked for this site.', { tone: 'warning' });
      else if (ev.error !== 'aborted' && ev.error !== 'no-speech') toast(`Dictation stopped: ${ev.error}`, { tone: 'warning' });
    };
    rec.onend = () => {
      rec = null;
      micBtn.setAttribute('aria-pressed', 'false');
      micBtn.classList.remove('is-recording');
      saveDraft();
    };
    try {
      rec.start();
      micBtn.setAttribute('aria-pressed', 'true');
      micBtn.classList.add('is-recording');
    } catch { rec = null; }
  }

  // ------------------------------------------------------------ state wiring

  function paintState() {
    const sess = model.session.value;
    if (!sess) return;
    const closed = sess.state === 'closed';
    // Shared with the user to view: they read, somebody else steers.
    const watching = !mayUse('project', sess.project_id);
    // Its work goes on in the session it was handed to; any other goes on when it is written to.
    const next = closed ? data.sessions.value.find((x) => x.handoff_from === sess.id) : null;
    form.hidden = watching || !!next;
    closedEl.hidden = !form.hidden;
    if (watching) {
      mount(closedEl, icon('eye'), h('span', { class: 'grow' }, closed ? 'This session is closed.' : 'You can follow this session. To steer it, ask for its project to be shared with you to work in.'));
    } else if (next) {
      mount(closedEl, icon('archive'), h('span', { class: 'grow' }, 'This session was handed over. Its work goes on in another one.'), button('Open it', { size: 'sm', kind: 'primary', href: `/sessions/${next.id}` }));
    }
    let content = null;
    lookForFree(sess);
    if (closed) {
      content = [icon('archive'), h('span', { class: 'grow' }, closedText(model.tl.state?.auto))];
      banner.dataset.tone = 'muted';
    } else if (sess.state === 'limited') {
      const other = free.value[sess.id];
      const tryNow = button('Try now', { size: 'sm', title: 'Ask the account again although its limit has not lifted yet', onclick: () => busy(tryNow, () => model.resume()).catch(() => {}) });
      content = [icon('hourglass'), h('span', { class: 'grow' }, limitText(sess), sess.limited_until ? [' · lifts in ', countdown(sess.limited_until, { done: 'a moment' })] : null,
        other?.by_itself || model.autoResume.value == null ? null : model.autoResume.value ? ', then the session continues by itself' : sess.queued_messages ? ', then your message is delivered' : ', then it waits for you',
        other ? ['. ', freeLine(other)] : null),
        other && !other.by_itself ? moveButton(sess, other) : null, tryNow, button('Hand off', { size: 'sm', onclick: opts.onHandoff })];
      banner.dataset.tone = 'warning';
    } else if (sess.state === 'waiting' && model.questions.value.length) {
      const list = model.questions.value;
      const mine = list.filter((q) => !data.forName(q.for)).length;
      content = [icon('question'), h('span', { class: 'grow' }, mine ? `${plural(mine, 'question')} waiting for your answer` : `Waiting for an answer from ${data.forName(list[0].for)}`),
        button('Show', { size: 'sm', onclick: opts.onShowQuestion })];
      banner.dataset.tone = mine ? 'attention' : 'muted';
    } else if (sess.state === 'paused') {
      const go = button('Resume', { size: 'sm', icon: 'play', onclick: () => busy(go, () => model.resume()).catch(() => {}) });
      content = [icon('pause'), h('span', { class: 'grow' }, sess.packed ? 'Packed: its files are in an archive to save space. Resume puts them back, which can take some minutes, and it continues where it was.' : 'Paused. Nothing of this session is running; it continues where it left off.'), go];
      banner.dataset.tone = 'muted';
    } else if (sess.state === 'failed' && needsLogin(data.accounts.get(sess.account_id))) {
      const acct = data.accounts.get(sess.account_id);
      content = [icon('key'), h('span', { class: 'grow' }, 'The account ', h('b', null, acct.label), ' has lost its login. The session continues by itself once you have logged in.'), loginButton(acct), button('Hand off', { size: 'sm', onclick: opts.onHandoff })];
      banner.dataset.tone = 'danger';
    } else if (sess.state === 'failed') {
      content = [icon('alert-circle'), h('span', { class: 'grow' }, 'The session stopped with an error. Send a message to try again.')];
      banner.dataset.tone = 'danger';
    }
    banner.hidden = !content || form.hidden;
    if (content) mount(banner, content);
    const who = agentShort(sess.agent);
    input.placeholder = sess.state === 'waiting' ? 'Answer above, or send a message…' : `Message ${who}…`;
    const [fate, rest] = destination(model.tl.pausing ? 'paused' : sess.state, who, sess.waits_for_room && sess.state === 'running');
    mount(destEl, icon('message'), h('span', { class: 'truncate' }, h('b', null, fate), rest));
    paintSend();
    paintQueue();
  }

  s.on(model.session, paintState);
  s.on(shares, paintState);
  s.on(data.accounts, paintState);
  s.on(free, paintState);
  s.on(model.questions, paintState);
  s.on(model.autoResume, paintState);
  s.on(model.changed, () => { paintSend(); paintQueue(); });
  s.listen(window, 'resize', fit);
  s.add(() => { if (rec) rec.abort(); saveDraft.flush(); files.clear(); });

  input.value = prefs.drafts.get(id) || '';
  requestAnimationFrame(fit);
  paintState();

  return {
    el,
    focus: () => { if (!form.hidden) input.focus(); },
    addFiles: files.add,
    /** Puts text into the box (a quick action that wants review first). */
    setText(text) { input.value = text; fit(); paintSend(); saveDraft(); input.focus(); },
    dispose: () => s.dispose(),
  };
}
