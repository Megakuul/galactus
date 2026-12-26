// What a tool call is, independent of which CLI made it. Claude Code, Codex
// and Gemini/Antigravity name the same things differently ("Bash",
// "command_execution", "run_shell_command"); describe() maps a tool_use to
// one of a few kinds with normalised fields, which the session screen then
// renders. Pure.

import { unwrap, findGalactus, quote } from './shell.js';

const KIND_BY_NAME = {
  // shell
  bash: 'shell', command_execution: 'shell', run_shell_command: 'shell', shell: 'shell',
  local_shell: 'shell', exec_command: 'shell', execute_command: 'shell', bashoutput: 'shell',
  // read
  read: 'read', read_file: 'read', read_many_files: 'read', view: 'read', view_file: 'read', notebookread: 'read',
  // edit
  edit: 'edit', multiedit: 'edit', replace: 'edit', str_replace: 'edit', str_replace_editor: 'edit',
  edit_file: 'edit', apply_patch: 'patch', file_change: 'files', notebookedit: 'edit',
  // write
  write: 'write', write_file: 'write', create_file: 'write',
  // search
  grep: 'search', glob: 'search', search_file_content: 'search', list_directory: 'search', ls: 'search',
  find_files: 'search', grep_search: 'search', codebase_search: 'search',
  // web
  webfetch: 'fetch', web_fetch: 'fetch', fetch: 'fetch', read_url_content: 'fetch',
  websearch: 'websearch', web_search: 'websearch', google_web_search: 'websearch', search_web: 'websearch',
  // plan
  todowrite: 'todo', todo_list: 'todo', write_todos: 'todo', update_plan: 'todo',
  // sub-agents
  task: 'task', agent: 'task', collab_tool_call: 'task', spawn_agent: 'task', delegate: 'task',
};

const str = (v) => (typeof v === 'string' ? v : v == null ? '' : String(v));
const obj = (v) => (v && typeof v === 'object' && !Array.isArray(v) ? v : {});

