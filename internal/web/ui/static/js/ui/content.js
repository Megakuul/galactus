// Rich content: markdown, code blocks, diffs, terminal output and live logs.
// The pure parts (parsing, lexing, diffing) live in lib/; this file turns
// their results into elements.

import { h, icon } from '../core/dom.js';
import * as md from '../lib/markdown.js';
import { highlight, highlightLines, normalizeLang, langFromPath } from '../lib/highlight.js';
import { parseAnsi, hasAnsi } from '../lib/ansi.js';
import { diffTexts, parseUnified, markInline } from '../lib/diff.js';
import { copyButton, iconButton, errMsg } from './kit.js';

const LANG_LABEL = {
  js: 'JavaScript', go: 'Go', py: 'Python', rust: 'Rust', c: 'C/C++', java: 'Code', sh: 'Shell', json: 'JSON', yaml: 'YAML',
  toml: 'TOML', nix: 'Nix', css: 'CSS', sql: 'SQL', html: 'HTML', diff: 'Diff', lua: 'Lua', markdown: 'Markdown',
};

function tokensInto(el, tokens) {
  for (const t of tokens) {
    if (t.t) el.append(h('span', { class: 'tk-' + t.t }, t.v));
    else el.append(t.v);
  }
  return el;
}

/**
 * A code block with a header: language, wrap toggle, copy.
 * @param {{lang?: string, title?: string, wrap?: boolean, maxLines?: number}} [opts]
 */
export function codeBlock(code, { lang = '', title = '', wrap = false, flush = false } = {}) {
  const id = normalizeLang(lang);
  const pre = h('pre', { class: ['code-pre', wrap && 'wrap'], tabindex: '0' });
  const codeEl = h('code');
  tokensInto(codeEl, highlight(code, id));
  pre.append(codeEl);
  const wrapBtn = iconButton('wrap', 'Wrap long lines', { small: true, pressed: wrap });
  wrapBtn.addEventListener('click', () => {
    const on = !pre.classList.contains('wrap');
    pre.classList.toggle('wrap', on);
    wrapBtn.setAttribute('aria-pressed', String(on));
  });
  return h('div', { class: ['code', flush && 'flush'] },
    h('div', { class: 'code-head' },
      h('span', { class: 'label grow truncate' }, title || LANG_LABEL[id] || lang || 'Text'),
      wrapBtn, copyButton(() => code, 'Copy code')),
    pre);
}

/** Markdown rendered into a .md container with decorated code blocks. */
export function markdown(text, { cls = 'md' } = {}) {
  const box = h('div', { class: cls });
  box.append(md.renderDOM(text));
  for (const pre of [...box.querySelectorAll('pre')]) {
    const lang = pre.getAttribute('data-lang') || '';
    pre.replaceWith(codeBlock(pre.textContent.replace(/\n$/, ''), { lang }));
  }
  return box;
}

/** Updates a markdown container in place (streaming text). */
export function setMarkdown(box, text) {
  const next = markdown(text, { cls: box.className });
  box.replaceChildren(...next.childNodes);
}

// ------------------------------------------------------------------ ansi

function spanFor(sp) {
  const cls = [];
  if (sp.bold) cls.push('ansi-b');
  if (sp.dim) cls.push('ansi-d');
  if (sp.italic) cls.push('ansi-i');
  if (sp.underline) cls.push('ansi-u');
  let fg = sp.inverse ? sp.bg : sp.fg;
  const bg = sp.inverse ? sp.fg : sp.bg;
  if (sp.inverse && fg == null) fg = 0;
  if (typeof fg === 'number') cls.push('ansi-' + fg);
  if (!cls.length && typeof fg !== 'string' && bg == null) return document.createTextNode(sp.text);
  const el = h('span', { class: cls.join(' ') || null }, sp.text);
  // Arbitrary colours are set through CSSOM, which the CSP allows.
  if (typeof fg === 'string') el.style.color = fg;
  if (typeof bg === 'string') el.style.backgroundColor = bg;
  return el;
}

/** Appends terminal output to an element, interpreting colour escapes. */
export function appendAnsi(el, text) {
  if (!hasAnsi(text)) { el.append(text); return; }
  const lines = parseAnsi(text);
  lines.forEach((line, i) => {
    for (const sp of line) el.append(spanFor(sp));
    if (i < lines.length - 1 || text.endsWith('\n')) el.append('\n');
  });
}

/**
 * Command output. Long output is cut to the first and last lines with a
 * button to show all of it, because the middle of a 400-line build log is
 * rarely what one is looking for.
 */
