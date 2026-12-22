// A small markdown renderer: headings, paragraphs, emphasis, strikethrough,
// inline code, fenced and indented code, block quotes, nested and task lists,
// GFM tables, rules and links.
//
// Safety comes from structure, not from sanitising HTML: the parser produces
// a tree of known node types, raw HTML in the source stays literal text, and
// the renderer builds elements through a caller-supplied factory. Links only
// keep http(s), mailto and relative targets; images become links because the
// UI never loads third-party resources.

// ------------------------------------------------------------------ blocks

const RE_FENCE = /^ {0,3}(`{3,}|~{3,})[ \t]*([^`\s]*)[^`]*$/;
const RE_HEADING = /^ {0,3}(#{1,6})(?:[ \t]+(.*?))?(?:[ \t]+#+)?[ \t]*$/;
const RE_HR = /^ {0,3}([-*_])(?:[ \t]*\1){2,}[ \t]*$/;
const RE_QUOTE = /^ {0,3}> ?/;
const RE_ITEM = /^( {0,3})([-*+]|\d{1,9}[.)])([ \t]+|$)(.*)$/;
const RE_TABLE_DELIM = /^ {0,3}\|?[ \t]*:?-+:?[ \t]*(\|[ \t]*:?-+:?[ \t]*)*\|?[ \t]*$/;
const RE_SETEXT = /^ {0,3}(=+|-+)[ \t]*$/;
const RE_INDENTED = /^(?: {4}|\t)/;
const isBlank = (l) => /^[ \t]*$/.test(l);

function expandTabs(line) {
  if (line.indexOf('\t') < 0) return line;
  let out = '';
  for (const ch of line) {
    if (ch === '\t') out += ' '.repeat(4 - (out.length % 4));
    else out += ch;
  }
  return out;
}

function indentOf(line) {
  const m = /^ */.exec(line);
  return m[0].length;
}

function splitRow(line) {
  let s = line.trim();
  if (s.startsWith('|')) s = s.slice(1);
  if (s.endsWith('|') && !s.endsWith('\\|')) s = s.slice(0, -1);
  const cells = [];
  let cur = '';
  let inCode = false;
  for (let i = 0; i < s.length; i++) {
    const c = s[i];
    if (c === '\\' && s[i + 1] === '|') { cur += '|'; i++; continue; }
    if (c === '`') inCode = !inCode;
    if (c === '|' && !inCode) { cells.push(cur.trim()); cur = ''; continue; }
    cur += c;
  }
  cells.push(cur.trim());
  return cells;
}

function startsBlock(line, next) {
  return RE_FENCE.test(line) || RE_HEADING.test(line) || RE_HR.test(line) ||
    RE_QUOTE.test(line) || RE_ITEM.test(line) ||
    (next !== undefined && line.includes('|') && RE_TABLE_DELIM.test(next));
}

