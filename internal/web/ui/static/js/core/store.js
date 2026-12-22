// The app's whole idea of reactivity: values you can subscribe to.
//
//   const count = signal(0);
//   const stop = count.subscribe((v) => …);   // called on every change
//   count.set(1); count.update((v) => v + 1);
//
// collection() is a signal holding a keyed list with upsert/remove.
// scope() collects subscriptions and listeners so a screen can drop all of
// them at once when it is left. Notifications are batched per microtask, so
// a burst of live events redraws once.

const queue = new Set();
let scheduled = false;

function flush() {
  scheduled = false;
  const run = [...queue];
  queue.clear();
  for (const s of run) s._notify();
}

function schedule(sig) {
  queue.add(sig);
  if (!scheduled) {
    scheduled = true;
    queueMicrotask(flush);
  }
}

export function signal(initial) {
  let value = initial;
  const subs = new Set();
  const self = {
    get value() { return value; },
    get: () => value,
    set(v) {
      if (v === value) return;
      value = v;
      schedule(self);
    },
    update(fn) { self.set(fn(value)); },
    /** Marks a mutated object/array value as changed. */
    touch() { schedule(self); },
    subscribe(fn, { immediate = false } = {}) {
      subs.add(fn);
      if (immediate) fn(value);
      return () => subs.delete(fn);
    },
    _notify() {
      for (const fn of [...subs]) {
        try { fn(value); } catch (err) { console.error('subscriber failed', err); }
      }
    },
  };
  return self;
}

/**
 * A keyed list. `value` is an array in insertion order unless `sort` is given.
 * @param {(item) => string} key
 * @param {(a, b) => number} [sort]
 */
export function collection(key = (x) => x.id, sort) {
  const map = new Map();
  const sig = signal([]);
  const publish = () => {
    const list = [...map.values()];
    if (sort) list.sort(sort);
    sig.set(list);
  };
  return {
    get value() { return sig.value; },
    get: (id) => map.get(id),
    has: (id) => map.has(id),
    get size() { return map.size; },
    subscribe: sig.subscribe,
    replace(items) {
      map.clear();
      for (const it of items || []) map.set(key(it), it);
      publish();
    },
    upsert(item) {
      if (!item) return;
      map.set(key(item), item);
      publish();
    },
    patch(id, fields) {
      const cur = map.get(id);
      if (!cur) return;
      map.set(id, { ...cur, ...fields });
      publish();
    },
    remove(id) {
      if (map.delete(id)) publish();
    },
  };
}

/** A derived signal recomputed when any source changes. */
export function computed(sources, fn) {
  const out = signal(fn(...sources.map((s) => s.value)));
  for (const s of sources) s.subscribe(() => out.set(fn(...sources.map((x) => x.value))));
  return out;
}

/**
 * Collects cleanups. `on` subscribes to a signal-like, `listen` adds a DOM
 * listener, `add` registers any cleanup function, `timer` an interval.
 */
export function scope() {
  const cleanups = [];
  let dead = false;
  const self = {
    get alive() { return !dead; },
    add(fn) { if (dead) fn(); else cleanups.push(fn); return fn; },
    on(sig, fn, opts) { self.add(sig.subscribe(fn, opts)); },
    /** Runs fn now and whenever any of the signals changes. */
    watch(sigs, fn) {
      const run = () => { if (!dead) fn(...sigs.map((s) => s.value)); };
      for (const s of sigs) self.add(s.subscribe(run));
      run();
    },
    listen(target, type, fn, opts) {
      target.addEventListener(type, fn, opts);
      self.add(() => target.removeEventListener(type, fn, opts));
    },
    timer(fn, ms) {
      const t = setInterval(fn, ms);
      self.add(() => clearInterval(t));
    },
    abort() {
      const ac = new AbortController();
      self.add(() => ac.abort());
      return ac.signal;
    },
    child() {
      const c = scope();
      self.add(() => c.dispose());
      return c;
    },
    dispose() {
      if (dead) return;
      dead = true;
      for (const fn of cleanups.splice(0).reverse()) {
        try { fn(); } catch (err) { console.error('cleanup failed', err); }
      }
    },
  };
  return self;
}
