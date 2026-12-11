#!/usr/bin/env node
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const source = fs.readFileSync(path.join(__dirname, "autosave.go"), "utf8");
const js = source.split("const OfflineQueueJS = `")[1].split("`\n\n// RepeatingJS")[0];

function deferred() {
  let resolve;
  const promise = new Promise((done) => { resolve = done; });
  return { promise, resolve };
}

function browser(opaque) {
  const listeners = {};
  let stored = "[]";
  const localStorage = {
    getItem() { if (opaque) throw new Error("SecurityError"); return stored; },
    setItem(key, value) { if (opaque) throw new Error("SecurityError"); stored = value; },
  };
  const on = (type, fn) => { listeners[type] = fn; };
  const window = { addEventListener: on };
  const document = { addEventListener: on, querySelector: () => ({ value: "csrf" }) };
  const calls = [];
  let fetchImpl = async () => ({ ok: true });
  const navigator = { onLine: true };
  vm.runInNewContext(js, { window, document, localStorage, navigator,
    fetch(url, options) {
      calls.push(options.body);
      return fetchImpl(url, options);
    },
  });
  return {
    api: window.TogavsuFormsOffline, listeners, calls, navigator,
    fetch(fn) { fetchImpl = fn; },
    queue() { return JSON.parse(stored); },
    seed(items) { stored = JSON.stringify(items); },
  };
}

async function checks(opaque) {
  // Enqueue during a genuinely pending replay, without requesting another flush.
  const b = browser(opaque);
  const gate = deferred();
  b.fetch(() => gate.promise);
  b.api.enqueue("/save", "A");
  const first = b.api.flush();
  assert.deepEqual(b.calls, ["A"]);
  b.api.enqueue("/save", "B");
  gate.resolve({ ok: true });
  await first;
  if (!opaque) assert.deepEqual(b.queue().map((item) => item.body), ["B"]);
  b.fetch(async () => ({ ok: true }));
  await b.api.flush();
  await b.api.flush();
  assert.deepEqual(b.calls, ["A", "B"], "A removed, B preserved and replayed exactly once");

  // Each entry is a full copy of a form, so a newer copy replaces older ones.
  const n = browser(opaque);
  n.api.enqueue("/save", "older");
  n.api.enqueue("/save", "newer");
  if (!opaque) assert.deepEqual(n.queue().map((item) => item.body), ["newer"]);
  await n.api.flush();
  assert.deepEqual(n.calls, ["newer"], "an older copy is never sent once a newer one is queued");

  // A rejected or unreachable entry stays queued without holding up any other
  // form, and the next copy of its own form replaces it and replays.
  for (const failure of [async () => ({ ok: false, status: 400 }), async () => { throw new Error("offline"); }]) {
    const f = browser(opaque);
    f.api.enqueue("/save", "rejected");
    f.api.enqueue("/other", "other");
    f.fetch((url, opts) => opts.body === "rejected" ? failure() : Promise.resolve({ ok: true }));
    await f.api.flush();
    assert.deepEqual(f.calls, ["rejected", "other"]);
    if (!opaque) assert.deepEqual(f.queue().map((item) => item.body), ["rejected"]);
    f.api.enqueue("/save", "fixed");
    if (!opaque) assert.deepEqual(f.queue().map((item) => item.body), ["fixed"]);
    await f.api.flush();
    assert.deepEqual(f.calls, ["rejected", "other", "fixed"], "the newer copy replays despite the earlier rejection");
    if (!opaque) assert.deepEqual(f.queue(), []);
  }

  // A copy superseded while an earlier fetch is pending is skipped, not sent
  // after the newer copy has already been queued.
  const s = browser(opaque);
  const supersedeGate = deferred();
  s.api.enqueue("/a", "a1");
  s.api.enqueue("/b", "b1");
  s.fetch((url, opts) => opts.body === "a1" ? supersedeGate.promise : Promise.resolve({ ok: true }));
  const supersedeFlush = s.api.flush();
  s.api.enqueue("/b", "b2");
  supersedeGate.resolve({ ok: true });
  await supersedeFlush;
  await s.api.flush();
  assert.deepEqual(s.calls, ["a1", "b2"], "superseded b1 is not replayed");

  // DOMContentLoaded and repeated online events share one replay, then coalesce
  // into one more pass. The second gate proves all callers await that pass too.
  const c = browser(opaque);
  const gateA = deferred();
  const gateB = deferred();
  const startedB = deferred();
  let active = 0;
  let maximum = 0;
  c.fetch(async (url, opts) => {
    active++;
    maximum = Math.max(maximum, active);
    if (opts.body === "B") startedB.resolve();
    const result = await (opts.body === "A" ? gateA.promise : gateB.promise);
    active--;
    return result;
  });
  c.api.enqueue("/save", "A");
  const loading = c.listeners.DOMContentLoaded();
  c.api.enqueue("/save", "B");
  const online = c.listeners.online();
  const again = c.listeners.online();
  assert.equal(loading, online);
  assert.equal(loading, again);
  assert.deepEqual(c.calls, ["A"], "overlapping events must not replay A again");
  gateA.resolve({ ok: true });
  await startedB.promise;
  assert.deepEqual(c.calls, ["A", "B"]);
  gateB.resolve({ ok: false });
  await Promise.all([loading, online, again]);
  assert.equal(maximum, 1);
  assert.deepEqual(c.calls, ["A", "B"], "coalesced requests run only one follow-up pass");
  c.fetch(async () => ({ ok: true }));
  await c.api.flush();
  assert.deepEqual(c.calls, ["A", "B", "B"]);

  // Even identical payloads need separate identities.
  const d = browser(opaque);
  const duplicateGate = deferred();
  d.api.enqueue("/save", "same");
  d.fetch(() => duplicateGate.promise);
  const duplicateFlush = d.api.flush();
  d.api.enqueue("/save", "same");
  duplicateGate.resolve({ ok: true });
  await duplicateFlush;
  d.fetch(async () => ({ ok: true }));
  await d.api.flush();
  await d.api.flush();
  assert.deepEqual(d.calls, ["same", "same"]);

  const offline = browser(opaque);
  offline.api.enqueue("/save", "offline");
  offline.navigator.onLine = false;
  await offline.api.flush();
  assert.deepEqual(offline.calls, []);
  offline.navigator.onLine = true;
  await offline.api.flush();
  assert.deepEqual(offline.calls, ["offline"]);
}

