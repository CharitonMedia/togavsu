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

function sharedStorage() {
  const values = new Map();
  const locks = new Map();
  return {
    values,
    locks: {
      request(name, work) {
        const pending = (locks.get(name) || Promise.resolve()).then(work);
        locks.set(name, pending.catch(() => {}));
        return pending;
      },
    },
  };
}

function storageWithIndexedDB() {
  const storage = sharedStorage();
  delete storage.locks;
  const databases = new Map();
  storage.indexedDB = {
    open(name) {
      const request = {};
      setImmediate(() => {
        const stores = new Map();
        if (!databases.has(name)) {
          request.result = {
            createObjectStore(name) { stores.set(name, Promise.resolve()); },
            transaction(name, mode) {
              assert.equal(mode, "readwrite");
              const previous = stores.get(name);
              const complete = deferred();
              stores.set(name, complete.promise);
              const store = {
                get() {
                  pending = true;
                  const request = {};
                  previous.then(() => setImmediate(() => {
                    pending = false;
                    request.onsuccess();
                    if (!pending) {
                      transaction.oncomplete();
                      complete.resolve();
                    }
                  }));
                  return request;
                },
              };
              let pending = false;
              const transaction = { objectStore: () => store };
              return transaction;
            },
          };
          databases.set(name, request.result);
          request.onupgradeneeded();
        }
        request.result = databases.get(name);
        request.onsuccess();
      });
      return request;
    },
  };
  return storage;
}

function browser(opaque, storage = sharedStorage()) {
  const listeners = {};
  const localStorage = {
    get length() { return storage.values.size; },
    key(index) { return Array.from(storage.values.keys())[index] ?? null; },
    getItem(key) { if (opaque) throw new Error("SecurityError"); return storage.values.get(key) ?? null; },
    setItem(key, value) { if (opaque) throw new Error("SecurityError"); storage.values.set(key, value); },
    removeItem(key) { storage.values.delete(key); },
  };
  const on = (type, fn) => { listeners[type] = fn; };
  const window = { addEventListener: on, indexedDB: storage.indexedDB };
  const document = { addEventListener: on, querySelector: () => ({ value: "csrf" }) };
  const calls = [];
  let fetchImpl = async () => ({ ok: true });
  const navigator = { onLine: true, locks: storage.locks };
  vm.runInNewContext(js, { window, document, localStorage, navigator, URLSearchParams,
    fetch(url, options) {
      calls.push(options.body);
      return fetchImpl(url, options);
    },
  });
  const api = window.TogavsuFormsOffline;
  return {
    api, listeners, calls, navigator,
    configureRequest(attrs, parameters, controls = {}) {
      const elt = {
        tagName: "FORM",
        getAttribute: (name) => attrs[name] ?? null,
        querySelectorAll: (query) => controls[query] || [],
      };
      const requestConfig = { elt, parameters, headers: {} };
      listeners["htmx:configRequest"]({ detail: requestConfig });
      return requestConfig;
    },
    failRequest(requestConfig) {
      return listeners["htmx:sendError"]({ detail: { elt: requestConfig.elt, xhr: {}, requestConfig } });
    },
    failedAutosave(attrs, parameters, controls) {
      return this.failRequest(this.configureRequest(attrs, parameters, controls));
    },
    fetch(fn) { fetchImpl = fn; },
    queue() {
      const items = JSON.parse(storage.values.get(api.key) || "[]");
      for (const [key, value] of storage.values) {
        if (key.startsWith(`togavsu-forms:entry:${JSON.stringify(api.key)}:`)) items.push(JSON.parse(value));
      }
      return items.sort((a, b) => a.at - b.at);
    },
    seed(items) { storage.values.set(api.key, JSON.stringify(items)); },
  };
}

