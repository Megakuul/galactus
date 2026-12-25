// Fuzzy matching for the command palette: every character of the query must
// appear in order; consecutive matches and matches at word starts score
// higher. Pure.

/**
 * @returns {{score: number, ranges: Array<[number, number]>}|null}
 *   ranges are [start, end) spans of `text` that matched, for highlighting.
 */
export function fuzzy(query, text) {
  const q = String(query || '').toLowerCase().replace(/\s+/g, '');
  const t = String(text || '');
  if (!q) return { score: 0, ranges: [] };
  const lower = t.toLowerCase();
  // A plain substring is the best kind of match.
  const sub = lower.indexOf(q);
  if (sub >= 0) {
    const atWord = sub === 0 || /[\s/_.\-:]/.test(t[sub - 1]);
    return { score: 1000 - sub + (atWord ? 200 : 0) + (q.length === lower.length ? 500 : 0), ranges: [[sub, sub + q.length]] };
  }
  let score = 0;
  let ti = 0;
  let run = 0;
  const ranges = [];
  for (let qi = 0; qi < q.length; qi++) {
    const found = lower.indexOf(q[qi], ti);
    if (found < 0) return null;
    const atWord = found === 0 || /[\s/_.\-:]/.test(t[found - 1]) || (t[found] !== lower[found] && t[found - 1] === lower[found - 1]);
    if (found === ti && qi > 0) { run++; ranges[ranges.length - 1][1] = found + 1; } else { run = 0; ranges.push([found, found + 1]); }
    score += 10 + run * 8 + (atWord ? 25 : 0) - Math.min(20, found - ti);
    ti = found + 1;
  }
  return { score, ranges };
}

/**
 * Ranks items by the best match over their search strings.
 * @param {Array} items
 * @param {(item) => string[]} keys strings to match, most important first
 * @param {(item) => boolean} [last] items that come after all others, however well they match
 */
export function rank(query, items, keys, limit = 50, last = () => false) {
  const q = String(query || '').trim();
  if (!q) return items.slice(0, limit).map((item) => ({ item, score: 0, ranges: [] }));
  const out = [];
  for (const item of items) {
    const ks = keys(item);
    let best = null;
    for (let i = 0; i < ks.length; i++) {
      const m = fuzzy(q, ks[i]);
      if (!m) continue;
      const score = m.score - i * 40;
      if (!best || score > best.score) best = { item, score, ranges: i === 0 ? m.ranges : [] };
    }
    if (best) out.push(best);
  }
  out.sort((a, b) => Number(!!last(a.item)) - Number(!!last(b.item)) || b.score - a.score);
  return out.slice(0, limit);
}
