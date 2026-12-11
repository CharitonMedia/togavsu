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
            close() {},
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
    getItem(key) { if (opaque) throw new Error("SecurityError"); storage.read?.(key); return storage.values.get(key) ?? null; },
    setItem(key, value) { if (opaque) throw new Error("SecurityError"); storage.write?.(key, value); storage.values.set(key, value); },
    removeItem(key) { storage.remove?.(key); storage.values.delete(key); },
  };
  const on = (type, fn) => { listeners[type] = fn; };
  const events = [];
  const forms = [];
  const window = {
    addEventListener: on, indexedDB: storage.indexedDB,
    htmx: { trigger: (elt, type, detail) => events.push({ elt, type, detail }) },
  };
  const document = {
    baseURI: storage.baseURI || "https://forms.example.test/client",
    body: {},
    addEventListener: on,
    querySelector: () => ({ value: "csrf" }),
    querySelectorAll: () => forms,
  };
  const calls = [];
  const liveCalls = [];
  let fetchImpl = async () => ({ ok: true });
  const navigator = { onLine: true, locks: storage.locks };
  vm.runInNewContext(js, { window, document, localStorage, navigator, URL, URLSearchParams, Event,
    Date: { now: storage.now || Date.now },
    fetch(url, options) {
      calls.push(options.body);
      return fetchImpl(url, options);
    },
  });
  const api = window.TogavsuFormsOffline;
  return {
    api, storage, listeners, calls, liveCalls, navigator, events,
    form(attrs, controls = {}) {
      return {
        tagName: "FORM",
        getAttribute: (name) => attrs[name] ?? null,
        querySelector: (query) => query in controls ? controls[query] : query === "input[name=csrf]" ? { value: "csrf" } : null,
        querySelectorAll: (query) => controls[query] || [],
      };
    },
    showForm(attrs, controls) {
      const elt = this.form(attrs, controls);
      forms.push(elt);
      return elt;
    },
    configureRequest(attrs, parameters, controls) {
      const elt = this.form(attrs, controls);
      const requestConfig = { elt, parameters, headers: {} };
      listeners["htmx:configRequest"]({ detail: requestConfig });
      return requestConfig;
    },
    sendRequest(requestConfig, transmit = async () => 204) {
      const xhr = Object.assign(new EventTarget(), {
        readyState: 1,
        status: 0,
        abort() { this.readyState = 0; },
        send(body) {
          liveCalls.push(body);
          Promise.resolve(transmit(body)).then((status) => {
            this.readyState = 4;
            this.status = status;
            this.dispatchEvent(new Event("loadend"));
          });
        },
      });
      listeners["htmx:beforeSend"]({ detail: { xhr, requestConfig } });
      const body = new URLSearchParams();
      for (const [name, parameter] of Object.entries(requestConfig.parameters)) {
        for (const value of [].concat(parameter)) body.append(name, value);
      }
      return xhr.send(body.toString());
    },
    async failedAutosave(attrs, parameters, controls) {
      navigator.onLine = false;
      try { await this.sendRequest(this.configureRequest(attrs, parameters, controls)); }
      finally { navigator.onLine = true; }
    },
    fetch(fn) { fetchImpl = fn; },
    queue() {
      const items = JSON.parse(storage.values.get(api.key) || "[]");
      for (const [key, value] of storage.values) {
        if (key.startsWith(`togavsu-forms:entry:${JSON.stringify(api.key)}:`) && value !== "null") items.push(JSON.parse(value));
      }
      return items.filter(({ heldStatus }) => !heldStatus).sort((a, b) => a.at - b.at);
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
  const differentResponses = ["name=Avery&csrf=csrf", "name=Bailey&csrf=csrf", "name=Alex&csrf=csrf"];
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

  // A retryable response or network error keeps the head ahead of every other draft.
  for (const failure of [
    async () => ({ ok: false, status: 503 }),
    async () => ({ ok: false, status: 408 }),
    async () => ({ ok: false, status: 425 }),
    async () => ({ ok: false, status: 429 }),
    async () => { throw new Error("offline"); },
  ]) {
    const f = browser(opaque);
    await f.api.enqueue("/save", "field=retry", {}, "response-a");
    await f.api.enqueue("/save", "other=edit", {}, "response-b");
    f.fetch(failure);
    await f.api.flush();
    assert.deepEqual(f.calls, ["field=retry"]);
    assert.equal((await f.api.heldDrafts()).length, 0);
    await f.api.enqueue("/save", "field=new", {}, "response-a");
    if (!opaque) assert.deepEqual(f.queue().map((item) => item.body), ["field=retry", "other=edit", "field=new"]);
    f.fetch(async () => ({ ok: true }));
    await f.api.flush();
    assert.deepEqual(f.calls, ["field=retry", "field=retry", "other=edit", "field=new"]);
    if (!opaque) assert.deepEqual(f.queue(), []);
  }

  // Replaying an older row save before a removal keeps the row removed.
  const r = browser(opaque);
  const row = "__present=kids&kids%5B0%5D.__row=one&kids%5B0%5D.name=Alex";
  const removed = "__present=kids";
  await r.api.enqueue("/save", row, {}, "response-a");
  await r.api.enqueue("/save", row, {}, "response-b");
  await r.api.enqueue("/save", removed, {}, "response-a");
  r.fetch(async () => ({ ok: false, status: 503 }));
  await r.api.flush();
  assert.deepEqual(r.calls, [row]);
  r.fetch(async () => ({ ok: true }));
  await r.api.flush();
  assert.deepEqual(r.calls, [row, row, row, removed]);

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
  assert.equal(request._togavsuURL, undefined);
  await upload.sendRequest(request, async () => 0);
  await upload.api.flush();
  assert.deepEqual(upload.calls, []);

  // DOMContentLoaded and repeated online events share the queue's replay, then
  // coalesce into one more pass. Both online callers await that pass too.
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
  await c.api.enqueue("/save", "field=A", {}, "response-a");
  const loading = c.listeners.DOMContentLoaded();
  await startedA.promise;
  await c.api.enqueue("/save", "field=B", {}, "response-a");
  const online = c.listeners.online();
  const again = c.listeners.online();
  await new Promise(setImmediate);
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
  storage.now = () => 1000;
  const first = browser(false, storage);
  const second = browser(false, storage);
  const gate = deferred();
  const started = deferred();
  const seen = [];
  function save(tab) {
    tab.fetch(async (url, { body }) => {
      seen.push(body);
      if (body === "masked=a1") {
        started.resolve();
        await gate.promise;
      }
      return { ok: true };
    });
  }
  save(first);
  save(second);
  await first.api.enqueue("/save", "masked=a1", {}, "a");
  await second.api.enqueue("/save", "field=b1", {}, "b");
  const firstFlush = first.api.flush();
  await started.promise;
  await second.api.enqueue("/save", "field=b2");
  const secondFlush = second.api.flush();
  await new Promise(setImmediate);
  try {
    assert.deepEqual(seen, ["masked=a1"], "both tabs wait for the oldest active draft");
    assert.deepEqual(first.queue().map(({ body }) => body), ["masked=a1", "field=b1", "field=b2"]);
  } finally { gate.resolve(); }
  await Promise.all([firstFlush, secondFlush]);
  assert.deepEqual(seen, ["masked=a1", "field=b1", "field=b2"], "both tabs share one creation order");
  assert.deepEqual(first.queue(), []);
}

async function identifiedAndUnidentifiedReplayInOrder(opaque) {
  const b = browser(opaque);
  const old = deferred();
  const newer = deferred();
  const started = deferred();
  const nextStarted = deferred();
  let saved;
  b.fetch(async (url, { body }) => {
    if (body === "name=Old") {
      started.resolve();
      await old.promise;
    } else {
      nextStarted.resolve();
      if (!opaque) assert.deepEqual(b.queue().map(({ body }) => body), ["name=New"]);
      await newer.promise;
    }
    saved = body;
    return { ok: true };
  });
  await b.api.enqueue("/save", "name=Old", {}, "response-a");
  await b.api.enqueue("/save", "name=New");
  const replay = b.api.flush();
  await started.promise;
  // The newer response can finish first if the requests run in parallel.
  newer.resolve();
  await new Promise(setImmediate);
  try {
    assert.equal(saved, undefined);
    assert.deepEqual(b.calls, ["name=Old"]);
    if (!opaque) assert.deepEqual(b.queue().map(({ body }) => body), ["name=Old", "name=New"]);
  } finally { old.resolve(); }
  await nextStarted.promise;
  await replay;
  assert.equal(saved, "name=New");
  if (!opaque) assert.deepEqual(b.queue(), []);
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
  assert.deepEqual(saved, { name: "Original", masked: "original" });
  assert.equal(b.calls.length, 1, "a failed partial save holds later saves of the same response");
  await b.api.flush();
  assert.deepEqual(saved, { name: "New", masked: "edited" });
  assert.deepEqual(b.queue(), []);

  const covered = browser(false);
  await covered.failedAutosave(form, { name: "Old" });
  await covered.failedAutosave(form, { name: "New", masked: "edited" });
  covered.fetch(async (url, { body }) => ({ ok: body.includes("masked=edited"), status: 422 }));
  await covered.api.flush();
  assert.deepEqual(covered.queue(), []);
  assert.deepEqual(Array.from(await covered.api.heldDrafts(), ({ body }) => body), ["name=Old&csrf=csrf"]);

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
  assert.equal(repeating.calls.length, 3);
  assert.equal(repeating.calls[0], repeating.calls[1]);
  assert.ok(repeating.calls[2].includes(".name=New"));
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
    "response_id=a&name=Alex&csrf=csrf", "response_id=b&name=Bailey&csrf=csrf", "response_id=a&name=Avery&csrf=csrf",
    "record=c&name=Cameron&csrf=csrf", "record=d&name=Dana&csrf=csrf",
  ]);

  const conflict = browser(false);
  const shared = { ...form, "data-response-id": "a" };
  await conflict.failedAutosave(shared, { response_id: "b", name: "Bailey" });
  await conflict.failedAutosave(shared, { response_id: "c", name: "Cameron" });
  await conflict.api.flush();
  assert.deepEqual(conflict.calls, ["response_id=b&name=Bailey&csrf=csrf", "response_id=c&name=Cameron&csrf=csrf"]);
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
    if (!name.endsWith(":locks")) return open(name);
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