async function checks(opaque) {
  // Enqueue during a genuinely pending replay, without requesting another flush.
  const b = browser(opaque);
  const gate = deferred();
  const started = deferred();
  b.fetch(() => { started.resolve(); return gate.promise; });
  await b.api.enqueue("/save", "field=A");
  const first = b.api.flush();
  await started.promise;
  assert.deepEqual(b.calls, ["field=A"]);
  await b.api.enqueue("/save", "field=B");
  gate.resolve({ ok: true });
  await first;
  if (!opaque) assert.deepEqual(b.queue().map((item) => item.body), ["field=B"]);
  b.fetch(async () => ({ ok: true }));
  await b.api.flush();
  await b.api.flush();
  assert.deepEqual(b.calls, ["field=A", "field=B"], "A removed, B preserved and replayed exactly once");

  // A hidden response value can differ even when the URL and field names match.
  const n = browser(opaque);
  const formWithoutID = { "hx-post": "/save", "data-autosave": "1" };
  await n.failedAutosave(formWithoutID, { response_id: "a", name: "Alex" });
  await n.failedAutosave(formWithoutID, { response_id: "b", name: "Avery" });
  const differentHiddenIDs = ["response_id=a&name=Alex&csrf=csrf", "response_id=b&name=Avery&csrf=csrf"];
  if (!opaque) assert.deepEqual(n.queue().map((item) => item.body), differentHiddenIDs);
  await n.api.flush();
  assert.deepEqual(n.calls, differentHiddenIDs);

  // The HTMX handlers carry form identity through to the queue even when two
  // responses on the same screen use the same URL and field names.
  const storage = sharedStorage();
  const h = browser(opaque, storage);
  const otherTab = opaque ? h : browser(false, storage);
  const form = { ...formWithoutID, "data-autosave-id": "response-a:screen-1" };
  await h.failedAutosave(form, { name: "Avery" });
  await otherTab.failedAutosave({ "hx-post": "/save", "data-autosave-id": "response-b:screen-1" }, { name: "Bailey" });
  await h.failedAutosave(form, { name: "Alex" });
  const differentResponses = ["name=Bailey&csrf=csrf", "name=Alex&csrf=csrf"];
  if (!opaque) assert.deepEqual(h.queue().map((item) => item.body), differentResponses);
  await h.api.flush();
  assert.deepEqual(h.calls, differentResponses);

  // One form can omit a control on a later save, for example a masked field.
  const m = browser(opaque);
  await m.failedAutosave(form, { __present: ["name", "masked"], name: "Avery", masked: "edited" });
  await m.failedAutosave(form, { __present: ["name", "masked"], name: "Alex" });
  await m.api.flush();
  assert.deepEqual(m.calls, [
    "__present=name&__present=masked&name=Avery&masked=edited&csrf=csrf",
    "__present=name&__present=masked&name=Alex&csrf=csrf",
  ]);

  const unidentified = browser(opaque);
  await unidentified.api.enqueue("/save", "csrf=first");
  await unidentified.api.enqueue("/save", "csrf=last");
  await unidentified.api.flush();
  assert.deepEqual(unidentified.calls, ["csrf=first", "csrf=last"]);

  // A rejected or unreachable entry stays queued without holding up other
  // forms. A newer copy with the same fields can replace it.
  for (const failure of [async () => ({ ok: false, status: 400 }), async () => { throw new Error("offline"); }]) {
    const f = browser(opaque);
    await f.api.enqueue("/save", "field=rejected", {}, "response-a");
    await f.api.enqueue("/save", "other=edit", {}, "response-b");
    f.fetch((url, opts) => opts.body === "field=rejected" ? failure() : Promise.resolve({ ok: true }));
    await f.api.flush();
    assert.deepEqual(f.calls, ["field=rejected", "other=edit"]);
    if (!opaque) assert.deepEqual(f.queue().map((item) => item.body), ["field=rejected"]);
    await f.api.enqueue("/save", "field=fixed", {}, "response-a");
    if (!opaque) assert.deepEqual(f.queue().map((item) => item.body), ["field=fixed"]);
    await f.api.flush();
    assert.deepEqual(f.calls, ["field=rejected", "other=edit", "field=fixed"], "the newer copy replays despite the earlier rejection");
    if (!opaque) assert.deepEqual(f.queue(), []);
  }

  // A successful save after a row removal retires the older failed save even
  // though it posted a different set of fields.
  const r = browser(opaque);
  const row = "__present=kids&kids%5B0%5D.__row=one&kids%5B0%5D.name=Alex";
  const removed = "__present=kids";
  await r.api.enqueue("/save", row, {}, "response-a");
  await r.api.enqueue("/save", row, {}, "response-b");
  await r.api.enqueue("/save", removed, {}, "response-a");
  r.fetch(async (url, opts) => ({ ok: opts.body === removed }));
  await r.api.flush();
  assert.deepEqual(r.calls, [row, row, removed]);
  r.fetch(async () => ({ ok: true }));
  await r.api.flush();
  assert.deepEqual(r.calls, [row, row, removed, row], "only the other response is retried");

  // A failed explicit submit must keep its file, masked field and headers.
  const upload = browser(opaque);
  const file = { name: "intake.pdf" };
  const parameters = { document: file, masked: "" };
  const request = upload.configureRequest({ "hx-post": "/save" }, parameters, {
    "input[type=file], input[type='file']": [{ name: "document" }],
    "[data-autosave-masked='1']": [{ name: "masked", value: "" }],
  });
  assert.deepEqual(parameters, { document: file, masked: "" });
  assert.deepEqual(request.headers, {});
  assert.equal(request._togavsuBody, undefined);
  await upload.failRequest(request);
  await upload.api.flush();
  assert.deepEqual(upload.calls, []);

  // DOMContentLoaded and repeated online events share one replay, then coalesce
  // into one more pass. The second gate proves all callers await that pass too.
  const c = browser(opaque);
  const gateA = deferred();
  const gateB = deferred();
  const startedA = deferred();
  const startedB = deferred();
  let active = 0;
  let maximum = 0;
  c.fetch(async (url, opts) => {
    active++;
    maximum = Math.max(maximum, active);
    if (opts.body === "field=A") startedA.resolve();
    else startedB.resolve();
    const result = await (opts.body === "field=A" ? gateA.promise : gateB.promise);
    active--;
    return result;
  });
  await c.api.enqueue("/save", "field=A");
  const loading = c.listeners.DOMContentLoaded();
  await startedA.promise;
  await c.api.enqueue("/save", "field=B");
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
  const duplicateStarted = deferred();
  await d.api.enqueue("/save", "field=same", {}, "response-a");
  d.fetch(() => { duplicateStarted.resolve(); return duplicateGate.promise; });
  const duplicateFlush = d.api.flush();
  await duplicateStarted.promise;
  await d.api.enqueue("/save", "field=same", {}, "response-a");
  duplicateGate.resolve({ ok: true });
  await duplicateFlush;
  d.fetch(async () => ({ ok: true }));
  await d.api.flush();
  await d.api.flush();
  assert.deepEqual(d.calls, ["field=same", "field=same"]);

  const offline = browser(opaque);
  await offline.api.enqueue("/save", "field=offline");
  offline.navigator.onLine = false;
  await offline.api.flush();
  assert.deepEqual(offline.calls, []);
  offline.navigator.onLine = true;
  await offline.api.flush();
  assert.deepEqual(offline.calls, ["field=offline"]);
}

