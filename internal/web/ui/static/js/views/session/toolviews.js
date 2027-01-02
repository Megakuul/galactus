// How each kind of tool call looks in the conversation. A tool call is a
// compact row (icon, what it did, outcome) that opens to its detail; the
// `galactus` commands are cards because they are the things the user acts
// on (answer, open, download, watch). Unknown tools get a tidy generic view.

import { passRow } from '../../ui/pass.js';
import { h, icon, resize } from '../../core/dom.js';
import * as api from '../../core/api.js';
import * as data from '../../core/data.js';
import { mayUse } from '../../core/me.js';
import { outputText, exitCode, parseRunOutput, shortPath, structured, fieldLabel } from '../../lib/tools.js';
import { stepSummary, toolsIn } from '../../lib/timeline.js';
import { fmtDuration, secondsBetween, fmtBytes, STATE_LABEL, stateTone, plural } from '../../lib/format.js';
import { diffTexts } from '../../lib/diff.js';
import { deliveryOf } from '../../lib/project.js';
import { isScreen, previewName } from '../../lib/preview.js';
import { stripAnsi } from '../../lib/ansi.js';
import { codeBlock, outputBlock, fileDiff, diffBody, diffStat, fileView, parseNumbered, liveLog, markdown, unifiedDiff } from '../../ui/content.js';
import { optionLabel, pictureChoice } from '../../ui/attach.js';
import { langFromPath } from '../../lib/highlight.js';
import { pill, tag, busy, sheet, button, copyButton, toast, errMsg, autoGrow } from '../../ui/kit.js';

const KIND_ICON = {
  shell: 'terminal', read: 'file', edit: 'edit', write: 'file-plus', files: 'file-diff', patch: 'file-diff', search: 'search',
  fetch: 'globe', websearch: 'globe', todo: 'plan', task: 'subagent', mcp: 'tool', generic: 'tool', galactus: 'bolt',
};

const status = (item) => (item.done ? (item.isError ? 'error' : 'ok') : item.stale ? 'stale' : 'running');

function duration(item) {
  const s = secondsBetween(item.time, item.endTime);
  return s != null && s >= 1 ? fmtDuration(s) : '';
}

function statusMark(item) {
  const st = status(item);
  if (st === 'running') return h('span', { class: 'orbit is-live tool-state', role: 'img', aria: { label: 'Running' } });
  if (st === 'error') return h('span', { class: 'tool-state is-error', role: 'img', aria: { label: 'Failed' } }, icon('circle-x'));
  if (st === 'stale') return h('span', { class: 'tool-state is-stale', role: 'img', aria: { label: 'No result' } }, icon('minus'));
  return null;
}

/** The pure-text facts of a row, right-aligned: exit code, counts, time. */
function metaFor(item) {
  const v = item.view;
  const out = [];
  const text = item.done ? outputText(item.output) : '';
  if ((v.kind === 'shell' || v.kind === 'galactus') && item.done) {
    const code = exitCode(text);
    if (code != null && code !== 0) out.push(h('span', { class: 'tool-exit is-error' }, `exit ${code}`));
    else if (item.isError) out.push(h('span', { class: 'tool-exit is-error' }, 'failed'));
  } else if (v.kind === 'edit') {
    let add = 0;
    let del = 0;
    for (const e of v.edits) { const d = diffTexts(e.old, e.new, 0); add += d.additions; del += d.deletions; }
    out.push(diffStat(add, del));
  } else if (v.kind === 'write') {
    out.push(diffStat(v.content ? v.content.replace(/\n$/, '').split('\n').length : 0, 0));
  } else if (v.kind === 'search' && item.done && !item.isError) {
    const n = text.trim() ? text.trim().split('\n').length : 0;
    out.push(h('span', null, n ? plural(n, v.mode === 'grep' ? 'match' : 'result', v.mode === 'grep' ? 'matches' : 'results') : 'nothing found'));
  } else if (v.kind === 'read' && v.range) {
    out.push(h('span', null, v.range));
  } else if (v.kind === 'todo') {
    out.push(h('span', null, `${v.done}/${v.total}`));
  }
  if (item.isError && v.kind !== 'shell' && v.kind !== 'galactus') out.push(h('span', { class: 'tool-exit is-error' }, 'failed'));
  const d = duration(item);
  if (d) out.push(h('span', null, d));
  return out;
}

function defaultOpen(item) {
  const v = item.view;
  if (item.isError) return true;
  if (v.kind === 'edit') return v.edits.reduce((n, e) => n + e.old.split('\n').length + e.new.split('\n').length, 0) <= 24;
  if (v.kind === 'task') return !item.done;
  return false;
}

// ---------------------------------------------------------------- details

function labelled(name, node) {
  return h('div', { class: 'tool-field' }, h('div', { class: 'label' }, name), node);
}

const scalar = (v) => v == null || typeof v !== 'object';

function scalarView(v) {
  if (v == null || v === '') return h('span', { class: 'faint' }, 'none');
  if (typeof v === 'boolean') return h('span', null, v ? 'yes' : 'no');
  if (typeof v === 'number') return h('span', { class: 'num' }, String(v));
  const s = String(v);
  if (/^https?:\/\/\S+$/.test(s)) return h('a', { href: s, target: '_blank', rel: 'noopener noreferrer' }, s);
  if (s.includes('\n') || s.length > 160) {
    // Long text may itself be data (a tool that answers with JSON in a string).
    const inner = structured(s);
    if (inner) return dataView(inner, 1);
    return h('div', { class: 'data-text' }, s.length > 6000 ? s.slice(0, 6000) + '\n…' : s);
  }
  return h('span', null, s);
}

