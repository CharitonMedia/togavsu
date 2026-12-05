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

  // Both HTTP failure and network rejection keep their entry, and a newer copy of
  // the same form waits behind it, so the older copy can't overwrite the newer one.
  // Another form's entry is not held up.
  for (const failure of [async () => ({ ok: false }), async () => { throw new Error("offline"); }]) {
    const f = browser(opaque);
    f.api.enqueue("/save", "older");
    f.api.enqueue("/save", "newer");
    f.api.enqueue("/other", "other");
    f.fetch((url, opts) => opts.body === "older" ? failure() : Promise.resolve({ ok: true }));
    await f.api.flush();
    assert.deepEqual(f.calls, ["older", "other"], "newer copy must not be sent after the older one failed");
    if (!opaque) assert.deepEqual(f.queue().map((item) => item.body), ["older", "newer"]);
    f.fetch(async () => ({ ok: true }));
    await f.api.flush();
    await f.api.flush();
    assert.deepEqual(f.calls, ["older", "other", "older", "newer"], "replayed in order, newest last");
  }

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