/** The last path segments of a file path, for compact display. */
export function shortPath(p, keep = 2) {
  const s = str(p);
  const parts = s.split('/').filter(Boolean);
  if (parts.length <= keep) return s.replace(/^\.\//, '');
  return '…/' + parts.slice(-keep).join('/');
}

export const baseName = (p) => str(p).split('/').filter(Boolean).pop() || str(p);

/** First line, trimmed to max characters. */
export function oneLine(s, max = 120) {
  const line = str(s).trim().split('\n')[0];
  return line.length > max ? line.slice(0, max - 1) + '…' : line;
}

/**
 * The text of a tool result whatever its shape: a string, Claude's
 * [{type:'text',text}] blocks, an MCP {content:[…]} envelope, or any JSON.
 */
export function outputText(output) {
  if (output == null) return '';
  if (typeof output === 'string') return output;
  if (Array.isArray(output)) {
    const texts = output.map((b) => (b && typeof b === 'object' && typeof b.text === 'string' ? b.text : b && b.type === 'image' ? '[image]' : null));
    if (texts.every((t) => t !== null)) return texts.join('\n');
  } else if (typeof output === 'object') {
    if (Array.isArray(output.content)) return outputText(output.content);
    if (typeof output.message === 'string' && Object.keys(output).length <= 3) return output.message;
    if (typeof output.stdout === 'string') return output.stdout + (output.stderr ? '\n' + output.stderr : '');
    if (typeof output.output === 'string') return output.output;
  }
  try { return JSON.stringify(output, null, 2); } catch { return String(output); }
}

/**
 * A tool's input or result as data, when it is data: an object or array, or
 * text that is JSON for one. Null for plain text, for the text-block shapes
 * outputText reads, and for JSON that is only a number or a word.
 */
export function structured(value) {
  let v = value;
  if (typeof v === 'string') {
    const t = v.trim();
    if (t.length < 2 || t.length > 400_000 || !'{['.includes(t[0]) || !'}]'.includes(t[t.length - 1])) return null;
    try { v = JSON.parse(t); } catch { return null; }
  }
  if (!v || typeof v !== 'object') return null;
  if (Array.isArray(v)) {
    if (v.length && v.every((b) => b && typeof b === 'object' && (typeof b.text === 'string' || b.type === 'image'))) {
      // Text blocks: data only if the text they carry is.
      return v.length === 1 && typeof v[0].text === 'string' ? structured(v[0].text) : null;
    }
    return v;
  }
  if (Array.isArray(v.content) && Object.keys(v).every((k) => ['content', 'isError', 'is_error', 'structuredContent'].includes(k))) {
    return v.structuredContent && typeof v.structuredContent === 'object' ? v.structuredContent : structured(v.content);
  }
  return v;
}

const ACRONYMS = new Set(['id', 'url', 'uri', 'api', 'cpu', 'gpu', 'os', 'pr', 'ip', 'ui', 'cli', 'json', 'html', 'http', 'https', 'sha', 'mcp', 'tty', 'vm']);

/** "max_memory_bytes" and "maxMemoryBytes" as "Max memory bytes". */
export function fieldLabel(key) {
  const words = str(key).replace(/([a-z0-9])([A-Z])/g, '$1 $2').split(/[\s_.-]+/).filter(Boolean).map((w) => w.toLowerCase());
  if (!words.length) return str(key);
  const out = words.map((w) => (ACRONYMS.has(w) ? w.toUpperCase() : w));
  if (!ACRONYMS.has(words[0])) out[0] = out[0][0].toUpperCase() + out[0].slice(1);
  return out.join(' ');
}

// The fields that say what a call is about, most telling first.
const GIST = ['description', 'title', 'query', 'q', 'question', 'prompt', 'command', 'cmd', 'path', 'file_path', 'url', 'uri', 'name', 'id', 'text', 'message', 'pattern'];

/** One line saying what a call with this input is about; '' when nothing does. */
export function gist(input) {
  const o = obj(input);
  for (const k of GIST) {
    const v = o[k];
    if (typeof v === 'string' && v.trim()) return oneLine(v, 100);
    if (Array.isArray(v) && v.length && v.every((x) => typeof x === 'string')) return oneLine(v.join(' '), 100);
  }
  for (const v of Object.values(o)) if (typeof v === 'string' && v.trim() && v.length <= 200) return oneLine(v, 100);
  return '';
}

/**
 * An error as a sentence. CLIs pass on what the provider answered, often as
 * `API Error: 529 {"type":"error","error":{"message":"Overloaded"}}`; the
 * message inside is what there is to read.
 */
export function plainError(text) {
  const s = str(text);
  const at = s.indexOf('{');
  if (at < 0) return s;
  let j;
  try { j = JSON.parse(s.slice(at)); } catch { return s; }
  if (!j || typeof j !== 'object') return s;
  const inner = j.error && typeof j.error === 'object' ? j.error : j;
  const msg = [inner.message, j.message, typeof j.error === 'string' ? j.error : '', inner.detail, j.detail, inner.error_description].find((m) => typeof m === 'string' && m.trim());
  if (!msg) return s;
  const head = s.slice(0, at).trim().replace(/[:\s]+$/, '');
  return head ? `${head}: ${msg}` : msg;
}

/** Plan items from any CLI's todo tool input. */
export function todoItems(input) {
  const o = obj(input);
  const raw = Array.isArray(o.todos) ? o.todos : Array.isArray(o.items) ? o.items : Array.isArray(o.plan) ? o.plan : [];
  return raw.map((t) => {
    if (typeof t === 'string') return { text: t, status: 'pending', active: '' };
    const text = str(t.content || t.text || t.description || t.step || t.title);
    let status = str(t.status).toLowerCase();
    if (t.completed === true || status === 'done' || status === 'complete') status = 'completed';
    else if (status === 'in-progress' || status === 'active' || status === 'doing') status = 'in_progress';
    else if (status === 'cancelled' || status === 'canceled') status = 'cancelled';
    else if (status !== 'completed' && status !== 'in_progress') status = 'pending';
    return { text, status, active: str(t.activeForm || t.active_form) };
  }).filter((t) => t.text);
}

function mcpName(name) {
  let m = /^mcp__([^_]+(?:_[^_]+)*?)__(.+)$/.exec(name);
  if (m) return { server: m[1], tool: m[2] };
  m = /^([A-Za-z0-9_-]+)\.([A-Za-z0-9_.-]+)$/.exec(name);
  if (m) return { server: m[1], tool: m[2] };
  return null;
}

function galactusView(g, line) {
  const flag = (k) => (Array.isArray(g.flags[k]) ? g.flags[k][0] : g.flags[k]);
  const all = (k) => (g.flags[k] === undefined ? [] : [].concat(g.flags[k]));
  const base = { kind: 'galactus', sub: g.sub, command: line, flags: g.flags, args: g.args };
  switch (g.sub) {
    case 'run': {
      const needs = [];
      for (const k of ['on', 'os', 'arch', 'gpu-vendor', 'gpu-api', 'min-vram', 'cores', 'memory']) {
        for (const v of all(k)) needs.push(k === 'on' ? `on ${v}` : `${k} ${v}`);
      }
      for (const k of ['gpu', 'display', 'kvm']) if (g.flags[k]) needs.push(k);
      const cmd = g.command.map(quote).join(' ');
      return { ...base, argv: g.command, detach: !!g.flags.detach, needs, node: str(flag('on')), title: cmd || 'galactus run', verb: 'Job' };
    }
    case 'ask':
      return { ...base, question: g.args.join(' '), options: all('option').map((o) => str(o).split(' | ')[0].trim()), noWait: !!g.flags['no-wait'], title: oneLine(g.args.join(' '), 90), verb: 'Question' };
    case 'imagine':
      return { ...base, title: oneLine(g.args.join(' '), 120) || (flag('discard') ? `throw out ${flag('discard')}` : flag('resume') ? 'missing pictures' : 'pictures'), verb: 'Pictures' };
    case 'compare':
      return { ...base, title: `${baseName(g.args[0])} and ${baseName(g.args[1])}`, verb: 'Compare' };
    case 'make3d':
    case 'edit3d':
      return { ...base, title: baseName(flag('out')) || '3D model', verb: '3D model' };
    case 'preview':
      return { ...base, port: Number(flag('port')) || 0, job: str(flag('job')), node: str(flag('node')), title: `Port ${flag('port') || '?'}`, verb: 'Preview' };
    case 'screen':
      return { ...base, sub: 'preview', screen: true, port: 1, job: str(flag('job')), node: str(flag('node')), title: flag('node') ? `Screen of ${flag('node')}` : 'Live screen', verb: 'Screen' };
    case 'deploy':
      return { ...base, cluster: str(g.args[0]), title: str(g.args[0]) || 'deploy', verb: 'Deployment' };
    // `ship` and its older name `pr` are one card: what it shows (a push onto
    // the default branch or a pull request) is the project's setting.
    case 'ship':
    case 'pr':
      return { ...base, sub: 'pr', prTitle: str(flag('title')), body: str(flag('body')), title: str(flag('title')) || 'Ship', verb: 'Ship' };
    case 'artifact':
      return { ...base, path: str(g.args[0]), title: baseName(g.args[0]) || 'artifact', verb: 'Artifact' };
    case 'screenshot':
      return { ...base, node: str(flag('node')), title: flag('node') ? `Screenshot of ${flag('node')}` : 'Screenshot', verb: 'Screenshot' };
    case 'logs':
    case 'cancel':
      return { ...base, job: str(g.args[0]), title: `${g.sub} ${g.args[0] || ''}`.trim(), verb: g.sub === 'logs' ? 'Job logs' : 'Cancel job' };
    default:
      return { ...base, title: `galactus ${g.sub}`, verb: 'Galactus' };
  }
}

/**
 * Describes a tool call.
 * @returns {{kind: string, title: string, verb: string, [k: string]: any}}
 *   kind: shell | read | edit | write | files | patch | search | fetch |
 *         websearch | todo | task | galactus | mcp | generic
 *   verb: what the row says before the title ("Ran", "Read", "Edited" …)
 */
export function describe(name, input) {
  const n = str(name);
  const o = obj(input);
  const mcp = mcpName(n);
  if (mcp && mcp.server === 'galactus') {
    // The Galactus MCP server mirrors the CLI: galactus.run {argv, needs}.
    const flags = { ...o };
    delete flags.argv; delete flags.command; delete flags.question; delete flags.options;
    const g = {
      sub: mcp.tool,
      flags: { ...flags, ...(o.options ? { option: o.options } : {}) },
      args: [o.question || o.prompt || o.cluster || o.path || o.job || o.title].filter(Boolean),
      command: Array.isArray(o.argv) ? o.argv : Array.isArray(o.command) ? o.command : [],
    };
    return { ...galactusView(g, `galactus ${mcp.tool}`), mcp: true };
  }
  let kind = KIND_BY_NAME[n.toLowerCase()];
  if (!kind && mcp) kind = 'mcp';
  switch (kind) {
    case 'shell': {
      const raw = o.command ?? o.cmd ?? o.script ?? '';
      const line = unwrap(raw);
      const g = findGalactus(line);
      if (g && g.sub !== 'help') return { ...galactusView(g, line), description: str(o.description) };
      return { kind, command: line, description: str(o.description), cwd: str(o.cwd || o.workdir || o.directory), title: oneLine(line, 160), verb: 'Ran' };
    }
    case 'read': {
      const paths = Array.isArray(o.paths) ? o.paths.map(str) : [];
      const path = str(o.file_path || o.path || o.absolute_path || o.notebook_path || paths[0]);
      const offset = Number(o.offset) || 0;
      const limit = Number(o.limit) || 0;
      const range = offset || limit ? `lines ${offset || 1}${limit ? '–' + ((offset || 1) + limit - 1) : '+'}` : '';
      return { kind, path, paths, range, title: shortPath(path, 3) + (paths.length > 1 ? ` +${paths.length - 1}` : ''), verb: 'Read' };
    }
    case 'edit': {
      const path = str(o.file_path || o.path || o.notebook_path);
      let edits = [];
      if (Array.isArray(o.edits)) edits = o.edits.map((e) => ({ old: str(e.old_string ?? e.old_str ?? e.oldText), new: str(e.new_string ?? e.new_str ?? e.newText) }));
      else if (o.old_string !== undefined || o.new_string !== undefined || o.old_str !== undefined) edits = [{ old: str(o.old_string ?? o.old_str), new: str(o.new_string ?? o.new_str) }];
      else if (o.new_source !== undefined) edits = [{ old: '', new: str(o.new_source) }];
      return { kind, path, edits, title: shortPath(path, 3), verb: 'Edited' };
    }
    case 'write': {
      const path = str(o.file_path || o.path);
      return { kind, path, content: str(o.content ?? o.contents ?? o.file_text), title: shortPath(path, 3), verb: 'Wrote' };
    }
    case 'files': {
      const changes = (Array.isArray(o.changes) ? o.changes : []).map((c) => ({ path: str(c.path), change: str(c.kind || c.type || 'update') }));
      const title = changes.length === 1 ? shortPath(changes[0].path, 3) : `${changes.length} files`;
      return { kind, changes, title, verb: 'Changed' };
    }
    case 'patch':
      return { kind, patch: str(o.patch || o.input || o.diff), title: 'patch', verb: 'Applied' };
    case 'search': {
      const pattern = str(o.pattern || o.query || o.regex || '');
      const path = str(o.path || o.dir_path || o.directory || '');
      const lower = n.toLowerCase();
      const mode = lower === 'glob' || lower === 'find_files' ? 'glob' : lower === 'ls' || lower === 'list_directory' ? 'list' : 'grep';
      const title = mode === 'list' ? shortPath(path || '.', 3) : pattern;
      return { kind, mode, pattern, path, glob: str(o.glob || o.include || ''), title, verb: mode === 'list' ? 'Listed' : mode === 'glob' ? 'Found files' : 'Searched' };
    }
    case 'fetch': {
      const url = str(o.url || o.uri || (Array.isArray(o.urls) ? o.urls[0] : ''));
      let host = url;
      try { host = new URL(url).host + new URL(url).pathname.replace(/\/$/, ''); } catch { /* keep as written */ }
      return { kind, url, prompt: str(o.prompt), title: host, verb: 'Fetched' };
    }
    case 'websearch':
      return { kind, query: str(o.query || o.q), title: str(o.query || o.q), verb: 'Searched the web' };
    case 'todo': {
      const items = todoItems(o);
      const done = items.filter((t) => t.status === 'completed').length;
      return { kind, items, done, total: items.length, title: `${done} of ${items.length} done`, verb: 'Plan' };
    }
    case 'task':
      return {
        kind, description: str(o.description || o.title || o.name), prompt: str(o.prompt || o.task || o.instructions),
        agent: str(o.subagent_type || o.agent || o.agent_type), model: str(o.model), background: o.run_in_background === true,
        worktree: str(o.isolation) === 'worktree', title: str(o.description || o.title) || oneLine(o.prompt || o.task || 'Sub-agent', 80), verb: 'Sub-agent',
      };
    case 'mcp':
      return { kind, server: mcp.server, tool: mcp.tool, title: [fieldLabel(mcp.tool), gist(o)].filter(Boolean).join(': '), verb: mcp.server };
    default:
      return { kind: 'generic', title: gist(o) || fieldLabel(n) || 'tool', verb: n && gist(o) ? fieldLabel(n) : 'Tool' };
  }
}

/** Exit status mentioned in a shell tool's output, or null. */
export function exitCode(text) {
  const s = str(text);
  let m = /^Exit code:? (\d+)/im.exec(s);
  if (m) return Number(m[1]);
  m = /galactus: exit code (\d+) on /.exec(s);
  if (m) return Number(m[1]);
  m = /exited with (?:code|status) (\d+)/i.exec(s);
  return m ? Number(m[1]) : null;
}

/**
 * What `galactus run` printed about its job: {node, phase, exit, took, jobID}.
 * Progress lines go to stderr and are interleaved with the command's output.
 */
export function parseRunOutput(text) {
  const s = str(text);
  const out = { node: '', phase: '', exit: null, took: '', jobID: '', error: '', output: '' };
  const rest = [];
  for (const line of s.split('\n')) {
    let m;
    if ((m = /^galactus: (queued), waiting for a machine/.exec(line))) out.phase = 'queued';
    else if ((m = /^galactus: syncing working tree to (\S+)/.exec(line))) { out.phase = 'syncing'; out.node = m[1]; }
    else if ((m = /^galactus: preparing toolchain on (\S+)/.exec(line))) { out.phase = 'preparing'; out.node = m[1]; }
    else if ((m = /^galactus: running on (\S+)/.exec(line))) { out.phase = 'running'; out.node = m[1]; }
    else if ((m = /^galactus: exit code (\d+) on (\S+?)(?: \((?:took )?([^)]+)\)| after (\S+))?$/.exec(line))) { out.phase = 'done'; out.exit = Number(m[1]); out.node = m[2]; out.took = m[3] || m[4] || ''; }
    else if ((m = /^galactus: job (\S+) keeps running on (\S+?);/.exec(line))) { out.phase = 'running'; out.jobID = m[1]; out.node = m[2]; }
    else if ((m = /^galactus: job canceled/.exec(line))) out.phase = 'canceled';
    else if ((m = /^galactus: (?:the job could not run(?: on (\S+))?|no machine can run this job): (.*)$/.exec(line))) { out.phase = 'failed'; out.error = m[2]; if (m[1]) out.node = m[1]; }
    else rest.push(line);
  }
  out.output = rest.join('\n').replace(/^\n+|\n+$/g, '');
  return out;
}
