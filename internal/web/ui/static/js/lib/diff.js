// Line diffs: computing one from two texts (an edit's old and new string),
// parsing unified diffs (git output), and the word-level detail inside a
// changed line. Pure.
//
// A hunk is {oldStart, newStart, header, lines}; a line is
// {type: 'ctx'|'add'|'del', text, oldNo, newNo}.

const splitLines = (s) => {
  const t = String(s ?? '');
  if (t === '') return [];
  const lines = t.split('\n');
  if (lines[lines.length - 1] === '') lines.pop();
  return lines;
};

// Longest common subsequence by dynamic programming, bounded: beyond the
// budget the middle is reported as replaced wholesale, which is still a
// correct (if not minimal) diff.
const LCS_BUDGET = 4_000_000;

function lcsOps(a, b) {
  const n = a.length;
  const m = b.length;
  if (n === 0) return b.map(() => 'add');
  if (m === 0) return a.map(() => 'del');
  if (n * m > LCS_BUDGET) return [...a.map(() => 'del'), ...b.map(() => 'add')];
  const w = m + 1;
  const t = new Uint32Array((n + 1) * w);
  for (let i = n - 1; i >= 0; i--) {
    for (let j = m - 1; j >= 0; j--) {
      t[i * w + j] = a[i] === b[j] ? t[(i + 1) * w + j + 1] + 1 : Math.max(t[(i + 1) * w + j], t[i * w + j + 1]);
    }
  }
  const ops = [];
  let i = 0;
  let j = 0;
  while (i < n && j < m) {
    if (a[i] === b[j]) { ops.push('ctx'); i++; j++; }
    else if (t[(i + 1) * w + j] >= t[i * w + j + 1]) { ops.push('del'); i++; }
    else { ops.push('add'); j++; }
  }
  while (i++ < n) ops.push('del');
  while (j++ < m) ops.push('add');
  return ops;
}

/** Every line of both texts as ctx/add/del with line numbers. */
export function diffAll(oldText, newText, oldStart = 1, newStart = 1) {
  const a = splitLines(oldText);
  const b = splitLines(newText);
  let pre = 0;
  while (pre < a.length && pre < b.length && a[pre] === b[pre]) pre++;
  let suf = 0;
  while (suf < a.length - pre && suf < b.length - pre && a[a.length - 1 - suf] === b[b.length - 1 - suf]) suf++;
  const ops = [
    ...Array(pre).fill('ctx'),
    ...lcsOps(a.slice(pre, a.length - suf), b.slice(pre, b.length - suf)),
    ...Array(suf).fill('ctx'),
  ];
  const out = [];
  let i = 0;
  let j = 0;
  for (const op of ops) {
    if (op === 'ctx') { out.push({ type: 'ctx', text: a[i], oldNo: oldStart + i, newNo: newStart + j }); i++; j++; }
    else if (op === 'del') { out.push({ type: 'del', text: a[i], oldNo: oldStart + i, newNo: null }); i++; }
    else { out.push({ type: 'add', text: b[j], oldNo: null, newNo: newStart + j }); j++; }
  }
  return out;
}

/** Groups diff lines into hunks with `context` unchanged lines around changes. */
export function toHunks(lines, context = 3) {
  const keep = new Uint8Array(lines.length);
  for (let i = 0; i < lines.length; i++) {
    if (lines[i].type === 'ctx') continue;
    for (let k = Math.max(0, i - context); k <= Math.min(lines.length - 1, i + context); k++) keep[k] = 1;
  }
  const hunks = [];
  let cur = null;
  for (let i = 0; i < lines.length; i++) {
    if (!keep[i]) { cur = null; continue; }
    if (!cur) {
      const first = lines[i];
      cur = { oldStart: first.oldNo ?? nextNo(lines, i, 'oldNo'), newStart: first.newNo ?? nextNo(lines, i, 'newNo'), header: '', lines: [] };
      hunks.push(cur);
    }
    cur.lines.push(lines[i]);
  }
  for (const h of hunks) {
    const olds = h.lines.filter((l) => l.type !== 'add').length;
    const news = h.lines.filter((l) => l.type !== 'del').length;
    h.header = `@@ -${h.oldStart},${olds} +${h.newStart},${news} @@`;
  }
  return hunks;
}

function nextNo(lines, from, field) {
  for (let i = from; i < lines.length; i++) if (lines[i][field] != null) return lines[i][field];
  for (let i = from; i >= 0; i--) if (lines[i][field] != null) return lines[i][field] + 1;
  return 1;
}

export function countChanges(lines) {
  let additions = 0;
  let deletions = 0;
  for (const l of lines) {
    if (l.type === 'add') additions++;
    else if (l.type === 'del') deletions++;
  }
  return { additions, deletions };
}

/** A file diff from an edit's old and new text. */
export function diffTexts(oldText, newText, context = 3) {
  const lines = diffAll(oldText, newText);
  return { hunks: toHunks(lines, context), ...countChanges(lines) };
}

const HUNK_RE = /^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@ ?(.*)$/;