async function liveJoinsFailedReplay() {
  const storage = sharedStorage();
  storage.baseURI = "https://forms.example.test/client";
  const earlier = browser(false, storage);
  const live = browser(false, storage);
  const form = { "hx-post": "/save", "data-autosave-id": "response-a:screen-1" };
  const failed = earlier.configureRequest(form, { name: "Old", csrf: "form-csrf" });
  assert.equal(failed.headers["X-CSRF-Token"], "form-csrf");
  await earlier.sendRequest(failed, async () => 0);

  const sameEndpoint = { ...form, "hx-post": "https://forms.example.test/save" };
  live.fetch(async () => ({ ok: false, status: 503 }));
  await live.sendRequest(live.configureRequest(sameEndpoint, { name: "New", email: "new@example.com" }));
  assert.deepEqual(live.liveCalls, []);
  assert.deepEqual(live.queue().map(({ body }) => body), [
    "name=Old&csrf=form-csrf", "name=New&email=new%40example.com&csrf=csrf",
  ]);
  await live.api.flush();
  await earlier.api.flush();
  assert.deepEqual(earlier.calls, ["name=Old&csrf=form-csrf", "name=New&email=new%40example.com&csrf=csrf"]);
  assert.deepEqual(earlier.queue(), []);
}

async function rejectedLegacyDoesNotBlockLiveSave() {
  const b = browser(false);
  const legacy = { url: "/save", body: "response_id=old&csrf=expired", at: 1 };
  const invalid = { url: "https://[", body: "name=Invalid", at: 2 };
  b.seed([legacy, invalid]);
  b.fetch(async () => ({ ok: false, status: 403 }));
  await b.api.flush();
  const form = { "hx-post": "/save", "data-autosave": "1" };
  await b.sendRequest(b.configureRequest(form, { response_id: "new", name: "Avery" }));
  assert.deepEqual(b.liveCalls, ["response_id=new&name=Avery&csrf=csrf"]);
  assert.deepEqual(b.calls, [legacy.body]);
  assert.deepEqual(b.queue(), []);
  const held = await browser(false, b.storage).api.heldDrafts();
  assert.deepEqual(Array.from(held, ({ body, heldStatus }) => [body, heldStatus]), [
    [legacy.body, 403], [invalid.body, 400],
  ]);
}

