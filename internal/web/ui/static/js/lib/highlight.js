// A small syntax highlighter: one generic lexer configured per language
// family (comment and string syntax, keyword lists). It aims for "reads like
// code", not for a faithful grammar: strings, comments, numbers, keywords,
// types, function names and a few punctuation classes. Pure; returns tokens,
// the caller builds the elements.
//
// Token types: com str num kw lit type fn prop tag attr op add del meta

const words = (s) => new Set(s.split(/\s+/).filter(Boolean));

const C_LIKE = { line: ['//'], block: [['/*', '*/']], strings: ['"', "'"] };

const LANGS = {
  js: {
    ...C_LIKE, strings: ['"', "'", '`'], regex: true,
    kw: words('async await break case catch class const continue debugger default delete do else export extends finally for from function get if import in instanceof let new of return set static super switch this throw try typeof var void while with yield as satisfies implements interface type enum namespace declare readonly abstract public private protected keyof infer is'),
    lit: words('true false null undefined NaN Infinity'),
    types: words('string number boolean any unknown never object symbol bigint void Promise Array Map Set Record Partial'),
  },
  go: {
    ...C_LIKE, strings: ['"', "'", '`'],
    kw: words('break case chan const continue default defer else fallthrough for func go goto if import interface map package range return select struct switch type var'),
    lit: words('true false nil iota'),
    types: words('bool byte complex64 complex128 error float32 float64 int int8 int16 int32 int64 rune string uint uint8 uint16 uint32 uint64 uintptr any comparable'),
  },
  py: {
    line: ['#'], block: [], strings: ['"""', "'''", '"', "'"],
    kw: words('and as assert async await break class continue def del elif else except finally for from global if import in is lambda nonlocal not or pass raise return try while with yield match case'),
    lit: words('True False None self cls'),
    types: words('int float str bool bytes list dict set tuple object type'),
  },
  rust: {
    ...C_LIKE, strings: ['"'], lifetimes: true,
    kw: words('as async await break const continue crate dyn else enum extern fn for if impl in let loop match mod move mut pub ref return self Self static struct super trait type unsafe use where while'),
    lit: words('true false None Some Ok Err'),
    types: words('bool char f32 f64 i8 i16 i32 i64 i128 isize str u8 u16 u32 u64 u128 usize String Vec Option Result Box'),
  },
  c: {
    ...C_LIKE, preproc: true,
    kw: words('alignas alignof auto break case catch class const constexpr continue default delete do else enum explicit export extern for friend goto if inline namespace new noexcept operator private protected public register return sizeof static struct switch template this throw try typedef typename union using virtual volatile while override final co_await co_return co_yield concept requires'),
    lit: words('true false nullptr NULL'),
    types: words('bool char double float int long short signed unsigned void size_t uint8_t uint16_t uint32_t uint64_t int8_t int16_t int32_t int64_t wchar_t auto'),
  },
  java: {
    ...C_LIKE,
    kw: words('abstract assert break case catch class const continue default do else enum extends final finally for fun func guard if implements import in init instanceof interface internal is let native new object open override package private protected public return sealed static struct super switch synchronized this throw throws try val var when where while protocol extension defer'),
    lit: words('true false null nil'),
    types: words('boolean byte char double float int long short void String Int Long Double Float Boolean Unit Any List Map Set'),
  },
  sh: {
    line: ['#'], block: [], strings: ['"', "'"], vars: true,
    kw: words('if then else elif fi for while until do done case esac in function select time return exit break continue local export readonly declare unset set shift source alias eval exec trap'),
    lit: words('true false'),
    types: new Set(),
    cmds: words('cd echo printf cat grep rg sed awk find xargs sort uniq head tail wc cut tr tee ls cp mv rm mkdir rmdir touch chmod chown ln curl wget git go cargo npm npx node pnpm yarn make nix docker podman ssh scp rsync tar gzip unzip python python3 pip galactus sudo env test kill ps'),
  },
  json: { line: [], block: [], strings: ['"'], kw: new Set(), lit: words('true false null'), types: new Set(), keys: true },
  yaml: { line: ['#'], block: [], strings: ['"', "'"], kw: new Set(), lit: words('true false null yes no on off ~'), types: new Set(), yamlKeys: true },
  toml: { line: ['#'], block: [], strings: ['"""', "'''", '"', "'"], kw: new Set(), lit: words('true false'), types: new Set(), tomlKeys: true },
  nix: {
    line: ['#'], block: [['/*', '*/']], strings: ["''", '"'],
    kw: words('let in with rec inherit if then else assert or import'),
    lit: words('true false null'),
    types: new Set(), nixKeys: true,
  },
  css: {
    line: [], block: [['/*', '*/']], strings: ['"', "'"],
    kw: new Set(), lit: new Set(), types: new Set(), css: true,
  },
  sql: {
    line: ['--'], block: [['/*', '*/']], strings: ["'", '"'], nocase: true,
    kw: words('select from where and or not in is null as join left right inner outer full cross on group by order having limit offset insert into values update set delete create table index view drop alter add column primary key foreign references unique default constraint begin commit rollback transaction union all distinct case when then else end exists between like with returning if'),
    lit: words('true false'),
    types: words('int integer bigint smallint text varchar char boolean bool timestamp timestamptz date time real float double numeric decimal blob json jsonb uuid serial'),
  },
  lua: {
    line: ['--'], block: [['--[[', ']]']], strings: ['"', "'"],
    kw: words('and break do else elseif end for function goto if in local not or repeat return then until while'),
    lit: words('true false nil'), types: new Set(),
  },
};

