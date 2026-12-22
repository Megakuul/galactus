// ANSI escape sequences in command output -> styled spans. Handles SGR
// (colours 16/256/truecolor, bold, dim, italic, underline, inverse), drops
// every other control sequence, and applies carriage returns the way a
// terminal would (a progress bar rewriting its line shows only its last
// state). Pure.

// eslint-disable-next-line no-control-regex
const ESC_RE = /\x1b(?:\[([0-9;:?<=>]*)([@-~])|\][^\x07\x1b]*(?:\x07|\x1b\\)?|[()][0-9A-B]|[@-Z\\^_=>78])/y;

const XTERM_16 = [
  '#000000', '#cd3131', '#0dbc79', '#e5e510', '#2472c8', '#bc3fbc', '#11a8cd', '#e5e5e5',
  '#666666', '#f14c4c', '#23d18b', '#f5f543', '#3b8eea', '#d670d6', '#29b8db', '#ffffff',
];

/** Colour of the xterm 256 palette as a CSS hex string. */
export function color256(n) {
  if (n < 16) return XTERM_16[n];
  if (n < 232) {
    const c = n - 16;
    const v = (x) => (x === 0 ? 0 : 55 + x * 40);
    const hex = (x) => v(x).toString(16).padStart(2, '0');
    return '#' + hex(Math.floor(c / 36)) + hex(Math.floor(c / 6) % 6) + hex(c % 6);
  }
  const g = (8 + (n - 232) * 10).toString(16).padStart(2, '0');
  return '#' + g + g + g;
}

const blank = () => ({ fg: null, bg: null, bold: false, dim: false, italic: false, underline: false, inverse: false });

function applySGR(st, params) {
  const p = params.length ? params : [0];
  for (let i = 0; i < p.length; i++) {
    const c = p[i];
    if (c === 0) Object.assign(st, blank());
    else if (c === 1) st.bold = true;
    else if (c === 2) st.dim = true;
    else if (c === 3) st.italic = true;
    else if (c === 4) st.underline = true;
    else if (c === 7) st.inverse = true;
    else if (c === 22) { st.bold = false; st.dim = false; }
    else if (c === 23) st.italic = false;
    else if (c === 24) st.underline = false;
    else if (c === 27) st.inverse = false;
    else if (c >= 30 && c <= 37) st.fg = c - 30;
    else if (c === 39) st.fg = null;
    else if (c >= 40 && c <= 47) st.bg = c - 40;
    else if (c === 49) st.bg = null;
    else if (c >= 90 && c <= 97) st.fg = c - 90 + 8;
    else if (c >= 100 && c <= 107) st.bg = c - 100 + 8;
    else if (c === 38 || c === 48) {
      const key = c === 38 ? 'fg' : 'bg';
      if (p[i + 1] === 5 && p[i + 2] !== undefined) {
        const n = p[i + 2];
        st[key] = n >= 0 && n < 16 ? n : color256(Math.max(0, Math.min(255, n)));
        i += 2;
      } else if (p[i + 1] === 2 && p[i + 4] !== undefined) {
        const hex = (x) => Math.max(0, Math.min(255, x | 0)).toString(16).padStart(2, '0');
        st[key] = '#' + hex(p[i + 2]) + hex(p[i + 3]) + hex(p[i + 4]);
        i += 4;
      }
    }
  }
}

const same = (a, b) => a.fg === b.fg && a.bg === b.bg && a.bold === b.bold && a.dim === b.dim &&
  a.italic === b.italic && a.underline === b.underline && a.inverse === b.inverse;

/**
 * Parses text into lines of spans.
 * fg/bg are null (default), a number 0-15 (theme colour) or '#rrggbb'.
 * @returns {Array<Array<{text: string, fg, bg, bold, dim, italic, underline, inverse}>>}
 */
export function parseAnsi(input) {
  const s = String(input ?? '');
  const lines = [];
  let line = [];
  const st = blank();
  let buf = '';
  const flush = () => {
    if (!buf) return;
    const last = line[line.length - 1];
    if (last && same(last, st)) last.text += buf;
    else line.push({ text: buf, ...st });
    buf = '';
  };
  let i = 0;
  while (i < s.length) {
    const c = s.charCodeAt(i);
    if (c === 0x1b) {
      ESC_RE.lastIndex = i;
      const m = ESC_RE.exec(s);
      if (m) {
        if (m[2] === 'm') {
          flush();
          applySGR(st, m[1] ? m[1].split(/[;:]/).map((x) => (x === '' ? 0 : Number(x))) : []);
        } else if (m[2] === 'K' || m[2] === 'G') {
          // Erase line / cursor to column: treat like a carriage return when
          // it clears from the start, otherwise ignore.
          if (m[2] === 'K' && (m[1] === '2' || m[1] === '1')) { buf = ''; line = []; }
        }
        i += m[0].length;
        continue;
      }
      i++;
      continue;
    }
    if (c === 0x0a) { flush(); lines.push(line); line = []; i++; continue; }
    if (c === 0x0d) {
      if (s.charCodeAt(i + 1) === 0x0a) { i++; continue; }
      // A bare CR returns to column 0: what follows overwrites the line.
      buf = '';
      line = [];
      i++;
      continue;
    }
    if (c === 0x08) { if (buf) buf = buf.slice(0, -1); i++; continue; }
    if (c < 0x20 && c !== 0x09) { i++; continue; }
    buf += s[i];
    i++;
  }
  flush();
  if (line.length || lines.length === 0 || !s.endsWith('\n')) lines.push(line);
  return lines;
}

/** Removes every escape sequence. */
export function stripAnsi(input) {
  return parseAnsi(input).map((l) => l.map((sp) => sp.text).join('')).join('\n');
}

/** True when the text has any escape sequence worth parsing. */
export const hasAnsi = (s) => typeof s === 'string' && (s.includes('\x1b') || s.includes('\r'));