async function staleCSRFAndHeldDrafts(opaque) {
  const b = browser(opaque);
  const form = { "hx-post": "/save", "data-autosave-id": "response-a" };
  b.showForm({ ...form, "data-autosave-id": "response-b" }, { "input[name=csrf]": { value: "other-token" } });
  const shown = b.showForm(form, { "input[name=csrf]": { value: "fresh" } });
  await b.failedAutosave(form, { name: "Old", removed: "bad value", csrf: "expired" });
  await b.failedAutosave(form, { name: "New", csrf: "expired" });
  b.storage.write = (key, value) => {
    if (key.startsWith("togavsu-forms:entry:") && value.length > b.storage.values.get(key).length) {
      throw new Error("QuotaExceededError");
    }
  };
  b.fetch(async (url, { body, headers }) => {
    const posted = new URLSearchParams(body);
    assert.equal(headers["X-CSRF-Token"], "fresh");
    assert.equal(posted.get("csrf"), "fresh");
    return posted.has("removed") ? { ok: false, status: 403 } : { ok: true };
  });
  await b.api.flush();
  assert.deepEqual(b.calls, ["name=Old&removed=bad+value&csrf=fresh", "name=New&csrf=fresh"]);
  assert.deepEqual(b.events.map(({ elt, type, detail }) => [elt, type, detail.xhr.status]), [[shown, "htmx:responseError", 403]]);
  const reopened = opaque ? b : browser(false, b.storage);
  const held = await reopened.api.heldDrafts();
  assert.equal(held.length, 1);
  assert.equal(held[0].body, "name=Old&removed=bad+value&csrf=expired");
  assert.equal(held[0].headers["X-CSRF-Token"], "expired");
  assert.equal(held[0].heldStatus, 403);
  await reopened.api.flush();
  assert.equal(b.calls.length, 2, "held drafts do not retry");
  if (!opaque) assert.deepEqual(reopened.calls, []);
  assert.deepEqual(reopened.queue(), []);
}

