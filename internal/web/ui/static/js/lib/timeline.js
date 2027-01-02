// Turns a session's event stream (core.Event, as normalised by the Claude
// Code, Codex and Gemini adapters) into what the session screen shows: an
// ordered list of items with tool calls paired with their results and
// sub-agent events nested under the tool call that started them, the current
// plan, the turn outline, token totals and the text being streamed. Pure.
//
// Events must be added in ascending seq order. Earlier pages are prepended
// with prepend(), which rebuilds: a tool result whose tool_use was on an
// earlier page only resolves then.

import { describe, todoItems, outputText, oneLine, plainError } from './tools.js';
import { diffTexts } from './diff.js';

function dataOf(ev) {
  const d = ev && ev.data;
  if (d && typeof d === 'object') return d;
  if (typeof d === 'string') {
    try { const j = JSON.parse(d); return j && typeof j === 'object' ? j : { text: d }; } catch { return { text: d }; }
  }
  return {};
}

const str = (v) => (typeof v === 'string' ? v : v == null ? '' : String(v));

/** Text of a user/assistant/thinking event, which may be a string or blocks. */
function textOf(d) {
  if (typeof d.text === 'string') return d.text;
  if (Array.isArray(d.text)) return outputText(d.text);
  if (typeof d.message === 'string') return d.message;
  return '';
}

const ATTACH_RE = /\n*^Attached files?:[ \t]*((?:\n?[ \t]*(?:[-*] )?\S.*)+)\s*$/m;

/** Splits "Attached files: a, b" (as the composer writes it) off a prompt. */
export function splitAttachments(text) {
  const m = ATTACH_RE.exec(text);
  if (!m || m.index + m[0].length < text.trimEnd().length) return { text, files: [] };
  const files = m[1].split(/[\n,]/).map((s) => s.replace(/^[ \t]*[-*] /, '').trim()).filter(Boolean);
  return { text: text.slice(0, m.index).trimEnd(), files };
}

/** A message nobody typed, as its first sentence and the rest, which is folded.
 *  Agents know the program by its technical name; people see the shown one. */
export function noteParts(text) {
  const t = str(text).trim().replace(/\bGalactus\b/g, 'Raincall');
  const end = /[.:?!](?=\s)|\n/.exec(t);
  if (!end) return { title: t.replace(/:$/, ''), body: '' };
  return { title: t.slice(0, end.index + 1).replace(/[:.\n]$/, ''), body: t.slice(end.index + 1).trim() };
}

/** The `galactus` commands shown as cards: things the user acts on. */
export const CARD_SUBS = ['run', 'ask', 'preview', 'deploy', 'pr', 'artifact'];

/** Whether a tool call is drawn as a card of its own. */
export const isCard = (item) => item.type === 'tool' && item.view.kind === 'galactus' && CARD_SUBS.includes(item.view.sub);

// What goes into a stack of steps: the routine work between two things worth
// reading (a reply, a card, a sub-agent). Thoughts ride along, or every stack
// would end at the next one.
function stackable(item) {
  if (item.type === 'thinking') return true;
  return item.type === 'tool' && item.view.kind !== 'task' && !isCard(item);
}

const STEP_WORDS = {
  shell: ['command', 'commands'], galactus: ['command', 'commands'], read: ['read', 'reads'], edit: ['edit', 'edits'], write: ['edit', 'edits'],
  files: ['edit', 'edits'], patch: ['edit', 'edits'], search: ['search', 'searches'], fetch: ['web lookup', 'web lookups'],
  websearch: ['web lookup', 'web lookups'], todo: ['plan update', 'plan updates'],
};

/**
 * What a stack of steps did, for its one-line header:
 * {steps, parts: ['7 commands', '2 edits'], running: [item], failed, last}.
 */