const ALIAS = {
  'javascript': 'js', jsx: 'js', mjs: 'js', cjs: 'js', ts: 'js', tsx: 'js', typescript: 'js',
  golang: 'go', python: 'py', python3: 'py', rs: 'rust',
  'c++': 'c', cpp: 'c', cc: 'c', cxx: 'c', h: 'c', hpp: 'c', hh: 'c', objc: 'c', glsl: 'c', hlsl: 'c', slang: 'c', wgsl: 'c', cs: 'java', csharp: 'java',
  kotlin: 'java', kt: 'java', swift: 'java', scala: 'java', dart: 'java', php: 'java', zig: 'rust',
  bash: 'sh', shell: 'sh', zsh: 'sh', fish: 'sh', console: 'sh', shellsession: 'sh', dockerfile: 'sh', makefile: 'sh', make: 'sh', just: 'sh',
  jsonc: 'json', json5: 'json', jsonl: 'json', yml: 'yaml', ini: 'toml', conf: 'toml', cfg: 'toml',
  scss: 'css', less: 'css', postgres: 'sql', sqlite: 'sql', mysql: 'sql',
  htm: 'html', xml: 'html', svg: 'html', vue: 'html', svelte: 'html',
  patch: 'diff', md: 'markdown',
};

const EXT_NAMES = { Dockerfile: 'sh', Makefile: 'sh', Justfile: 'sh', 'flake.lock': 'json', 'go.mod': 'go', 'go.sum': 'text', 'Cargo.lock': 'toml' };

/** Canonical language id for a fence label, or '' when unknown. */
export function normalizeLang(lang) {
  const l = String(lang || '').toLowerCase().trim();
  if (LANGS[l] || l === 'html' || l === 'diff' || l === 'markdown') return l;
  return ALIAS[l] || '';
}

/** Language id from a file path. */
export function langFromPath(path) {
  const base = String(path || '').split('/').pop() || '';
  if (EXT_NAMES[base]) return EXT_NAMES[base];
  const dot = base.lastIndexOf('.');
  if (dot < 0) return '';
  return normalizeLang(base.slice(dot + 1));
}