async function overlappingTabs(storage) {
  const first = browser(false, storage);
  const second = browser(false, storage);
  const gate = deferred();
  const started = deferred();
  await first.api.enqueue("/a", "field=a1", {}, "a");
  await first.api.enqueue("/b", "field=b1", {}, "b");
  first.fetch((url, opts) => {
    if (opts.body !== "field=a1") return Promise.resolve({ ok: true });
    started.resolve();
    return gate.promise;
  });
  const firstFlush = first.api.flush();
  await started.promise;
  const secondFlush = second.api.flush();
  await second.api.enqueue("/b", "field=b2", {}, "b");
  assert.deepEqual(second.calls, [], "the second tab waits for the active replay");
  gate.resolve({ ok: true });
  await Promise.all([firstFlush, secondFlush]);
  assert.deepEqual(first.calls, ["field=a1"], "the first tab skips the replaced entry");
  assert.deepEqual(second.calls, ["field=b2"], "the second tab sends only the newer edit");
  assert.deepEqual(first.queue(), []);
}

async function retriesUncoveredFields() {
  const b = browser(false);
  const form = { "hx-post": "/save", "data-autosave-id": "response-a:screen-1" };
  await b.failedAutosave(form, { __present: ["name", "masked"], name: "Old", masked: "edited" });
  await b.failedAutosave(form, { __present: ["name", "masked"], name: "New" });

  const saved = { name: "Original", masked: "original" };
  let first = true;
  b.fetch(async (url, { body }) => {
    if (first) {
      first = false;
      return { ok: false };
    }
    const posted = new URLSearchParams(body);
    for (const field of Object.keys(saved)) {
      if (posted.has(field)) saved[field] = posted.get(field);
    }
    return { ok: true };
  });
  await b.api.flush();
  assert.deepEqual(saved, { name: "New", masked: "original" });
  await b.api.flush();
  assert.deepEqual(saved, { name: "New", masked: "edited" });
  assert.deepEqual(b.queue(), []);

  const covered = browser(false);
  await covered.failedAutosave(form, { name: "Old" });
  await covered.failedAutosave(form, { name: "New", masked: "edited" });
  covered.fetch(async (url, { body }) => ({ ok: body.includes("masked=edited") }));
  await covered.api.flush();
  assert.deepEqual(covered.queue(), [], "the successful superset covers the rejected save");

  const repeating = browser(false);
  const childFields = ["children", "children[0].name", "children[0].masked"];
  await repeating.failedAutosave(form, {
    __present: childFields, "children[0].__row": "one", "children[0].name": "Old", "children[0].masked": "edited",
  });
  await repeating.failedAutosave(form, {
    __present: childFields, "children[0].__row": "one", "children[0].name": "New",
  });
  repeating.fetch(async (url, { body }) => ({ ok: !body.includes("masked=edited") }));
  await repeating.api.flush();
  assert.ok(repeating.queue().some(({ body }) => body.includes("masked=edited")), "the row marker leaves the masked edit pending");
  repeating.fetch(async () => ({ ok: true }));
  await repeating.api.flush();
  assert.deepEqual(repeating.calls.slice(2), repeating.calls.slice(0, 2));
  assert.deepEqual(repeating.queue(), []);
}