export function outputBlock(text, { maxLines = 24, tall = false, error = false } = {}) {
  const pre = h('pre', { class: ['log', tall && 'tall', error && 'is-error'], tabindex: '0' });
  const lines = text.replace(/\n$/, '').split('\n');
  if (lines.length <= maxLines + 6) {
    appendAnsi(pre, lines.join('\n'));
    return pre;
  }
  const headN = Math.floor(maxLines / 3);
  const tailN = maxLines - headN;
  appendAnsi(pre, lines.slice(0, headN).join('\n') + '\n');
  const more = h('button', { class: 'log-more', type: 'button' }, `Show ${lines.length - maxLines} more lines`);
  const tail = document.createElement('span');
  appendAnsi(tail, '\n' + lines.slice(-tailN).join('\n'));
  more.addEventListener('click', () => {
    const mid = document.createElement('span');
    appendAnsi(mid, lines.slice(headN, -tailN).join('\n'));
    more.replaceWith(mid);
  });
  pre.append(more, tail);
  return pre;
}

/**
 * A log that follows a text stream. `start(onChunk, signal)` begins the
 * stream and resolves when it ends. Keeps the view pinned to the end while
 * the user has not scrolled up, and bounds how much it keeps.
 */
export function liveLog(start, { tall = true, maxChars = 400_000, emptyText = 'No output yet.' } = {}) {
  const pre = h('pre', { class: ['log', tall && 'tall'], tabindex: '0', aria: { label: 'Log output', live: 'off' } });
  const status = h('div', { class: 'log-status xs faint' }, 'Connecting…');
  const el = h('div', { class: 'log-wrap' }, pre, status);
  const ac = new AbortController();
  let size = 0;
  let pendingText = '';
  let raf = 0;
  const flush = () => {
    raf = 0;
    const stick = pre.scrollHeight - pre.scrollTop - pre.clientHeight < 40;
    appendAnsi(pre, pendingText);
    size += pendingText.length;
    pendingText = '';
    while (size > maxChars && pre.firstChild) {
      size -= pre.firstChild.textContent.length;
      pre.firstChild.remove();
    }
    if (stick) pre.scrollTop = pre.scrollHeight;
  };
  const onChunk = (chunk) => {
    pendingText += chunk;
    status.textContent = 'Following…';
    if (!raf) raf = requestAnimationFrame(flush);
  };
  start(onChunk, ac.signal).then(() => {
    if (pendingText) flush();
    status.textContent = size ? 'End of output.' : emptyText;
  }).catch((err) => {
    if (err && err.name === 'AbortError') return;
    status.textContent = `Stream ended: ${errMsg(err)}`;
  });
  el.stop = () => ac.abort();
  el.text = () => pre.textContent;
  return el;
}

// ------------------------------------------------------------------- diff

function diffLine(line, tokens) {
  const sign = line.type === 'add' ? '+' : line.type === 'del' ? '−' : ' ';
  const code = h('span', { class: 'diff-code' });
  if (line.mark && tokens) {
    // Draw the changed middle on top of the syntax colours.
    let pos = 0;
    const [from, to] = line.mark;
    for (const t of tokens) {
      const start = pos;
      const end = pos + t.v.length;
      pos = end;
      const cut = (a, b, marked) => {
        if (b <= a) return;
        const piece = t.v.slice(a - start, b - start);
        const span = h('span', { class: [t.t && 'tk-' + t.t, marked && 'diff-mark'].filter(Boolean).join(' ') || null }, piece);
        code.append(span);
      };
      cut(start, Math.min(end, from), false);
      cut(Math.max(start, from), Math.min(end, to), true);
      cut(Math.max(start, to), end, false);
    }
  } else if (tokens) tokensInto(code, tokens);
  else code.append(line.text);
  return h('div', { class: 'diff-line diff-' + line.type },
    h('span', { class: 'diff-no', 'aria-hidden': 'true' }, line.oldNo ?? ''),
    h('span', { class: 'diff-no', 'aria-hidden': 'true' }, line.newNo ?? ''),
    h('span', { class: 'diff-sign' }, sign), code);
}

/** Hunks as a table of lines with syntax colours. */
export function diffBody(hunks, lang) {
  const body = h('div', { class: 'diff-body', role: 'group', aria: { label: 'Changes' } });
  const id = normalizeLang(lang);
  hunks.forEach((hunk, hi) => {
    if (hi > 0 || hunk.section) body.append(h('div', { class: 'diff-hunk' }, hunk.section ? `@@ ${hunk.section}` : '⋯'));
    markInline(hunk.lines);
    // Lex each side as a whole so multi-line strings and comments colour right.
    const olds = hunk.lines.filter((l) => l.type !== 'add');
    const news = hunk.lines.filter((l) => l.type !== 'del');
    const oldTok = id ? highlightLines(olds.map((l) => l.text).join('\n'), id) : null;
    const newTok = id ? highlightLines(news.map((l) => l.text).join('\n'), id) : null;
    let oi = 0;
    let ni = 0;
    for (const line of hunk.lines) {
      let tokens = null;
      if (line.type === 'add') tokens = newTok && newTok[ni++];
      else if (line.type === 'del') tokens = oldTok && oldTok[oi++];
      else { tokens = newTok && newTok[ni++]; oi++; }
      body.append(diffLine(line, tokens || null));
    }
  });
  return body;
}