/**
 * Data as something to read: fields with their names in words, lists as
 * lists, nested data indented. This is what stands where a tool's input or
 * result is JSON; the JSON itself can still be copied.
 */
export function dataView(value, depth = 0) {
  if (scalar(value)) return scalarView(value);
  if (depth > 5) return h('span', { class: 'faint' }, Array.isArray(value) ? plural(value.length, 'item') : 'more fields');
  if (Array.isArray(value)) {
    if (!value.length) return h('span', { class: 'faint' }, 'none');
    if (value.every(scalar) && value.join(', ').length <= 120) return h('span', null, value.map((v) => (v == null ? 'none' : String(v))).join(', '));
    const shown = value.slice(0, 50);
    const list = h('ol', { class: 'data-list' }, shown.map((v) => h('li', null, dataView(v, depth + 1))));
    if (value.length > shown.length) list.append(h('li', { class: 'faint' }, `and ${value.length - shown.length} more`));
    return list;
  }
  const keys = Object.keys(value);
  if (!keys.length) return h('span', { class: 'faint' }, 'none');
  const dl = h('dl', { class: 'kv data-kv' });
  for (const k of keys.slice(0, 80)) {
    const v = value[k];
    const wide = !scalar(v) || (typeof v === 'string' && (v.includes('\n') || v.length > 160));
    dl.append(h('dt', { class: wide && 'is-wide' }, fieldLabel(k)), h('dd', { class: wide && 'is-wide' }, dataView(v, depth + 1)));
  }
  if (keys.length > 80) dl.append(h('dt', null, ''), h('dd', { class: 'faint' }, `and ${keys.length - 80} more fields`));
  return dl;
}

/** A titled block of data with a way to copy it as it was sent. */
function dataBlock(value, title) {
  const raw = () => { try { return typeof value === 'string' ? value : JSON.stringify(value, null, 2); } catch { return String(value); } };
  return h('div', { class: 'data-block' },
    h('div', { class: 'data-head' }, h('span', { class: 'label' }, title), copyButton(raw, 'Copy as JSON')),
    dataView(structured(value) ?? value));
}

function detail(item, env) {
  const v = item.view;
  const out = item.done ? outputText(item.output) : '';
  const parts = [];
  switch (v.kind) {
    case 'shell':
    case 'galactus':
      if (v.description) parts.push(h('p', { class: 'muted small' }, v.description));
      parts.push(codeBlock(v.command, { lang: 'sh', title: v.cwd ? `Command in ${shortPath(v.cwd, 3)}` : 'Command', wrap: true }));
      if (item.done) parts.push(out.trim() ? outputBlock(out, { error: item.isError }) : h('p', { class: 'faint small' }, 'No output.'));
      break;
    case 'read': {
      if (!item.done) break;
      if (item.isError) { parts.push(outputBlock(out, { error: true })); break; }
      const numbered = parseNumbered(out);
      const body = fileView(v.path, numbered ? numbered.text : out, { startLine: numbered ? numbered.start : 1 });
      parts.push(h('div', { class: 'diff' }, h('div', { class: 'diff-head static' }, icon('file'), h('span', { class: 'diff-path mono truncate', title: v.path }, v.path), copyButton(() => (numbered ? numbered.text : out), 'Copy contents')), body));
      break;
    }
    case 'edit':
      // One edit needs no second header under the row that already names the file.
      if (v.edits.length === 1) {
        const d = diffTexts(v.edits[0].old, v.edits[0].new);
        parts.push(h('div', { class: 'diff' }, d.hunks.length ? diffBody(d.hunks, langFromPath(v.path)) : h('div', { class: 'diff-empty' }, 'No textual changes')));
      } else for (const e of v.edits) parts.push(fileDiff(v.path, { old: e.old, new: e.new }));
      if (!v.edits.length) parts.push(dataBlock(item.input, 'Input'));
      if (item.isError) parts.push(outputBlock(out, { error: true }));
      break;
    case 'write':
      parts.push(h('div', { class: 'diff' }, h('div', { class: 'diff-head static' }, icon('file-plus'), h('span', { class: 'diff-path mono truncate', title: v.path }, v.path), tag('new file', { tone: 'ok' }), copyButton(() => v.content, 'Copy contents')), fileView(v.path, v.content)));
      if (item.isError) parts.push(outputBlock(out, { error: true }));
      break;
    case 'files':
      parts.push(h('ul', { class: 'file-list' }, v.changes.map((c) => h('li', null, icon(c.change === 'add' ? 'file-plus' : 'file-diff'),
        h('span', { class: 'mono truncate grow', title: c.path }, c.path),
        tag(c.change, { tone: c.change === 'add' ? 'ok' : c.change === 'delete' ? 'danger' : 'accent' })))));
      if (item.isError) parts.push(outputBlock(out, { error: true }));
      break;
    case 'patch':
      parts.push(/^(diff --git|--- )/m.test(v.patch) ? unifiedDiff(v.patch) : codeBlock(v.patch, { lang: 'diff', title: 'Patch' }));
      if (item.isError) parts.push(outputBlock(out, { error: true }));
      break;
    case 'search': {
      const facts = h('dl', { class: 'kv' });
      const add = (k, val) => { if (val) facts.append(h('dt', null, k), h('dd', { class: 'mono' }, val)); };
      add(v.mode === 'list' ? 'Directory' : 'Pattern', v.mode === 'list' ? v.path || '.' : v.pattern);
      if (v.mode !== 'list') add('In', v.path);
      add('Files', v.glob);
      parts.push(facts);
      if (item.done) parts.push(out.trim() ? outputBlock(out, { error: item.isError, maxLines: 30 }) : h('p', { class: 'faint small' }, 'Nothing found.'));
      break;
    }
    case 'fetch':
      parts.push(h('p', { class: 'small' }, h('a', { href: v.url, target: '_blank', rel: 'noopener noreferrer', class: 'mono' }, v.url)));
      if (v.prompt) parts.push(labelled('Asked', h('p', { class: 'small' }, v.prompt)));
      if (item.done && out.trim()) parts.push(structured(item.output) ? dataBlock(structured(item.output), 'Result') : labelled('Result', h('div', { class: 'tool-prose' }, markdown(out.length > 6000 ? out.slice(0, 6000) + '\n\n…' : out))));
      break;
    case 'websearch':
      if (item.done && out.trim()) parts.push(structured(item.output) ? dataBlock(structured(item.output), 'Result') : h('div', { class: 'tool-prose' }, markdown(out.length > 6000 ? out.slice(0, 6000) + '\n\n…' : out)));
      break;
    case 'todo':
      parts.push(planList(v.items));
      break;
    case 'mcp':
    case 'generic':
    default:
      if (item.input != null && !(typeof item.input === 'object' && !Object.keys(item.input).length)) parts.push(dataBlock(item.input, 'Input'));
      if (item.done) {
        const data = structured(item.output);
        parts.push(data ? dataBlock(data, item.isError ? 'Error' : 'Result') : out.trim() ? outputBlock(out, { error: item.isError }) : h('p', { class: 'faint small' }, 'No output.'));
      }
      break;
  }
  if (!item.done && !item.stale && !parts.length) parts.push(h('p', { class: 'faint small' }, 'Running…'));
  if (item.stale) parts.push(h('p', { class: 'faint small' }, 'The turn ended before this call reported a result.'));
  return parts;
}