async function stalledReplayLetsOtherFormsQueue(storage, opaque = false) {
  const b = browser(opaque, storage);
  const other = opaque ? b : browser(false, storage);
  const stalled = deferred();
  const started = deferred();
  const seen = [];
  const stuck = "name=Stalled";
  await b.api.enqueue("/save", stuck, {}, "response-a");
  const fetch = async (url, { body }) => {
    seen.push(body);
    if (body === stuck) {
      started.resolve();
      await stalled.promise;
    }
    return { ok: true };
  };
  b.fetch(fetch);
  other.fetch(fetch);
  const replay = b.api.flush();
  await started.promise;

  const form = { "hx-post": "/save", "data-autosave-id": "response-b" };
  const sameForm = { ...form, "data-autosave-id": "response-a" };
  try {
    await other.sendRequest(other.configureRequest(sameForm, { name: "Next" }));
    await other.sendRequest(other.configureRequest(form, { name: "Avery" }));
    await b.api.enqueue("/save", "name=Ready", {}, "response-c");
    assert.deepEqual(other.liveCalls, []);
    assert.deepEqual(seen, [stuck]);
    if (!opaque) assert.equal(b.queue().length, 4);
  } finally { stalled.resolve(); }
  await Promise.all([replay, b.api.flush(), other.api.flush()]);
  assert.deepEqual(seen, [stuck, "name=Next&csrf=csrf", "name=Avery&csrf=csrf", "name=Ready"]);
  if (!opaque) assert.deepEqual(b.queue(), []);
}

