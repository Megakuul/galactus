import { test } from 'node:test';
import assert from 'node:assert/strict';
import { upload, PIECE } from '../ui/static/js/core/upload.js';
import { tooLarge, progressText } from '../ui/static/js/lib/attach.js';

const MB = 2 ** 20;
const json = (status, body) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });

/** A Galactus that takes pieces. cut(n) says after how many bytes piece n breaks off. */
function galactus({ cut = () => -1, refuse = null } = {}) {
  const g = { size: 0, got: 0, asked: [], pieces: 0, begun: 0, forget: false };
  globalThis.fetch = async (url, init) => {
    g.asked.push(`${init.method} ${url.replace('/api/v1', '')}`);
    if (init.method === 'POST') {
      if (refuse) return refuse();
      g.begun++; g.got = 0; g.size = JSON.parse(init.body).size;
      return json(200, { id: 'u1', size: g.size, offset: 0 });
    }
    if (g.forget) { g.forget = false; return json(404, { error: 'gone' }); }
    return json(200, { id: 'u1', size: g.size, offset: g.got });
  };
  globalThis.XMLHttpRequest = class {
    constructor() { this.upload = {}; }
    open(method, url) { this.offset = Number(new URL(url, 'http://x').searchParams.get('offset')); }
    setRequestHeader() {}
    abort() { this.aborted = true; }
    send(body) {
      g.asked.push(`PUT ${this.offset / MB}`);
      const n = cut(g.pieces++);
      setTimeout(() => {
        if (this.aborted) return;
        assert.equal(this.offset, g.got);
        this.upload.onprogress({ loaded: body.size / 2 });
        g.got += n < 0 ? body.size : n;
        if (n >= 0) { this.onerror(); return; }
        this.status = 200;
        this.responseText = JSON.stringify({ id: 'u1', size: g.size, offset: g.got });
        this.onload();
      }, 1);
    }
  };
  return g;
}
const file = (size) => new Blob([new Uint8Array(size)]);

test('a file goes in pieces and tells how far it is', async () => {
  const g = galactus();
  const seen = [];
  assert.equal(await upload(file(2 * PIECE + 5), 'golem.glb', { onprogress: (n) => seen.push(n) }).run(), 'u1');
  assert.equal(g.got, 2 * PIECE + 5);
  assert.deepEqual(g.asked, ['POST /attachments/uploads', 'PUT 0', 'PUT 16', 'PUT 32']);
  assert.deepEqual(seen, [...seen].sort((a, b) => a - b));
  assert.equal(seen[0], PIECE / 2);
});

test('a lost connection goes on where it stopped', async () => {
  const g = galactus({ cut: (n) => (n === 1 ? 3 * MB : -1) });
  const waits = [];
  await upload(file(2 * PIECE), 'golem.glb', { onprogress: (n, waiting) => { if (waiting) waits.push(n); } }).run();
  assert.deepEqual(g.asked, ['POST /attachments/uploads', 'PUT 0', 'PUT 16', 'GET /attachments/uploads/u1', 'PUT 19']);
  assert.deepEqual(waits, [PIECE]);
  assert.equal(g.got, 2 * PIECE);
});

test('an upload Galactus no longer has begins anew, once', async () => {
  const g = galactus({ cut: (n) => (n === 0 ? 5 : -1) });
  g.forget = true;
  await upload(file(100), 'a', {}).run();
  assert.equal(g.begun, 2);
  assert.equal(g.got, 100);
});

test('what is refused is not sent and not repeated', async () => {
  for (const status of [400, 413, 507]) {
    const g = galactus({ refuse: () => json(status, { error: 'golem.glb (300 MB) is too large' }) });
    await assert.rejects(upload(file(10), 'golem.glb').run(), (err) => err.status === status && /300 MB/.test(err.message));
    assert.deepEqual(g.asked, ['POST /attachments/uploads']);
  }
});

test('a cancelled upload stops and is deleted', async () => {
  const g = galactus();
  const up = upload(file(PIECE * 3), 'a', { onprogress: (n) => { if (n >= PIECE) up.cancel(); } });
  await assert.rejects(up.run(), (err) => err.name === 'AbortError');
  assert.equal(g.asked.at(-1), 'DELETE /attachments/u1');
  assert.ok(g.pieces <= 2);
});

test('a file that cannot be read any more is not taken for a lost connection', async () => {
  galactus({ cut: () => 0 });
  const f = { size: 10, slice: () => ({ size: 10, arrayBuffer: async () => { throw new Error('NotReadableError'); } }) };
  await assert.rejects(upload(f, 'a').run(), /cannot be read/);
});

test('sizes are named', () => {
  assert.equal(tooLarge(180 * MB, 256 * MB), '');
  assert.equal(tooLarge(400 * MB, undefined), '');
  assert.match(tooLarge(400 * MB, 256 * MB), /400 M\w*B.*256 M\w*B/);
  assert.match(tooLarge(256 * MB + 1, 256 * MB), /little more than 256/);
  assert.match(progressText(45 * MB, 180 * MB), /^25% · 45 \/ 180 M/);
  assert.match(progressText(45 * MB, 180 * MB, true), /^reconnecting… 45/);
});