function parseBlocks(lines) {
  const out = [];
  let i = 0;
  while (i < lines.length) {
    const line = lines[i];
    if (isBlank(line)) { i++; continue; }

    let m = RE_FENCE.exec(line);
    if (m) {
      const fence = m[1];
      const indent = indentOf(line);
      const body = [];
      i++;
      while (i < lines.length) {
        const l = lines[i];
        const close = new RegExp('^ {0,3}' + (fence[0] === '`' ? '`' : '~') + '{' + fence.length + ',}[ \\t]*$');
        if (close.test(l)) { i++; break; }
        body.push(l.slice(Math.min(indent, indentOf(l))));
        i++;
      }
      out.push({ type: 'code', lang: m[2] || '', text: body.join('\n') });
      continue;
    }

    m = RE_HEADING.exec(line);
    if (m) {
      out.push({ type: 'heading', level: m[1].length, children: parseInline(m[2] || '') });
      i++;
      continue;
    }

    if (RE_HR.test(line)) { out.push({ type: 'hr' }); i++; continue; }

    if (RE_QUOTE.test(line)) {
      const body = [];
      while (i < lines.length && !isBlank(lines[i])) {
        if (RE_QUOTE.test(lines[i])) body.push(lines[i].replace(RE_QUOTE, ''));
        else if (startsBlock(lines[i])) break;
        else body.push(lines[i]); // lazy continuation
        i++;
      }
      out.push({ type: 'blockquote', children: parseBlocks(body) });
      continue;
    }

    m = RE_ITEM.exec(line);
    if (m) {
      const res = parseList(lines, i);
      out.push(res.node);
      i = res.next;
      continue;
    }

    if (line.includes('|') && i + 1 < lines.length && RE_TABLE_DELIM.test(lines[i + 1])) {
      const head = splitRow(line);
      const align = splitRow(lines[i + 1]).map((c) => {
        const l = c.startsWith(':');
        const r = c.endsWith(':');
        return l && r ? 'center' : r ? 'right' : l ? 'left' : null;
      });
      if (align.length === head.length) {
        i += 2;
        const rows = [];
        while (i < lines.length && !isBlank(lines[i]) && lines[i].includes('|') && !startsBlock(lines[i])) {
          const cells = splitRow(lines[i]);
          while (cells.length < head.length) cells.push('');
          rows.push(cells.slice(0, head.length).map(parseInline));
          i++;
        }
        out.push({ type: 'table', align, head: head.map(parseInline), rows });
        continue;
      }
    }

    if (RE_INDENTED.test(line)) {
      const body = [];
      while (i < lines.length && (RE_INDENTED.test(lines[i]) || isBlank(lines[i]))) {
        body.push(lines[i].replace(RE_INDENTED, ''));
        i++;
      }
      while (body.length && isBlank(body[body.length - 1])) body.pop();
      out.push({ type: 'code', lang: '', text: body.join('\n') });
      continue;
    }

    // Paragraph, possibly a setext heading.
    const para = [line];
    i++;
    let heading = 0;
    while (i < lines.length && !isBlank(lines[i])) {
      const s = RE_SETEXT.exec(lines[i]);
      if (s) { heading = s[1][0] === '=' ? 1 : 2; i++; break; }
      if (startsBlock(lines[i], lines[i + 1])) break;
      para.push(lines[i]);
      i++;
    }
    const text = para.map((l) => l.replace(/^[ \t]+/, '')).join('\n');
    if (heading) out.push({ type: 'heading', level: heading, children: parseInline(text) });
    else out.push({ type: 'paragraph', children: parseInline(text) });
  }
  return out;
}

function parseList(lines, start) {
  const first = RE_ITEM.exec(lines[start]);
  const ordered = /\d/.test(first[2]);
  const delim = ordered ? first[2].slice(-1) : first[2];
  const baseIndent = first[1].length;
  const node = { type: 'list', ordered, start: ordered ? parseInt(first[2], 10) : 1, tight: true, items: [] };
  let i = start;
  let sawBlank = false;
  while (i < lines.length) {
    const m = RE_ITEM.exec(lines[i]);
    if (!m || m[1].length !== baseIndent) break;
    const isOrdered = /\d/.test(m[2]);
    if (isOrdered !== ordered || (ordered ? m[2].slice(-1) : m[2]) !== delim) break;
    if (sawBlank) node.tight = false;
    sawBlank = false;
    const contentIndent = m[1].length + m[2].length + (m[3].length > 4 || m[4] === '' ? 1 : m[3].length);
    const body = [m[4]];
    i++;
    while (i < lines.length) {
      const l = lines[i];
      if (isBlank(l)) {
        // A blank line ends the item unless indented content follows.
        let j = i + 1;
        while (j < lines.length && isBlank(lines[j])) j++;
        if (j < lines.length && indentOf(lines[j]) >= contentIndent) {
          for (; i < j; i++) body.push('');
          node.tight = false;
          continue;
        }
        sawBlank = true;
        i = j;
        break;
      }
      if (indentOf(l) >= contentIndent) { body.push(l.slice(contentIndent)); i++; continue; }
      if (RE_ITEM.test(l) || startsBlock(l, lines[i + 1])) break;
      body.push(l.trimStart()); // lazy continuation of the item's paragraph
      i++;
    }
    let task = null;
    const t = /^\[([ xX])\][ \t]+/.exec(body[0]);
    if (t) {
      task = t[1] !== ' ';
      body[0] = body[0].slice(t[0].length);
    }
    node.items.push({ task, children: parseBlocks(body) });
    if (sawBlank && !(i < lines.length && RE_ITEM.test(lines[i]) && RE_ITEM.exec(lines[i])[1].length === baseIndent)) break;
  }
  return { node, next: i };
}

// ------------------------------------------------------------------ inline

