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

function browser(opaque, storage = { value: "[]" }) {
  const listeners = {};
  const localStorage = {
    getItem() { if (opaque) throw new Error("SecurityError"); return storage.value; },
    setItem(key, value) { if (opaque) throw new Error("SecurityError"); storage.value = value; },
  };
  const on = (type, fn) => { listeners[type] = fn; };
  const window = { addEventListener: on };
  const document = { addEventListener: on, querySelector: () => ({ value: "csrf" }) };
  const calls = [];
  let fetchImpl = async () => ({ ok: true });
  const navigator = { onLine: true };
  vm.runInNewContext(js, { window, document, localStorage, navigator, URLSearchParams,
    fetch(url, options) {
      calls.push(options.body);
      return fetchImpl(url, options);
    },
  });
  return {
    api: window.TogavsuFormsOffline, listeners, calls, navigator,
    failedAutosave(attrs, parameters) {
      const elt = { getAttribute: (name) => attrs[name] };
      const requestConfig = { elt, parameters, headers: {} };
      listeners["htmx:configRequest"]({ detail: requestConfig });
      listeners["htmx:sendError"]({ detail: { elt, xhr: {}, requestConfig } });
    },
    fetch(fn) { fetchImpl = fn; },
    queue() { return JSON.parse(storage.value); },
    seed(items) { storage.value = JSON.stringify(items); },
  };
}

async function checks(opaque) {
  // Enqueue during a genuinely pending replay, without requesting another flush.
  const b = browser(opaque);
  const gate = deferred();
  b.fetch(() => gate.promise);
  b.api.enqueue("/save", "field=A");
  const first = b.api.flush();
  assert.deepEqual(b.calls, ["field=A"]);
  b.api.enqueue("/save", "field=B");
  gate.resolve({ ok: true });
  await first;
  if (!opaque) assert.deepEqual(b.queue().map((item) => item.body), ["field=B"]);
  b.fetch(async () => ({ ok: true }));
  await b.api.flush();
  await b.api.flush();
  assert.deepEqual(b.calls, ["field=A", "field=B"], "A removed, B preserved and replayed exactly once");

  // Without a form ID, the exact set of posted field names identifies a copy.
  const n = browser(opaque);
  const newer = "given+name=Avery&tags=one";
  n.api.enqueue("/save", "tags=one&tags=two&given%20name=Alex");
  n.api.enqueue("/save", "email=a@example.com");
  n.api.enqueue("/save", newer);
  const differentScreens = ["email=a@example.com", newer];
  if (!opaque) assert.deepEqual(n.queue().map((item) => item.body), differentScreens);
  await n.api.flush();
  assert.deepEqual(n.calls, differentScreens);

  // The HTMX handlers carry form identity through to the queue even when two
  // responses on the same screen use the same URL and field names.
  const storage = { value: "[]" };
  const h = browser(opaque, storage);
  const otherTab = opaque ? h : browser(false, storage);
  const form = { "hx-post": "/save", "data-autosave-id": "response-a:screen-1" };
  h.failedAutosave(form, { name: "Avery" });
  otherTab.failedAutosave({ ...form, "data-autosave-id": "response-b:screen-1" }, { name: "Bailey" });
  h.failedAutosave(form, { name: "Alex" });
  const differentResponses = ["name=Bailey&csrf=csrf", "name=Alex&csrf=csrf"];
  if (!opaque) assert.deepEqual(h.queue().map((item) => item.body), differentResponses);
  await h.api.flush();
  assert.deepEqual(h.calls, differentResponses);

  // One form can omit a control on a later save, for example a masked field.
  const m = browser(opaque);
  m.failedAutosave(form, { __present: ["name", "masked"], name: "Avery", masked: "edited" });
  m.failedAutosave(form, { __present: ["name", "masked"], name: "Alex" });
  await m.api.flush();
  assert.deepEqual(m.calls, [
    "__present=name&__present=masked&name=Avery&masked=edited&csrf=csrf",
    "__present=name&__present=masked&name=Alex&csrf=csrf",
  ]);

  const unidentified = browser(opaque);
  unidentified.api.enqueue("/save", "csrf=first");
  unidentified.api.enqueue("/save", "csrf=last");
  await unidentified.api.flush();
  assert.deepEqual(unidentified.calls, ["csrf=first", "csrf=last"]);

  // A rejected or unreachable entry stays queued without holding up any other
  // form, and the next copy of its own form replaces it and replays.
  for (const failure of [async () => ({ ok: false, status: 400 }), async () => { throw new Error("offline"); }]) {
    const f = browser(opaque);
    f.api.enqueue("/save", "field=rejected");
    f.api.enqueue("/save", "other=edit");
    f.fetch((url, opts) => opts.body === "field=rejected" ? failure() : Promise.resolve({ ok: true }));
    await f.api.flush();
    assert.deepEqual(f.calls, ["field=rejected", "other=edit"]);
    if (!opaque) assert.deepEqual(f.queue().map((item) => item.body), ["field=rejected"]);
    f.api.enqueue("/save", "field=fixed");
    if (!opaque) assert.deepEqual(f.queue().map((item) => item.body), ["field=fixed"]);
    await f.api.flush();
    assert.deepEqual(f.calls, ["field=rejected", "other=edit", "field=fixed"], "the newer copy replays despite the earlier rejection");
    if (!opaque) assert.deepEqual(f.queue(), []);
  }

  // A copy superseded while an earlier fetch is pending is skipped, not sent
  // after the newer copy has already been queued.
  const s = browser(opaque);
  const supersedeGate = deferred();
  s.api.enqueue("/a", "field=a1");
  s.api.enqueue("/b", "field=b1");
  s.fetch((url, opts) => opts.body === "field=a1" ? supersedeGate.promise : Promise.resolve({ ok: true }));
  const supersedeFlush = s.api.flush();
  s.api.enqueue("/b", "field=b2");
  supersedeGate.resolve({ ok: true });
  await supersedeFlush;
  await s.api.flush();
  assert.deepEqual(s.calls, ["field=a1", "field=b2"], "superseded b1 is not replayed");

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
    if (opts.body === "field=B") startedB.resolve();
    const result = await (opts.body === "field=A" ? gateA.promise : gateB.promise);
    active--;
    return result;
  });
  c.api.enqueue("/save", "field=A");
  const loading = c.listeners.DOMContentLoaded();
  c.api.enqueue("/save", "field=B");
  const online = c.listeners.online();
  const again = c.listeners.online();
  assert.equal(loading, online);
  assert.equal(loading, again);
  assert.deepEqual(c.calls, ["field=A"], "overlapping events must not replay A again");
  gateA.resolve({ ok: true });
  await startedB.promise;
  assert.deepEqual(c.calls, ["field=A", "field=B"]);
  gateB.resolve({ ok: false });
  await Promise.all([loading, online, again]);
  assert.equal(maximum, 1);
  assert.deepEqual(c.calls, ["field=A", "field=B"], "coalesced requests run only one follow-up pass");
  c.fetch(async () => ({ ok: true }));
  await c.api.flush();
  assert.deepEqual(c.calls, ["field=A", "field=B", "field=B"]);

  // Even identical payloads need separate queue entry IDs.
  const d = browser(opaque);
  const duplicateGate = deferred();
  d.api.enqueue("/save", "field=same");
  d.fetch(() => duplicateGate.promise);
  const duplicateFlush = d.api.flush();
  d.api.enqueue("/save", "field=same");
  duplicateGate.resolve({ ok: true });
  await duplicateFlush;
  d.fetch(async () => ({ ok: true }));
  await d.api.flush();
  await d.api.flush();
  assert.deepEqual(d.calls, ["field=same", "field=same"]);

  const offline = browser(opaque);
  offline.api.enqueue("/save", "field=offline");
  offline.navigator.onLine = false;
  await offline.api.flush();
  assert.deepEqual(offline.calls, []);
  offline.navigator.onLine = true;
  await offline.api.flush();
  assert.deepEqual(offline.calls, ["field=offline"]);
}