export function stepSummary(group) {
  const counts = new Map();
  const running = [];
  let steps = 0;
  let failed = 0;
  let last = null;
  for (const it of group.children) {
    if (it.type !== 'tool') continue;
    steps++;
    last = it;
    if (it.isError) failed++;
    if (!it.done && !it.stale) running.push(it);
    const words = STEP_WORDS[it.view.kind] || ['tool call', 'tool calls'];
    const c = counts.get(words[0]) || { n: 0, words };
    c.n++;
    counts.set(words[0], c);
  }
  const parts = [...counts.values()].map((c) => `${c.n} ${c.n === 1 ? c.words[0] : c.words[1]}`);
  return { steps, parts, running, failed, last };
}

/** Every tool call under a list of items, looking through stacks (not into sub-agents). */
export function toolsIn(items) {
  const out = [];
  for (const it of items) {
    if (it.type === 'steps') out.push(...it.children.filter((c) => c.type === 'tool'));
    else if (it.type === 'tool') out.push(it);
  }
  return out;
}

export class Timeline {
  constructor() { this.reset(); }

  reset() {
    this.events = [];      // every event kept, ascending (raw events are not kept)
    this.items = [];       // top-level items in display order
    this.tools = new Map(); // tool id -> tool item, any depth
    this.plan = null;      // {items, done, total, seq, time}
    this.turns = [];       // [{key, seq, time, text}] one per real user message
    this.firstSeq = 0;
    this.lastSeq = 0;
    this.state = null;     // last state event: {state, detail, until, time, auto}
    this.usage = { input: 0, output: 0, cached: 0, cost: 0, durationMs: 0, turns: 0, rate: null };
    this.stream = { text: '', thinking: '', tool: null }; // tool: {id, name, size} of the call being written
    this.files = new Map(); // path -> {path, added: bool, calls: [tool item]}
    this.pausing = false;  // the agent is writing down its status for a pause
    this.turnAt = null;    // when the agent got the last prompt
    this.silentSince = null; // set while the turn is reported as stalled
    this.terminal = false; // somebody has the CLI's own terminal open
    this.queue = new Map(); // message id -> {id, text, time, priority}: sent, waiting for the turn to end
    this.rev = 0;          // bumped on every change
    this.changed = new Set(); // keys of items changed since takeChanged()
  }

  /** Adds events (any order within the batch); ignores ones already seen. */
  add(events) {
    const list = (Array.isArray(events) ? events : [events]).filter((e) => e && e.kind !== 'raw' && e.kind !== 'delta');
    list.sort((a, b) => a.seq - b.seq);
    let added = 0;
    for (const ev of list) {
      if (ev.seq && ev.seq <= this.lastSeq) continue;
      this.events.push(ev);
      this.#apply(ev);
      added++;
    }
    return added;
  }

  /** Adds a page of earlier events and rebuilds. */
  prepend(events) {
    const fresh = (events || []).filter((e) => e && e.kind !== 'raw' && e.kind !== 'delta' && (!this.firstSeq || e.seq < this.firstSeq));
    if (!fresh.length) return 0;
    const all = fresh.concat(this.events).sort((a, b) => a.seq - b.seq);
    const stream = this.stream;
    this.reset();
    for (const ev of all) { this.events.push(ev); this.#apply(ev); }
    this.stream = stream;
    return fresh.length;
  }

  /** A streaming piece from the session.delta topic. */
  delta(d) {
    if (!d) return;
    const piece = str(d.text);
    // A sub-agent's writing belongs to its thread, which shows the finished
    // pieces; mixed into the main reply it would read as the agent's own.
    if (d.parent_tool_use_id) return;
    if (d.tool) {
      // The input of a tool call arrives as fragments of JSON. They are held
      // back: the call appears as a step once it is complete.
      const id = str(d.tool.id);
      const cur = this.stream.tool;
      if (cur && cur.id === id) cur.size += piece.length;
      else this.stream.tool = { id, name: str(d.tool.name), size: piece.length };
      this.rev++;
      return;
    }
    if (!piece) return;
    if (d.thinking) this.stream.thinking += piece;
    else this.stream.text += piece;
    this.rev++;
  }

  takeChanged() {
    const c = this.changed;
    this.changed = new Set();
    return c;
  }

  #touch(item) {
    item.rev = (item.rev || 0) + 1;
    // A change inside a sub-agent thread redraws the thread's root.
    let top = item;
    while (top.parent) { top = top.parent; top.rev++; }
    this.changed.add(top.key);
    this.rev++;
  }