async function sharedFormTemplate() {
  const b = browser(false);
  const form = { "hx-post": "/save", "data-autosave": "1", id: "intake-screen" };
  await b.failedAutosave(form, { response_id: "a", name: "Alex" });
  await b.failedAutosave(form, { response_id: "b", name: "Bailey" });
  await b.failedAutosave(form, { response_id: "a", name: "Avery" });
  await b.failedAutosave(form, { record: "c", name: "Cameron" });
  await b.failedAutosave(form, { record: "d", name: "Dana" });
  await b.api.flush();
  assert.deepEqual(b.calls, [
    "response_id=b&name=Bailey&csrf=csrf", "response_id=a&name=Avery&csrf=csrf",
    "record=c&name=Cameron&csrf=csrf", "record=d&name=Dana&csrf=csrf",
  ]);
}

async function failedLockBackend() {
  for (const indexedDB of [undefined, { open() {
    const request = { error: new Error("IndexedDB unavailable") };
    setImmediate(() => request.onerror());
    return request;
  } }]) {
    const storage = { values: new Map(), indexedDB };
    const b = browser(false, storage);
    const otherTab = browser(false, storage);
    const form = { "hx-post": "/save", "data-autosave-id": "response-a:screen-1" };
    await Promise.all([
      b.failedAutosave(form, { name: "Alex" }),
      otherTab.failedAutosave(form, { masked: "edited" }),
    ]);
    const reloaded = browser(false, storage);
    await reloaded.api.flush();
    assert.deepEqual(reloaded.calls.sort(), ["masked=edited&csrf=csrf", "name=Alex&csrf=csrf"]);
    assert.deepEqual(reloaded.queue(), []);
  }

  const storage = storageWithIndexedDB();
  const open = storage.indexedDB.open;
  let attempts = 0;
  storage.indexedDB.open = (name) => {
    if (attempts++ > 0) return open(name);
    const request = {};
    setImmediate(() => request.onblocked());
    return request;
  };
  const recovering = browser(false, storage);
  await recovering.api.enqueue("/save", "field=queued");
  await recovering.api.flush();
  assert.equal(attempts, 2, "a failed open is retried on the same page");
  assert.deepEqual(recovering.calls, ["field=queued"]);
  assert.deepEqual(recovering.queue(), []);
}