async function main() {
  await checks(false);
  await checks(true);
  // Existing localStorage entries without IDs are upgraded before awaiting.
  const legacy = browser(false);
  legacy.seed([{ url: "/save", body: "field=legacy", headers: {}, at: 1 }]);
  const gate = deferred();
  legacy.fetch(() => gate.promise);
  const pending = legacy.api.flush();
  assert.ok(legacy.queue()[0].id);
  legacy.api.enqueue("/save", "field=new");
  gate.resolve({ ok: true });
  await pending;
  assert.deepEqual(legacy.queue().map((item) => item.body), ["field=new"]);
  // Legacy duplicates collapse only when the URL and field names match.
  const dupes = browser(false);
  const legacyBodies = ["email=a@example.com", "field=other", "__present=phone", "__present=fax", "field=last"];
  dupes.seed([
    { url: "/save", body: "field=first", headers: {}, at: 1 },
    ...legacyBodies.map((body, i) => ({ url: i === 1 ? "/other" : "/save", body, headers: {}, at: i + 2 })),
  ]);
  await dupes.api.flush();
  assert.deepEqual(dupes.calls, legacyBodies);
  // JSON bodies can be partial patches, so each one stays queued and replays in order,
  // in new queues and in legacy ones.
  const json = { "Content-Type": "application/json" };
  const partial = browser(false);
  partial.api.enqueue("/save", '{"field":"name","value":"Avery"}', json);
  partial.api.enqueue("/save", '{"field":"email","value":"a@example.com"}', json);
  partial.api.enqueue("/save", "field=whole-1");
  partial.api.enqueue("/save", "field=whole-2");
  assert.deepEqual(partial.queue().map((item) => item.body),
    ['{"field":"name","value":"Avery"}', '{"field":"email","value":"a@example.com"}', "field=whole-2"]);
  await partial.api.flush();
  assert.deepEqual(partial.calls,
    ['{"field":"name","value":"Avery"}', '{"field":"email","value":"a@example.com"}', "field=whole-2"]);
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