const isIdStart = (c) => (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c === '_' || c === '$' || c > '\x7f';
const isIdPart = (c) => isIdStart(c) || (c >= '0' && c <= '9');
const isDigit = (c) => c >= '0' && c <= '9';

function push(out, t, v) {
  if (!v) return;
  const last = out[out.length - 1];
  if (last && last.t === t) last.v += v;
  else out.push({ t, v });
}

function lexGeneric(src, L) {
  const out = [];
  const n = src.length;
  let i = 0;
  let lineStart = true; // only whitespace since the last newline
  let prevSig = ''; // last significant token type, to tell regex from division
  while (i < n) {
    const c = src[i];
    if (c === '\n') { push(out, null, c); i++; lineStart = true; continue; }
    if (c === ' ' || c === '\t' || c === '\r') { push(out, null, c); i++; continue; }

    // comments
    let matched = false;
    for (const lc of L.line) {
      if (src.startsWith(lc, i)) {
        let e = src.indexOf('\n', i);
        if (e < 0) e = n;
        push(out, 'com', src.slice(i, e));
        i = e;
        matched = true;
        break;
      }
    }
    if (matched) continue;
    for (const [open, close] of L.block) {
      if (src.startsWith(open, i)) {
        let e = src.indexOf(close, i + open.length);
        e = e < 0 ? n : e + close.length;
        push(out, 'com', src.slice(i, e));
        i = e;
        matched = true;
        break;
      }
    }
    if (matched) continue;

    if (L.preproc && lineStart && c === '#') {
      let e = src.indexOf('\n', i);
      if (e < 0) e = n;
      push(out, 'meta', src.slice(i, e));
      i = e;
      continue;
    }

    // strings
    for (const q of L.strings) {
      if (!src.startsWith(q, i)) continue;
      if (L.lifetimes && q === "'") break;
      let j = i + q.length;
      const multi = q.length > 1 || q === '`';
      while (j < n) {
        if (src[j] === '\\' && q !== "''") { j += 2; continue; }
        if (src.startsWith(q, j)) { j += q.length; break; }
        if (!multi && src[j] === '\n') break;
        j++;
      }
      j = Math.min(j, n);
      let type = 'str';
      if (L.keys && q === '"') {
        // A JSON string followed by a colon is a key.
        let k = j;
        while (k < n && (src[k] === ' ' || src[k] === '\t')) k++;
        if (src[k] === ':') type = 'prop';
      }
      push(out, type, src.slice(i, j));
      i = j;
      matched = true;
      prevSig = 'str';
      break;
    }
    if (matched) { lineStart = false; continue; }

    if (L.regex && c === '/' && prevSig !== 'num' && prevSig !== 'id' && prevSig !== 'close') {
      let j = i + 1;
      let inClass = false;
      let ok = false;
      while (j < n && src[j] !== '\n') {
        if (src[j] === '\\') { j += 2; continue; }
        if (src[j] === '[') inClass = true;
        else if (src[j] === ']') inClass = false;
        else if (src[j] === '/' && !inClass) { ok = true; j++; break; }
        j++;
      }
      if (ok && j > i + 2) {
        while (j < n && /[a-z]/.test(src[j])) j++;
        push(out, 'str', src.slice(i, j));
        i = j;
        prevSig = 'str';
        lineStart = false;
        continue;
      }
    }

    if (L.vars && c === '$') {
      let j = i + 1;
      if (src[j] === '{') { const e = src.indexOf('}', j); j = e < 0 ? n : e + 1; }
      else if (src[j] === '(') { push(out, 'op', '$('); i += 2; continue; }
      else { while (j < n && (isIdPart(src[j]) || '@#?*!'.includes(src[j]))) { j++; if ('@#?*!'.includes(src[j - 1])) break; } }
      push(out, 'prop', src.slice(i, j));
      i = j;
      prevSig = 'id';
      lineStart = false;
      continue;
    }

    if (isDigit(c) || (c === '.' && isDigit(src[i + 1] || ''))) {
      let j = i + 1;
      while (j < n && /[0-9a-fA-FxXoObB_.eEpP]/.test(src[j])) {
        if ((src[j] === 'e' || src[j] === 'E' || src[j] === 'p' || src[j] === 'P') && (src[j + 1] === '+' || src[j + 1] === '-')) j++;
        j++;
      }
      while (j < n && /[a-zA-Z%]/.test(src[j])) j++; // suffixes: 10px, 1u64, 5s
      push(out, 'num', src.slice(i, j));
      i = j;
      prevSig = 'num';
      lineStart = false;
      continue;
    }

    if (L.css && (c === '#' || c === '.' || c === '@') && (isIdStart(src[i + 1] || '') || src[i + 1] === '-' || isDigit(src[i + 1] || ''))) {
      let j = i + 1;
      while (j < n && (isIdPart(src[j]) || src[j] === '-')) j++;
      push(out, c === '@' ? 'kw' : c === '#' && /^#[0-9a-fA-F]{3,8}$/.test(src.slice(i, j)) ? 'num' : 'type', src.slice(i, j));
      i = j;
      lineStart = false;
      continue;
    }

    if (isIdStart(c) || (L.css && c === '-' && (isIdStart(src[i + 1] || '') || src[i + 1] === '-'))) {
      let j = i + 1;
      const dash = L.css || L.nixKeys || L.yamlKeys || L.tomlKeys || L.vars;
      while (j < n && (isIdPart(src[j]) || (dash && src[j] === '-' && isIdPart(src[j + 1] || '')))) j++;
      const word = src.slice(i, j);
      const key = L.nocase ? word.toLowerCase() : word;
      let k = j;
      while (k < n && (src[k] === ' ' || src[k] === '\t')) k++;
      const next = src[k];
      let type = null;
      if (L.kw.has(key)) type = 'kw';
      else if (L.lit.has(key)) type = 'lit';
      else if (L.types.has(key)) type = 'type';
      else if (L.css) type = next === ':' ? 'prop' : next === '(' ? 'fn' : null;
      else if ((L.yamlKeys || L.tomlKeys || L.nixKeys) && lineStart && (next === ':' || next === '=' || (next === '.' && !L.yamlKeys))) type = 'prop';
      else if (L.nixKeys && next === '=' && src[k + 1] !== '=') type = 'prop';
      else if (L.cmds && (lineStart || prevSig === 'pipe') && L.cmds.has(word)) type = 'fn';
      else if (next === '(' && !L.vars) type = 'fn';
      else if (!L.vars && !L.yamlKeys && /^[A-Z][A-Za-z0-9]*[a-z][A-Za-z0-9]*$/.test(word) && word.length > 1) type = 'type';
      else if (L.vars && lineStart && next === '=') type = 'prop';
      push(out, type, word);
      i = j;
      prevSig = type === 'kw' ? 'kw' : 'id';
      lineStart = false;
      continue;
    }

    if (L.lifetimes && c === "'") {
      // 'a lifetime or 'x' char literal
      if (src[i + 2] === "'" || (src[i + 1] === '\\' && src[i + 3] === "'")) {
        const j = src[i + 1] === '\\' ? i + 4 : i + 3;
        push(out, 'str', src.slice(i, j));
        i = j;
      } else {
        let j = i + 1;
        while (j < n && isIdPart(src[j])) j++;
        push(out, 'type', src.slice(i, j));
        i = j;
      }
      lineStart = false;
      continue;
    }

    if (L.vars && c === '-' && (src[i - 1] === ' ' || src[i - 1] === undefined) && /[A-Za-z-]/.test(src[i + 1] || '')) {
      let j = i + 1;
      while (j < n && /[A-Za-z0-9-]/.test(src[j])) j++;
      push(out, 'attr', src.slice(i, j));
      i = j;
      lineStart = false;
      continue;
    }

    // punctuation and operators
    push(out, '{}[]();,'.includes(c) ? null : 'op', c);
    prevSig = c === ')' || c === ']' || c === '}' ? 'close' : c === '|' || c === ';' || (c === '&' && src[i - 1] === '&') ? 'pipe' : 'op';
    if (c === '|' || c === ';' || c === '&') { /* the next word is a command */ } else lineStart = false;
    i++;
  }
  return out;
}

function lexHTML(src) {
  const out = [];
  const re = /<!--[\s\S]*?(?:-->|$)|<\/?[A-Za-z][^\s>/]*|\/?>|"[^"]*"|'[^']*'|[^<>"']+|[<>"']/g;
  let inTag = false;
  let m;
  while ((m = re.exec(src))) {
    const t = m[0];
    if (t.startsWith('<!--')) push(out, 'com', t);
    else if (/^<\/?[A-Za-z]/.test(t)) { push(out, 'tag', t); inTag = true; }
    else if (t === '>' || t === '/>') { push(out, inTag ? 'tag' : null, t); inTag = false; }
    else if (inTag && (t[0] === '"' || t[0] === "'")) push(out, 'str', t);
    else if (inTag) {
      // attribute names, "=" and whitespace
      const parts = t.split(/([A-Za-z_:@.-][A-Za-z0-9_:@.-]*)/);
      parts.forEach((p, idx) => push(out, idx % 2 ? 'attr' : null, p));
    } else push(out, null, t);
  }
  return out;
}