/** A checklist: the plan as it was at one point, or the live one. */
export function planList(items) {
  return h('ol', { class: 'plan-list' }, items.map((t) => h('li', { class: 'plan-item', dataset: { status: t.status } },
    t.status === 'completed' ? icon('circle-check') : t.status === 'in_progress' ? h('span', { class: 'orbit is-live' }) : icon('circle'),
    h('span', { class: 'grow' }, t.status === 'in_progress' && t.active ? t.active : t.text))));
}

// -------------------------------------------------------------------- row

/**
 * @param {object} item a tool item from the Timeline
 * @param {object} env {model, renderChildren(container, items)}
 */
export function toolView(item, env) {
  const v = item.view;
  if (v.kind === 'galactus') {
    const card = galactusCard(item, env);
    if (card) return card;
  }
  if (v.kind === 'task') return subAgent(item, env);

  const st = status(item);
  const open = env.model.open.has(item.key) ? env.model.open.get(item.key) : defaultOpen(item);
  const body = h('div', { class: 'tool-body', hidden: !open });
  let built = false;
  const build = () => {
    if (built) return;
    built = true;
    body.append(...detail(item, env));
  };
  const title = v.kind === 'galactus' ? v.command : v.title;
  const head = h('button', { class: 'tool-head', type: 'button', aria: { expanded: String(open) } },
    h('span', { class: 'tool-ic' }, icon(KIND_ICON[v.kind] || 'tool')),
    h('span', { class: 'tool-verb' }, v.verb),
    h('span', { class: ['tool-title', (v.kind === 'shell' || v.kind === 'search' || v.kind === 'galactus' || v.kind === 'read' || v.kind === 'edit' || v.kind === 'write' || v.kind === 'files') && 'mono'], title: typeof title === 'string' ? title : null }, title),
    h('span', { class: 'tool-meta num' }, metaFor(item)),
    statusMark(item),
    icon('chevron-right', { cls: 'tool-chev' }));
  head.addEventListener('click', () => {
    const now = body.hidden;
    if (now) build();
    body.hidden = !now;
    head.setAttribute('aria-expanded', String(now));
    env.model.open.set(item.key, now);
  });
  if (open) build();
  return h('div', { class: 'tool', dataset: { kind: v.kind, status: st } }, head, body);
}

// ------------------------------------------------------------------ stack

// From this many steps on a run of routine work is one line that opens.
const STACK_MIN = 3;

/**
 * A run of consecutive steps (commands, reads, edits, thoughts). Short runs
 * are listed as they are; longer ones fold into one line saying what was
 * done, with whatever is running right now kept in view under it.
 */