const stripPrefix = (p) => {
  const s = String(p || '').trim().replace(/\t.*$/, '');
  if (s === '/dev/null') return '';
  return s.replace(/^[ab]\//, '');
};

/**
 * Parses a unified diff (one or many files, git or plain).
 * @returns {Array<{oldPath, newPath, path, status, binary, hunks, additions, deletions}>}
 */
export function parseUnified(text) {
  const files = [];
  let file = null;
  let hunk = null;
  let oldNo = 0;
  let newNo = 0;
  const start = () => {
    file = { oldPath: '', newPath: '', path: '', status: 'modified', binary: false, hunks: [], additions: 0, deletions: 0 };
    files.push(file);
    hunk = null;
  };
  const lines = String(text ?? '').replace(/\r\n/g, '\n').split('\n');
  for (let idx = 0; idx < lines.length; idx++) {
    const line = lines[idx];
    if (line.startsWith('diff --git ')) {
      start();
      const m = /^diff --git a\/(.*?) b\/(.*)$/.exec(line);
      if (m) { file.oldPath = m[1]; file.newPath = m[2]; }
      continue;
    }
    if (line.startsWith('--- ') && (lines[idx + 1] || '').startsWith('+++ ')) {
      if (!file || file.hunks.length) start();
      file.oldPath = stripPrefix(line.slice(4));
      file.newPath = stripPrefix(lines[idx + 1].slice(4));
      if (!file.oldPath) file.status = 'added';
      if (!file.newPath) file.status = 'deleted';
      idx++;
      hunk = null;
      continue;
    }
    if (file && !hunk) {
      if (line.startsWith('new file mode')) { file.status = 'added'; continue; }
      if (line.startsWith('deleted file mode')) { file.status = 'deleted'; continue; }
      if (line.startsWith('rename from ')) { file.status = 'renamed'; file.oldPath = line.slice(12); continue; }
      if (line.startsWith('rename to ')) { file.newPath = line.slice(10); continue; }
      if (line.startsWith('Binary files ') || line === 'GIT binary patch') { file.binary = true; continue; }
    }
    const m = HUNK_RE.exec(line);
    if (m) {
      if (!file) start();
      oldNo = Number(m[1]);
      newNo = Number(m[3]);
      hunk = { oldStart: oldNo, newStart: newNo, header: line, section: m[5] || '', lines: [] };
      file.hunks.push(hunk);
      continue;
    }
    if (!hunk) continue;
    const c = line[0];
    if (c === '+') { hunk.lines.push({ type: 'add', text: line.slice(1), oldNo: null, newNo: newNo++ }); file.additions++; }
    else if (c === '-') { hunk.lines.push({ type: 'del', text: line.slice(1), oldNo: oldNo++, newNo: null }); file.deletions++; }
    else if (c === ' ') hunk.lines.push({ type: 'ctx', text: line.slice(1), oldNo: oldNo++, newNo: newNo++ });
    else if (c === '\\') continue; // "\ No newline at end of file"
    else if (line === '' && idx === lines.length - 1) continue;
    else if (line === '') hunk.lines.push({ type: 'ctx', text: '', oldNo: oldNo++, newNo: newNo++ });
    else hunk = null;
  }
  for (const f of files) f.path = f.newPath || f.oldPath;
  return files.filter((f) => f.path || f.hunks.length);
}

/**
 * The changed middle of two lines: [prefixLen, oldEnd, newEnd] so that
 * a.slice(prefixLen, oldEnd) was replaced by b.slice(prefixLen, newEnd).
 * Returns null when the lines are too different for the detail to help.
 */
export function inlineChange(a, b) {
  let p = 0;
  const max = Math.min(a.length, b.length);
  while (p < max && a[p] === b[p]) p++;
  let s = 0;
  while (s < max - p && a[a.length - 1 - s] === b[b.length - 1 - s]) s++;
  if (p + s < Math.max(a.length, b.length) * 0.4) return null;
  return [p, a.length - s, b.length - s];
}

/**
 * Pairs each run of removed lines with the added lines that follow it, so
 * the renderer can mark what changed inside a line. Sets line.mark =
 * [from, to] on both lines of a pair.
 */
export function markInline(hunkLines) {
  let i = 0;
  while (i < hunkLines.length) {
    if (hunkLines[i].type !== 'del') { i++; continue; }
    let d = i;
    while (d < hunkLines.length && hunkLines[d].type === 'del') d++;
    let a = d;
    while (a < hunkLines.length && hunkLines[a].type === 'add') a++;
    const dels = d - i;
    const adds = a - d;
    if (dels === adds) {
      for (let k = 0; k < dels; k++) {
        const x = hunkLines[i + k];
        const y = hunkLines[d + k];
        const ch = inlineChange(x.text, y.text);
        if (ch && (ch[1] > ch[0] || ch[2] > ch[0])) { x.mark = [ch[0], ch[1]]; y.mark = [ch[0], ch[2]]; }
      }
    }
    i = a;
  }
  return hunkLines;
}