  #push(item, parentID) {
    const parent = (parentID && this.tools.get(parentID)) || null;
    const list = parent ? parent.children : this.items;
    if (stackable(item)) {
      // Consecutive steps share one stack. It exists from the first step on,
      // so the list never has to swap an item for its stack later.
      let stack = list[list.length - 1];
      if (!stack || stack.type !== 'steps') {
        stack = { key: 'g' + item.key, seq: item.seq, time: item.time, rev: 0, parent, type: 'steps', children: [] };
        list.push(stack);
      }
      item.parent = stack;
      stack.children.push(item);
      this.#touch(item);
      return;
    }
    item.parent = parent;
    list.push(item);
    this.#touch(item);
  }

  #apply(ev) {
    const d = dataOf(ev);
    const seq = ev.seq || 0;
    if (!this.firstSeq || seq < this.firstSeq) this.firstSeq = seq;
    if (seq > this.lastSeq) this.lastSeq = seq;
    const base = { key: 's' + seq, seq, time: ev.time, rev: 0, parent: null };
    const parentID = str(d.parent_tool_use_id);

    switch (ev.kind) {
      case 'user': {
        const full = textOf(d);
        if (!d.synthetic && !parentID) { this.turnAt = ev.time; this.silentSince = null; }
        // What Galactus or the CLI wrote is not the user's words.
        if (d.synthetic || d.follow_up || d.auto) {
          this.#push({ ...base, type: 'system', text: full, interrupted: /^\[Request interrupted/.test(full) }, parentID);
          break;
        }
        // A queued message is delivered under the ID it was queued with.
        if (d.id) this.queue.delete(str(d.id));
        const { text, files } = splitAttachments(full);
        const item = { ...base, type: 'user', text, files };
        this.#push(item, parentID);
        if (!parentID) this.turns.push({ key: item.key, seq, time: ev.time, text: oneLine(text, 140) || (files.length ? `${files.length} file(s)` : '(empty message)') });
        break;
      }
      case 'assistant':
        if (!parentID) { this.stream.text = ''; this.stream.tool = null; }
        this.#push({ ...base, type: 'assistant', text: textOf(d) }, parentID);
        break;
      case 'thinking':
        if (!parentID) this.stream.thinking = '';
        this.#push({ ...base, type: 'thinking', text: textOf(d) }, parentID);
        break;
      case 'tool_use': {
        const id = str(d.id) || base.key;
        const existing = this.tools.get(id);
        // Codex re-emits a todo_list with the same id as it progresses. Its
        // item ids also restart with every turn (one process per turn), so
        // an id whose call already has a result names a new call.
        if (existing && !existing.done) {
          existing.input = d.input;
          existing.view = describe(existing.name, d.input);
          existing.updated = ev.time;
          if (this.stream.tool && this.stream.tool.id === id) this.stream.tool = null;
          this.#touch(existing);
          this.#track(existing, seq, ev.time);
          break;
        }
        if (!parentID) { this.stream.text = ''; this.stream.thinking = ''; }
        if (this.stream.tool && (!parentID || this.stream.tool.id === id)) this.stream.tool = null;
        const item = {
          ...base, type: 'tool', id, name: str(d.name), input: d.input, view: describe(str(d.name), d.input),
          output: undefined, isError: false, done: false, endTime: null, children: [],
        };
        this.tools.set(id, item);
        this.#push(item, parentID);
        this.#track(item, seq, ev.time);
        break;
      }
      case 'tool_result': {
        const item = this.tools.get(str(d.id));
        if (!item) break; // its tool_use is on a page not loaded yet
        // A sub-agent in the background: this only says that it was started.
        // A task event tells when it ends.
        if (item.view.kind === 'task' && !d.is_error && /^Async agent launched/.test(outputText(d.output))) {
          if (!item.done) { item.background = true; this.#touch(item); }
          break;
        }
        item.output = d.output;
        item.isError = !!d.is_error;
        item.done = true;
        item.endTime = ev.time;
        if (item.view.kind === 'todo' && d.output && typeof d.output === 'object' && !Array.isArray(d.output)) {
          // Codex: the completed item carries the final list.
          const items = todoItems(d.output);
          if (items.length) {
            item.view = { ...item.view, items, done: items.filter((t) => t.status === 'completed').length, total: items.length };
            this.#setPlan(items, seq, ev.time);
          }
        }
        this.#touch(item);
        break;
      }
      case 'state': {
        this.state = { state: str(d.state), detail: str(d.detail), until: d.until || null, time: ev.time, auto: d.auto_closed === true };
        // State events double as the session manager's notes. The queue's
        // bookkeeping is shown as chips at the message box, an attached file
        // with the message that names it; everything else that has something
        // to say becomes a line. Plain running/idle is visible from the turn.
        if ('attached' in d) this.terminal = d.attached === true;
        if (d.stalled === true) this.silentSince = new Date(new Date(ev.time).getTime() - (Number(d.silent_seconds) || 0) * 1000).toISOString();
        else if (d.stalled === false || (d.state && d.state !== 'running')) this.silentSince = null;
        const ended = d.task && d.task.status !== 'started' && this.tools.get(str(d.task.tool_use_id));
        if (ended && ended.background && !ended.done) {
          ended.done = true;
          ended.isError = d.task.status !== 'completed';
          ended.endTime = ev.time;
          this.#touch(ended);
        }
        if (d.pausing) this.pausing = true;
        else if (d.state !== 'running') this.pausing = false;
        if (d.queued && d.queued.id) {
          this.queue.set(str(d.queued.id), { id: str(d.queued.id), text: str(d.queued.text), time: d.queued.time || ev.time, priority: str(d.queued.priority) });
        } else if (d.prioritized) {
          // It goes behind what already waits with the same priority, so it
          // is also the last of them here.
          const q = this.queue.get(str(d.prioritized.id));
          if (q) { this.queue.delete(q.id); this.queue.set(q.id, { ...q, priority: str(d.prioritized.priority) }); }
        } else if (d.cancelled) {
          this.queue.delete(str(d.cancelled));
          // The guard took it away, which nobody sees from the chip alone.
          if (d.guard && d.detail) this.#push({ ...base, type: 'state', state: 'failed', detail: str(d.detail), until: null, note: false, auto: false });
        } else if (d.file) {
          // nothing to show
        } else if (['limited', 'failed', 'closed', 'paused'].includes(d.state) || d.detail) {
          const major = d.paused === true || ['limited', 'failed', 'closed', 'waiting'].includes(d.state) && !('attached' in d) && !('stalled' in d) && !('auto_resume' in d);
          this.#push({ ...base, type: 'state', state: str(d.state), detail: str(d.detail), until: d.until || null, note: !major, auto: d.auto_closed === true });
        }
        if (d.state === 'closed') this.queue.clear();
        if (d.state === 'idle' || d.state === 'failed' || d.state === 'closed' || d.state === 'limited' || d.state === 'paused') {
          this.stream.text = '';
          this.stream.thinking = '';
          this.stream.tool = null;
          // Whatever still looks like it is running is not: the turn ended.
          for (const t of this.tools.values()) {
            if (!t.done && !t.stale) { t.stale = true; this.#touch(t); }
          }
        }
        break;
      }
      case 'usage': {
        const u = d.usage && typeof d.usage === 'object' ? d.usage : d;
        if (d.unifiedWindows || d.rateLimitType || d.status) {
          this.usage.rate = d;
          break;
        }
        const input = Number(u.input_tokens ?? u.input ?? 0) || 0;
        const output = Number(u.output_tokens ?? 0) || 0;
        const cached = Number(u.cache_read_input_tokens ?? u.cached_input_tokens ?? u.cached ?? 0) || 0;
        const cost = Number(d.total_cost_usd ?? 0) || 0;
        const durationMs = Number(d.duration_ms ?? u.duration_ms ?? 0) || 0;
        this.usage.input += input;
        this.usage.output += output;
        this.usage.cached += cached;
        this.usage.cost += cost;
        this.usage.durationMs += durationMs;
        this.usage.turns++;
        this.#push({ ...base, type: 'turnend', input, output, cached, cost, durationMs }, parentID);
        break;
      }
      case 'error':
        this.#push({ ...base, type: 'error', message: plainError(str(d.message)) || 'Unknown error', warning: !!d.warning }, parentID);
        break;
      default:
        break;
    }
  }

  #setPlan(items, seq, time) {
    this.plan = { items, done: items.filter((t) => t.status === 'completed').length, total: items.length, seq, time };
  }

  // Side effects of a tool call on the derived state (plan, touched files).
  #track(item, seq, time) {
    const v = item.view;
    if (v.kind === 'todo') { this.#setPlan(v.items, seq, time); return; }
    const note = (path, added) => {
      if (!path) return;
      let f = this.files.get(path);
      if (!f) { f = { path, added, calls: [] }; this.files.set(path, f); }
      if (!f.calls.includes(item)) f.calls.push(item);
    };
    if (v.kind === 'edit') note(v.path, false);
    else if (v.kind === 'write') note(v.path, true);
    else if (v.kind === 'files') for (const c of v.changes) note(c.path, c.change === 'add');
  }

  /** Tool calls that have no result yet, innermost last. */
  running() {
    const out = [];
    const walk = (list) => {
      for (const it of list) {
        if (it.type === 'steps') { walk(it.children); continue; }
        if (it.type !== 'tool') continue;
        if (!it.done && !it.stale) out.push(it);
        if (it.children.length) walk(it.children);
      }
    };
    walk(this.items.slice(-40));
    return out;
  }

  /** Whether an item sits inside a sub-agent's thread. */
  static inThread(item) {
    for (let p = item.parent; p; p = p.parent) if (p.type === 'tool') return true;
    return false;
  }

  /** Sub-agents that are working now. */
  agents() {
    const out = [];
    for (const t of this.tools.values()) if (t.view.kind === 'task' && !t.done && !t.stale) out.push(t);
    return out;
  }
}