const PUNCT = /[!"#$%&'()*+,\-./:;<=>?@[\\\]^_`{|}~]/;
const RE_AUTOLINK = /^<((?:https?:\/\/|mailto:)[^\s<>]+)>/i;
const RE_BARE_URL = /^https?:\/\/[^\s<>"'`]*[^\s<>"'`.,:;!?)\]}*_~]/i;

function pushText(out, s) {
  if (!s) return;
  const last = out[out.length - 1];
  if (last && last.type === 'text') last.value += s;
  else out.push({ type: 'text', value: s });
}

// Length of the backtick run at src[i].
function tickRun(src, i) {
  let j = i;
  while (src[j] === '`') j++;
  return j - i;
}

// Index just past the code span starting at src[i], or i + run length when
// the run is not closed (then it is literal text).
function skipCode(src, i) {
  const n = tickRun(src, i);
  const run = '`'.repeat(n);
  let end = src.indexOf(run, i + n);
  while (end >= 0 && src[end + n] === '`') {
    let k = end;
    while (src[k] === '`') k++;
    end = src.indexOf(run, k);
  }
  return end < 0 ? i + n : end + n;
}

// failed caches, per delimiter, the earliest start from which no closer was
// found; later starts scan a suffix of the same text and fail too. Without
// it, inputs like "*a *a *a ..." take quadratic time.
function findClose(src, from, delim, failed) {
  if (failed.has(delim) && from >= failed.get(delim)) return -1;
  let i = from;
  while (i < src.length) {
    const c = src[i];
    if (c === '\\') { i += 2; continue; }
    if (c === '`') { i = skipCode(src, i); continue; }
    if (src.startsWith(delim, i) && !/\s/.test(src[i - 1] || ' ')) {
      // For single delimiters, skip doubled ones that belong to strong.
      if (delim.length === 1 && src[i + 1] === delim) { i += 2; continue; }
      if (delim[0] === '_' && /[A-Za-z0-9]/.test(src[i + delim.length] || '')) { i++; continue; }
      return i;
    }
    i++;
  }
  if (!failed.has(delim) || from < failed.get(delim)) failed.set(delim, from);
  return -1;
}

function findBracket(src, from) {
  if (src.indexOf(']', from) < 0) return -1;
  let depth = 0;
  for (let i = from; i < src.length; i++) {
    const c = src[i];
    if (c === '\\') { i++; continue; }
    if (c === '`') { i = skipCode(src, i) - 1; continue; }
    if (c === '[') depth++;
    else if (c === ']') {
      if (depth === 0) return i;
      depth--;
    }
  }
  return -1;
}

// Parses "(url "title")" starting at src[from] === '('.
function parseDest(src, from) {
  let i = from + 1;
  while (src[i] === ' ') i++;
  let url = '';
  if (src[i] === '<') {
    const end = src.indexOf('>', i);
    if (end < 0) return null;
    url = src.slice(i + 1, end);
    i = end + 1;
  } else {
    let depth = 0;
    const s = i;
    // Destinations are capped so that "[a](" repeated stays linear.
    const stop = Math.min(src.length, i + 2048);
    while (i < stop) {
      const c = src[i];
      if (c === '\\') { i += 2; continue; }
      if (c === '(') depth++;
      else if (c === ')') { if (depth === 0) break; depth--; }
      else if (/\s/.test(c)) break;
      i++;
    }
    url = src.slice(s, i);
  }
  while (src[i] === ' ') i++;
  let title = '';
  if (src[i] === '"' || src[i] === "'") {
    const q = src[i];
    const end = src.indexOf(q, i + 1);
    if (end < 0) return null;
    title = src.slice(i + 1, end);
    i = end + 1;
    while (src[i] === ' ') i++;
  }
  if (src[i] !== ')') return null;
  return { url: url.replace(/\\(.)/g, '$1'), title, end: i + 1 };
}

/** Returns the URL if it is safe to link to, else null. */
export function safeHref(url) {
  if (typeof url !== 'string') return null;
  // Browsers ignore control characters and whitespace inside schemes
  // ("java\tscript:"), so strip them before deciding.
  const u = url.replace(/[\u0000- \u007f-\u009f]/g, '');
  if (!u) return null;
  const scheme = /^([a-zA-Z][a-zA-Z0-9+.-]*):/.exec(u);
  if (scheme) {
    const s = scheme[1].toLowerCase();
    return s === 'http' || s === 'https' || s === 'mailto' ? url.trim() : null;
  }
  // Relative URLs: path, fragment or query. Protocol-relative "//host" is
  // another origin in disguise.
  if (u.startsWith('//') || u.startsWith('\\')) return null;
  return url.trim();
}

export function parseInline(src) {
  const out = [];
  let i = 0;
  let text = '';
  // text holds the current line only; finished lines go to lines. Trimming
  // a long accumulated string at every newline would be quadratic.
  let lines = [];
  const flush = () => {
    pushText(out, lines.length ? lines.join('') + text : text);
    lines = [];
    text = '';
  };
  const failed = new Map();
  const trimEnd = () => { let k = text.length; while (k > 0 && text[k - 1] === ' ') k--; const n = text.length - k; if (n) text = text.slice(0, k); return n; };
  while (i < src.length) {
    const c = src[i];

    if (c === '\\') {
      if (src[i + 1] === '\n') { flush(); out.push({ type: 'br' }); i += 2; continue; }
      if (PUNCT.test(src[i + 1] || '')) { text += src[i + 1]; i += 2; continue; }
      text += c; i++; continue;
    }
    if (c === '\n') {
      if (trimEnd() >= 2) { flush(); out.push({ type: 'br' }); }
      else { lines.push(text + '\n'); text = ''; }
      i++;
      continue;
    }
    if (c === '`') {
      // The closing run must be exactly as long as the opening one.
      const n = tickRun(src, i);
      const next = skipCode(src, i);
      if (next > i + n) {
        flush();
        let code = src.slice(i + n, next - n).replace(/\n/g, ' ');
        if (/^ .*[^ ].* $/.test(code)) code = code.slice(1, -1);
        out.push({ type: 'inlineCode', value: code });
        i = next;
        continue;
      }
      text += src.slice(i, next); i = next; continue;
    }
    if (c === '<') {
      const m = RE_AUTOLINK.exec(src.slice(i, i + 2048));
      if (m) {
        flush();
        const href = safeHref(m[1]);
        if (href) out.push({ type: 'link', href, title: '', children: [{ type: 'text', value: m[1].replace(/^mailto:/i, '') }] });
        else text += m[0];
        i += m[0].length;
        continue;
      }
      text += c; i++; continue;
    }
    if ((c === 'h' || c === 'H') && !/[A-Za-z0-9]/.test(src[i - 1] || '')) {
      const m = RE_BARE_URL.exec(src.slice(i, i + 2048));
      if (m) {
        flush();
        out.push({ type: 'link', href: m[0], title: '', children: [{ type: 'text', value: m[0] }] });
        i += m[0].length;
        continue;
      }
    }
    if (c === '!' && src[i + 1] === '[') {
      const close = findBracket(src, i + 2);
      if (close > 0 && src[close + 1] === '(') {
        const d = parseDest(src, close + 1);
        if (d) {
          flush();
          const alt = src.slice(i + 2, close) || 'image';
          const href = safeHref(d.url);
          if (href) out.push({ type: 'link', href, title: d.title, image: true, children: [{ type: 'text', value: alt }] });
          else pushText(out, alt);
          i = d.end;
          continue;
        }
      }
    }
    if (c === '[') {
      const close = findBracket(src, i + 1);
      if (close > 0 && src[close + 1] === '(') {
        const d = parseDest(src, close + 1);
        if (d) {
          flush();
          const children = parseInline(src.slice(i + 1, close));
          const href = safeHref(d.url);
          if (href) out.push({ type: 'link', href, title: d.title, children });
          else for (const ch of children) out.push(ch);
          i = d.end;
          continue;
        }
      }
      text += c; i++; continue;
    }
    if (c === '*' || c === '_' || c === '~') {
      const dbl = src[i + 1] === c;
      if (c === '~' && !dbl) { text += c; i++; continue; }
      // Intraword underscores (snake_case) are not emphasis.
      if (c === '_' && /[A-Za-z0-9]/.test(src[i - 1] || '')) { text += c; i++; continue; }
      const delim = dbl ? c + c : c;
      const next = src[i + delim.length];
      if (next && !/\s/.test(next)) {
        const end = findClose(src, i + delim.length, delim, failed);
        if (end > i + delim.length) {
          flush();
          const type = c === '~' ? 'del' : dbl ? 'strong' : 'em';
          out.push({ type, children: parseInline(src.slice(i + delim.length, end)) });
          i = end + delim.length;
          continue;
        }
      }
      text += delim; i += delim.length; continue;
    }
    text += c;
    i++;
  }
  flush();
  return out;
}

/** Parses markdown into a block tree. */
export function parse(src) {
  const lines = String(src ?? '').replace(/\r\n?/g, '\n').split('\n').map(expandTabs);
  return parseBlocks(lines);
}

// ---------------------------------------------------------------- render

/**
 * Renders a tree with an element factory: el(tag, attrs, children) returns a
 * node, txt(string) returns a text node. Attribute values and text are passed
 * through unchanged; the factory is responsible for treating them as data
 * (DOM APIs do; renderHTML escapes).
 */
export function render(tree, el, txt) {
  const inline = (nodes) => nodes.map((n) => {
    switch (n.type) {
      case 'text': return txt(n.value);
      case 'br': return el('br', {}, []);
      case 'inlineCode': return el('code', {}, [txt(n.value)]);
      case 'strong': return el('strong', {}, inline(n.children));
      case 'em': return el('em', {}, inline(n.children));
      case 'del': return el('del', {}, inline(n.children));
      case 'link': {
        const attrs = { href: n.href };
        if (n.title) attrs.title = n.title;
        if (/^(https?:|mailto:)/i.test(n.href)) { attrs.target = '_blank'; attrs.rel = 'noopener noreferrer'; }
        if (n.image) attrs.class = 'md-image-link';
        return el('a', attrs, inline(n.children));
      }
      default: return txt('');
    }
  });
  const blocks = (nodes, tight) => nodes.map((n) => {
    switch (n.type) {
      case 'heading': return el('h' + n.level, {}, inline(n.children));
      case 'paragraph': return tight ? el('span', { class: 'md-tight' }, inline(n.children)) : el('p', {}, inline(n.children));
      case 'hr': return el('hr', {}, []);
      case 'code': {
        const attrs = n.lang ? { 'data-lang': n.lang } : {};
        return el('pre', attrs, [el('code', {}, [txt(n.text)])]);
      }
      case 'blockquote': return el('blockquote', {}, blocks(n.children));
      case 'list': {
        const attrs = {};
        if (n.ordered && n.start !== 1) attrs.start = String(n.start);
        const items = n.items.map((it) => {
          const kids = blocks(it.children, n.tight);
          if (it.task !== null) {
            const box = { type: 'checkbox', disabled: '' };
            if (it.task) box.checked = '';
            kids.unshift(el('input', box, []));
            return el('li', { class: 'md-task' }, kids);
          }
          return el('li', {}, kids);
        });
        return el(n.ordered ? 'ol' : 'ul', attrs, items);
      }
      case 'table': {
        const cell = (tag, c, idx) => el(tag, n.align[idx] ? { class: 'md-' + n.align[idx] } : {}, inline(c));
        const thead = el('thead', {}, [el('tr', {}, n.head.map((c, idx) => cell('th', c, idx)))]);
        const tbody = el('tbody', {}, n.rows.map((r) => el('tr', {}, r.map((c, idx) => cell('td', c, idx)))));
        return el('div', { class: 'md-table' }, [el('table', {}, [thead, tbody])]);
      }
      default: return txt('');
    }
  });
  return blocks(tree, false);
}

const ESC = { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' };
export const escapeHTML = (s) => String(s).replace(/[&<>"']/g, (c) => ESC[c]);

/** Renders markdown to an escaped HTML string (used by tests and debugging). */
export function renderHTML(src) {
  const el = (tag, attrs, kids) => {
    const a = Object.entries(attrs).map(([k, v]) => (v === '' ? ' ' + k : ` ${k}="${escapeHTML(v)}"`)).join('');
    if (tag === 'br' || tag === 'hr' || tag === 'input') return `<${tag}${a}>`;
    return `<${tag}${a}>${kids.join('')}</${tag}>`;
  };
  return render(parse(src), el, escapeHTML).join('');
}

/** Renders markdown into a DocumentFragment without ever parsing HTML. */
export function renderDOM(src, doc = globalThis.document) {
  const frag = doc.createDocumentFragment();
  const el = (tag, attrs, kids) => {
    const e = doc.createElement(tag);
    for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
    for (const k of kids) e.append(k);
    return e;
  };
  for (const n of render(parse(src), el, (s) => doc.createTextNode(s))) frag.append(n);
  return frag;
}