export function stepsView(item, env) {
  const el = h('div', { class: 'steps' });
  const verb = h('span', { class: 'tool-verb' });
  const title = h('span', { class: 'tool-title' });
  const meta = h('span', { class: 'tool-meta num' });
  const mark = h('span', { class: 'steps-mark' });
  const head = h('button', { class: 'tool-head steps-head', type: 'button' },
    h('span', { class: 'tool-ic' }, icon('layers')), verb, title, meta, mark, icon('chevron-right', { cls: 'tool-chev' }));
  const list = h('div', { class: 'steps-items' });
  const paint = () => {
    const sum = stepSummary(item);
    const stacked = sum.steps >= STACK_MIN;
    const open = !stacked || env.model.open.get(item.key) === true;
    el.dataset.stacked = String(stacked);
    el.dataset.status = sum.running.length ? 'running' : sum.failed ? 'error' : 'ok';
    head.hidden = !stacked;
    if (stacked) {
      verb.textContent = plural(sum.steps, 'step');
      title.textContent = sum.parts.join(' · ');
      const took = sum.running.length ? null : secondsBetween(item.time, sum.last && sum.last.endTime);
      meta.replaceChildren(...[
        sum.failed ? h('span', { class: 'tool-exit is-error' }, `${sum.failed} failed`) : null,
        took != null && took >= 1 ? h('span', null, fmtDuration(took)) : null,
      ].filter(Boolean));
      mark.replaceChildren(sum.running.length ? h('span', { class: 'orbit is-live tool-state', role: 'img', aria: { label: 'Running' } }) : '');
      head.setAttribute('aria-expanded', String(open));
    }
    const shown = open ? item.children : sum.running;
    list.hidden = !shown.length;
    env.renderChildren(list, shown);
  };
  head.addEventListener('click', () => {
    env.model.open.set(item.key, env.model.open.get(item.key) !== true);
    paint();
  });
  el.append(head, list);
  el.update = paint;
  paint();
  return el;
}

// -------------------------------------------------------------- sub-agent

/** Where and as what a sub-agent runs: its kind, its model, the machine. */
function agentFacts(v, env) {
  const sess = env.model.session.value;
  const provider = sess ? sess.agent : '';
  const facts = h('div', { class: 'thread-facts' });
  if (v.agent) facts.append(tag(v.agent, { icon: 'subagent', title: 'Kind of sub-agent' }));
  if (v.model) facts.append(tag(data.modelName(provider, v.model), { icon: 'bolt', title: 'Model this sub-agent was started with' }));
  else facts.append(tag(sess && sess.model ? data.modelName(provider, sess.model) : 'session model', { icon: 'bolt', title: 'No model was named for this sub-agent: it uses the session\'s' }));
  facts.append(tag('control plane', { icon: 'fleet', title: 'Sub-agents run inside the session\'s sandbox on the control plane. Only jobs (galactus run) go to fleet machines.' }));
  if (v.background) facts.append(tag('background'));
  if (v.worktree) facts.append(tag('own worktree', { icon: 'branch' }));
  return facts;
}

function subAgent(item, env) {
  const v = item.view;
  let open = env.model.open.has(item.key) ? env.model.open.get(item.key) : !item.done;
  const el = h('div', { class: 'tool thread', dataset: { kind: 'task' } });
  const meta = h('span', { class: 'tool-meta num' });
  const pillSlot = h('span', { class: 'thread-pill' });
  const head = h('button', { class: 'tool-head thread-head', type: 'button' },
    h('span', { class: 'tool-ic' }, icon('subagent')),
    h('span', { class: 'tool-verb' }, v.agent ? `${v.agent} agent` : 'Sub-agent'),
    h('span', { class: 'tool-title' }, v.title),
    meta, pillSlot, icon('chevron-right', { cls: 'tool-chev' }));
  const list = h('div', { class: 'thread-items' });
  const tail = h('div');
  const thread = h('div', { class: 'thread-body' },
    agentFacts(v, env),
    v.prompt ? h('details', { class: 'thread-prompt' }, h('summary', null, icon('chevron-right', { cls: 'twist' }), h('span', { class: 'label' }, 'Brief')), h('div', { class: 'small' }, markdown(v.prompt))) : null,
    list, tail);
  let tailFor = '';
  // Redrawn in place when a step arrives, so that open details and live
  // logs of earlier steps are not thrown away.
  const paint = () => {
    const st = status(item);
    el.dataset.status = st;
    const steps = toolsIn(item.children).length;
    meta.replaceChildren(...[steps ? h('span', null, plural(steps, 'step')) : null, duration(item) ? h('span', null, duration(item)) : null].filter(Boolean));
    pillSlot.replaceChildren(st === 'running' ? pill('Working', 'live') : st === 'error' ? pill('Failed', 'danger') : st === 'stale' ? pill('Stopped', 'muted') : pill('Done', 'ok'));
    thread.hidden = !open;
    head.setAttribute('aria-expanded', String(open));
    if (!open) return;
    env.renderChildren(list, item.children);
    if (tailFor === st) return;
    tailFor = st;
    if (item.done) {
      const text = outputText(item.output).trim();
      const data = structured(item.output);
      tail.replaceChildren(text ? h('div', { class: 'thread-result' }, h('div', { class: 'label' }, item.isError ? 'Failed' : 'Report'), data ? dataView(data) : markdown(text)) : '');
    } else if (!item.stale) {
      tail.replaceChildren(h('div', { class: 'thread-working faint small' }, h('span', { class: 'orbit is-live' }), 'Working…'));
    } else tail.replaceChildren();
  };
  head.addEventListener('click', () => {
    open = !open;
    env.model.open.set(item.key, open);
    paint();
  });
  el.append(head, thread);
  el.update = paint;
  paint();
  return el;
}