function lexDiff(src) {
  const out = [];
  const lines = src.split('\n');
  lines.forEach((line, idx) => {
    let t = null;
    if (line.startsWith('@@')) t = 'meta';
    else if (line.startsWith('+++') || line.startsWith('---') || line.startsWith('diff ') || line.startsWith('index ')) t = 'com';
    else if (line.startsWith('+')) t = 'add';
    else if (line.startsWith('-')) t = 'del';
    push(out, t, line);
    if (idx < lines.length - 1) push(out, null, '\n');
  });
  return out;
}

// Beyond this the lexer would cost more than it gives on a phone.
const MAX_HIGHLIGHT = 60_000;

/**
 * Tokenises code. Unknown languages and very large inputs come back as one
 * plain token.
 * @returns {Array<{t: string|null, v: string}>}
 */
export function highlight(code, lang) {
  const src = String(code ?? '');
  const id = normalizeLang(lang);
  if (!id || src.length > MAX_HIGHLIGHT) return src ? [{ t: null, v: src }] : [];
  if (id === 'html') return lexHTML(src);
  if (id === 'diff') return lexDiff(src);
  if (id === 'markdown') return [{ t: null, v: src }];
  return lexGeneric(src, LANGS[id]);
}

/**
 * Tokens split per line, for renderers that draw line by line (diffs).
 * @returns {Array<Array<{t: string|null, v: string}>>}
 */
export function highlightLines(code, lang) {
  const lines = [[]];
  for (const tok of highlight(code, lang)) {
    const parts = tok.v.split('\n');
    parts.forEach((p, idx) => {
      if (idx > 0) lines.push([]);
      if (p) lines[lines.length - 1].push({ t: tok.t, v: p });
    });
  }
  return lines;
}