async function liveBodyStaysInMemory() {
  const storage = sharedStorage();
  storage.now = () => 1000;
  const b = browser(false, storage);
  const other = browser(false, storage);
  other.fetch(async () => ({ ok: false, status: 503 }));
  const writes = [];
  storage.write = (key, value) => writes.push(value);
  const form = { "hx-post": "/save", "data-autosave-id": "response-a" };
  for (const status of [204, 503]) {
    const gate = deferred();
    const started = deferred();
    const save = b.sendRequest(b.configureRequest(form, { masked: "edited-online" }), () => {
      started.resolve();
      return gate.promise;
    });
    await started.promise;
    assert.ok(writes.every((value) => !value.includes("edited-online")), "the online masked edit stays in memory");
    assert.deepEqual(b.queue(), []);
    if (status === 503) {
      await other.sendRequest(other.configureRequest(form, { name: "Later edit" }));
      assert.equal(b.queue().length, 1, "another tab can capture a draft while the live body is in flight");
      assert.deepEqual(other.liveCalls, []);
      assert.deepEqual(other.calls, []);
    }
    gate.resolve(status);
    await save;
  }
  await other.api.flush();
  assert.ok(other.calls.every((body) => body === "masked=edited-online&csrf=csrf"));
  assert.deepEqual(b.queue().map(({ body }) => body), [
    "masked=edited-online&csrf=csrf", "name=Later+edit&csrf=csrf",
  ], "a failed live save keeps its place ahead of later edits");
  await b.api.flush();
  assert.deepEqual(b.calls, ["masked=edited-online&csrf=csrf", "name=Later+edit&csrf=csrf"]);
  assert.deepEqual(b.queue(), []);
}

async function customAutosaveMarkup() {
  const b = browser(false);
  const form = { "hx-post": "/save", "hx-include": "this" };
  const file = { name: "example.pdf" };
  const params = { response_id: "a", masked: "", document: file, upload: file, name: "Avery" };
  const controls = {
    "[data-autosave-masked='1']": [{ name: "masked", value: "" }],
    "input[type=file], input[type='file']": [{ name: "upload", getAttribute: () => "document" }],
  };
  for (const attrs of [
    { "hx-post": "/save" },
    { ...form, "hx-encoding": "multipart/form-data" },
    { ...form, "data-autosave-id": "a", "data-hx-encoding": "multipart/form-data" },
    { ...form, enctype: "multipart/form-data" },
  ]) {
    const request = b.configureRequest(attrs, { ...params }, controls);
    assert.deepEqual(request.parameters, params);
    assert.deepEqual(request.headers, {});
    assert.equal(request._togavsuURL, undefined);
    await b.sendRequest(request, async () => 503);
  }
  assert.deepEqual(b.queue(), []);
  const request = b.configureRequest(form, { ...params }, controls);
  assert.deepEqual(request.parameters, { response_id: "a", name: "Avery", csrf: "csrf" });
  assert.equal(request.headers["X-CSRF-Token"], "csrf");
  b.navigator.onLine = false;
  await b.sendRequest(request);
  b.navigator.onLine = true;
  await b.api.flush();
  assert.deepEqual(b.calls, ["response_id=a&name=Avery&csrf=csrf"]);
  assert.deepEqual(b.queue(), []);
}