// --------------------------------------------------------- galactus cards

function cardShell(item, { ic, eyebrow, title, tone, pillEl, mono = false }) {
  const head = h('div', { class: 'gcard-head' },
    h('span', { class: 'gcard-ic', dataset: { tone: tone || '' } }, icon(ic)),
    h('div', { class: 'grow' }, h('div', { class: 'label' }, eyebrow), h('div', { class: ['gcard-title', mono && 'mono'] }, title)),
    pillEl || null);
  const el = h('div', { class: 'gcard', dataset: { tone: tone || '', sub: item.view.sub } }, head);
  return el;
}

function matchJob(item, env) {
  const v = item.view;
  const jobs = env.model.jobs.value;
  const parsed = item.done ? parseRunOutput(outputText(item.output)) : null;
  const text = item.done ? outputText(item.output) : '';
  const want = JSON.stringify(v.argv);
  const t0 = new Date(item.time).getTime() - 5000;
  const t1 = item.endTime ? new Date(item.endTime).getTime() + 2000 : Infinity;
  const at = (j) => new Date(j.created_at).getTime();
  const lostRun = (j) => !!(j.exit && ['node_lost', 'low_memory'].includes(j.exit.reason));
  const mine = [];
  let exact = null;
  for (const j of jobs) {
    if (parsed && parsed.jobID && j.id === parsed.jobID) exact = j;
    else if (v.detach && text.includes(j.id)) exact = j;
    if (JSON.stringify(j.argv) !== want) continue;
    const c = at(j);
    if (c >= t0 && c <= t1) mine.push(j);
  }
  mine.sort((a, b) => at(a) - at(b));
  // A run that lost its machine is started again as a new job: the card
  // follows the latest of them and says how many came before.
  const lost = mine.filter(lostRun);
  const best = exact || mine.find((j) => !lostRun(j)) || mine[mine.length - 1] || null;
  if (best) lastLost.set(best.id, lost.filter((j) => j !== best));
  return best;
}

/** job id -> the earlier runs of the same call that lost their machine. */
const lastLost = new Map();

/** Opens a job's full output, following it while it runs. */
export function openJobLog(job) {
  let log;
  return sheet({ title: 'Job output', size: 'xwide', onClose: () => log?.stop() }, () => {
    log = liveLog((onChunk, signal) => api.jobs.followLogs(job.id, onChunk, { signal }));
    return {
      body: [h('p', { class: 'mono small muted job-cmd' }, (job.argv || []).join(' ')), log],
      headActions: copyButton(() => stripAnsi(log.text()), 'Copy output', { small: false }),
    };
  });
}

function runCard(item, env) {
  const v = item.view;
  const job = matchJob(item, env);
  const text = item.done ? outputText(item.output) : '';
  const parsed = parseRunOutput(text);
  // The job record is the truth while it exists; the CLI's own lines fill in
  // when the job list does not have it (older session, other page).
  let state = job ? job.state : parsed.phase || (item.done ? 'done' : 'running');
  let exit = job && job.exit ? job.exit.exit_code : parsed.exit;
  if (!job && item.done && exit == null) exit = item.isError ? 1 : 0;
  if (item.stale && !job) state = 'canceled';
  const failed = (exit != null && exit !== 0) || state === 'failed' || (job && job.exit && job.exit.error);
  const running = ['queued', 'syncing', 'preparing', 'running'].includes(state);
  const node = job ? data.nodeName(job.node_id) : parsed.node || v.node;
  const took = job && job.exit && job.exit.wall_seconds ? fmtDuration(job.exit.wall_seconds) : parsed.took || duration(item);

  const tone = failed ? 'danger' : running ? 'live' : state === 'canceled' ? 'muted' : 'ok';
  const label = failed ? (exit != null ? `Exit ${exit}` : 'Failed') : running ? STATE_LABEL[state] || state : state === 'canceled' ? 'Canceled' : v.detach && state !== 'done' ? 'Running' : 'Exit 0';
  const el = cardShell(item, { ic: 'cpu', eyebrow: v.detach ? 'Background job' : 'Job', title: v.title, tone, pillEl: pill(label, tone), mono: true });

  const facts = h('div', { class: 'gcard-facts' });
  if (node) facts.append(tag(node, { icon: 'fleet', title: 'Node' }));
  for (const n of v.needs) facts.append(tag(n));
  if (took) facts.append(tag(took, { icon: 'clock', title: 'Duration' }));
  const before = (job && lastLost.get(job.id)) || [];
  if (before.length) {
    const names = [...new Set(before.map((j) => data.nodeName(j.node_id)).filter(Boolean))].join(', ');
    facts.append(tag(`run again after ${names || 'a machine'} gave out`, { icon: 'refresh', tone: 'warning', title: `${plural(before.length, 'earlier run')} of this command lost its machine or ran it short of memory; it was started again from the beginning.` }));
  }
  if (job && job.exit && job.exit.peak_memory_bytes) facts.append(tag(`peak ${fmtBytes(job.exit.peak_memory_bytes)}`, { icon: 'memory' }));
  if (facts.children.length) el.append(facts);

  const err = (job && job.exit && job.exit.error) || parsed.error;
  if (err) el.append(h('p', { class: 'inline-error' }, err));
  // What the scheduler says about a job that is not simply running: queued
  // for a busy machine, moved to another one, waiting for its node to return.
  else if (job && job.detail && running) el.append(h('p', { class: 'gcard-note small muted' }, icon('info'), job.detail));

  if (running && job && !item.done) {
    // A live tail while the agent waits on the job.
    const log = liveLog((onChunk, signal) => api.jobs.followLogs(job.id, onChunk, { signal }), { tall: false });
    log.classList.add('gcard-tail');
    el.append(log);
    el.cleanup = () => log.stop();
  } else if (item.done && parsed.output && !v.detach) {
    const d = h('details', { class: 'gcard-out', open: failed }, h('summary', null, icon('chevron-right', { cls: 'twist' }), 'Output', h('span', { class: 'faint' }, ` · ${plural(parsed.output.split('\n').length, 'line')}`)));
    let built = false;
    const build = () => { if (!built) { built = true; d.append(outputBlock(parsed.output, { error: failed, maxLines: failed ? 40 : 24 })); } };
    if (failed) build();
    d.addEventListener('toggle', () => { if (d.open) build(); });
    el.append(d);
  }

  const actions = h('div', { class: 'gcard-actions' });
  if (job) {
    actions.append(button('Full logs', { icon: 'terminal', size: 'sm', onclick: () => openJobLog(job) }));
    if (['queued', 'syncing', 'preparing', 'running'].includes(job.state) && mayUse('project', job.project_id)) {
      const cancel = button('Cancel job', { size: 'sm', kind: 'danger-quiet' });
      cancel.addEventListener('click', () => busy(cancel, async () => { await api.jobs.cancel(job.id); toast('Job canceled.', { tone: 'ok' }); }));
      actions.append(cancel);
    }
  }
  if (actions.children.length) el.append(actions);
  return el;
}

