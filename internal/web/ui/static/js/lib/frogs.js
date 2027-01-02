// Which frog a session is. Its ID alone would give two open sessions the same one
// every other day, so a frog that is taken is passed over while there are others.

/** A number for a word, the same one everywhere. */
export function hash(word) {
  let n = 2166136261;
  for (const c of String(word)) n = Math.imul(n ^ c.codePointAt(0), 16777619) >>> 0;
  return (n ^ (n >>> 15)) >>> 0;
}

const NEAR = 20; // closed sessions whose frogs a new one avoids as well

/**
 * Gives every session in the list a frog that has none, the oldest first, so
 * that devices agree. Who has one keeps it.
 * @param {string[]} faces all frogs
 * @param {Object<string, string>} known frogs given before, by session ID
 * @param {{id: string, state: string, created_at: string}[]} sessions
 * @returns {Object<string, string>} the frogs of these sessions
 */
export function allot(faces, known, sessions) {
  const list = [...sessions].sort((a, b) => (Date.parse(a.created_at) || 0) - (Date.parse(b.created_at) || 0) || (a.id < b.id ? -1 : 1));
  const out = {};
  for (const s of list) if (faces.includes(known[s.id])) out[s.id] = known[s.id];
  list.forEach((s, i) => {
    if (out[s.id]) return;
    const taken = new Map();
    list.forEach((o, k) => {
      const weight = o.state !== 'closed' ? 100 : Math.abs(i - k) <= NEAR ? 1 : 0;
      if (out[o.id] && weight) taken.set(out[o.id], (taken.get(out[o.id]) || 0) + weight);
    });
    const from = hash(s.id);
    let best = null;
    for (let k = 0; k < faces.length; k++) {
      const face = faces[(from + k) % faces.length];
      const n = taken.get(face) || 0;
      if (!best || n < best.n) best = { face, n };
      if (!n) break;
    }
    out[s.id] = best.face;
  });
  return out;
}