/**
 * The files the conversation's edit calls touched, with the lines they
 * added and removed. This is what the agent did, not what git would say
 * (a later edit may undo an earlier one); the panel prefers the server's
 * list when it has one. Failed calls are left out.
 */
export function touchedFiles(tl) {
  const out = [];
  for (const f of tl.files.values()) {
    let additions = 0;
    let deletions = 0;
    let counted = false;
    let calls = 0;
    for (const item of f.calls) {
      if (item.isError) continue;
      calls++;
      const v = item.view;
      if (v.kind === 'edit') {
        for (const e of v.edits) { const d = diffTexts(e.old, e.new, 0); additions += d.additions; deletions += d.deletions; counted = true; }
      } else if (v.kind === 'write') {
        additions += v.content ? v.content.replace(/\n$/, '').split('\n').length : 0;
        counted = true;
      }
    }
    if (!calls) continue;
    out.push({ path: f.path, status: f.added ? 'added' : 'modified', additions, deletions, counted, calls: f.calls.filter((c) => !c.isError) });
  }
  return out.sort((a, b) => a.path.localeCompare(b.path));
}

/**
 * What the agent is doing right now, in words. `state` is the session's
 * state; `open` is whether a question of this session is waiting.
 */
/** What the agent is writing when it is writing a tool call, in words. */
export function preparing(name) {
  switch (describe(str(name), {}).kind) {
    case 'shell': case 'galactus': return 'Writing a command';
    case 'edit': case 'files': case 'patch': return 'Writing an edit';
    case 'write': return 'Writing a file';
    case 'task': return 'Briefing a sub-agent';
    case 'todo': return 'Updating the plan';
    case 'search': case 'read': return 'Looking something up';
    default: return name ? `Preparing ${name}` : 'Preparing a step';
  }
}