/** Typed answers on their way, so that one the server refused can be sent again. */
const drafts = new Map();

/** The background of a question, folded; null when it has none. */
const questionDetails = (q) => (q.details ? h('details', { class: 'gcard-out answer-details' }, h('summary', null, icon('chevron-right', { cls: 'twist' }), 'Details'), markdown(q.details)) : null);

/**
 * The answer controls for an open question: its details, option buttons and free text.
 * Shared with the home screen and the side panel. The question closes with
 * the click (data.answerQuestion), whoever shows it takes it away then.
 */
export function answerBox(q, { onAnswered, compact = false } = {}) {
  const input = h('textarea', { class: 'textarea', rows: 1, placeholder: q.options && q.options.length ? 'Or answer in your own words…' : 'Your answer…', aria: { label: 'Your answer' } });
  input.value = drafts.get(q.id) || '';
  autoGrow(input, 180);
  const sendBtn = h('button', { class: compact ? 'btn' : 'btn btn-primary', type: 'submit' }, icon('send'), compact ? null : 'Answer');
  if (compact) sendBtn.setAttribute('aria-label', 'Send answer');
  input.addEventListener('input', () => drafts.set(q.id, input.value));
  const answer = async (text) => {
    drafts.set(q.id, input.value.trim());
    try {
      await data.answerQuestion(q, text);
      drafts.delete(q.id);
      if (onAnswered) onAnswered(text);
    } catch (err) {
      toast({ title: 'Your answer did not arrive', body: errMsg(err) }, { tone: 'danger' });
    }
  };
  const form = h('form', { class: 'answer-form' }, input, sendBtn);
  form.addEventListener('submit', (e) => {
    e.preventDefault();
    if (input.value.trim()) { answer(input.value.trim()); return; }
    input.focus();
    toast('Write your answer first.');
  });
  input.addEventListener('keydown', (e) => { if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) { e.preventDefault(); form.requestSubmit(); } });
  const opts = (q.images || []).length ? pictureChoice(q, answer) : (q.options || []).length ? h('div', { class: ['answer-options', (q.option_notes || []).some(Boolean) && 'has-notes'] }, q.options.map((o, i) => h('button', { class: 'btn', type: 'button', onclick: () => answer(o) }, optionLabel(q, i)))) : null;
  return h('div', { class: 'answer' }, questionDetails(q), opts, form);
}