async function main() {
  await checks(false);
  await checks(true);
  // Existing localStorage entries without IDs are upgraded before awaiting.
  const legacy = browser(false);
  legacy.seed([{ url: "/save", body: "legacy", headers: {}, at: 1 }]);
  const gate = deferred();
  legacy.fetch(() => gate.promise);
  const pending = legacy.api.flush();
  assert.ok(legacy.queue()[0].id);
  legacy.api.enqueue("/save", "new");
  gate.resolve({ ok: true });
  await pending;
  assert.deepEqual(legacy.queue().map((item) => item.body), ["new"]);
  // Legacy duplicates for one form collapse to the newest copy.
  const dupes = browser(false);
  dupes.seed([
    { url: "/save", body: "first", headers: {}, at: 1 },
    { url: "/other", body: "other", headers: {}, at: 2 },
    { url: "/save", body: "last", headers: {}, at: 3 },
  ]);
  await dupes.api.flush();
  assert.deepEqual(dupes.calls, ["other", "last"]);
  // JSON bodies can be partial patches, so each one stays queued and replays in order,
  // in new queues and in legacy ones.
  const json = { "Content-Type": "application/json" };
  const partial = browser(false);
  partial.api.enqueue("/save", '{"field":"name","value":"Avery"}', json);
  partial.api.enqueue("/save", '{"field":"email","value":"a@example.com"}', json);
  partial.api.enqueue("/save", "whole-1");
  partial.api.enqueue("/save", "whole-2");
  assert.deepEqual(partial.queue().map((item) => item.body),
    ['{"field":"name","value":"Avery"}', '{"field":"email","value":"a@example.com"}', "whole-2"]);
  await partial.api.flush();
  assert.deepEqual(partial.calls,
    ['{"field":"name","value":"Avery"}', '{"field":"email","value":"a@example.com"}', "whole-2"]);
  const legacyJSON = browser(false);
  legacyJSON.seed([
    { url: "/save", body: "p1", headers: json, at: 1 },
    { url: "/save", body: "p2", headers: json, at: 2 },
  ]);
  await legacyJSON.api.flush();
  assert.deepEqual(legacyJSON.calls, ["p1", "p2"]);
  console.log("offline_queue_test.js: ok (localStorage and opaque-origin fallback)");
}
let completed = false;
process.on("beforeExit", () => {
  if (!completed) {
    console.error("offline queue checks did not finish");
    process.exitCode = 1;
  }
});
main().then(() => { completed = true; }).catch((error) => {
  completed = true;
  console.error(error);
  process.exitCode = 1;
});