export function diffStat(additions, deletions) {
  return h('span', { class: 'diffstat num', aria: { label: `${additions} additions, ${deletions} deletions` } },
    additions ? h('span', { class: 'add' }, `+${additions}`) : null,
    deletions ? h('span', { class: 'del' }, `−${deletions}`) : null,
    !additions && !deletions ? h('span', { class: 'faint' }, '±0') : null);
}

/**
 * One file's diff with a header. Pass either {old, new} texts or parsed
 * {hunks, additions, deletions}.
 */
export function fileDiff(path, src, { status = '', open = true, flush = false } = {}) {
  const d = src.hunks ? src : diffTexts(src.old, src.new);
  const lang = langFromPath(path);
  const body = d.binary ? h('div', { class: 'diff-empty' }, 'Binary file') : d.hunks.length ? null : h('div', { class: 'diff-empty' }, 'No textual changes');
  const details = h('details', { class: ['diff', flush && 'flush'], open });
  const summary = h('summary', { class: 'diff-head' },
    icon('chevron-right', { cls: 'twist' }), icon(status === 'added' ? 'file-plus' : 'file-diff'),
    h('span', { class: 'diff-path mono truncate', title: path }, path || 'file'),
    status && status !== 'modified' ? h('span', { class: 'tag', dataset: { tone: status === 'added' ? 'ok' : status === 'deleted' ? 'danger' : 'accent' } }, status) : null,
    diffStat(d.additions, d.deletions));
  details.append(summary);
  // Large diffs are built when first opened.
  let built = false;
  const build = () => {
    if (built) return;
    built = true;
    details.append(body || diffBody(d.hunks, lang));
  };
  if (open) build();
  details.addEventListener('toggle', () => { if (details.open) build(); });
  return details;
}

/** A unified diff text (possibly many files) as a list of file diffs. */
export function unifiedDiff(text, { openLimit = 400 } = {}) {
  const files = parseUnified(text);
  if (!files.length) return h('pre', { class: 'log' }, text || 'No changes.');
  let lines = 0;
  return h('div', { class: 'vstack gap-3' }, files.map((f) => {
    lines += f.additions + f.deletions;
    return fileDiff(f.path, f, { status: f.status, open: lines <= openLimit });
  }));
}

/** File content with line numbers (a Write, a Read result). */
export function fileView(path, content, { startLine = 1, maxLines = 60 } = {}) {
  const lang = langFromPath(path);
  const all = content.replace(/\n$/, '').split('\n');
  const shown = all.slice(0, maxLines);
  const toks = highlightLines(shown.join('\n'), lang);
  const body = h('div', { class: 'diff-body' });
  shown.forEach((_, i) => {
    body.append(h('div', { class: 'diff-line' }, h('span', { class: 'diff-no', 'aria-hidden': 'true' }, startLine + i), tokensInto(h('span', { class: 'diff-code' }), toks[i] || [])));
  });
  if (all.length > maxLines) {
    const more = h('button', { class: 'log-more', type: 'button' }, `Show ${all.length - maxLines} more lines`);
    more.addEventListener('click', () => {
      const rest = all.slice(maxLines);
      const t2 = highlightLines(rest.join('\n'), lang);
      const fr = document.createDocumentFragment();
      rest.forEach((_, i) => fr.append(h('div', { class: 'diff-line' }, h('span', { class: 'diff-no', 'aria-hidden': 'true' }, startLine + maxLines + i), tokensInto(h('span', { class: 'diff-code' }), t2[i] || []))));
      more.replaceWith(fr);
    });
    body.append(more);
  }
  return body;
}

/**
 * Claude Code prints file contents as "   12→text". Splits that into the
 * first line number and the plain text; null when the output is not in
 * that form.
 */
export function parseNumbered(text) {
  const lines = String(text || '').replace(/\n$/, '').split('\n');
  const re = /^\s*(\d+)(?:→|\t|\|)(.*)$/;
  const first = re.exec(lines[0] || '');
  if (!first) return null;
  const out = [];
  for (const l of lines) {
    const m = re.exec(l);
    if (!m) { if (l.trim() === '') { out.push(''); continue; } return null; }
    out.push(m[2]);
  }
  return { start: Number(first[1]), text: out.join('\n') };
}

/** Text with every occurrence of `query` wrapped in <mark>. */
export function highlightText(text, query) {
  const out = document.createDocumentFragment();
  const q = query.toLowerCase();
  const lower = text.toLowerCase();
  let i = 0;
  for (;;) {
    const j = q ? lower.indexOf(q, i) : -1;
    if (j < 0) { out.append(text.slice(i)); break; }
    out.append(text.slice(i, j), h('mark', null, text.slice(j, j + q.length)));
    i = j + q.length;
  }
  return out;
}