async function liveAndReplayShareOrder(storage, startWithLive, fallback = storage) {
  const first = browser(false, storage);
  const second = browser(false, fallback);
  const form = { "hx-post": "/save", "data-autosave-id": "response-a:screen-1" };
  const gate = deferred();
  const started = deferred();
  const seen = [];
  function transmit(body) {
    seen.push(new URLSearchParams(body).get("name"));
    started.resolve();
    return gate.promise;
  }
  let firstSave;
  if (startWithLive) {
    firstSave = first.sendRequest(first.configureRequest(form, { name: "Old" }), transmit);
  } else {
    await first.failedAutosave(form, { name: "Old" });
    first.fetch(async (url, { body }) => ({ ok: await transmit(body) === 204 }));
    firstSave = first.api.flush();
  }
  await started.promise;
  second.fetch(async () => { seen.push("New"); return { ok: true }; });
  let secondSave;
  if (startWithLive) {
    await second.failedAutosave(form, { name: "New" });
    secondSave = second.api.flush();
  } else {
    secondSave = second.sendRequest(second.configureRequest(form, { name: "New" }), async () => {
      seen.push("New");
      return 204;
    });
  }
  // Let the second tab enqueue and request its turn while the first is at the server.
  await new Promise(setImmediate);
  try { assert.deepEqual(seen, ["Old"]); }
  finally { gate.resolve(204); }
  await Promise.all([firstSave, secondSave]);
  await second.api.flush();
  assert.deepEqual(seen, ["Old", "New"]);
  assert.deepEqual(second.queue(), []);
}

async function maskedUnknownClearStaysPending() {
  const form = { "hx-post": "/save", "data-autosave-id": "response-a:screen-1" };
  for (const name of ["masked", "kids[0].masked"]) {
    const b = browser(false);
    const row = name === "masked" ? {} : { "kids[0].__row": "one" };
    const marker = `${name}.__unknown`;
    const old = { ...row, __present: name, [marker]: ["0", "1"] };
    await b.failedAutosave(form, old);
    await b.failedAutosave(form, { ...row, __present: name, [marker]: "0" });
    assert.equal(b.queue().length, 2, "unchecking does not replace the older clear at enqueue");
    const state = { value: "original", unknown: false };
    b.fetch(async () => ({ ok: false }));
    await b.api.flush();
    assert.equal(b.calls.length, 1, "a failed clear must stay ahead of the blank save");
    assert.equal(b.queue().length, 2);
    b.fetch(async (url, { body }) => {
      const values = new URLSearchParams(body);
      state.unknown = values.getAll(marker).at(-1) === "1";
      if (state.unknown) state.value = "";
      return { ok: true };
    });
    await b.api.flush();
    assert.deepEqual(state, { value: "", unknown: false });
    assert.deepEqual(b.queue(), []);

    for (const value of ["replacement", "__clear__"]) {
      const covered = browser(false);
      await covered.failedAutosave(form, old);
      covered.fetch(async () => ({ ok: false, status: 503 }));
      await covered.sendRequest(covered.configureRequest(form, { ...row, [marker]: "0", [name]: value }));
      assert.deepEqual(covered.liveCalls, []);
      assert.equal(covered.queue().length, 2, "a newer masked value leaves the older edit in place");
      await covered.api.flush();
      covered.fetch(async () => ({ ok: true }));
      await covered.api.flush();
      assert.deepEqual(covered.queue(), []);
    }
  }
}

async function legacyReplaysAtQuota() {
  const storage = sharedStorage();
  const b = browser(false, storage);
  const entry = { url: "/save", body: "field=legacy", at: 1 };
  b.seed([entry, entry, { ...entry, body: "field=last" }]);
  let quotaErrors = 0;
  storage.write = (key, value) => {
    if (value.length > (storage.values.get(key) || "").length) {
      quotaErrors++;
      throw new Error("QuotaExceededError");
    }
  };
  await b.api.flush();
  assert.ok(quotaErrors > 0);
  assert.deepEqual(b.calls, ["field=legacy", "field=legacy", "field=last"]);
  assert.deepEqual(b.queue(), []);
  await browser(false, storage).api.flush();
}