export function activity(tl, state, waitsForRoom = false, who = '') {
  if (waitsForRoom && state === 'running') return { text: 'Waits for room on the server', tone: 'warning' };
  if (state === 'waiting' && who) return { text: `Waiting for an answer from ${who}`, tone: 'muted' };
  if (state === 'waiting') return { text: 'Waiting for your answer', tone: 'attention' };
  if (state === 'limited') return { text: 'Usage limit reached', tone: 'warning' };
  if (state === 'paused') return { text: 'Paused', tone: 'muted' };
  if (state === 'failed') return { text: 'Stopped with an error', tone: 'danger' };
  if (state === 'closed') return { text: 'Closed', tone: 'muted' };
  if (state !== 'running') return { text: 'Turn finished', tone: 'muted' };
  if (tl.pausing) return { text: 'Pausing: writing down where it is', tone: 'live' };
  if (tl.stream.text) return { text: 'Writing a reply', tone: 'live' };
  const running = tl.running();
  const t = running[running.length - 1];
  if (t) {
    const v = t.view;
    const inAgent = Timeline.inThread(t) ? 'Sub-agent: ' : '';
    switch (v.kind) {
      case 'shell': return { text: `${inAgent}Running ${oneLine(v.command, 60)}`, tone: 'live', code: true };
      case 'read': return { text: `${inAgent}Reading ${v.title}`, tone: 'live' };
      case 'edit': case 'files': case 'patch': return { text: `${inAgent}Editing ${v.title}`, tone: 'live' };
      case 'write': return { text: `${inAgent}Writing ${v.title}`, tone: 'live' };
      case 'search': return { text: `${inAgent}Searching for ${oneLine(v.title, 50)}`, tone: 'live' };
      case 'fetch': return { text: `${inAgent}Fetching ${oneLine(v.title, 50)}`, tone: 'live' };
      case 'websearch': return { text: `${inAgent}Searching the web: ${oneLine(v.title, 50)}`, tone: 'live' };
      case 'task': return { text: `Sub-agent working: ${oneLine(v.title, 60)}`, tone: 'live' };
      case 'todo': return { text: 'Updating the plan', tone: 'live' };
      case 'galactus':
        if (v.sub === 'run') return { text: `Running a job${v.node ? ' on ' + v.node : ''}: ${oneLine(v.title, 48)}`, tone: 'live' };
        if (v.sub === 'ask') return { text: 'Asking you a question', tone: 'attention' };
        if (v.sub === 'deploy') return { text: `Deploying to ${v.cluster || 'a cluster'}`, tone: 'live' };
        return { text: `${v.verb}: ${oneLine(v.title, 50)}`, tone: 'live' };
      default: return { text: `${inAgent}Using ${t.name}`, tone: 'live' };
    }
  }
  if (tl.stream.tool) return { text: preparing(tl.stream.tool.name), tone: 'live' };
  if (tl.stream.thinking) return { text: 'Thinking', tone: 'live' };
  const active = tl.plan && tl.plan.items.find((p) => p.status === 'in_progress');
  if (active) return { text: active.active || active.text, tone: 'live' };
  return { text: 'Working', tone: 'live' };
}

/**
 * Case-insensitive search over the visible text of items. Returns keys of
 * the top-level items that match, in order.
 */
export function search(tl, query) {
  const q = str(query).trim().toLowerCase();
  if (!q) return [];
  const hit = (it) => {
    if (it.type === 'steps') return it.children.some(hit);
    if (it.type === 'tool') {
      const v = it.view;
      const hay = [it.name, v.title, v.command, v.path, v.pattern, v.url, v.query, v.prompt, v.description, v.question, outputText(it.output)].filter(Boolean).join('\n').toLowerCase();
      return hay.includes(q) || it.children.some(hit);
    }
    return str(it.text || it.message || it.detail).toLowerCase().includes(q);
  };
  return tl.items.filter(hit).map((it) => it.key);
}
