// Just enough shell parsing to recognise what a command line does: split
// into words (quotes, escapes), split a line into simple commands, unwrap
// `bash -lc '...'`, and find `galactus <subcommand>` invocations. Pure.
//
// This is for presentation only. It never needs to be exact for exotic
// syntax; when it cannot tell, callers fall back to showing the raw command.

/**
 * Splits a command line into tokens. Operators (&&, ||, ;, |, &, redirects)
 * become {op: '&&'} tokens; words become {word: 'text', raw: 'as written'}.
 */
export function tokenize(src) {
  const out = [];
  const s = String(src ?? '');
  let i = 0;
  let word = null; // {word, raw}
  const push = () => { if (word) { out.push(word); word = null; } };
  const add = (text, raw) => {
    if (!word) word = { word: '', raw: '' };
    word.word += text;
    word.raw += raw;
  };
  while (i < s.length) {
    const c = s[i];
    if (c === ' ' || c === '\t') { push(); i++; continue; }
    if (c === '\n') { push(); out.push({ op: ';' }); i++; continue; }
    if (c === '\\' && i + 1 < s.length) {
      if (s[i + 1] === '\n') { i += 2; continue; }
      add(s[i + 1], s.slice(i, i + 2)); i += 2; continue;
    }
    if (c === "'") {
      const end = s.indexOf("'", i + 1);
      const stop = end < 0 ? s.length : end;
      add(s.slice(i + 1, stop), s.slice(i, stop + 1));
      i = stop + 1;
      continue;
    }
    if (c === '"') {
      let j = i + 1;
      let text = '';
      while (j < s.length && s[j] !== '"') {
        if (s[j] === '\\' && j + 1 < s.length && '"\\$`\n'.includes(s[j + 1])) { text += s[j + 1] === '\n' ? '' : s[j + 1]; j += 2; continue; }
        text += s[j]; j++;
      }
      add(text, s.slice(i, j + 1));
      i = j + 1;
      continue;
    }
    if (c === '$' && s[i + 1] === '(') {
      // Command substitution: keep as one opaque word piece.
      let depth = 0;
      let j = i + 1;
      for (; j < s.length; j++) {
        if (s[j] === '(') depth++;
        else if (s[j] === ')') { depth--; if (depth === 0) break; }
      }
      add(s.slice(i, j + 1), s.slice(i, j + 1));
      i = j + 1;
      continue;
    }
    if (c === '#' && !word) {
      const nl = s.indexOf('\n', i);
      i = nl < 0 ? s.length : nl;
      continue;
    }
    const two = s.slice(i, i + 2);
    if (two === '&&' || two === '||' || two === '>>' || two === '2>' || two === '&>') {
      push();
      out.push({ op: two });
      i += 2;
      continue;
    }
    if (c === ';' || c === '|' || c === '&' || c === '>' || c === '<') {
      push();
      out.push({ op: c });
      i++;
      continue;
    }
    add(c, c);
    i++;
  }
  push();
  return out;
}

/** Words of a simple command line (operators dropped). */
export function words(src) {
  return tokenize(src).filter((t) => t.word !== undefined).map((t) => t.word);
}

/** Splits a line into simple commands at ; && || | &. Each is a word list. */
export function commands(src) {
  const out = [];
  let cur = [];
  let skip = false; // the word after a redirect is a file, not an argument
  for (const t of tokenize(src)) {
    if (t.op) {
      if (t.op === '>' || t.op === '>>' || t.op === '<' || t.op === '2>' || t.op === '&>') { skip = true; continue; }
      if (cur.length) out.push(cur);
      cur = [];
      skip = false;
      continue;
    }
    if (skip) { skip = false; continue; }
    cur.push(t.word);
  }
  if (cur.length) out.push(cur);
  return out;
}

const SHELLS = new Set(['bash', 'sh', 'zsh', '/bin/bash', '/bin/sh', '/bin/zsh', '/usr/bin/bash', '/usr/bin/env']);