function askCard(first, env) {
  const norm = (s) => String(s || '').replace(/\s+/g, ' ').trim();
  let asked = null;  // the question this card showed as open
  let shown = '';    // what is drawn, to redraw only when it differs

  /** The card's state: {open} to answer, {text} once answered, or neither. */
  const look = (item) => {
    const v = item.view;
    const list = env.model.questions.value.filter((q) => !q.answered);
    const open = list.find((q) => norm(q.text) === norm(v.question))
      || (!item.done && !item.stale ? list.find((q) => new Date(q.asked_at).getTime() >= new Date(item.time).getTime() - 3000) : null);
    if (open) { asked = open; return { open }; }
    const session = env.model.session.value;
    const given = data.answerTo((q) => (asked ? q.id === asked.id : !!session && q.session_id === session.id && norm(q.text) === norm(v.question)), new Date(item.time).getTime() || undefined);
    if (given) return { answered: true, text: given.text, by: data.answeredBy(given.question) };
    if (!item.done || item.isError) return {};
    // Its open questions are gone with a closed session, so this may be one.
    if (v.noWait && session && session.state === 'closed') return { filed: true };
    return { answered: true, text: v.noWait ? '' : outputText(item.output).split('\n').filter((l) => !l.startsWith('galactus:')).join('\n').trim() };
  };

  let row = null;    // whose it is, while it is open

  const draw = (item, { open, answered, filed, text, by }) => {
    const v = item.view;
    const theirs = open ? data.forName(open.for) : '';
    const el = cardShell(item, {
      ic: 'question', eyebrow: theirs ? `Question for ${theirs}` : open ? 'Question for you' : 'Question', title: '', tone: theirs ? 'muted' : open ? 'attention' : answered ? 'ok' : 'muted',
      pillEl: theirs ? pill(`Waits for ${theirs}`, 'muted') : open ? pill('Needs you', 'attention') : answered ? pill('Answered', 'ok') : filed ? pill('Asked', 'muted') : item.done ? pill('Not answered', 'muted') : v.noWait ? pill('Asked', 'muted') : pill('Waiting', 'attention'),
    });
    el.querySelector('.gcard-title').replaceWith(h('div', { class: 'gcard-question' }, markdown(open ? open.text : asked ? asked.text : v.question)));
    if (open) {
      row = passRow(open);
      if (mayUse('project', open.project_id)) el.append(answerBox(open), row);
      else el.append(...[questionDetails(open), pictureChoice(open, null), row].filter(Boolean));
    } else if (text) {
      el.append(h('div', { class: 'answer-given' }, h('div', { class: 'label' }, by || 'Answer'), h('div', null, text)));
    } else if (answered) {
      if (v.noWait) el.append(h('p', { class: 'faint small' }, 'Filed without waiting; the answer arrives later.'));
    } else if (v.options.length) {
      el.append(h('div', { class: 'gcard-facts' }, v.options.map((o) => tag(o))));
    }
    return el;
  };
  const signature = (item, st) => (st.open ? `open:${st.open.id}:${data.forName(st.open.for)}` : JSON.stringify([!!st.answered, !!st.filed, st.text || '', st.by || '', !!item.done]));

  const now = look(first);
  shown = signature(first, now);
  const el = draw(first, now);
  el.update = (item) => {
    const st = look(item);
    const sig = signature(item, st);
    if (st.open && row) row.paint(st.open);
    if (sig === shown) return;
    shown = sig;
    const next = draw(item, st);
    resize(el, () => {
      el.dataset.tone = next.dataset.tone;
      el.replaceChildren(...next.children);
    });
  };
  return el;
}

function previewCard(item, env) {
  const v = item.view;
  const out = item.done ? outputText(item.output) : '';
  const m = /https?:\/\/([a-z][a-z0-9]{3,})\.[^\s/]+/i.exec(out);
  const p = env.model.previews.value.find((x) => (m && x.id === m[1]) || (!m && x.port === v.port)) || null;
  const failed = item.done && item.isError;
  const el = cardShell(item, {
    ic: 'eye', eyebrow: v.screen ? 'Live screen' : 'Preview', title: p ? previewName(p, data.nodeName(p.node_id)) : v.screen ? `Live screen${v.node ? ' of ' + v.node : ''}` : `Port ${v.port || '?'}${v.node ? ' on ' + v.node : ''}`,
    tone: failed ? 'danger' : 'accent', pillEl: failed ? pill('Failed', 'danger') : !item.done ? pill('Opening', 'live') : null,
  });
  if (failed) { el.append(outputBlock(out, { error: true })); return el; }
  if (m) el.append(h('p', { class: 'mono small muted truncate' }, m[0]));
  if (p) {
    // Top-level navigation through the API, which hands the preview host its
    // own login cookie; the preview never shares an origin with this UI.
    el.append(h('div', { class: 'gcard-actions' }, button(isScreen(v.port || 0) || (p && isScreen(p.port)) ? 'Open the screen' : 'Open preview', { icon: 'external', size: 'sm', href: api.previews.openURL(p.id), external: true })));
  } else if (item.done) {
    el.append(h('p', { class: 'faint small' }, v.screen ? 'This live screen is closed.' : 'This preview is no longer registered.'));
  }
  return el;
}

function deployCard(item, env) {
  const v = item.view;
  const out = item.done ? outputText(item.output) : '';
  const t0 = new Date(item.time).getTime() - 5000;
  const cluster = data.clusters.value.find((c) => c.name === v.cluster || c.id === v.cluster);
  const dep = env.model.deployments.value
    .filter((d) => (out && out.includes(d.id)) || ((!cluster || d.cluster_id === cluster.id) && new Date(d.started_at).getTime() >= t0 && (!item.endTime || new Date(d.started_at).getTime() <= new Date(item.endTime).getTime() + 2000)))
    .sort((a, b) => String(a.started_at).localeCompare(String(b.started_at)))[0] || null;
  const state = dep ? dep.state : item.done ? (item.isError ? 'failed' : 'live') : 'pending';
  const el = cardShell(item, {
    ic: 'rocket', eyebrow: 'Deployment',
    title: `to ${v.cluster || (dep ? data.clusterName(dep.cluster_id) : 'a cluster')}`, tone: stateTone(state), pillEl: pill(STATE_LABEL[state] || state, stateTone(state)),
  });
  const facts = h('div', { class: 'gcard-facts' });
  if (dep && dep.commit) facts.append(tag(dep.commit.slice(0, 8), { icon: 'branch', title: 'Commit' }));
  if (dep) facts.append(tag(timeLabel(dep.started_at), { icon: 'clock' }));
  if (facts.children.length) el.append(facts);
  if (dep && dep.error) el.append(h('p', { class: 'inline-error' }, dep.error));
  else if (item.done && item.isError && out) el.append(outputBlock(out, { error: true, maxLines: 16 }));
  if (dep) el.append(h('div', { class: 'gcard-actions' }, button('Deployment log', { icon: 'terminal', size: 'sm', href: `/deploy/deployments/${dep.id}` })));
  return el;
}