async function recoversAfterStorageFailure() {
  const storage = sharedStorage();
  storage.now = () => 1000;
  const b = browser(false, storage);
  const headers = { "Content-Type": "application/json" };
  await b.api.enqueue("/save", "name=Old", headers, "response-a");
  storage.read = () => { throw new Error("storage unavailable"); };
  await b.api.enqueue("/save", "name=New", headers, "response-a");
  await b.api.flush();
  assert.deepEqual(b.calls, [], "an unreadable older save cannot be bypassed");
  delete storage.read;
  const oldKey = Array.from(storage.values.keys()).find((key) => key.startsWith("togavsu-forms:entry:"));
  storage.read = (key) => {
    if (key === oldKey) throw new Error("storage temporarily unavailable");
  };
  await b.api.flush();
  assert.deepEqual(b.calls, [], "a read failure during replay cannot let a newer save pass");
  delete storage.read;
  storage.remove = () => { throw new Error("storage unavailable"); };
  storage.write = () => { throw new Error("storage unavailable"); };
  await b.api.flush();
  await b.api.flush();
  assert.deepEqual(b.calls, ["name=Old"], "failed cleanup leaves the newer edit pending and does not resend the completed save");
  delete storage.write;
  await b.api.flush();
  assert.deepEqual(b.calls, ["name=Old", "name=New"], "the newer edit goes through when the older copy can be retired");
  const reloaded = browser(false, storage);
  await reloaded.api.flush();
  assert.deepEqual(reloaded.calls, [], "a shorter record can retire a save when removal fails");
  assert.deepEqual(b.queue(), []);
}

async function repeatingRowRemovalReplaysInOrder() {
  const form = { "hx-post": "/save", "data-autosave-id": "response-a:screen-1" };
  const previous = {
    __present: "kids", "kids[0].__row": "one", "kids[0].name": "One", "kids[0].masked": "edited",
    "kids[1].__row": "two", "kids[1].name": "Two",
  };
  const removed = { __present: "kids", "kids[0].__row": "two", "kids[0].name": "New" };
  const b = browser(false);
  await b.failedAutosave(form, previous);
  b.fetch(async () => ({ ok: false }));
  await b.sendRequest(b.configureRequest(form, removed));
  assert.deepEqual(b.liveCalls, []);
  assert.equal(b.queue().length, 2, "removing a row leaves the earlier draft in place");
  await b.api.flush();
  b.fetch(async () => ({ ok: true }));
  await b.api.flush();
  assert.deepEqual(b.queue(), []);
  assert.equal(new URLSearchParams(b.calls.at(-1)).get("kids[0].__row"), "two");

  const c = browser(false);
  await c.failedAutosave(form, removed);
  c.fetch(async () => ({ ok: false }));
  await c.sendRequest(c.configureRequest(form, previous));
  assert.deepEqual(c.liveCalls, [], "adding a row cannot bypass an edit that may clear the earlier row values");
  assert.equal(c.queue().length, 2);
}

async function maskedRepeatingRowThroughHandler(url) {
  const b = browser(false);
  const form = { "hx-post": url, "data-autosave-id": "response-a" };
  const row = { __present: ["kids", "kids[0].masked"], "kids[0].__row": "one" };
  const post = (url, options) => fetch(url, { method: "POST", ...options });
  b.fetch(post);
  const clear = b.configureRequest(form, { ...row, "kids[0].masked": "__clear__" });
  await b.sendRequest(clear, async (body) => {
    const res = await post(url, { headers: { "Content-Type": "application/x-www-form-urlencoded" }, body });
    assert.equal(res.status, 400);
    return res.status;
  });
  assert.deepEqual(b.queue().map(({ body }) => body), b.liveCalls);
  const unknown = b.configureRequest(form, { ...row, "kids[0].masked.__unknown": ["0", "1"] });
  await b.sendRequest(unknown);
  await b.api.flush();
  assert.equal(b.liveCalls.length, 1, "the newer edit joined the queue");
  assert.equal(b.calls.length, 2);
  assert.equal(new URLSearchParams(b.calls[0]).get("kids[0].masked"), "__clear__");
  assert.equal(new URLSearchParams(b.calls[1]).getAll("kids[0].masked.__unknown").at(-1), "1");
  assert.deepEqual(b.queue(), []);
  assert.equal((await b.api.heldDrafts()).length, 0);
}

