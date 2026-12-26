// Sending a file to Galactus in pieces (docs/API.md, "Attached files"). What
// has arrived stays there, so after a lost connection, a restart of Galactus
// or a phone that slept it goes on where it stopped. What Galactus refuses is
// refused before the first piece, and never sent again by itself.

import { ApiError, BASE, request, requestKey, pause } from './api.js';

/** Small enough for any proxy on the way. */
export const PIECE = 16 * 1024 * 1024;
// A connection over which nothing moves for this long is given up for a new one.
const STALL = 40_000;
/** How long it tries without getting a single byte further. */
export const GIVE_UP = 10 * 60_000;
const PAUSES = [500, 1500, 3000, 5000, 10_000];
const e = encodeURIComponent;

/** True for a failure of the way to Galactus, not an answer of it. */
const lost = (err) => err instanceof ApiError && (err.restarting || [0, 408, 502, 503, 504].includes(err.status));

/** Sends one piece. fetch cannot say how much of a body has gone. */
function put(path, body, { signal, onsent }) {
  return new Promise((resolve, reject) => {
    const x = new XMLHttpRequest();
    let timer = 0;
    const done = (fn, v) => { clearTimeout(timer); if (signal) signal.removeEventListener('abort', cancel); fn(v); };
    const cancel = () => { x.abort(); done(reject, new DOMException('Aborted', 'AbortError')); };
    const gone = () => done(reject, new ApiError('The connection to Galactus was lost.', 0));
    const alive = () => { clearTimeout(timer); timer = setTimeout(() => { x.abort(); gone(); }, STALL); };
    if (signal && signal.aborted) { reject(new DOMException('Aborted', 'AbortError')); return; }
    if (signal) signal.addEventListener('abort', cancel, { once: true });
    x.open('PUT', BASE + path);
    x.setRequestHeader('Accept', 'application/json');
    x.setRequestHeader('Content-Type', 'application/octet-stream');
    // With a name Galactus says when it was its restart that ended the request.
    x.setRequestHeader('Idempotency-Key', requestKey());
    x.upload.onprogress = (ev) => { alive(); onsent(ev.loaded); };
    x.onerror = gone;
    x.onload = () => {
      let v = null;
      try { v = JSON.parse(x.responseText); } catch { /* not from Galactus */ }
      if (x.status >= 200 && x.status < 300 && v) { done(resolve, v); return; }
      if (x.status === 401 && typeof window !== 'undefined') window.dispatchEvent(new CustomEvent('galactus:unauthorized'));
      const err = new ApiError((v && v.error) || `${x.status} ${x.statusText || 'request failed'}`, x.status, v);
      if (v && Number.isFinite(v.offset)) err.offset = v.offset;
      done(reject, err);
    };
    alive();
    x.send(body);
  });
}

/** Waits, and when the browser is offline until it is not. */
async function patience(tries, signal) {
  if (typeof navigator !== 'undefined' && navigator.onLine === false && typeof window !== 'undefined') {
    let back;
    const online = new Promise((resolve) => { back = resolve; window.addEventListener('online', back, { once: true }); });
    try { await Promise.race([online, pause(30_000, signal)]); } finally { window.removeEventListener('online', back); }
    return;
  }
  await pause(PAUSES[Math.min(tries, PAUSES.length - 1)], signal);
}

/**
 * An upload. run() resolves to the ID that names the file in the request that
 * takes it; after a failure it can be called again and goes on from there.
 * @param {File|Blob} file
 * @param {string} name
 * @param {{session?: string, chat?: string, onprogress?: (sent: number, waiting: boolean) => void}} opts
 *   session, chat (a project): what it is for, so that a full one refuses it at once.
 */
export function upload(file, name, { session = '', chat = '', onprogress = () => {} } = {}) {
  const stop = new AbortController();
  const signal = stop.signal;
  let id = '';
  let offset = 0;

  const begin = async () => {
    const up = await request('POST', '/attachments/uploads', { name, size: file.size, session, chat }, { key: requestKey(), signal });
    id = up.id;
    offset = up.offset;
  };

  async function run() {
    let moved = Date.now();
    let tries = 0;
    let anew = false;
    const at = (n) => { if (n > offset) { moved = Date.now(); tries = 0; } offset = n; onprogress(offset, false); };
    if (!id) await begin();
    let ask = offset > 0; // after a failed run: how far did it get?
    while (ask || offset < file.size) {
      try {
        if (ask) { at((await request('GET', `/attachments/uploads/${e(id)}`, undefined, { signal, patience: 0 })).offset); ask = false; continue; }
        const from = offset;
        const res = await put(`/attachments/uploads/${e(id)}?offset=${from}`, file.slice(from, from + PIECE), { signal, onsent: (n) => onprogress(Math.min(from + n, file.size), false) });
        at(res.offset);
      } catch (err) {
        if (err.offset !== undefined && tries < PAUSES.length) { tries++; at(err.offset); continue; }
        if (err.status === 404 && !anew) { anew = true; ask = false; await begin(); onprogress(offset, false); continue; }
        if (!lost(err)) throw err;
        // A file that was moved or changed fails like a connection.
        try { await file.slice(offset, offset + 1).arrayBuffer(); } catch { throw new ApiError('It cannot be read any more: it was moved or changed, or it is a folder. Attach it again.', 400); }
        if (Date.now() - moved > GIVE_UP) throw new ApiError('The connection was lost for too long.', 0);
        onprogress(offset, true);
        await patience(tries++, signal);
        ask = true;
      }
    }
    return id;
  }
  return {
    run,
    /** Ends it, and has Galactus delete what arrived. */
    cancel() {
      stop.abort();
      if (id) discard(id);
    },
  };
}

/** Best effort: Galactus drops what was not used after a day. An idea's own file stays. */
export function discard(ref) {
  if (!ref.startsWith('idea:')) fetch(`${BASE}/attachments/${e(ref)}`, { method: 'DELETE', credentials: 'same-origin', keepalive: true }).catch(() => {});
}