/**
 * Codex wraps every command as `bash -lc '<script>'`. Returns the inner
 * script, or the input unchanged. Accepts a string or an argv array.
 */
export function unwrap(command) {
  let argv;
  if (Array.isArray(command)) argv = command.map(String);
  else {
    const toks = tokenize(command);
    if (toks.some((t) => t.op)) return String(command ?? '');
    argv = toks.map((t) => t.word);
  }
  let i = 0;
  if (argv[i] === '/usr/bin/env' || argv[i] === 'env') i++;
  if (SHELLS.has(argv[i]) && /^-[a-z]*c$/.test(argv[i + 1] || '') && argv.length === i + 3) {
    return unwrap(argv[i + 2]);
  }
  return Array.isArray(command) ? argv.map(quote).join(' ') : String(command ?? '');
}

/** Quotes a word for display when it needs it. */
export function quote(w) {
  if (w === '') return "''";
  if (/^[A-Za-z0-9_@%+=:,./-]+$/.test(w)) return w;
  return "'" + w.replace(/'/g, "'\\''") + "'";
}

const VALUE_FLAGS = {
  run: new Set(['on', 'os', 'arch', 'gpu-vendor', 'gpu-api', 'min-vram', 'cpu-flag', 'cores', 'memory', 'timeout', 'C', 'e']),
  ask: new Set(['option', 'recommend', 'details', 'image', 'timeout']),
  preview: new Set(['port', 'node', 'job']),
  pr: new Set(['title', 'body', 'body-file']),
  ship: new Set(['title', 'body', 'body-file']),
  screen: new Set(['node', 'job']),
  screenshot: new Set(['node', 'job', 'o']),
  deploy: new Set(['ref', 'project']),
  artifact: new Set(['name']),
  answer: new Set(['timeout']),
};

/**
 * Finds the first `galactus <sub>` invocation in a command line.
 * Returns {sub, flags: {name: value|true|[values]}, args: [positional],
 * command: [argv after "--"], assign: 'VAR' when written as VAR=$(galactus …)}
 * or null.
 */
export function findGalactus(commandLine) {
  const line = unwrap(commandLine);
  for (let cmd of commands(line)) {
    let assign = '';
    // VAR=$(galactus run …) arrives as one word.
    const m = /^([A-Za-z_][A-Za-z0-9_]*)=\$\((.*)\)$/s.exec(cmd.join(' '));
    if (m && cmd.length === 1) {
      assign = m[1];
      cmd = words(m[2]);
    }
    let i = 0;
    while (i < cmd.length && /^[A-Za-z_][A-Za-z0-9_]*=/.test(cmd[i])) i++; // env prefix
    if (cmd[i] === 'exec' || cmd[i] === 'time') i++;
    if (!/(^|\/)galactus$/.test(cmd[i] || '')) continue;
    const sub = cmd[i + 1];
    if (!sub || sub.startsWith('-')) return { sub: 'help', flags: {}, args: [], command: [], assign };
    const valued = VALUE_FLAGS[sub] || new Set();
    const flags = {};
    const args = [];
    let command = [];
    const set = (k, v) => {
      if (k in flags) flags[k] = [].concat(flags[k], v);
      else flags[k] = v;
    };
    for (let j = i + 2; j < cmd.length; j++) {
      const w = cmd[j];
      if (w === '--') { command = cmd.slice(j + 1); break; }
      const f = /^--?([A-Za-z][A-Za-z0-9-]*)(?:=(.*))?$/s.exec(w);
      if (!f) { args.push(w); continue; }
      if (f[2] !== undefined) set(f[1], f[2]);
      else if (valued.has(f[1]) && j + 1 < cmd.length) set(f[1], cmd[++j]);
      else set(f[1], true);
    }
    return { sub, flags, args, command, assign };
  }
  return null;
}