async function main() {
  if (process.argv[2]) {
    await maskedRepeatingRowThroughHandler(process.argv[2]);
    return;
  }
  const both = storageWithIndexedDB();
  both.locks = sharedStorage().locks;
  const fallback = { ...both, locks: { request: async () => { throw new Error("Web Locks unavailable"); } } };
  const review = await Promise.allSettled([
    retriesUncoveredFields(), sharedFormTemplate(), failedLockBackend(), liveJoinsFailedReplay(),
    rejectedLegacyDoesNotBlockLiveSave(), liveBodyStaysInMemory(), customAutosaveMarkup(),
    staleCSRFAndHeldDrafts(false), staleCSRFAndHeldDrafts(true),
    identifiedAndUnidentifiedReplayInOrder(false), identifiedAndUnidentifiedReplayInOrder(true),
    stalledReplayLetsOtherFormsQueue(sharedStorage()), stalledReplayLetsOtherFormsQueue(storageWithIndexedDB()),
    stalledReplayLetsOtherFormsQueue(sharedStorage(), true),
    maskedUnknownClearStaysPending(), legacyReplaysAtQuota(), recoversAfterStorageFailure(), repeatingRowRemovalReplaysInOrder(),
    liveAndReplayShareOrder(sharedStorage(), false), liveAndReplayShareOrder(sharedStorage(), true),
    liveAndReplayShareOrder(storageWithIndexedDB(), false), liveAndReplayShareOrder(storageWithIndexedDB(), true),
    liveAndReplayShareOrder(both, false, fallback),
  ]);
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
  // Migration preserves each save regardless of form identity.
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
    "response_id=a&field=first", "response_id=b&field=second", "field=old", "field=other", "field=last",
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
    ['{"field":"name","value":"Avery"}', '{"field":"email","value":"a@example.com"}', "field=whole-1", "field=whole-2"]);
  await partial.api.flush();
  assert.deepEqual(partial.calls,
    ['{"field":"name","value":"Avery"}', '{"field":"email","value":"a@example.com"}', "field=whole-1", "field=whole-2"]);
  const jsonRetry = browser(false);
  const olderPatch = '{"field":"name","value":"name=Old"}';
  const newerPatch = '{"field":"name","value":"name=New"}';
  await jsonRetry.api.enqueue("/save", olderPatch, { "CONTENT-TYPE": "application/json" }, "response-a");
  await jsonRetry.api.enqueue("/save", newerPatch, { "CONTENT-TYPE": "application/json" }, "response-a");
  jsonRetry.fetch(async (url, { body }) => ({ ok: body === newerPatch }));
  await jsonRetry.api.flush();
  jsonRetry.fetch(async () => ({ ok: true }));
  await jsonRetry.api.flush();
  assert.deepEqual(jsonRetry.calls, [olderPatch, olderPatch, newerPatch]);
  assert.deepEqual(jsonRetry.queue(), []);
  const legacyJSON = browser(false);
  legacyJSON.seed([
    { url: "/save", body: "p1", headers: json, at: 1 },
    { url: "/save", body: "p2", headers: json, at: 1 },
    { url: "/save", body: "p3", headers: json, at: 1 },
  ]);
  await legacyJSON.api.flush();
  assert.deepEqual(legacyJSON.calls, ["p1", "p2", "p3"], "legacy entries keep array order within a timestamp");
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
