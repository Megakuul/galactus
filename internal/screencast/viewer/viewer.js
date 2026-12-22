'use strict';
// Viewer of a Galactus screen stream. One file, no dependencies. It shows
// the video on a canvas (H.264 through WebCodecs, or JPEG images where
// that is not possible) and sends pointer and keyboard input back.
(() => {
  const $ = (id) => document.getElementById(id);
  const stage = $('stage'), canvas = $('screen'), info = $('info'), message = $('message'), keys = $('keys');
  const ctx = canvas.getContext('2d', { alpha: false });
  const params = new URLSearchParams(location.search);

  // Readable from the console and by the tests.
  const state = window.screencast = {
    mode: '', status: null, frames: 0, keyFrames: 0, dropped: 0, bytes: 0,
    width: 0, height: 0, inputOpen: false, rtt: null, age: null, clockOffset: 0, zoom: 1,
  };

  const wsURL = (path) => {
    const u = new URL(path, location.href);
    u.protocol = location.protocol === 'https:' ? 'wss:' : 'ws:';
    u.search = '';
    return u.href;
  };
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  const show = (text) => { message.textContent = text || ''; message.hidden = !text; };

  // ------------------------------------------------------------ layout

  let panX = 0, panY = 0, fitW = 16, fitH = 9, fitX = 0, fitY = 0;

  function layout() {
    const sw = stage.clientWidth, sh = stage.clientHeight;
    const w = canvas.width || 16, h = canvas.height || 9;
    const s = Math.min(sw / w, sh / h);
    fitW = w * s; fitH = h * s; fitX = (sw - fitW) / 2; fitY = (sh - fitH) / 2;
    canvas.style.width = fitW + 'px';
    canvas.style.height = fitH + 'px';
    // Keep the zoomed picture over the stage.
    const z = state.zoom;
    const minX = Math.min(fitX, sw - fitX - fitW * z), minY = Math.min(fitY, sh - fitY - fitH * z);
    panX = z === 1 ? 0 : Math.max(minX - fitX, Math.min(0, panX));
    panY = z === 1 ? 0 : Math.max(minY - fitY, Math.min(0, panY));
    canvas.style.transform = `translate(${fitX + panX}px, ${fitY + panY}px) scale(${z})`;
    $('fit').hidden = z === 1;
  }
  addEventListener('resize', layout);

  function zoomAt(cx, cy, factor) {
    const r = stage.getBoundingClientRect();
    const px = cx - r.left - fitX - panX, py = cy - r.top - fitY - panY;
    const z = Math.max(1, Math.min(8, state.zoom * factor));
    const k = z / state.zoom;
    panX -= px * (k - 1); panY -= py * (k - 1);
    state.zoom = z;
    layout();
  }

  function paint(source, w, h) {
    if (canvas.width !== w || canvas.height !== h) {
      canvas.width = w; canvas.height = h;
      state.width = w; state.height = h;
      layout();
    }
    ctx.drawImage(source, 0, 0);
    state.frames++;
  }

  // ------------------------------------------------------------ video

  async function getStatus() {
    const t0 = performance.now(), d0 = Date.now();
    const r = await fetch('status', { cache: 'no-store' });
    const st = await r.json();
    if (st.now_ms) {
      // The node's clock against this one, to tell how old a frame is.
      const rtt = performance.now() - t0;
      state.clockOffset = st.now_ms - (d0 + rtt / 2);
    }
    state.status = st;
    return st;
  }

  function h264(st) {
    return new Promise((resolve) => {
      const ws = new WebSocket(wsURL('video'));
      ws.binaryType = 'arraybuffer';
      let decoder = null, config = null, needKey = true, lastSeq = 0, failed = '', behindSince = 0;
      const fail = (why) => { failed = failed || why; ws.close(); };
      const configure = () => {
        if (decoder && decoder.state !== 'closed') decoder.close();
        decoder = new VideoDecoder({
          output: (frame) => {
            paint(frame, frame.displayWidth, frame.displayHeight);
            state.age = Date.now() + state.clockOffset - frame.timestamp / 1000;
            frame.close();
          },
          error: (e) => fail('decoder: ' + e.message),
        });
        decoder.configure(config);
        needKey = true;
      };
      ws.onmessage = (ev) => {
        const v = new DataView(ev.data);
        if (v.byteLength < 20 || v.getUint8(1) !== 1) return;
        const kind = v.getUint8(0), seq = v.getUint32(4);
        const payload = new Uint8Array(ev.data, 20);
        state.bytes += v.byteLength;
        if (kind === 1) {
          const hex = (n) => n.toString(16).padStart(2, '0');
          config = {
            codec: 'avc1.' + hex(payload[1]) + hex(payload[2]) + hex(payload[3]),
            description: payload, optimizeForLatency: true,
          };
          try { configure(); } catch (e) { fail('decoder: ' + e.message); }
          return;
        }
        if (!decoder || decoder.state !== 'configured') return;
        if (lastSeq && seq !== lastSeq + 1) needKey = true; // frames were dropped on the way
        lastSeq = seq;
        // A device that decodes slower than frames arrive falls further and
        // further behind. A backlog that does not clear (the burst sent on
        // joining does, quickly) is cut off: skip to the next key frame.
        if (decoder.decodeQueueSize > 4) {
          if (!behindSince) behindSince = performance.now();
          else if (performance.now() - behindSince > 1000) { needKey = true; behindSince = 0; }
        } else {
          behindSince = 0;
        }
        if (kind === 3 && needKey) { state.dropped++; return; }
        if (kind === 2) { needKey = false; state.keyFrames++; }
        const us = Number(v.getBigUint64(8));
        try {
          decoder.decode(new EncodedVideoChunk({ type: kind === 2 ? 'key' : 'delta', timestamp: us, data: payload }));
        } catch (e) { fail('decoder: ' + e.message); }
      };
      ws.onclose = (ev) => {
        if (decoder && decoder.state !== 'closed') decoder.close();
        resolve(failed || ev.reason || '');
      };
    });
  }

  // JPEG images over multipart HTTP, read with fetch so that they land on
  // the same canvas as the video.
  async function mjpeg() {
    const resp = await fetch('video.mjpeg', { cache: 'no-store' });
    if (!resp.ok) {
      let why = 'HTTP ' + resp.status;
      try { why = (await resp.json()).error || why; } catch (e) { /* not JSON */ }
      return why;
    }
    const reader = resp.body.getReader();
    let buf = new Uint8Array(0);
    const dec = new TextDecoder();
    for (;;) {
      // Part header, ended by an empty line.
      let end = -1;
      for (;;) {
        for (let i = 0; i + 3 < buf.length; i++) {
          if (buf[i] === 13 && buf[i + 1] === 10 && buf[i + 2] === 13 && buf[i + 3] === 10) { end = i; break; }
        }
        if (end >= 0) break;
        const { done, value } = await reader.read();
        if (done) return '';
        const n = new Uint8Array(buf.length + value.length);
        n.set(buf); n.set(value, buf.length); buf = n;
      }
      const m = /content-length:\s*(\d+)/i.exec(dec.decode(buf.subarray(0, end)));
      if (!m) return 'malformed stream';
      const len = Number(m[1]), start = end + 4;
      const img = new Uint8Array(len);
      let have = Math.min(len, buf.length - start);
      img.set(buf.subarray(start, start + have));
      buf = buf.subarray(start + have);
      while (have < len) {
        const { done, value } = await reader.read();
        if (done) return '';
        const take = Math.min(len - have, value.length);
        img.set(value.subarray(0, take), have);
        have += take;
        buf = value.subarray(take);
      }
      state.bytes += len;
      const blob = new Blob([img], { type: 'image/jpeg' });
      if (window.createImageBitmap) {
        const bmp = await createImageBitmap(blob);
        paint(bmp, bmp.width, bmp.height);
        bmp.close();
      } else {
        await new Promise((done) => {
          const el = new Image(), url = URL.createObjectURL(blob);
          el.onload = () => { paint(el, el.naturalWidth, el.naturalHeight); URL.revokeObjectURL(url); done(); };
          el.onerror = () => { URL.revokeObjectURL(url); done(); };
          el.src = url;
        });
      }
    }
  }

  async function run() {
    let forceJPEG = params.get('mode') === 'mjpeg';
    for (let delay = 500; ; delay = Math.min(delay * 2, 5000)) {
      let why = '';
      try {
        const st = await getStatus();
        updateInput(st);
        if (st.error) {
          why = st.error;
        } else {
          const canH264 = st.h264.available && 'VideoDecoder' in window && !forceJPEG;
          state.mode = canH264 ? 'h264' : 'mjpeg';
          show('');
          const before = state.frames, t0 = Date.now();
          why = await (canH264 ? h264(st) : mjpeg());
          if (state.frames > before && Date.now() - t0 > 5000) delay = 500;
          // A browser that claims WebCodecs but cannot decode this stream.
          if (canH264 && /^decoder/.test(why) && state.frames === before) forceJPEG = true;
        }
      } catch (e) {
        why = 'not reachable: ' + e.message;
      }
      state.mode = '';
      show(why || 'stream interrupted, reconnecting');
      await sleep(delay);
    }
  }

  // ------------------------------------------------------------ status line

  let lastFrames = 0, lastBytes = 0, lastAt = performance.now();
  setInterval(() => {
    const now = performance.now(), dt = (now - lastAt) / 1000;
    const fps = (state.frames - lastFrames) / dt, kbit = (state.bytes - lastBytes) * 8 / dt / 1000;
    lastFrames = state.frames; lastBytes = state.bytes; lastAt = now;
    const st = state.status;
    if (!st || !state.mode) { info.textContent = 'not connected'; return; }
    const parts = [`${st.width || state.width}×${st.height || state.height}`];
    parts.push(state.mode === 'h264' ? (st.h264.encoder || 'h264') : 'jpeg');
    parts.push(`${fps.toFixed(0)} fps`);
    parts.push(kbit >= 1000 ? `${(kbit / 1000).toFixed(1)} Mbit/s` : `${kbit.toFixed(0)} kbit/s`);
    if (state.mode === 'h264' && state.age !== null && fps > 0) parts.push(`${Math.max(0, state.age).toFixed(0)} ms`);
    if (!st.input.available) parts.push('view only');
    info.textContent = parts.join(' · ');
    info.title = st.input.available ? '' : st.input.reason;
  }, 1000);
  setInterval(() => { if (state.mode) getStatus().then(updateInput).catch(() => {}); }, 5000);

  // ------------------------------------------------------------ input

  let input = null, inputWanted = false, pingAt = 0;
  const held = new Set();

  function updateInput(st) {
    inputWanted = st.input.available;
    $('kbd').hidden = !inputWanted;
    if (inputWanted && !input) connectInput();
  }

  function connectInput() {
    const ws = input = new WebSocket(wsURL('input'));
    ws.onopen = () => { state.inputOpen = true; };
    ws.onmessage = (ev) => {
      const m = JSON.parse(ev.data);
      if (m.t === 'pong') state.rtt = performance.now() - pingAt;
    };
    ws.onclose = () => {
      state.inputOpen = false; input = null; held.clear();
      setTimeout(() => { if (inputWanted && !input) connectInput(); }, 2000);
    };
  }
  setInterval(() => { pingAt = performance.now(); send({ t: 'ping', n: 1 }); }, 5000);

  function send(m) {
    if (input && input.readyState === 1) input.send(JSON.stringify(m));
  }

  // Position of a client point as fractions of the remote screen.
  function at(ev) {
    const r = canvas.getBoundingClientRect();
    const clamp = (v) => Math.max(0, Math.min(1, v));
    return { x: clamp((ev.clientX - r.left) / r.width), y: clamp((ev.clientY - r.top) / r.height) };
  }

  // Pointer positions are sent at most once per displayed frame.
  let pendingMove = null;
  function move(p) {
    if (!pendingMove) requestAnimationFrame(() => { send({ t: 'move', ...pendingMove }); pendingMove = null; });
    pendingMove = p;
  }
  function flushMove() {
    if (pendingMove) { send({ t: 'move', ...pendingMove }); pendingMove = null; }
  }
  function button(b, down, p) { flushMove(); send({ t: 'button', b, down, ...p }); }
  function click(b, p) { button(b, true, p); button(b, false, p); }

  // Touch: tap clicks, a long press is a right click, dragging one finger
  // drags, two fingers scroll or, when they move apart, zoom and pan.
  const touches = new Map();
  let gesture = null;
  const LONG_PRESS = 550, SLOP = 10;

  function touchDown(ev) {
    touches.set(ev.pointerId, { x: ev.clientX, y: ev.clientY });
    if (touches.size === 1) {
      const p = at(ev);
      gesture = { kind: 'tap', x: ev.clientX, y: ev.clientY, p, timer: 0 };
      move(p);
      gesture.timer = setTimeout(() => {
        if (gesture && gesture.kind === 'tap') { gesture.kind = 'done'; click(2, p); }
      }, LONG_PRESS);
    } else if (touches.size === 2) {
      if (gesture) {
        clearTimeout(gesture.timer);
        if (gesture.kind === 'drag') button(0, false, gesture.p);
      }
      const [a, b] = [...touches.values()];
      gesture = {
        kind: state.zoom > 1 ? 'zoom' : 'two',
        dist: Math.hypot(a.x - b.x, a.y - b.y), dist0: Math.hypot(a.x - b.x, a.y - b.y),
        cx: (a.x + b.x) / 2, cy: (a.y + b.y) / 2, cx0: (a.x + b.x) / 2, cy0: (a.y + b.y) / 2,
      };
    }
  }

  function touchMove(ev) {
    const t = touches.get(ev.pointerId);
    if (!t || !gesture) return;
    t.x = ev.clientX; t.y = ev.clientY;
    if (touches.size === 1) {
      if (gesture.kind === 'tap' && Math.hypot(ev.clientX - gesture.x, ev.clientY - gesture.y) > SLOP) {
        clearTimeout(gesture.timer);
        gesture.kind = 'drag';
        button(0, true, gesture.p);
      }
      if (gesture.kind === 'drag') { gesture.p = at(ev); move(gesture.p); }
      return;
    }
    if (touches.size !== 2 || gesture.dist === undefined) return;
    const [a, b] = [...touches.values()];
    const dist = Math.hypot(a.x - b.x, a.y - b.y), cx = (a.x + b.x) / 2, cy = (a.y + b.y) / 2;
    if (gesture.kind === 'two') {
      if (Math.abs(dist - gesture.dist0) > 24) gesture.kind = 'zoom';
      else if (Math.hypot(cx - gesture.cx0, cy - gesture.cy0) > SLOP) gesture.kind = 'scroll';
    }
    if (gesture.kind === 'zoom') {
      zoomAt(cx, cy, dist / gesture.dist);
      panX += cx - gesture.cx; panY += cy - gesture.cy;
      layout();
    } else if (gesture.kind === 'scroll') {
      // Content follows the fingers, as on a touch screen.
      send({ t: 'wheel', dx: (gesture.cx - cx) * 3, dy: (gesture.cy - cy) * 3 });
    }
    gesture.dist = dist; gesture.cx = cx; gesture.cy = cy;
  }

  function touchUp(ev, cancelled) {
    if (!touches.delete(ev.pointerId) || !gesture) return;
    if (gesture.dist === undefined) {
      clearTimeout(gesture.timer);
      if (gesture.kind === 'drag') button(0, false, at(ev));
      else if (gesture.kind === 'tap' && !cancelled) click(0, gesture.p);
      gesture = null;
    } else if (touches.size === 0) {
      gesture = null;
    } else {
      gesture.kind = 'done'; // one finger of two lifted: wait for the other
    }
  }

  stage.addEventListener('pointerdown', (ev) => {
    ev.preventDefault();
    if (document.activeElement !== keys) window.focus();
    if (ev.pointerType === 'touch') { touchDown(ev); return; }
    stage.setPointerCapture(ev.pointerId);
    button(ev.button === 1 ? 1 : ev.button === 2 ? 2 : 0, true, at(ev));
  });
  stage.addEventListener('pointermove', (ev) => {
    if (ev.pointerType === 'touch') { touchMove(ev); return; }
    move(at(ev));
  });
  const up = (cancelled) => (ev) => {
    if (ev.pointerType === 'touch') { touchUp(ev, cancelled); return; }
    button(ev.button === 1 ? 1 : ev.button === 2 ? 2 : 0, false, at(ev));
  };
  stage.addEventListener('pointerup', up(false));
  stage.addEventListener('pointercancel', up(true));
  stage.addEventListener('contextmenu', (ev) => ev.preventDefault());
  stage.addEventListener('wheel', (ev) => {
    ev.preventDefault();
    if (ev.ctrlKey && !inputWanted) { zoomAt(ev.clientX, ev.clientY, ev.deltaY < 0 ? 1.15 : 1 / 1.15); return; }
    const unit = ev.deltaMode === 1 ? 33 : ev.deltaMode === 2 ? 800 : 1;
    send({ t: 'wheel', dx: ev.deltaX * unit, dy: ev.deltaY * unit });
  }, { passive: false });

  // Keyboard. Keys go to the remote screen while the page has the focus;
  // what the browser or the OS reserves (closing the tab, switching
  // windows) never reaches the page, except in fullscreen where
  // supporting browsers hand those over too.
  function key(ev, down) {
    if (!inputWanted || ev.isComposing) return;
    if (ev.target === keys) {
      // Text comes through the input event; only keys without text here.
      if (ev.key.length === 1 || ev.key === 'Unidentified' || ev.key === 'Process' || ev.key === 'Dead') return;
    }
    ev.preventDefault();
    if (down) held.add(ev.code); else held.delete(ev.code);
    send({ t: 'key', key: ev.key, code: ev.code, down });
  }
  addEventListener('keydown', (ev) => key(ev, true));
  addEventListener('keyup', (ev) => key(ev, false));
  addEventListener('blur', () => {
    // Keys released while another window had the focus are never reported.
    for (const code of held) send({ t: 'key', key: '', code, down: false });
    held.clear();
  });

  // The on-screen keyboard types into a hidden text field; whatever
  // appears in it is sent as text.
  keys.addEventListener('input', (ev) => {
    if (ev.isComposing) return;
    if (keys.value) send({ t: 'text', s: keys.value });
    keys.value = '';
  });
  keys.addEventListener('compositionend', () => {
    if (keys.value) send({ t: 'text', s: keys.value });
    keys.value = '';
  });
  keys.addEventListener('beforeinput', (ev) => {
    const tap = (k) => { send({ t: 'key', key: k, code: 'osk' + k, down: true }); send({ t: 'key', key: k, code: 'osk' + k, down: false }); };
    if (ev.inputType === 'deleteContentBackward' && !keys.value) { ev.preventDefault(); tap('Backspace'); }
    if (ev.inputType === 'insertLineBreak' || ev.inputType === 'insertParagraph') { ev.preventDefault(); tap('Enter'); }
  });
  keys.addEventListener('blur', () => $('kbd').classList.remove('on'));
  $('kbd').addEventListener('click', () => {
    if (document.activeElement === keys) { keys.blur(); return; }
    keys.focus({ preventScroll: true });
    $('kbd').classList.add('on');
  });

  $('fit').addEventListener('click', () => { state.zoom = 1; layout(); });

  const root = document.documentElement;
  if (root.requestFullscreen) {
    $('full').hidden = false;
    $('full').addEventListener('click', () => {
      if (document.fullscreenElement) document.exitFullscreen();
      else root.requestFullscreen().then(() => navigator.keyboard && navigator.keyboard.lock && navigator.keyboard.lock()).catch(() => {});
    });
  }

  layout();
  run();
})();