const timeLabel = (t) => new Date(t).toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' });

// `galactus ship` (and `pr`, its older name): a push onto the default branch
// or a pull request, whichever the project is set to. The command's output
// says which.
function prCard(item, env) {
  const v = item.view;
  const out = item.done ? outputText(item.output) : '';
  const pushed = /\bpushed ([0-9a-f]{7,64}) to (\S+)/.exec(out);
  const already = /^(\S+) already contains ([0-9a-f]{7,64})/m.exec(out);
  const failed = item.done && item.isError;
  const project = data.projects.get(env.model.session.value?.project_id);
  if (pushed || already || (deliveryOf(project && project.delivery) === 'push' && !/\/pull\/\d+/.test(out))) {
    const base = (pushed && pushed[2]) || (already && already[1]) || (project && project.default_branch) || 'the default branch';
    const commit = (pushed && pushed[1]) || (already && already[2]) || '';
    const link = /https:\/\/\S+\/commit\/[0-9a-f]+/.exec(out);
    const moved = failed && /has moved/.test(out);
    const el = cardShell(item, {
      ic: 'upload', eyebrow: 'Ship',
      title: pushed ? `Shipped ${commit} to ${base}` : already ? `${base} already has ${commit}` : v.prTitle || `Ship to ${base}`,
      tone: failed ? (moved ? 'warning' : 'danger') : 'ok',
      pillEl: failed ? pill(moved ? `${base} moved` : 'Failed', moved ? 'warning' : 'danger') : !item.done ? pill('Shipping', 'live') : pushed ? pill('Shipped', 'ok') : pill('Nothing new'),
    });
    if (pushed && v.prTitle) el.append(h('p', { class: 'small muted' }, v.prTitle));
    if (failed) el.append(outputBlock(out, { error: true }));
    if (link) el.append(h('div', { class: 'gcard-actions' }, button('Commit on GitHub', { icon: 'external', size: 'sm', href: link[0], external: true })));
    return el;
  }
  const m = /https?:\/\/\S+\/pull\/(\d+)/.exec(out);
  const rec = env.model.pr.value;
  const url = m ? m[0] : rec && rec.pr.url;
  const number = m ? m[1] : rec && rec.pr.number;
  const el = cardShell(item, {
    ic: 'pr', eyebrow: number ? `Pull request #${number}` : 'Pull request', title: v.prTitle || (rec && rec.pr.title) || 'Pull request',
    tone: failed ? 'danger' : 'ok', pillEl: failed ? pill('Failed', 'danger') : item.done ? pill('Opened', 'ok') : pill('Opening', 'live'),
  });
  if (v.body) {
    el.append(h('details', { class: 'gcard-out' }, h('summary', null, icon('chevron-right', { cls: 'twist' }), 'Description'), h('div', { class: 'small gcard-prose' }, markdown(v.body))));
  }
  if (failed) el.append(outputBlock(out, { error: true }));
  if (url && /^https?:\/\//.test(url)) el.append(h('div', { class: 'gcard-actions' }, button('Open on GitHub', { icon: 'external', size: 'sm', href: url, external: true })));
  return el;
}

function artifactCard(item, env) {
  const v = item.view;
  const name = v.title;
  const said = item.done ? outputText(item.output) : '';
  const a = env.model.artifacts.value.find((x) => x.name === name || (said && said.includes(x.name))) || null;
  const failed = item.done && item.isError;
  const el = cardShell(item, {
    ic: 'box', eyebrow: 'Artifact', title: a ? a.name : name, mono: true,
    tone: failed ? 'danger' : 'accent', pillEl: failed ? pill('Failed', 'danger') : !item.done ? pill('Uploading', 'live') : null,
  });
  if (failed) { el.append(outputBlock(outputText(item.output), { error: true })); return el; }
  const facts = h('div', { class: 'gcard-facts' });
  if (a) facts.append(tag(fmtBytes(a.size), { icon: 'disk' }));
  if (v.path) facts.append(tag(shortPath(v.path, 3), { icon: 'file' }));
  el.append(facts);
  if (a) {
    const link = h('a', { class: 'btn btn-sm', href: api.sessions.artifactURL(env.model.id, a.name), download: a.name }, icon('download'), 'Download');
    el.append(h('div', { class: 'gcard-actions' }, link));
  } else if (item.done) {
    el.append(h('p', { class: 'faint small' }, 'The file is not available for download here.'));
  }
  return el;
}

function galactusCard(item, env) {
  switch (item.view.sub) {
    case 'run': return runCard(item, env);
    case 'ask': return askCard(item, env);
    case 'preview': return previewCard(item, env);
    case 'deploy': return deployCard(item, env);
    case 'pr': return prCard(item, env);
    case 'artifact': return artifactCard(item, env);
    default: return null; // nodes, logs, status …: an ordinary command row
  }
}