async function main() {
  const review = await Promise.allSettled([retriesUncoveredFields(), sharedFormTemplate(), failedLockBackend()]);
  const failures = review.filter((result) => result.status === "rejected");
  if (failures.length) throw new AggregateError(failures.map((result) => result.reason));
  await checks(false);
  await checks(true);
  await overlappingTabs(sharedStorage());
  await overlappingTabs(storageWithIndexedDB());
  // Existing localStorage entries without IDs are upgraded before awaiting.
  const legacy = browser(false);
  legacy.seed([{ url: "/save", body: "field=legacy", headers: {}, at: 1 }]);
  const gate = deferred();
  const started = deferred();
  legacy.fetch(() => { started.resolve(); return gate.promise; });
  const pending = legacy.api.flush();
  await started.promise;
  assert.ok(legacy.queue()[0].id);
  await legacy.api.enqueue("/save", "field=new");
  gate.resolve({ ok: true });
  await pending;
  assert.deepEqual(legacy.queue().map((item) => item.body), ["field=new"]);
  // Migration preserves each unidentified save and combines identified copies.
  const dupes = browser(false);
  dupes.seed([
    { url: "/save", body: "response_id=a&field=first", at: 1 },
    { url: "/save", body: "response_id=b&field=second", at: 2 },
    { url: "/save", body: "field=old", formId: ["response-c", "screen"], at: 3 },
    { url: "/other", body: "field=other", formId: ["response-c", "screen"], at: 4 },
    { url: "/save", body: "field=last", formId: ["response-c", "screen"], at: 5 },
    { url: "/save", body: "response_id=d&field=first", formId: ["", "screen"], at: 6 },
    { url: "/save", body: "response_id=e&field=second", formId: ["", "screen"], at: 7 },
  ]);
  await dupes.api.flush();
  assert.deepEqual(dupes.calls, [
    "response_id=a&field=first", "response_id=b&field=second", "field=other", "field=last",
    "response_id=d&field=first", "response_id=e&field=second",
  ]);
  // JSON bodies can be partial patches, so each one stays queued and replays in order,
  // in new queues and in legacy ones.
  const json = { "Content-Type": "application/json" };
  const partial = browser(false);
  await partial.api.enqueue("/save", '{"field":"name","value":"Avery"}', json, "response-a");
  await partial.api.enqueue("/save", '{"field":"email","value":"a@example.com"}', json, "response-a");
  await partial.api.enqueue("/save", "field=whole-1", {}, "response-a");
  await partial.api.enqueue("/save", "field=whole-2", {}, "response-a");
  assert.deepEqual(partial.queue().map((item) => item.body),
    ['{"field":"name","value":"Avery"}', '{"field":"email","value":"a@example.com"}', "field=whole-2"]);
  await partial.api.flush();
  assert.deepEqual(partial.calls,
    ['{"field":"name","value":"Avery"}', '{"field":"email","value":"a@example.com"}', "field=whole-2"]);
  const jsonRetry = browser(false);
  const olderPatch = '{"field":"name","value":"name=Old"}';
  const newerPatch = '{"field":"name","value":"name=New"}';
  await jsonRetry.api.enqueue("/save", olderPatch, { "CONTENT-TYPE": "application/json" }, "response-a");
  await jsonRetry.api.enqueue("/save", newerPatch, { "CONTENT-TYPE": "application/json" }, "response-a");
  jsonRetry.fetch(async (url, { body }) => ({ ok: body === newerPatch }));
  await jsonRetry.api.flush();
  jsonRetry.fetch(async () => ({ ok: true }));
  await jsonRetry.api.flush();
  assert.deepEqual(jsonRetry.calls, [olderPatch, newerPatch, olderPatch, newerPatch]);
  assert.deepEqual(jsonRetry.queue(), []);
  const legacyJSON = browser(false);
  legacyJSON.seed([
    { url: "/save", body: "p1", headers: json, at: 1 },
    { url: "/save", body: "p2", headers: json, at: 2 },
  ]);
  await legacyJSON.api.flush();
  assert.deepEqual(legacyJSON.calls, ["p1", "p2"]);
  console.log("offline_queue_test.js: ok (shared replay and opaque-origin fallback)");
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
