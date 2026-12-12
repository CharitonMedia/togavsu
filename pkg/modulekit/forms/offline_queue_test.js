#!/usr/bin/env node
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { webcrypto: crypto } = require("node:crypto");

const source = fs.readFileSync(path.join(__dirname, "autosave.go"), "utf8");
const js = source.split("const OfflineQueueJS = `")[1].split("`\n\n// RepeatingJS")[0];

const saved = { status: 204, headers: new Headers({ "X-Togavsu-Autosave": "saved" }) };
const notSaved = { status: 204, headers: new Headers({ "X-Togavsu-Autosave": "not-saved" }) };
// Only the persisted/held copy has an empty credential field. On the wire,
// matching forms, a fresh credential provider, or this tab's memory restore it.
function storedBody(body) { return body.replace(/(^|&)csrf=[^&]*/g, "$1csrf="); }
function supplyFreshCSRF(tab, token = "csrf", path = "/save") {
  tab.credentials((url) => new URL(url).pathname === path ? {"X-CSRF-Token": token} : {});
}

const prepared = { status: 204, headers: new Headers({
  "X-Togavsu-Autosave": "not-saved", "X-Togavsu-Autosave-Revision": "1",
}) };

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
  const owners = new Map();
  storage.closeOwners = () => {
    for (const owner of owners.values()) owner.close();
  };
  storage.indexedDB = {
    deleteDatabase(name) {
      assert.ok(name.includes(":owner:"));
      const req = {};
      const closed = owners.get(name)?.closed ?? Promise.resolve();
      closed.then(() => setImmediate(() => req.onsuccess?.()));
      return req;
    },
    open(name) {
      const request = {};
      if (name.includes(":owner:")) {
        const closed = deferred();
        request.result = {
          closed: closed.promise,
          close() {
            owners.delete(name);
            closed.resolve();
          },
        };
        owners.set(name, request.result);
        setImmediate(() => request.onsuccess());
        return request;
      }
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
  const clock = storage.clock ??= { start: Date.now(), elapsed: 0 };
  const now = () => (storage.now?.() ?? clock.start) + clock.elapsed;
  const timers = new Map();
  const notifyStorage = (key) => {
    for (const listener of storage.tabs || []) {
      if (listener !== listeners) setImmediate(() => listener.storage({ key }));
    }
  };
  const localStorage = {
    get length() { return storage.values.size; },
    key(index) { return Array.from(storage.values.keys())[index] ?? null; },
    getItem(key) { if (opaque) throw new Error("SecurityError"); storage.read?.(key); return storage.values.get(key) ?? null; },
    setItem(key, value) {
      if (opaque) throw new Error("SecurityError");
      storage.write?.(key, value);
      if (storage.values.get(key) === value) return;
      storage.values.set(key, value);
      notifyStorage(key);
    },
    removeItem(key) {
      storage.remove?.(key);
      if (storage.values.delete(key)) notifyStorage(key);
    },
  };
  const on = (type, fn) => { listeners[type] = fn; };
  const events = [];
  const warnings = [];
  const forms = [];
  function storageNoticeTarget() {
    const notices = new Map();
    return {
      querySelector(selector) {
        return (selector ? notices.get(selector.slice(1, -1)) : notices.values().next().value) ?? null;
      },
      appendChild(child) {
        notices.set(child.attribute, child);
        child.remove = () => notices.delete(child.attribute);
      },
    };
  }
  const window = {
    addEventListener: on, indexedDB: storage.indexedDB, TOGAVSU_PUBLIC_CSRF: storage.pageToken,
    location: storage.location,
    htmx: { trigger: (elt, type, detail) => events.push({ elt, type, detail }) },
    setTimeout(fn, delay) { timers.set(fn, now() + delay); return fn; },
    clearTimeout(fn) { timers.delete(fn); },
  };
  const document = {
    baseURI: storage.baseURI || "https://forms.example.test/client",
    body: storageNoticeTarget(),
    addEventListener: on,
    querySelector: () => ({ value: "csrf" }),
    querySelectorAll: () => forms,
    createElement: () => ({ setAttribute(name) { if (name.startsWith("data-")) this.attribute = name; } }),
  };
  const calls = [];
  const liveCalls = [];
  const liveTransmissions = [];
  let fetchImpl = async (_url, { method }) => method === "GET" ? notSaved : saved;
  let prepareImpl = async () => prepared;
  const navigator = { onLine: true, locks: storage.locks };
  vm.runInNewContext(js, { window, document, console: { warn: (message) => warnings.push(message) }, localStorage, navigator, URL, URLSearchParams, Event, Headers, AbortController, crypto,
    Date: { now, parse: Date.parse },
    btoa,
    async fetch(url, options) {
      if (options.headers["X-Togavsu-Autosave-Prepare"]) return prepareImpl(url, options);
      if (options.method === "POST" && !new Headers(options.headers).has("X-Togavsu-Forms-Offline")) {
        assert.equal(options.redirect, "manual", "live autosave must not follow redirects");
        const pending = liveTransmissions.find((item) => item.body === options.body);
        assert.ok(pending, "live fetch has an originating HTMX request");
        liveCalls.push(options.body);
        const result = await pending.transmit(options.body, options.headers, options.signal);
        const response = typeof result === "number" ? { status: result } : result;
        return { headers:new Headers(), text:async () => { if (response.interrupted) throw new Error("lost body"); return ""; }, ...response };
      }
      calls.push(options.body);
      const response = await fetchImpl(url, options);
      return response.headers ? response : { headers: new Headers(), ...response };
    },
  });
  const realAPI = window.TogavsuFormsOffline;
  const api = { ...realAPI, enqueue(url, body, headers, formId, credentials, response = fixtureResponse(formId), memoryOnly) {
    return realAPI.enqueue(url, body, headers, formId, credentials, response, memoryOnly);
  } };
  function fixtureResponse(formId) {
    return (typeof formId === "string" ? formId.split(":")[0] : formId?.[0]) || "fixture-response";
  }
  storage.tabs?.push(listeners);
  return {
    api, storage, listeners, calls, liveCalls, navigator, events, warnings,
    bodyNotice: () => document.body.querySelector(),
    now,
    async advance(ms) {
      clock.elapsed += ms;
      for (const [run, at] of timers) {
        if (at > now()) continue;
        timers.delete(run);
        await run();
      }
    },
    form(attrs, controls = {}) {
      const target = storageNoticeTarget();
      return Object.assign(new EventTarget(), {
        tagName: "FORM",
        isConnected: true,
        getAttribute: (name) => name === "data-autosave-response" ?
          attrs[name] ?? attrs["data-response-id"] ?? controls["input[name=response_id]"]?.value ??
          fixtureResponse(attrs["data-autosave-id"]) : attrs[name] ?? null,
        querySelector(query) {
          if (query === "[data-autosave-storage-error]") return target.querySelector(query);
          return query in controls ? controls[query] : query === "input[name=csrf]" ? { value: "csrf" } : null;
        },
        appendChild: target.appendChild,
        querySelectorAll: (query) => controls[query] || [],
      });
    },
    showForm(attrs, controls) {
      const elt = this.form(attrs, controls);
      forms.push(elt);
      return elt;
    },
    removeForm(form) {
      forms.splice(forms.indexOf(form), 1);
      form.isConnected = false;
    },
    configureRequest(attrs, parameters, controls, headers = {}, options = {}) {
      const elt = this.form(attrs, controls);
      const requestConfig = { elt, parameters, headers, verb: "post", path: attrs["hx-post"], ...options };
      listeners["htmx:configRequest"]({ detail: requestConfig });
      return requestConfig;
    },
    sendRequest(requestConfig, transmit = async () => saved) {
      const xhr = Object.assign(new EventTarget(), {
        readyState: 1,
        status: 0,
        withCredentials: !!requestConfig.withCredentials,
        headers: { ...requestConfig.headers },
        setRequestHeader(name, value) { this.headers[name] = value; },
        getResponseHeader(name) { return this.responseHeaders?.get(name) ?? null; },
        abort() {
          this.readyState = 0;
          this.dispatchEvent(new Event("loadend"));
        },
        send(body) {
          liveCalls.push(body);
          Promise.resolve(transmit(body, this.headers)).then((result) => {
            if (this.readyState === 0) return;
            this.status = typeof result === "number" ? result : result.status;
            this.responseHeaders = result.headers;
            this.responseURL = result.url;
            if (result.interrupted) {
              this.readyState = 2;
              this.dispatchEvent(new Event("readystatechange"));
              this.status = 0;
              this.responseHeaders = null;
            }
            this.readyState = 4;
            this.dispatchEvent(new Event("readystatechange"));
            this.dispatchEvent(new Event("loadend"));
          });
        },
      });
      const event = { detail: { xhr, requestConfig } };
      listeners["htmx:beforeRequest"](event);
      listeners["htmx:beforeSend"](event);
      const body = new URLSearchParams();
      for (const [name, parameter] of Object.entries(requestConfig.parameters)) {
        for (const value of [].concat(parameter)) body.append(name, value);
      }
      const pending = { body:body.toString(), transmit };
      liveTransmissions.push(pending);
      return Promise.resolve(xhr.send(pending.body)).finally(() => {
        liveTransmissions.splice(liveTransmissions.indexOf(pending), 1);
      });
    },
    async failedAutosave(attrs, parameters, controls) {
      navigator.onLine = false;
      try { await this.sendRequest(this.configureRequest(attrs, parameters, controls)); }
      finally { navigator.onLine = true; }
    },
    fetch(fn) { fetchImpl = fn; },
    prepare(fn) { prepareImpl = fn; },
    credentials(fn) { window.TOGAVSU_FORMS_CREDENTIALS = fn; },
    records() {
      const items = [];
      for (const [key, value] of storage.values) {
        if (key.startsWith(`togavsu-forms:entry:${JSON.stringify(api.key)}:`) && value !== "null") items.push(JSON.parse(value));
      }
      return items.sort((a, b) => a.at - b.at);
    },
    queue() { return this.records().filter(({ body, heldStatus }) => body !== undefined && !heldStatus); },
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
  gate.resolve(saved);
  await first;
  if (!opaque) assert.deepEqual(b.queue().map((item) => item.body), ["field=B"]);
  b.fetch(async () => saved);
  await b.api.flush();
  await b.api.flush();
  assert.deepEqual(b.calls, ["field=A", "field=B"], "A removed, B preserved and replayed exactly once");

  // A hidden response value can differ even when the URL and field names match.
  const n = browser(opaque);
  const formWithoutID = { "hx-post": "/save", "data-autosave": "1" };
  await n.failedAutosave(formWithoutID, { response_id: "a", name: "Alex" });
  await n.failedAutosave(formWithoutID, { response_id: "b", name: "Avery" });
  const differentHiddenIDs = ["response_id=a&name=Alex&csrf=csrf", "response_id=b&name=Avery&csrf=csrf"];
  if (!opaque) assert.deepEqual(n.queue().map((item) => item.body), differentHiddenIDs.map(storedBody));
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
  if (!opaque) assert.deepEqual(h.queue().map((item) => item.body), differentResponses.map(storedBody));
  supplyFreshCSRF(h);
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

  // A retryable HTTP response keeps the head ahead of every other draft.
  for (const failure of [
    async () => ({ ok: false, status: 503 }),
    async () => ({ ok: false, status: 408 }),
    async () => ({ ok: false, status: 425 }),
    async () => ({ ok: false, status: 429 }),
  ]) {
    const f = browser(opaque);
    await f.api.enqueue("/save", "field=retry", {}, "response-a");
    await f.api.enqueue("/save", "other=edit", {}, "response-b");
    f.fetch((url, options) => options.method === "GET" ? notSaved : failure(url, options));
    await f.api.flush();
    assert.deepEqual(f.calls, ["field=retry"]);
    assert.equal((await f.api.heldDrafts()).length, 0);
    await f.api.enqueue("/save", "field=new", {}, "response-a");
    if (!opaque) assert.deepEqual(f.queue().map((item) => item.body), ["field=retry", "other=edit", "field=new"]);
    f.fetch(async () => saved);
    await f.advance(1000);
    assert.deepEqual(f.calls, ["field=retry", "field=retry", "other=edit", "field=new"]);
    if (!opaque) assert.deepEqual(f.queue(), []);
  }

  const dropped = browser(opaque);
  await dropped.api.enqueue("/save", "field=retry", {}, "response-a");
  await dropped.api.enqueue("/save", "other=edit", {}, "response-b");
  await dropped.api.enqueue("/save", "field=new", {}, "response-a");
  const seen = [];
  dropped.fetch(async (_url, { method, body }) => {
    seen.push(method === "GET" ? "check" : body);
    if (seen.length === 1) throw new Error("offline");
    return method === "GET" ? notSaved : saved;
  });
  await dropped.api.flush();
  assert.deepEqual(seen, ["field=retry", "other=edit"]);
  await dropped.advance(1000);
  assert.deepEqual(seen, ["field=retry", "other=edit", "check", "field=retry", "field=new"]);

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
  r.fetch(async () => saved);
  await r.advance(1000);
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
  gateA.resolve(saved);
  await startedB.promise;
  assert.deepEqual(c.calls, ["field=A", "field=B"]);
  gateB.resolve({ ok: false });
  await Promise.all([loading, online, again]);
  assert.equal(maximum, 1);
  assert.deepEqual(c.calls, ["field=A", "field=B"], "coalesced requests run only one follow-up pass");
  c.fetch(async () => saved);
  await c.advance(1000);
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
  duplicateGate.resolve(saved);
  await duplicateFlush;
  d.fetch(async () => saved);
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
      return saved;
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
  let lastBody;
  b.fetch(async (url, { body }) => {
    if (body === "name=Old") {
      started.resolve();
      await old.promise;
    } else {
      nextStarted.resolve();
      if (!opaque) assert.deepEqual(b.queue().map(({ body }) => body), ["name=New"]);
      await newer.promise;
    }
    lastBody = body;
    return saved;
  });
  await b.api.enqueue("/save", "name=Old", {}, "response-a");
  await b.api.enqueue("/save", "name=New");
  const replay = b.api.flush();
  await started.promise;
  // The newer response can finish first if the requests run in parallel.
  newer.resolve();
  await new Promise(setImmediate);
  try {
    assert.equal(lastBody, undefined);
    assert.deepEqual(b.calls, ["name=Old"]);
    if (!opaque) assert.deepEqual(b.queue().map(({ body }) => body), ["name=Old", "name=New"]);
  } finally { old.resolve(); }
  await nextStarted.promise;
  await replay;
  assert.equal(lastBody, "name=New");
  if (!opaque) assert.deepEqual(b.queue(), []);
}

async function retriesUncoveredFields() {
  const b = browser(false);
  const form = { "hx-post": "/save", "data-autosave-id": "response-a:screen-1" };
  await b.failedAutosave(form, { __present: ["name", "masked"], name: "Old", masked: "edited" });
  await b.failedAutosave(form, { __present: ["name", "masked"], name: "New" });

  const answers = { name: "Original", masked: "original" };
  let first = true;
  b.fetch(async (url, { body }) => {
    if (first) {
      first = false;
      return { ok: false };
    }
    const posted = new URLSearchParams(body);
    for (const field of Object.keys(answers)) {
      if (posted.has(field)) answers[field] = posted.get(field);
    }
    return saved;
  });
  await b.api.flush();
  assert.deepEqual(answers, { name: "Original", masked: "original" });
  assert.equal(b.calls.length, 1, "a failed partial save holds later saves of the same response");
  await b.advance(1000);
  assert.deepEqual(answers, { name: "New", masked: "edited" });
  assert.deepEqual(b.queue(), []);

  const covered = browser(false);
  await covered.failedAutosave(form, { name: "Old" });
  await covered.failedAutosave(form, { name: "New", masked: "edited" });
  covered.fetch(async (url, { body }) => body.includes("masked=edited") ? saved : { status: 422 });
  await covered.api.flush();
  assert.deepEqual(covered.queue(), []);
  assert.deepEqual(Array.from(await covered.api.heldDrafts(), ({ body }) => body), ["name=Old&csrf="]);

  const repeating = browser(false);
  const childFields = ["children", "children[0].name", "children[0].masked"];
  await repeating.failedAutosave(form, {
    __present: childFields, "children[0].__row": "one", "children[0].name": "Old", "children[0].masked": "edited",
  });
  await repeating.failedAutosave(form, {
    __present: childFields, "children[0].__row": "one", "children[0].name": "New",
  });
  repeating.fetch(async (url, { body }) => body.includes("masked=edited") ? { status: 503 } : saved);
  await repeating.api.flush();
  assert.ok(repeating.queue().some(({ body }) => body.includes("masked=edited")), "the row marker leaves the masked edit pending");
  repeating.fetch(async () => saved);
  await repeating.advance(1000);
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
    supplyFreshCSRF(reloaded);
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
    "name=Old&csrf=", "name=New&email=new%40example.com&csrf=",
  ]);
  await live.api.flush();
  supplyFreshCSRF(earlier);
  await earlier.advance(1000);
  assert.deepEqual(earlier.calls, [undefined, "name=Old&csrf=csrf", "name=New&email=new%40example.com&csrf=csrf"]);
  assert.deepEqual(earlier.queue(), []);
}

async function dropsOldFormatBeforeSaving() {
  const storage = sharedStorage();
  const b = browser(false, storage);
  b.seed([{ url: "/save", body: "name=Old", at: 1 }]);
  // The old array used the last available space.
  storage.write = () => {
    if (storage.values.has(b.api.key)) throw new Error("QuotaExceededError");
  };
  b.navigator.onLine = false;
  await b.listeners.DOMContentLoaded();
  assert.equal(storage.values.has(b.api.key), false);
  assert.deepEqual(b.warnings, ["Dropped 1 old-format autosave drafts."]);
  b.navigator.onLine = true;
  const form = { "hx-post": "/save", "data-autosave": "1" };
  await b.sendRequest(b.configureRequest(form, { name: "Avery" }));
  await b.api.flush();
  assert.deepEqual(b.liveCalls, ["name=Avery&csrf=csrf"]);
  assert.deepEqual(b.calls, []);
  assert.deepEqual(b.warnings, ["Dropped 1 old-format autosave drafts."]);
  assert.equal((await b.api.heldDrafts()).length, 0);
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
    return posted.has("removed") ? { ok: false, status: 403 } : saved;
  });
  await b.api.flush();
  assert.deepEqual(b.calls, ["name=Old&removed=bad+value&csrf=fresh", "name=New&csrf=fresh"]);
  assert.deepEqual(b.events.filter(({ type, detail }) => type === "htmx:responseError" && detail.xhr.status !== 507)
    .map(({ elt, type, detail }) => [elt, type, detail.xhr.status]), [[shown, "htmx:responseError", 403]]);
  const reopened = opaque ? b : browser(false, b.storage);
  const held = await reopened.api.heldDrafts();
  assert.equal(held.length, 1);
  assert.equal(held[0].body, "name=Old&removed=bad+value&csrf=");
  assert.equal(new Headers(held[0].headers).has("X-CSRF-Token"), false);
  assert.equal(held[0].heldStatus, 403);
  await reopened.api.flush();
  assert.equal(b.calls.length, 2, "held drafts do not retry");
  if (!opaque) assert.deepEqual(reopened.calls, []);
  assert.deepEqual(reopened.queue(), []);
}

async function onlyMatchingFormRefreshesToken() {
  for (const [draftID, shown, expected] of [
    [undefined, [{ "data-response-id": "b" }], "saved"],
    [["a", "screen-1"], [{ "data-response-id": "a", "data-form-id": "screen-2" }], "saved"],
    ["a:screen-1", [{ "data-autosave-id": "b:screen-1" }], "saved"],
    ["a:screen-1", [{ "data-autosave-id": "a:screen-1" }, { "data-autosave-id": "a:screen-1" }], "saved"],
    [["a", "screen-1"], [{ "data-response-id": "a", "data-form-id": "screen-1" }], "shown-token"],
  ]) {
    const storage = sharedStorage();
    storage.pageToken = "page-token";
    const b = browser(false, storage);
    for (const attrs of shown) {
      b.showForm({ "hx-post": "/save", "data-autosave": "1", ...attrs }, {
        "input[name=csrf]": { value: "shown-token" },
      });
    }
    await b.api.enqueue("/save", "response_id=a&csrf=saved", { "X-CSRF-Token": "saved" }, draftID);
    const tokens = [];
    b.fetch(async (url, { body, headers }) => {
      tokens.push([new URLSearchParams(body).get("csrf"), headers["X-CSRF-Token"]]);
      return saved;
    });
    await b.api.flush();
    assert.deepEqual(tokens, [[expected, expected]]);
  }
}

async function queuedResponseMustMatchBeforeRefreshingCredentials() {
  for (const pageResponse of ["response-a", "response-b"]) {
    const b = browser(false);
    const form = b.showForm({
      "hx-post": "/save", "data-autosave-id": "screen", "data-autosave-response": pageResponse,
    }, { "input[name=csrf]": { value: "page-csrf" } });
    const matching = pageResponse === "response-a";
    const credentials = [];
    b.credentials((_url, _id, matched) => {
      credentials.push(matched);
      return matched ? { "X-Togavsu-Context-Token": "page-context" } : {};
    });
    await b.api.enqueue("/save", "name=Queued&csrf=saved", { "X-CSRF-Token": "saved" }, "screen", [], "response-a");
    const requests = [];
    b.prepare(async (_url, options) => { requests.push(options); return prepared; });
    b.fetch(async (_url, options) => { requests.push(options); return saved; });
    await b.api.flush();
    assert.deepEqual(credentials, Array(2).fill(matching ? form : null));
    assert.deepEqual(requests.map(({ headers }) => headers["X-Togavsu-Context-Token"]),
      Array(2).fill(matching ? "page-context" : undefined));
    assert.equal(requests[1].headers["X-CSRF-Token"], matching ? "page-csrf" : "saved");
    assert.equal(new URLSearchParams(requests[1].body).get("csrf"), matching ? "page-csrf" : "saved");
  }
}

async function credentialRefreshChecksFormAfterPreparation() {
  const b = browser(false);
  const attrs = {
    "hx-post": "/save", "data-autosave-id": "screen", "data-autosave-response": "response-a",
  };
  const form = b.showForm(attrs, { "input[name=csrf]": { value: "page-csrf" } });
  const seen = [];
  b.credentials((_url, _id, candidate) => {
    seen.push(candidate);
    return candidate ? { "X-Togavsu-Context-Token": attrs["data-autosave-response"] } : {};
  });
  await b.api.enqueue("/save", "name=Queued&csrf=saved", { "X-CSRF-Token": "saved" }, "screen", [], "response-a");
  b.prepare(async () => {
    attrs["data-autosave-response"] = "response-b";
    return prepared;
  });
  const sends = [];
  b.fetch(async (_url, options) => {
    sends.push(options);
    return options.method === "POST" ? { status: 204 } : saved;
  });
  await b.api.flush();
  assert.deepEqual(seen, [form, null, null]);
  assert.deepEqual(sends.map(({ method, headers }) => [method, headers["X-Togavsu-Context-Token"]]),
    [["POST", undefined], ["GET", undefined]]);
  assert.equal(sends[0].headers["X-CSRF-Token"], "saved");
  assert.deepEqual(b.queue(), []);
}

async function queuedHTMXUsesOnlyACurrentUniqueForm() {
  for (const duplicates of [false, true]) {
    const b = browser(false);
    const attrs = { "hx-post": "/save", "data-autosave-id": "response:screen" };
    const old = b.showForm(attrs, { "input[name=csrf]": { value: "expired" } });
    const started = deferred();
    const finish = deferred();
    b.fetch(async (_url, { body }) => {
      if (body === "name=First") {
        started.resolve();
        await finish.promise;
      }
      return saved;
    });
    await b.api.enqueue("/save", "name=First", {}, "response:screen");
    const replay = b.api.flush();
    await started.promise;
    const request = b.configureRequest(attrs, { name: "Second", csrf: "expired" }, {},
      { "X-CSRF-Token": "expired" }, { elt: old });
    await b.sendRequest(request);
    b.removeForm(old);
    const current = b.showForm(attrs, { "input[name=csrf]": { value: "current" } });
    if (duplicates) b.showForm(attrs, { "input[name=csrf]": { value: "another" } });
    const matched = [];
    b.credentials((_url, _id, form) => { matched.push(form); });
    const token = duplicates ? "expired" : "current";
    const posts = [];
    b.fetch(async (_url, { headers, body }) => {
      posts.push([headers["X-CSRF-Token"], new URLSearchParams(body).get("csrf")]);
      return saved;
    });
    finish.resolve();
    await replay;
    await b.api.flush();
    assert.deepEqual(posts, [[token, token]]);
    assert.deepEqual(matched, Array(2).fill(duplicates ? null : current));
  }
}

async function credentialsCannotOverrideOfflineMarker() {
  const b = browser(false);
  b.credentials(() => ({
    "X-Togavsu-Forms-Offline": "0",
    "x-togavsu-forms-OFFLINE": "false",
    "X-Togavsu-Forms-Offline-URI-AutoEncoded": "true",
    "X-Module-Credential": "current",
  }));
  await b.api.enqueue("/save", "name=Draft", { "x-togavsu-forms-offline": "stored" }, "response:screen");
  const posts = [];
  b.fetch(async (_url, { headers }) => {
    posts.push(Array.from(new Headers(headers)).filter(([name]) =>
      name.startsWith("x-togavsu-forms-offline") || name === "x-module-credential"));
    return saved;
  });
  await b.api.flush();
  assert.deepEqual(posts, [[["x-module-credential", "current"], ["x-togavsu-forms-offline", "1"]]]);
}

async function csrfRefreshPrefersFormHeaders() {
  for (const [declaration, hidden, page, expected] of [
    ['{"x-cSrF-ToKeN":"from-header"}', "from-hidden", "from-page", "from-header"],
    ['{"Other":"unrelated"}', "from-hidden", "from-page", "from-hidden"],
    [null, "", "from-page", "from-page"],
    [null, "", "", "saved"],
  ]) {
    const storage = sharedStorage();
    storage.pageToken = page;
    const b = browser(false, storage);
    b.showForm({ "hx-post": "/save", "data-autosave-id": "a", "hx-headers": declaration }, {
      "input[name=csrf]": { value: hidden },
    });
    await b.api.enqueue("/save", "name=queued&csrf=saved", { "X-CSRF-Token": "saved" }, "a");
    b.fetch(async (url, { body, headers }) => {
      assert.equal(headers["X-CSRF-Token"], expected);
      assert.equal(new URLSearchParams(body).get("csrf"), expected);
      return saved;
    });
    await b.api.flush();
    assert.deepEqual(b.queue(), []);
  }
}

async function waitingSaveKeepsRequestHeaders(storage = sharedStorage()) {
  const b = browser(false, storage);
  const form = { "hx-post": "/save", "data-autosave-id": "a" };
  await b.api.enqueue("/save", "name=Old");
  const gate = deferred();
  const started = deferred();
  const replayedHeaders = [];
  const headers = {
    "If-Match": '"revision-1"', "If-Unmodified-Since": "Fri, 11 Dec 2026 11:00:00 GMT",
    "X-CSRF-Token": "saved", "HX-Request": "true", "HX-Trigger": "save-a", "X-Module-Route": "intake",
  };
  const credentials = { "X-Togavsu-Public-Step": "test-step", "X-Togavsu-Context-Token": "test-context" };
  b.fetch(async (url, options) => {
    if (options.body === "name=Old") {
      started.resolve();
      await gate.promise;
    } else {
      replayedHeaders.push(options.headers);
      if (replayedHeaders.length === 1) return { status: 503 };
    }
    return saved;
  });
  const replay = b.api.flush();
  await started.promise;
  try {
    const browserHeaders = { "Content-Length": "20", Cookie: "browser-cookie", Origin: "null", "Sec-Fetch-Mode": "cors" };
    const request = b.configureRequest(form, { name: "New" }, {}, {
      ...headers, ...credentials, ...browserHeaders, "HX-Target": "panel-\u627f",
      "X-Togavsu-Forms-Offline": "0", "x-togavsu-FORMS-offline": "0",
    }, {
      path: "https://forms.example.test/save#form",
    });
    await b.sendRequest(request, () => assert.fail("a queued request must use fetch"));
    assert.deepEqual(b.liveCalls, []);
    const storedNames = Object.keys(b.queue().at(-1).headers).map((name) => name.toLowerCase());
    for (const name of Object.keys(credentials)) assert.equal(storedNames.includes(name.toLowerCase()), false);
  } finally { gate.resolve(); }
  await replay;
  await b.api.flush();
  assert.deepEqual(b.liveCalls, []);
  assert.deepEqual(b.calls, ["name=Old", "name=New&csrf=csrf"]);
  for (const [name, value] of Object.entries(credentials)) assert.equal(replayedHeaders[0][name], value);
  assert.equal(replayedHeaders[0]["If-Match"], headers["If-Match"]);
  await b.advance(1000);
  assert.equal(b.calls.length, 3);
  const retry = replayedHeaders[1];
  for (const [name, value] of Object.entries(headers)) assert.equal(retry[name], value, name);
  for (const name of ["Content-Length", "Cookie", "Origin", "Sec-Fetch-Mode", ...Object.keys(credentials)]) {
    assert.equal(retry[name], undefined, name);
  }
  assert.equal(retry["HX-Target"], "panel-%E6%89%BF");
  assert.equal(retry["HX-Target-URI-AutoEncoded"], "true");
  assert.equal(retry["X-Togavsu-Forms-Offline"], "1");
  assert.deepEqual(Object.keys(retry).filter((name) => name.toLowerCase() === "x-togavsu-forms-offline"), [
    "X-Togavsu-Forms-Offline",
  ]);
  assert.deepEqual(b.queue(), []);
}

async function opaqueDraftShowsStorageFailure() {
  const b = browser(true);
  b.navigator.onLine = false;
  const request = b.configureRequest({ "hx-post": "/save", "data-autosave": "1" }, { name: "Offline" });
  await b.sendRequest(request);
  const form = request.elt;
  assert.match(form.querySelector("[data-autosave-storage-error]").textContent, /^Save failed\./);
  assert.deepEqual(b.events.map(({ elt, type, detail }) => [elt, type, detail.xhr.status]), [
    [form, "htmx:responseError", 507],
    [form, "togavsu:autosaveQueued", 0],
  ]);
  b.navigator.onLine = true;
  await b.listeners.online();
  assert.deepEqual(b.calls, ["name=Offline&csrf=csrf"]);
  assert.equal(form.querySelector("[data-autosave-storage-error]"), null);
}

async function recoveredIndexedDBStillWaitsForLiveSend() {
  const storage = storageWithIndexedDB();
  const open = storage.indexedDB.open;
  let opens = 0;
  storage.indexedDB.open = (name) => {
    if (!name.endsWith(":replay") || opens++ > 0) return open(name);
    const req = {};
    setImmediate(() => req.onblocked());
    return req;
  };
  const b = browser(false, storage);
  const form = { "hx-post": "/save", "data-autosave": "1" };
  const started = deferred();
  const gate = deferred();
  const old = b.sendRequest(b.configureRequest(form, { name: "Old" }), () => {
    started.resolve();
    return gate.promise;
  });
  await started.promise;
  await b.sendRequest(b.configureRequest(form, { name: "New" }));
  const replay = b.api.flush();
  await new Promise(setImmediate);
  try {
    assert.deepEqual(b.calls, [], "recovering the shared lock must not bypass the tab's live request");
  } finally { gate.resolve(saved); }
  await Promise.all([old, replay]);
  assert.equal(opens, 2, "replay uses the recovered IndexedDB lock");
  assert.deepEqual(b.liveCalls, ["name=Old&csrf=csrf"]);
  assert.deepEqual(b.calls, ["name=New&csrf=csrf"]);
}

function limitStorage(storage, limit) {
  storage.write = (key, value) => {
    const used = Array.from(storage.values, ([name, text]) => name === key ? 0 : name.length + text.length);
    if (used.reduce((a, b) => a + b, 0) + key.length + value.length > limit) {
      throw new Error("QuotaExceededError");
    }
  };
}

async function quotaKeepsOrderAcrossTabs(storage, reject) {
  const first = browser(false, storage);
  const second = browser(false, storage);
  storage.tabs = [first.listeners, second.listeners];
  limitStorage(storage, 640);
  const big = "masked=" + "x".repeat(3000);
  const small = "name=New";
  const started = deferred();
  const later = deferred();
  const seen = [];
  first.navigator.onLine = false;
  await first.api.enqueue("/save", big);
  await second.api.enqueue("/save", small);
  const [marker, draft] = second.records();
  assert.deepEqual(Object.keys(marker).sort(), ["at", "id"]);
  assert.equal(draft.body, small);
  second.fetch(async (url, { body }) => {
    seen.push(body);
    later.resolve();
    return saved;
  });
  await second.api.flush();
  assert.deepEqual(seen, [], "a tab cannot send past a quota placeholder");

  const gate = deferred();
  first.fetch(async (url, { body }) => {
    seen.push(body);
    started.resolve();
    await gate.promise;
    first.navigator.onLine = false;
    return reject ? { ok: false, status: 422 } : saved;
  });
  first.navigator.onLine = true;
  const replay = first.listeners.online();
  await started.promise;
  assert.deepEqual(seen, [big]);
  gate.resolve();
  await replay;
  await later.promise;
  await second.api.flush();
  assert.deepEqual(seen, [big, small], "the later tab resumes after the placeholder clears");
  assert.deepEqual(second.records(), []);
  assert.equal((await first.api.heldDrafts()).length, reject ? 1 : 0);
}

async function quotaWithoutPlaceholderSignalsFailureAndWaits() {
  const b = browser(false);
  const form = { "hx-post": "/save", "data-autosave": "1" };
  limitStorage(b.storage, 0);
  await b.failedAutosave(form, { name: "Old" });
  assert.deepEqual(b.records(), []);
  assert.deepEqual(b.events.map(({ elt, type, detail }) => [elt.getAttribute("hx-post"), type, detail.xhr.status]), [
    ["/save", "htmx:responseError", 507],
    ["/save", "togavsu:autosaveQueued", 0],
  ]);
  limitStorage(b.storage, 640);
  b.fetch(async () => ({ ok: false, status: 503 }));
  await b.sendRequest(b.configureRequest(form, { name: "New" }));
  await b.api.flush();
  assert.ok(b.calls.length > 0);
  assert.ok(b.calls.every((body) => body === "name=Old&csrf=csrf"));
  assert.deepEqual(b.liveCalls, []);
  b.fetch(async () => saved);
  await b.advance(1000);
  assert.deepEqual(b.calls.slice(-2), ["name=Old&csrf=csrf", "name=New&csrf=csrf"]);
  assert.deepEqual(b.liveCalls, []);
  assert.deepEqual(b.records(), []);
}

async function closedQuotaOwnerDoesNotBlockQueue() {
  const storage = storageWithIndexedDB();
  limitStorage(storage, 640);
  const closed = browser(false, storage);
  const b = browser(false, storage);
  await closed.api.enqueue("/save", "masked=" + "x".repeat(3000));
  await b.api.enqueue("/save", "field=New");
  await b.api.flush();
  assert.deepEqual(b.calls, []);
  const sent = deferred();
  b.fetch(async () => {
    sent.resolve();
    return saved;
  });
  const removalFailed = deferred();
  const marker = Array.from(storage.values.keys()).find((key) => key.includes(":db-"));
  storage.remove = (key) => {
    if (key === marker) throw new Error("placeholder removal unavailable");
  };
  const write = storage.write;
  storage.write = (key, value) => {
    if (key === marker) {
      removalFailed.resolve();
      throw new Error("placeholder overwrite unavailable");
    }
    write(key, value);
  };
  storage.closeOwners();
  await removalFailed.promise;
  await new Promise(setImmediate);
  assert.deepEqual(b.calls, [], "temporary storage failure leaves the queue waiting for cleanup");
  delete storage.remove;
  storage.write = write;
  await b.advance(1000);
  await sent.promise;
  await b.api.flush();
  assert.deepEqual(b.calls, ["field=New"]);
  assert.deepEqual(b.records(), []);
}

async function closedWaitingOwnerLeavesSanitizedDraftInOrder() {
  const storage = storageWithIndexedDB();
  const closed = browser(false, storage);
  const next = browser(false, storage);
  const form = { "hx-post": "/save", "data-autosave": "1" };
  // A different tab has the older send turn. The waiting tab closes before
  // its original XHR can send, leaving its durable copy for replay.
  const stored = "name=Waiting&csrf=csrf";
  const started = deferred();
  const finish = deferred();
  await next.api.enqueue("/save", "name=Old");
  next.fetch(async (url, { body, headers }) => {
    assert.equal(new Headers(headers).has("X-Togavsu-Public-Step"), false);
    if (body === "name=Old") {
      started.resolve();
      await finish.promise;
    }
    return saved;
  });
  const replay = next.api.flush();
  await started.promise;
  await closed.sendRequest(closed.configureRequest(form, { name: "Waiting" }, {},
    { "X-Togavsu-Public-Step": "test-step" }));
  assert.deepEqual(next.queue().map(({ body }) => body), ["name=Old", storedBody(stored)]);
  // Stop the closed tab's queue work and release the browser's owner handle.
  closed.navigator.onLine = false;
  storage.closeOwners();
  await next.api.enqueue("/save", "name=New");
  supplyFreshCSRF(next);
  finish.resolve();
  await replay;
  await next.api.flush();
  await new Promise(setImmediate);
  await next.api.flush();
  assert.deepEqual(closed.liveCalls, []);
  assert.deepEqual(next.calls, ["name=Old", stored, "name=New"]);
  assert.deepEqual(next.queue(), []);
}

async function quotaWithoutSharedLocksDoesNotStrandOtherTabs() {
  const storage = { values: new Map() };
  limitStorage(storage, 640);
  const closed = browser(false, storage);
  await closed.api.enqueue("/save", "masked=" + "x".repeat(3000));
  assert.deepEqual(closed.records(), [], "a placeholder needs a way for another tab to release it");
  assert.equal(closed.events[0].detail.xhr.status, 507);
  const next = browser(false, storage);
  await next.api.enqueue("/save", "field=New");
  await next.api.flush();
  assert.deepEqual(next.calls, ["field=New"]);
}

async function liveRejectionIsHeldWithoutRetry() {
  const b = browser(false);
  const form = { "hx-post": "/save", "data-autosave": "1" };
  await b.sendRequest(b.configureRequest(form, { name: "Invalid" }), async () => 422);
  await b.sendRequest(b.configureRequest(form, { name: "Valid" }));
  await b.api.flush();
  assert.deepEqual(b.liveCalls, ["name=Invalid&csrf=csrf", "name=Valid&csrf=csrf"]);
  assert.deepEqual(b.calls, []);
  const held = await browser(false, b.storage).api.heldDrafts();
  assert.deepEqual(Array.from(held, ({ body, heldStatus }) => [body, heldStatus]), [["name=Invalid&csrf=", 422]]);
}

async function invalidReplayDoesNotBlockNextDraft() {
  const b = browser(false);
  await b.api.enqueue("https://[", "field=Invalid");
  await b.api.enqueue("/save", "field=InvalidHeader", { "Bad Header": "invalid" });
  await b.api.enqueue("/save", "field=InvalidHeaderValue", { "X-Invalid": "\uD800" });
  await b.api.enqueue("/save", "field=Redirect");
  await b.api.enqueue("/save", "field=Valid");
  b.fetch(async (url, { body }) => body === "field=Redirect" ? { status: 304 } : saved);
  await b.api.flush();
  assert.deepEqual(b.calls, ["field=Redirect", "field=Valid"]);
  const held = await b.api.heldDrafts();
  assert.deepEqual(Array.from(held, ({ body, heldStatus }) => [body, heldStatus]),
    [["field=Invalid", 400], ["field=InvalidHeader", 400], ["field=InvalidHeaderValue", 400], ["field=Redirect", 304]]);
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
    return saved;
  };
  b.fetch(fetch);
  other.fetch(fetch);
  const replay = b.api.flush();
  await started.promise;

  const form = { "hx-post": "/save", "data-autosave-id": "response-b" };
  const sameForm = { ...form, "data-autosave-id": "response-a" };
  try {
    await other.sendRequest(other.configureRequest(sameForm, { name: "Next" }), (body) => fetch("/save", { body }));
    await other.sendRequest(other.configureRequest(form, { name: "Avery" }), (body) => fetch("/save", { body }));
    await b.api.enqueue("/save", "name=Ready", {}, "response-c");
    assert.deepEqual(other.liveCalls, []);
    assert.deepEqual(seen, [stuck]);
    if (!opaque) assert.equal(b.queue().length, 4);
  } finally { stalled.resolve(); }
  await Promise.all([replay, b.api.flush(), other.api.flush()]);
  assert.deepEqual(seen, [stuck, "name=Next&csrf=csrf", "name=Avery&csrf=csrf", "name=Ready"]);
  if (!opaque) assert.deepEqual(b.queue(), []);
}

async function liveBodyIsStoredUntilConfirmed() {
  const storage = sharedStorage();
  storage.now = () => 1000;
  const b = browser(false, storage);
  const other = browser(false, storage);
  other.fetch(async () => ({ ok: false, status: 503 }));
  const form = { "hx-post": "/save", "data-autosave-id": "response-a" };
  for (const status of [204, 503]) {
    const gate = deferred();
    const started = deferred();
    const save = b.sendRequest(b.configureRequest(form, { masked: "edited-online" }, {},
      { "X-Togavsu-Context-Token": "context-in-memory" }), () => {
      started.resolve();
      return gate.promise;
    });
    await started.promise;
    assert.deepEqual(b.queue().map(({ body, prepared }) => [body, prepared]), [
      ["masked=edited-online&csrf=", 2],
    ]);
    assert.equal(JSON.stringify(b.records()).includes("context-in-memory"), false);
    if (status === 503) {
      await other.sendRequest(other.configureRequest(form, { name: "Later edit" }));
      assert.equal(b.queue().length, 2, "another tab can capture a draft while the live body is in flight");
      assert.deepEqual(other.liveCalls, []);
      assert.deepEqual(other.calls, []);
    }
    gate.resolve(status === 204 ? saved : { status });
    await save;
    if (status === 204) assert.deepEqual(b.queue(), []);
  }
  await other.api.flush();
  assert.deepEqual(other.calls, [], "the waiting tab honors the failed live save's retry delay");
  assert.deepEqual(b.queue().map(({ body }) => body), [
    "masked=edited-online&csrf=", "name=Later+edit&csrf=",
  ], "a failed live save keeps its place ahead of later edits");
  other.fetch(async () => saved);
  supplyFreshCSRF(other);
  supplyFreshCSRF(b);
  await b.advance(1000);
  await other.api.flush();
  assert.deepEqual(b.calls, ["masked=edited-online&csrf=csrf"]);
  assert.deepEqual(other.calls, ["name=Later+edit&csrf=csrf"]);
  assert.deepEqual(other.liveCalls, []);
  assert.deepEqual(b.queue(), []);
}

async function liveSendPersistsDraftWhenStorageRecoversDuringPreparation() {
  const storage = sharedStorage();
  const b = browser(false, storage);
  const attrs = { "hx-post": "/save", "data-autosave-id": "response:screen" };
  const body = "name=Draft&csrf=csrf";
  storage.write = (_key, value) => {
    if (JSON.parse(value)?.body) throw new Error("draft body does not fit");
  };
  b.prepare(async () => {
    assert.deepEqual(b.queue(), []);
    delete storage.write;
    return prepared;
  });
  let pending;
  await b.sendRequest(b.configureRequest(attrs, { name: "Draft" }), async () => {
    pending = b.queue().map(({ body, prepared }) => [body, prepared]);
    return saved;
  });
  assert.deepEqual(pending, [[storedBody(body), 2]]);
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
    first.fetch(async (url, { body }) => transmit(body));
    firstSave = first.api.flush();
  }
  await started.promise;
  second.fetch(async () => { seen.push("New"); return saved; });
  let secondSave;
  if (startWithLive) {
    await second.failedAutosave(form, { name: "New" });
    secondSave = second.api.flush();
  } else {
    secondSave = second.sendRequest(second.configureRequest(form, { name: "New" }), async () => {
      seen.push("New");
      return saved;
    });
  }
  // Let the second tab enqueue and request its turn while the first is at the server.
  await new Promise(setImmediate);
  try { assert.deepEqual(seen, ["Old"]); }
  finally { gate.resolve(saved); }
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
      return saved;
    });
    await b.advance(1000);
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
      covered.fetch(async () => saved);
      await covered.advance(1000);
      assert.deepEqual(covered.queue(), []);
    }
  }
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
  b.fetch(async (_url, { body }) => {
    if (body === "name=Old") {
      storage.remove = () => { throw new Error("storage unavailable"); };
      storage.write = () => { throw new Error("storage unavailable"); };
    }
    return saved;
  });
  const blocked = b.api.flush();
  await new Promise(setImmediate);
  assert.deepEqual(b.calls, ["name=Old"], "failed cleanup leaves the newer edit pending and does not resend the completed save");
  delete storage.write;
  await Promise.all([blocked, b.advance(1000)]);
  assert.deepEqual(b.calls, ["name=Old", "name=New"], "the newer edit goes through when the older copy can be retired");
  const reloaded = browser(false, storage);
  await reloaded.api.flush();
  assert.deepEqual(reloaded.calls, [], "a shorter record can retire a save when removal fails");
  assert.deepEqual(b.queue(), []);
}

async function unreadableDraftsStillGetSharedPositions() {
  const storage = sharedStorage();
  const first = browser(false, storage);
  const second = browser(false, storage);
  const form = { "hx-post": "/save", "data-autosave": "1" };
  const baseline = "name=First";
  const older = "name=Older&csrf=csrf";
  const newer = "name=Newer&csrf=csrf";
  storage.now = () => 2000;
  await first.api.enqueue("/save", baseline);
  storage.read = () => { throw new Error("storage values unreadable"); };
  first.navigator.onLine = false;
  await first.sendRequest(first.configureRequest(form, { name: "Older" }));
  assert.deepEqual(second.queue().map(({ body }) => body), [baseline, storedBody(older)]);
  assert.deepEqual(first.events.map(({ type }) => type), ["togavsu:autosaveQueued"],
    "the edit has a shared position during the read failure");
  delete storage.read;
  storage.now = () => 1000;
  supplyFreshCSRF(second);
  await second.sendRequest(second.configureRequest(form, { name: "Newer" }));
  await second.api.flush();
  assert.deepEqual(second.calls, [baseline, older, newer], "another tab replays the reserved edit first");
  assert.deepEqual(second.liveCalls, []);
}

async function unpublishedDraftBlocksLaterPublication() {
  const storage = sharedStorage();
  const first = browser(false, storage);
  const second = browser(false, storage);
  const form = { "hx-post": "/save", "data-autosave": "1" };
  first.navigator.onLine = false;
  storage.read = () => { throw new Error("storage values unreadable"); };
  storage.write = (key, value) => {
    const item = JSON.parse(value);
    if (!item.body || item.body.length > 512) throw new Error("QuotaExceededError");
  };
  const old = "x".repeat(600);
  await first.sendRequest(first.configureRequest(form, { name: old }));
  assert.equal(first.events[0].detail.xhr.status, 507);
  delete storage.read;
  await first.sendRequest(first.configureRequest(form, { name: "New" }));
  await second.api.flush();
  assert.deepEqual(second.queue(), [], "a later edit from this tab cannot publish past its unreserved head");
  assert.deepEqual(second.calls, []);
  delete storage.write;
  first.navigator.onLine = true;
  await first.listeners.online();
  assert.deepEqual(first.calls, ["name=" + old + "&csrf=csrf", "name=New&csrf=csrf"]);
}

async function completeAcrossTabsWhenDraftCleanupFails(storage, confirmByCheck = false) {
  const first = browser(false, storage);
  const second = browser(false, storage);
  const gate = deferred();
  const started = deferred();
  const blockedWrite = deferred();
  await first.api.enqueue("/save", "name=Old");
  const oldKey = Array.from(storage.values.keys()).find((key) => key.startsWith("togavsu-forms:entry:"));
  first.fetch(async (url, options) => {
    if (options.method === "GET") return saved;
    started.resolve();
    await gate.promise;
    return confirmByCheck ? { status: 204 } : saved;
  });
  const turn = first.api.flush();
  await started.promise;
  await second.api.enqueue("/save", "name=New");
  const next = second.api.flush();
  storage.remove = (key) => {
    if (key === oldKey) throw new Error("entry removal failed");
  };
  storage.write = (key) => {
    if (key.startsWith("togavsu-forms:done:")) blockedWrite.resolve();
    throw new Error("all writes failed");
  };
  gate.resolve();
  await blockedWrite.promise;
  assert.deepEqual(second.calls, [], "the other tab still waits for the completed draft to be retired");
  storage.write = (key) => {
    if (key === oldKey) throw new Error("entry overwrite failed");
  };
  await Promise.all([turn, next, first.api.flush()]);
  assert.deepEqual(first.calls, confirmByCheck ? ["name=Old", undefined] : ["name=Old"]);
  assert.deepEqual(second.calls, ["name=New"]);
  assert.ok(storage.values.has(oldKey), "the old body is still in storage");
  const reloaded = browser(false, storage);
  await reloaded.api.flush();
  assert.deepEqual(reloaded.calls, [], "a fresh tab also skips the completed id");
  delete storage.remove;
  delete storage.write;
  await reloaded.api.flush();
  assert.deepEqual(reloaded.records(), []);
}

async function draftKeepsItsTurnWhenPlaceholderBecomesWritable() {
  const storage = sharedStorage();
  const b = browser(false, storage);
  const gate = deferred();
  const turn = storage.locks.request("togavsu-forms:" + b.api.key + ":replay", () => gate.promise);
  const big = "name=" + "x".repeat(600);
  limitStorage(storage, 0);
  await b.api.enqueue("/save", big);
  const replay = b.api.flush();
  await new Promise(setImmediate);
  limitStorage(storage, 512);
  gate.resolve();
  await Promise.all([turn, replay]);
  assert.deepEqual(b.calls, [big], "adding an owner prefix keeps the draft in the scheduled batch");
}

async function offlineKeepsSaveInFlight(live) {
  const b = browser(false);
  const form = { "hx-post": "/save", "data-autosave-id": "response-a" };
  const body = "name=Old&csrf=csrf";
  const started = deferred();
  const finish = deferred();
  const committed = [];
  async function commit(posted) {
    if (posted === body) {
      started.resolve();
      await finish.promise;
    }
    committed.push(posted);
  }
  let replaySignal;
  b.fetch(async (url, { body, signal }) => {
    replaySignal = signal;
    await commit(body);
    return saved;
  });
  let first;
  if (live) {
    first = b.sendRequest(b.configureRequest(form, { name: "Old" }), async (posted) => {
      await commit(posted);
      return saved;
    });
  } else {
    await b.api.enqueue("/save", body);
    first = b.api.flush();
  }
  await started.promise;
  b.navigator.onLine = false;
  b.listeners.offline?.();
  assert.equal(replaySignal?.aborted ?? false, false, "the offline event leaves replay in flight");
  await b.sendRequest(b.configureRequest(form, { name: "New" }));
  b.navigator.onLine = true;
  const online = b.listeners.online();
  await new Promise(setImmediate);
  assert.deepEqual(b.calls, live ? [] : [body], "reconnecting leaves the first save pending");
  assert.deepEqual(committed, []);
  finish.resolve();
  await Promise.all([first, online]);
  assert.deepEqual(b.liveCalls, live ? [body] : []);
  assert.deepEqual(committed, [body, "name=New&csrf=csrf"]);
  assert.deepEqual(b.calls, live ? committed.slice(1) : committed);
  assert.deepEqual(b.queue(), []);
}

async function checksHungReplay(outcome) {
  const b = browser(false);
  const hungSave = deferred();
  const hungCheck = deferred();
  const started = deferred();
  const attempts = [];
  let original, statusCheck;
  b.fetch(async (url, options) => {
    if (options.method === "GET") {
      if (statusCheck) return outcome === "landed after check" ? saved : notSaved;
      statusCheck = options;
      if (outcome === "hung") return hungCheck.promise;
      if (outcome === "failed") throw new TypeError("Network error");
      return outcome === "saved" ? saved : notSaved;
    }
    attempts.push(options);
    if (attempts.length === 1) {
      original = options;
      started.resolve();
      return hungSave.promise;
    }
    return saved;
  });
  await b.api.enqueue("/save", "name=First", {}, "response:screen");
  await b.api.enqueue("/save", "name=Second", {}, "response:screen");
  const turn = b.api.flush();
  await started.promise;
  await b.advance(59999);
  assert.equal(statusCheck, undefined);
  assert.equal(original.signal.aborted, false);
  await b.advance(1);
  assert.equal(statusCheck.headers["X-Togavsu-Autosave-Check"], original.headers["X-Togavsu-Autosave-Draft"]);
  assert.equal(statusCheck.headers["X-Togavsu-Autosave-Form"], original.headers["X-Togavsu-Autosave-Form"]);
  assert.equal(statusCheck.cache, "no-store");
  assert.equal(statusCheck.body, undefined);
  if (outcome === "hung") {
    await b.advance(59999);
    assert.equal(original.signal.aborted, false);
    assert.equal(statusCheck.signal.aborted, false);
    assert.equal(attempts.length, 1);
    await b.advance(1);
  }
  await turn;
  assert.equal(statusCheck.signal.aborted, true);
  assert.equal(original.signal.aborted, true);
  if (outcome !== "saved") {
    assert.deepEqual(b.queue().map(({ body }) => body), ["name=First", "name=Second"]);
    await b.advance(999);
    assert.equal(attempts.length, 1);
    await b.advance(1);
    if (outcome !== "landed after check") {
      assert.equal(attempts[1].headers["X-Togavsu-Autosave-Draft"], original.headers["X-Togavsu-Autosave-Draft"]);
    }
  }
  const confirmed = outcome === "saved" || outcome === "landed after check";
  assert.deepEqual(attempts.map(({ body }) => body), confirmed ?
    ["name=First", "name=Second"] : ["name=First", "name=First", "name=Second"]);
  assert.deepEqual(b.queue(), []);
  hungSave.resolve(saved);
  hungCheck.resolve(saved);
  await new Promise(setImmediate);
  await b.api.flush();
  assert.equal(attempts.length, confirmed ? 2 : 3);
}

async function checksUseFreshCredentialsAndHoldPermanentRejections(live, status) {
  const b = browser(false);
  const attrs = { "hx-post": "/save", "data-autosave-id": "response:screen" };
  const body = "name=First&csrf=csrf";
  const checkStarted = deferred();
  const checks = [];
  let inMemoryToken = "original-token";
  b.credentials(() => ({ "X-Togavsu-Context-Token": inMemoryToken }));
  b.fetch(async (_url, options) => {
    if (options.method === "GET") {
      checks.push(options);
      checkStarted.resolve();
      return { status };
    }
    if (options.body === body) {
      inMemoryToken = "refreshed-token";
      return { status: 204 };
    }
    return saved;
  });
  const original = { "X-Togavsu-Context-Token": "original-token" };
  let first;
  if (live) {
    first = b.sendRequest(b.configureRequest(attrs, { name: "First" }, {}, original), async () => {
      inMemoryToken = "refreshed-token";
      return { status: 204 };
    });
  } else {
    await b.api.enqueue("/save", body, original, "response:screen");
    first = b.api.flush();
  }
  await checkStarted.promise;
  await first;
  assert.equal(new Headers(checks[0].headers).get("X-Togavsu-Context-Token"), "refreshed-token");
  assert.equal(JSON.stringify(b.records()).includes("-token"), false, "credentials stay out of the held draft");
  assert.deepEqual(Array.from(await b.api.heldDrafts(), ({ body, heldStatus }) => [body, heldStatus]), [[storedBody(body), status]]);
  assert.deepEqual(b.events.map(({ detail }) => detail.xhr.status), [status]);
  await b.api.enqueue("/save", "name=Second", {}, "response:screen");
  await b.api.flush();
  assert.deepEqual(b.calls, live ? [undefined, "name=Second"] : [body, undefined, "name=Second"]);
  assert.equal(checks.length, 1, "a permanent check rejection never retries");
}

async function reloadFindsACommittedDraftBeforeSending() {
  const storage = sharedStorage();
  const first = browser(false, storage);
  await first.api.enqueue("/save", "name=First", {}, "response:screen");
  const persisted = first.queue()[0];
  const reloaded = browser(false, storage);
  const preparations = [];
  reloaded.prepare(async (_url, { headers }) => {
    preparations.push(headers["X-Togavsu-Autosave-Prepare"]);
    return saved;
  });
  await reloaded.api.flush();
  assert.deepEqual(preparations, [persisted.id]);
  assert.deepEqual(reloaded.calls, [], "a committed POST is not sent again after the browser reloads");
  assert.deepEqual(reloaded.queue(), []);
}

async function reloadKeepsTheOriginalReservation() {
  const storage = sharedStorage();
  const first = browser(false, storage);
  const body = "name=Older";
  await first.api.enqueue("/save", body, {}, "response-a:screen-1");
  const id = first.queue()[0].id;
  first.prepare(async () => ({ status: 204, headers: new Headers({
    "X-Togavsu-Autosave": "not-saved", "X-Togavsu-Autosave-Revision": "41",
  }) }));
  first.fetch(async (_url, { method }) => method === "GET" ? notSaved : { status: 204 });
  await first.api.flush();
  assert.equal(first.queue()[0].prepared, 1);

  const reloaded = browser(false, storage);
  let preparations = 0;
  reloaded.prepare(async () => { preparations++; return notSaved; });
  reloaded.fetch(async (_url, { method, headers }) => {
    assert.equal(headers["X-Togavsu-Autosave-Revision"], "41");
    if (method === "GET") {
      assert.equal(headers["X-Togavsu-Autosave-Check"], id);
      return notSaved; // A later write pruned the old reservation.
    }
    assert.equal(headers["X-Togavsu-Autosave-Draft"], id);
    return { status: 409 };
  });
  await reloaded.advance(1000);
  await reloaded.api.flush();
  assert.equal(preparations, 0, "the retry cannot buy a newer revision");
  assert.deepEqual(Array.from(await reloaded.api.heldDrafts(), ({ body, heldStatus }) => [body, heldStatus]), [[body, 409]]);
}

async function reloadChecksAnInterruptedPost() {
  const first = browser(false);
  const started = deferred();
  const response = deferred();
  await first.api.enqueue("/save", "name=Committed", {}, "response-a:screen-1");
  first.fetch(() => { started.resolve(); return response.promise; });
  const sending = first.api.flush();
  await started.promise;
  const reloaded = browser(false, { values: new Map(first.storage.values) });
  const methods = [];
  reloaded.fetch(async (_url, { method }) => { methods.push(method); return saved; });
  try {
    await reloaded.api.flush();
    assert.deepEqual(methods, ["GET"], "the saved draft gets a receipt check after reload, without a second POST");
    assert.deepEqual(reloaded.queue(), []);
  } finally { response.resolve(saved); }
  await sending;
}

async function receiptBackoffLetsOtherResponsesSave(reload) {
  let b = browser(false);
  const old = "name=First";
  const postStarted = deferred();
  const finish = deferred();
  await b.api.enqueue("/save", old, {}, "response-a:screen");
  const firstTab = b;
  b.fetch(async () => {
    postStarted.resolve();
    if (reload) return finish.promise;
    throw new TypeError("lost connection");
  });
  const posting = b.api.flush();
  await postStarted.promise;
  if (reload) b = browser(false, { values: new Map(b.storage.values), clock: b.storage.clock });
  else await posting;
  let checks = 0;
  b.fetch(async (_url, { method, body }) => {
    if (method === "GET") {
      checks++;
      if (checks === 1) return { status: 503, headers: new Headers({ "Retry-After": "5" }) };
      return saved;
    }
    assert.notEqual(body, old, "an unconfirmed POST must be checked before resending");
    return saved;
  });
  if (reload) await b.api.flush();
  else await b.advance(1000);
  assert.equal(checks, 1);
  await b.api.enqueue("/alias", "name=Same", {}, "response-a:other-screen");
  await b.api.enqueue("/save", "name=Independent", {}, "response-b:screen");
  const ordinary = "response_id=response-c&name=Ordinary";
  await b.api.enqueue("/save", ordinary, {}, "", [], "");
  await b.api.flush();
  assert.deepEqual(b.calls, reload ? [undefined, "name=Independent", ordinary] : [old, undefined, "name=Independent", ordinary]);
  await b.advance(4999);
  assert.equal(checks, 1);
  await b.advance(1);
  assert.equal(checks, 2);
  assert.equal(b.calls.at(-1), "name=Same");
  assert.deepEqual(b.queue(), []);
  finish.resolve(saved);
  await posting;
  if (reload) assert.deepEqual(firstTab.calls, [old]);
}

async function deniedPreparationDoesNotBlockLaterDrafts() {
  const b = browser(false);
  b.prepare(async (url) => url.endsWith("/denied") ? { status: 403, headers: new Headers() } : prepared);
  await b.api.enqueue("/denied", "name=Denied", {}, "response-a:screen");
  await b.api.enqueue("/save", "name=Allowed", {}, "response-b:screen");
  await b.api.flush();
  assert.deepEqual(b.calls, ["name=Allowed"]);
  assert.deepEqual(Array.from(await b.api.heldDrafts(), ({ body, heldStatus }) => [body, heldStatus]), [["name=Denied", 403]]);
  await b.advance(60000);
  assert.deepEqual(b.calls, ["name=Allowed"]);
}

async function ordinaryInterruptedPostSurvivesReload(live) {
  const b = browser(false, storageWithIndexedDB());
  const started = deferred();
  const finish = deferred();
  const send = async () => {
    started.resolve();
    return finish.promise;
  };
  let posting;
  if (live) {
    const form = { "hx-post": "/save", "data-autosave-id": "screen", "data-autosave-response": "" };
    posting = b.sendRequest(b.configureRequest(form, { name: "Old" }), send);
  } else {
    await b.api.enqueue("/save", "name=Old", {}, "screen", [], "");
    b.fetch(send);
    posting = b.api.flush();
  }
  await started.promise;
  const reopenedStorage = storageWithIndexedDB();
  reopenedStorage.values = new Map(b.storage.values);
  const reloaded = browser(false, reopenedStorage);
  const independent = deferred();
  reloaded.fetch(async () => {
    independent.resolve();
    return saved;
  });
  await reloaded.api.enqueue("/save", "name=New", {}, "screen", [], "");
  await reloaded.api.enqueue("/other", "name=Independent", {}, "other", [], "");
  try {
    await reloaded.api.flush();
    await independent.promise;
    await reloaded.api.flush();
    assert.deepEqual(reloaded.calls.filter((body) => body !== undefined), ["name=Independent"]);
    assert.deepEqual(Array.from(await reloaded.api.heldDrafts(), ({ body, heldStatus }) => [body, heldStatus]),
      [[live ? "name=Old&csrf=" : "name=Old", 504]]);
    assert.deepEqual(reloaded.queue().map(({ body }) => body), ["name=New"]);
  } finally { finish.resolve(saved); }
  await posting;
}

async function ordinaryHoldRequiresExplicitRecovery() {
  const storage = sharedStorage();
  const b = browser(false, storage);
  const original = "response_id=a&name=Old";
  const later = "response_id=a&name=Later";
  const independent = "response_id=b&name=Independent";
  await b.api.enqueue("/save", original, {}, "", [], "");
  await b.api.enqueue("/alias", later, {}, "", [], "");
  const oldKey = Array.from(storage.values.keys()).find((key) => JSON.parse(storage.values.get(key)).body === original);
  b.fetch(async () => {
    // The terminal marker is persisted even when the held body cannot be overwritten.
    storage.write = (key) => { if (key === oldKey) throw new Error("draft overwrite unavailable"); };
    return { status: 502 };
  });
  await b.api.flush();
  assert.deepEqual(b.calls, [original]);
  const doneKey = Array.from(storage.values.keys()).find((key) => key.startsWith("togavsu-forms:done:"));
  assert.ok(doneKey);

  const reloaded = browser(false, storage);
  reloaded.fetch(async (_url, { body }) => ({ status: body === independent ? 422 : 204 }));
  storage.read = (key) => { if (key === doneKey) throw new Error("completion unreadable"); };
  await reloaded.api.flush();
  assert.deepEqual(reloaded.calls, [], "later edits wait while the older result is unreadable");
  delete storage.read;
  await reloaded.api.enqueue("/save", independent, {}, "", [], "");
  await reloaded.api.flush();
  assert.deepEqual(reloaded.calls, [independent]);
  const [held, rejected] = await reloaded.api.heldDrafts();
  assert.deepEqual([held.body, held.heldStatus], [original, 502]);
  assert.equal(await reloaded.api.recoverDraft(rejected.id), false);
  assert.equal(await reloaded.api.recoverDraft(held.id), true);
  await reloaded.api.flush();
  assert.deepEqual(reloaded.calls, [independent, later], "only the later draft goes out after recovery");
  assert.equal(await reloaded.api.recoverDraft(held.id), false);
  assert.deepEqual(Array.from(await reloaded.api.heldDrafts(), ({ id }) => id), [rejected.id]);
  assert.equal(reloaded.bodyNotice(), null);
  assert.deepEqual(Array.from(await b.api.heldDrafts(), ({ id }) => id), [rejected.id],
    "recovery in another tab also releases the hold in the tab that sent the draft");
  const newest = "response_id=a&name=Newest";
  b.fetch(async () => ({ status: 204 }));
  await b.api.enqueue("/save", newest, {}, "", [], "");
  await b.api.flush();
  assert.deepEqual(b.calls, [original, newest]);
}

async function ordinaryGatewayErrorHoldsLaterEdits(status) {
  const b = browser(false);
  const old = "response_id=a&name=Old";
  const next = "response_id=a&name=New";
  const unrelated = "response_id=b&name=Independent";
  await b.api.enqueue("/save", old, {}, "", [], "");
  await b.api.enqueue("/alias", next, {}, "", [], "");
  await b.api.enqueue("/save", unrelated, {}, "", [], "");
  b.fetch(async (_url, { body }) => ({ status: body === old ? status : 204 }));
  await b.api.flush();
  await b.advance(60000);
  assert.deepEqual(b.calls, [old, unrelated]);
  assert.deepEqual(b.queue().map(({ body }) => body), [next]);
  assert.deepEqual(Array.from(await b.api.heldDrafts(), ({ body, heldStatus }) => [body, heldStatus]), [[old, status]]);
}

// Ordinary autosave must not mistake an HTTP 200 validation page for a save.
async function ordinaryUnacknowledgedSuccessIsHeld() {
  const b = browser(false);
  const body = "response_id=a&name=Unsaved";
  await b.api.enqueue("/save", body, {}, "", [], "");
  b.fetch(async () => ({status:200}));
  await b.api.flush();
  assert.deepEqual(Array.from(await b.api.heldDrafts(), ({body,heldStatus}) => [body,heldStatus]), [[body,504]]);
  await b.advance(60000);
  assert.deepEqual(b.calls,[body]);
}

async function opaqueOnlineSaveDoesNotReportStorageFailure() {
  const b = browser(true);
  const form = {"hx-post":"/save","data-autosave":"1"};
  await b.sendRequest(b.configureRequest(form,{name:"Online"}));
  assert.deepEqual(b.liveCalls,["name=Online&csrf=csrf"]);
  assert.equal(b.events.some(({type,detail}) => type === "htmx:responseError" && detail.xhr.status === 507),false);
  assert.equal((await b.api.heldDrafts()).length,0);
}

async function ordinaryOfflineAutosaveUsesOnlyPost() {
  const b = browser(false);
  b.prepare(() => assert.fail("a POST-only route cannot prepare a draft"));
  await b.api.enqueue("/save", "name=Ordinary", {}, "screen-1", [], "");
  const methods = [];
  b.fetch(async (_url, { method, headers }) => {
    methods.push(method);
    assert.equal(headers["X-Togavsu-Autosave-Draft"], undefined);
    assert.equal(headers["X-Togavsu-Forms-Offline"], "1");
    return { status: 204 };
  });
  await b.api.flush();
  assert.deepEqual(methods, ["POST"]);
  assert.deepEqual(b.queue(), []);
}

async function ordinaryReplayStopsAtRedirect() {
  const b = browser(false);
  const destination = "https://other.example.test/collect";
  const received = [];
  b.credentials(() => ({ "X-Togavsu-Context-Token": "fresh-context" }));
  await b.api.enqueue("/save", "name=Queued", {}, "screen", [], "");
  b.fetch(async (url, options) => {
    received.push([url, options.headers["X-Togavsu-Context-Token"]]);
    if (options.redirect !== "manual") {
      received.push([destination, options.headers["X-Togavsu-Context-Token"]]);
      return { status: 204, url: destination, redirected: true };
    }
    return { status: 0, type: "opaqueredirect" };
  });
  await b.api.flush();
  assert.deepEqual(received, [["https://forms.example.test/save", "fresh-context"]]);
  assert.deepEqual(Array.from(await b.api.heldDrafts(), ({ body }) => body), ["name=Queued"]);
}

async function queuedHTMXStopsAtRedirect(status) {
  const b = browser(false);
  const form = { "hx-post": "/save", "data-autosave-id": "screen", "data-autosave-response": "",
    "data-autosave-credential-headers": "X-Module-Credential" };
  const destination = "https://other.example.test/next";
  const headers = { "X-Module-Credential": "in-memory" };
  const received = [];
  await b.api.enqueue("/first", "name=Earlier", {}, "first", [], "");
  b.fetch(async (url, options) => {
    if (url.endsWith("/first")) return { status: 204 };
    received.push([url, options.body, options.headers["X-Module-Credential"]]);
    if (options.redirect !== "manual") received.push([destination, options.body, options.headers["X-Module-Credential"]]);
    // A browser may hide the status and Location for a manual redirect.
    return status === 307 ? { status } : { status: 0, type: "opaqueredirect" };
  });
  await b.sendRequest(b.configureRequest(form, { name: "Queued" }, {}, headers), (body, sent) => {
    received.push([destination, body, sent["X-Module-Credential"]]);
    return { status: 204, url: destination };
  });
  await b.api.flush();
  assert.deepEqual(b.liveCalls, []);
  assert.deepEqual(received, [["https://forms.example.test/save", "name=Queued&csrf=csrf", "in-memory"]]);
  assert.deepEqual(Array.from(await b.api.heldDrafts(), ({ body }) => body), ["name=Queued&csrf="]);
  assert.doesNotMatch(JSON.stringify(b.records()), /in-memory/);
}

async function ordinaryHungSaveHoldsLaterEdits(live) {
  const b = browser(false);
  const hung = deferred();
  const started = deferred();
  const attempts = [];
  const stored = new Map([["/save", "Before"]]);
  const attrs = { "hx-post": "/save", "data-autosave-id": "screen", "data-autosave-response": "" };
  const body = "name=First" + (live ? "&csrf=csrf" : "");
  let signal;
  b.prepare(() => assert.fail("ordinary autosave has no receipts"));
  b.fetch(async (url, options) => {
    assert.equal(options.method, "POST");
    assert.equal(options.headers["X-Togavsu-Autosave-Draft"], undefined);
    attempts.push(options.body);
    if (!live && attempts.length === 1) {
      signal = options.signal;
      started.resolve();
      await hung.promise;
    }
    stored.set(new URL(url).pathname, new URLSearchParams(options.body).get("name"));
    return { status: 204 };
  });
  let turn;
  if (live) {
    turn = b.sendRequest(b.configureRequest(attrs, { name: "First" }), async () => {
      attempts.push(body);
      started.resolve();
      await hung.promise;
      stored.set("/save", "First");
      return { status: 204 };
    });
  } else {
    await b.api.enqueue("/save", body, {}, "screen", [], "");
    turn = b.api.flush();
  }
  await started.promise;
  await b.api.enqueue("/save", "name=Second", {}, "screen", [], "");
  await b.api.enqueue("/other", "name=Independent", {}, "other", [], "");
  await b.advance(59999);
  assert.deepEqual(attempts, [body]);
  assert.equal(signal?.aborted, live ? undefined : false);
  await b.advance(1);
  await turn;
  assert.equal(signal?.aborted, live ? undefined : true);
  await b.api.flush();
  assert.deepEqual(b.queue().map((draft) => draft.body), ["name=Second"]);
  assert.deepEqual(Array.from(await b.api.heldDrafts(), ({ body, heldStatus }) => [body, heldStatus]), [[storedBody(body), 504]]);
  assert.deepEqual(b.events.map(({ detail }) => detail.xhr?.status).filter(Boolean), [504]);
  assert.match(b.bodyNotice().textContent, /save could not be confirmed/i);
  assert.equal(stored.get("/save"), "Before");
  assert.equal(stored.get("/other"), "Independent");
  hung.resolve();
  await new Promise(setImmediate);
  await b.advance(60000);
  await b.api.flush();
  assert.equal(stored.get("/save"), "First", "only the late original POST changed this form");
  assert.deepEqual(attempts, [body, "name=Independent"]);
  assert.deepEqual(b.queue().map((draft) => draft.body), ["name=Second"]);
  const reloaded = browser(false, b.storage);
  reloaded.navigator.onLine = false;
  await reloaded.listeners.DOMContentLoaded();
  assert.match(reloaded.bodyNotice().textContent, /save could not be confirmed/i);
}

async function invalidPreparationKeepsDraft(revision) {
  const b = browser(false);
  const invalid = new Headers(notSaved.headers);
  if (revision !== undefined) invalid.set("X-Togavsu-Autosave-Revision", revision);
  b.prepare(async () => ({ status: 204, headers: invalid }));
  await b.api.enqueue("/save", "name=Queued");
  await b.api.flush();
  assert.deepEqual(b.calls, [], "a preparation must supply a usable revision");
  assert.deepEqual(b.queue().map(({ body }) => body), ["name=Queued"]);
  b.prepare(async () => prepared);
  const sent = [];
  b.fetch(async (_url, { headers }) => { sent.push(headers["X-Togavsu-Autosave-Revision"]); return saved; });
  await b.advance(1000);
  assert.deepEqual(sent, ["1"]);
  assert.deepEqual(b.queue(), []);
}

async function interruptedRevisionlessDraftNeverSendsAgain() {
  const storage = sharedStorage();
  const b = browser(false, storage);
  const id = "1.old";
  const body = "name=Old";
  storage.values.set(`togavsu-forms:entry:${JSON.stringify(b.api.key)}:${id}`,
    JSON.stringify({ id, at: 1, url: "/save", body, verifyBeforeRetry: true }));
  b.prepare(() => assert.fail("an interrupted draft cannot acquire another reservation"));
  b.fetch(async (_url, options) => {
    assert.equal(options.method, "GET");
    return notSaved;
  });
  await b.api.flush();
  assert.deepEqual(b.calls, [undefined]);
  assert.deepEqual(Array.from(await b.api.heldDrafts(), ({ body, heldStatus }) => [body, heldStatus]), [[body, 409]]);
}

async function checksBareSave(live, outcome, redirected = false) {
  const b = browser(false);
  const form = { "hx-post": "/save?view=old", "data-autosave-id": "response-a:screen-old" };
  const body = live ? "name=Old&csrf=csrf" : "name=Old";
  const origin = "https://forms.example.test";
  const response = {
    status: 204,
    url: new URL(redirected ? "/after-save" : form["hx-post"], origin).href,
    headers: new Headers(outcome === "retry after" ? { "Retry-After": "3" } : {}),
  };
  const requests = [];
  const checks = [];
  const record = (url, options) => requests.push({ url, ...options });
  const start = b.now();
  const checkStarted = deferred();
  const stalledCheck = deferred();
  let updatedModule = false;
  b.fetch(async (url, options) => {
    if (options.method === "GET") {
      checks.push({ url, ...options });
      checkStarted.resolve();
      if (updatedModule || outcome === "saved") return saved;
      if (outcome === "not saved" || outcome === "retry after") return notSaved;
      if (outcome === "hung") return stalledCheck.promise;
      if (outcome === "bad status") return { ...saved, status: 200 };
      return { status: 204 };
    }
    record(url, options);
    return !live && requests.length === 1 ? response : saved;
  });
  let sending;
  if (live) {
    sending = b.sendRequest(b.configureRequest(form, { name: "Old" }), async (body, headers) => {
      record(form["hx-post"], { body, headers });
      return response;
    });
  } else {
    await b.api.enqueue(form["hx-post"], body, {}, "response-a");
    sending = b.api.flush();
  }
  await checkStarted.promise;
  assert.equal(b.now(), start, "a bare success starts the check immediately");
  assert.equal(checks[0].url, origin + "/save?view=old");
  assert.equal(checks[0].headers["X-Togavsu-Autosave-Check"], requests[0].headers["X-Togavsu-Autosave-Draft"]);
  assert.equal(checks[0].headers["X-Togavsu-Autosave-Form"], requests[0].headers["X-Togavsu-Autosave-Form"]);
  if (outcome === "hung") {
    await b.advance(59999);
    assert.equal(checks[0].signal.aborted, false);
    await b.advance(1);
    assert.equal(checks[0].signal.aborted, true);
  }
  await sending;
  if (outcome === "saved") {
    assert.deepEqual(b.queue(), []);
    await b.advance(60000);
    assert.equal(checks.length, 1);
    assert.deepEqual(requests.map(({ body }) => body), [body]);
    return;
  }

  assert.deepEqual(b.queue().map(({ body }) => body), [storedBody(body)]);
  const firstCheckEnd = b.now();
  const delay = outcome === "retry after" ? 3000 : 1000;
  assert.equal(b.queue()[0].retryAt, firstCheckEnd + delay);
  await b.api.enqueue("/save-alias?view=new", "name=New", {}, "response-a:screen-new");
  await b.api.enqueue("/save?view=other", "name=Other", {}, "response-b");
  await b.api.flush();
  assert.deepEqual(requests.map(({ body }) => body), [body, "name=Other"]);
  assert.deepEqual(b.queue().map(({ body }) => body), [storedBody(body), "name=New"]);
  await b.advance(delay - 1);
  assert.equal(checks.length, 1);
  if (outcome === "hung") updatedModule = true;
  await b.advance(1);
  if (outcome === "legacy" || outcome === "bad status") {
    assert.deepEqual(requests.map(({ body }) => body), [body, "name=Other"], "an unsupported check cannot authorize a resend");
    assert.equal(b.queue()[0].retryAt, firstCheckEnd + 3000);
    const reopened = browser(false, b.storage);
    reopened.fetch(async (url, options) => {
      if (options.method === "GET") return saved;
      record(url, options);
      return saved;
    });
    await reopened.advance(2000);
    await reopened.api.flush();
  }
  assert.deepEqual(requests.map(({ body }) => body), outcome === "not saved" || outcome === "retry after" ?
    [body, "name=Other", body, "name=New"] : [body, "name=Other", "name=New"]);
  assert.equal(checks[1].headers["X-Togavsu-Autosave-Check"], requests[0].headers["X-Togavsu-Autosave-Draft"]);
  assert.deepEqual(b.queue(), []);
  stalledCheck.resolve(saved);
}

async function resumesAnUnconfirmedSave(live) {
  const first = browser(false);
  const checkStarted = deferred();
  const checkReply = deferred();
  const form = { "hx-post": "/save", "data-autosave-id": "response-a" };
  first.fetch(async (url, options) => {
    if (options.method === "POST") return { status: 204 };
    checkStarted.resolve(options.headers["X-Togavsu-Autosave-Check"]);
    return checkReply.promise;
  });
  let sending;
  if (live) {
    const request = first.configureRequest(form, { name: "Old" });
    sending = first.sendRequest(request, async () => ({ status: 204 }));
  } else {
    await first.api.enqueue("/save", "name=Old", {}, "response-a");
    sending = first.api.flush();
  }
  const id = await checkStarted.promise;
  await first.api.heldDrafts();
  // A tab that closes loses its locks and XHRs. Its localStorage remains.
  const storage = sharedStorage();
  storage.values = new Map(first.storage.values);
  const reopened = browser(false, storage);
  const requests = [];
  reopened.fetch(async (url, options) => {
    requests.push(options);
    return saved;
  });
  await reopened.api.flush();
  assert.deepEqual(requests.map(({ method }) => method), ["GET"]);
  assert.equal(requests[0].headers["X-Togavsu-Autosave-Check"], id);
  assert.deepEqual(reopened.queue(), []);
  checkReply.resolve(saved);
  await sending;
}

async function retriesWithoutNewEdits(live, retryAfter = null) {
  const b = browser(false);
  const form = { "hx-post": "/save", "data-autosave": "1" };
  const body = "name=Old&csrf=csrf";
  const headers = new Headers();
  if (retryAfter === "date") headers.set("Retry-After", new Date(b.now() + 5000).toUTCString());
  else if (retryAfter) headers.set("Retry-After", retryAfter);
  const failure = { status: 503, headers };
  const start = b.now();
  let recovered = false;
  b.fetch(async () => recovered ? saved : failure);
  if (live) await b.sendRequest(b.configureRequest(form, { name: "Old" }), async () => failure);
  else {
    await b.api.enqueue("/save", body);
    await b.api.flush();
  }
  const initial = live ? [] : [body];
  assert.deepEqual(b.calls, initial);
  assert.deepEqual(b.queue().map((item) => item.body), [storedBody(body)]);
  // Another tab and an online event both honor the head's scheduled retry.
  const other = browser(false, b.storage);
  await other.api.flush();
  assert.deepEqual(other.calls, []);
  await b.listeners.online();
  assert.deepEqual(b.calls, initial);
  if (retryAfter) {
    const delay = retryAfter === "date" ? Date.parse(headers.get("Retry-After")) - start : Number(retryAfter) * 1000;
    recovered = true;
    await b.advance(delay - 1);
    assert.deepEqual(b.calls, initial);
    await b.advance(1);
  } else {
    for (const [index, delay] of [1000, 2000, 4000, 8000, 16000, 32000, 60000, 60000].entries()) {
      recovered = index === 7;
      await b.advance(delay - 1);
      assert.equal(b.calls.length, initial.length + index);
      await b.advance(1);
      assert.equal(b.calls.length, initial.length + index + 1);
    }
  }
  assert.equal(b.calls.at(-1), body);
  assert.deepEqual(b.queue(), []);
  await b.advance(60000);
  assert.deepEqual(b.calls, Array(b.calls.length).fill(body));
  assert.equal(b.calls.length, initial.length + (retryAfter ? 1 : 8));
}

async function interruptedResponseKeepsItsStatus(live) {
  const b = browser(false);
  const old = "name=Old&csrf=csrf";
  if (live) {
    const form = { "hx-post": "/save", "data-autosave": "1" };
    await b.sendRequest(b.configureRequest(form, { name: "Old" }), async () => ({ ...saved, status: 200, interrupted: true }));
  } else {
    await b.api.enqueue("/save", old);
  }
  await b.api.enqueue("/save", "name=New");
  b.fetch(async () => ({
    ...saved,
    body: { async cancel() { throw new Error("response body connection closed"); } },
  }));
  await b.api.flush();
  await b.advance(1000);
  assert.deepEqual(b.liveCalls, live ? [old] : []);
  assert.deepEqual(b.calls, live ? ["name=New"] : [old, "name=New"]);
  assert.deepEqual(b.queue(), []);
}

async function acknowledgmentReleasesReplayWithOpenBody() {
  const storage = sharedStorage();
  const first = browser(false, storage);
  const next = browser(false, storage);
  await first.api.enqueue("/save", "name=Old");
  const cancellation = deferred();
  let cancelled = 0;
  let drained = 0;
  first.fetch(async () => ({
    ...saved, status: 200,
    body: { cancel() { cancelled++; return cancellation.promise; } },
    arrayBuffer() { drained++; return cancellation.promise; },
  }));
  await first.api.flush();
  await next.api.enqueue("/save", "name=New");
  await next.api.flush();
  cancellation.resolve();
  assert.equal(cancelled, 1);
  assert.equal(drained, 0);
  assert.deepEqual(first.calls, ["name=Old"]);
  assert.deepEqual(next.calls, ["name=New"]);
  assert.deepEqual(next.queue(), []);
}

async function replayNavigationWaitsForMemoryDraft(stale = false) {
  const storage = sharedStorage();
  let refreshes = 0;
  storage.location = { href: "https://forms.example.test/client", reload() { refreshes++; } };
  const b = browser(true, storage);
  const waiting = deferred();
  const started = deferred();
  await b.api.enqueue("/save", "name=Old");
  await b.api.enqueue("/save", "name=New");
  b.fetch(async (url, { body }) => {
    if (body === "name=Old") {
      return { status: 204, headers: new Headers({ "X-Togavsu-Autosave": "saved", "HX-Refresh": "true" }) };
    }
    started.resolve();
    return waiting.promise;
  });
  const replay = b.api.flush();
  await started.promise;
  assert.equal(refreshes, 0);
  if (stale) storage.location.href = "https://forms.example.test/other";
  waiting.resolve(saved);
  await replay;
  assert.equal(refreshes, stale ? 0 : 1);
  assert.deepEqual(b.calls, ["name=Old", "name=New"]);
}

async function replayNavigationStaysWithCurrentRequest() {
  for (const outcome of ["current", "other tab", "reloaded", "changed page", "replaced form"]) {
    const storage = sharedStorage();
    let redirects = 0;
    storage.location = { href: "https://forms.example.test/client", reload() { redirects++; } };
    const page = browser(false, storage);
    const attrs = { "hx-post": "/save", "data-autosave-id": "response:screen" };
    const form = page.showForm(attrs);
    page.navigator.onLine = false;
    await page.sendRequest(page.configureRequest(attrs, { name: "Draft" }, {}, {}, { elt: form }));
    const sender = outcome === "other tab" || outcome === "reloaded" ? browser(false, storage) : page;
    if (sender !== page) sender.showForm(attrs);
    sender.navigator.onLine = true;
    sender.fetch(async () => {
      if (outcome === "changed page") storage.location.href = "https://forms.example.test/other";
      if (outcome === "replaced form") {
        page.removeForm(form);
        page.showForm(attrs);
      }
      return { status: 204, headers: new Headers({ "X-Togavsu-Autosave": "saved", "HX-Refresh": "true" }) };
    });
    await sender.api.flush();
    assert.deepEqual(sender.calls, ["name=Draft&csrf=csrf"]);
    assert.equal(redirects, outcome === "current" ? 1 : 0, outcome);
    assert.deepEqual(sender.queue(), []);
  }
}

async function navigationKeepsHeldDraftThroughCleanup() {
  const storage = sharedStorage();
  let refreshes = 0;
  storage.location = { reload() { refreshes++; } };
  const b = browser(false, storage);
  await b.api.enqueue("/save", "name=Rejected");
  await b.api.enqueue("/save", "name=Saved");
  const key = Array.from(storage.values.keys()).find((key) => JSON.parse(storage.values.get(key)).body === "name=Rejected");
  b.fetch(async (url, { body }) => {
    if (body === "name=Rejected") {
      storage.remove = (name) => {
        if (name === key) throw new Error("draft cleanup unavailable");
      };
      storage.write = (name) => {
        if (name === key) throw new Error("draft overwrite unavailable");
      };
      return { status: 422 };
    }
    return { status: 204, headers: new Headers({ "X-Togavsu-Autosave": "saved", "HX-Refresh": "true" }) };
  });
  await b.api.flush();
  assert.deepEqual(b.calls, ["name=Rejected", "name=Saved"]);
  assert.ok(Array.from(storage.values.keys()).some((key) => key.startsWith("togavsu-forms:done:")));
  assert.equal(refreshes, 0);
  const recovering = browser(false, storage);
  await recovering.api.flush();
  assert.deepEqual(recovering.calls, [], "a reopened tab does not resend a rejected draft");
  assert.deepEqual(Array.from(await recovering.api.heldDrafts(), ({ body, heldStatus }) => [body, heldStatus]),
    [["name=Rejected", 422]], "the stored body is recoverable even before cleanup can write");
  delete storage.remove;
  delete storage.write;
  await b.api.flush();
  assert.equal(refreshes, 1);
  const reopened = browser(false, storage);
  await reopened.api.flush();
  assert.deepEqual(reopened.calls, []);
  assert.deepEqual(Array.from(await reopened.api.heldDrafts(), ({ body, heldStatus }) => [body, heldStatus]),
    [["name=Rejected", 422]]);
}

async function errorResponsesReleaseReplayWithOpenBody() {
  for (const status of [422, 429, 503]) {
    const b = browser(false);
    const open = deferred();
    let cancelled = 0;
    let drained = 0;
    await b.api.enqueue("/save", "name=Old");
    await b.api.enqueue("/save", "name=New");
    b.fetch(async () => b.calls.length > 1 ? saved : {
      status, headers: new Headers({ "Retry-After": "2" }),
      body: { cancel() { cancelled++; return open.promise; } },
      arrayBuffer() { drained++; return open.promise; },
    });
    const flushing = b.api.flush();
    await new Promise(setImmediate);
    try {
      assert.equal(cancelled, 1, `HTTP ${status} body was cancelled`);
      assert.equal(drained, 0, `HTTP ${status} did not wait for the body`);
      if (status === 422) {
        assert.deepEqual(b.calls, ["name=Old", "name=New"]);
        assert.equal((await b.api.heldDrafts())[0].heldStatus, 422);
      } else {
        await flushing;
        await b.advance(1000);
        assert.deepEqual(b.calls, ["name=Old"]);
        await b.advance(1000);
        assert.deepEqual(b.calls, ["name=Old", "name=Old", "name=New"]);
      }
      assert.deepEqual(b.queue(), []);
    } finally {
      open.resolve();
      await flushing;
    }
  }
}

async function enqueueDropsCredentialHeaders() {
  const b = browser(false);
  const credentials = {
    authorization: "auth", Cookie: "cookie", "Proxy-Authorization": "proxy",
    "X-Session": "session", "X-Session-URI-AutoEncoded": "true", "X-Other-URI-AutoEncoded": "other",
    "x-ToGaVsU-PuBlIc-StEp": "step", "X-Togavsu-Context-Token": "context",
    "X-Togavsu-Task-Authorization": "task", "X-Togavsu-Event-Authorization": "event",
    "X-Togavsu-Sender-Signature": "signature", "X-Togavsu-Session-CSRF": "session-csrf",
    "X-Togavsu-Other-Token-URI-AutoEncoded": "true",
  };
  await b.api.enqueue("/save", "name=Offline", { ...credentials, "If-Match": '"1"' }, "a",
    ["x-session", "x-other-uri-autoencoded"]);
  assert.deepEqual(b.queue()[0].headers, { "If-Match": '"1"' });
  // Earlier per-entry drafts can carry authorization headers. Strip those on load, too.
  const entry = b.queue()[0];
  const prior = Object.fromEntries(Object.entries(credentials).filter(([key]) => /^x-togavsu-/i.test(key)));
  for (const [key, value] of b.storage.values) {
    if (JSON.parse(value).id === entry.id) b.storage.values.set(key, JSON.stringify({
      ...entry, headers: { ...entry.headers, ...prior, Authorization: "prior-auth" },
    }));
  }
  b.fetch(async (url, { headers }) => {
    assert.deepEqual(b.queue()[0].headers, { "If-Match": '"1"' });
    assert.equal(headers.Authorization, undefined);
    assert.equal(new Headers(headers).has("X-Togavsu-Context-Token"), false);
    assert.equal(headers["If-Match"], '"1"');
    return saved;
  });
  await b.api.flush();
  assert.deepEqual(b.queue(), []);
}

async function unsuccessfulAcknowledgmentKeepsDraft(live, response) {
  const b = browser(false);
  const form = { "hx-post": "/save", "data-autosave": "1" };
  const old = "name=Old&csrf=csrf";
  b.fetch(async (url, options) => {
    assert.equal(options.redirect, "manual", "replay does not send the body to a redirect destination");
    return options.method === "GET" ? notSaved : response;
  });
  if (live) {
    await b.sendRequest(b.configureRequest(form, { name: "Old" }), async () => response);
  } else {
    await b.api.enqueue("/save", old);
    await b.api.flush();
  }
  assert.deepEqual(b.queue().map(({ body }) => body), [storedBody(old)]);
  assert.equal((await b.api.heldDrafts()).length, 0);
  await b.api.enqueue("/save", "name=New");
  b.fetch(async (url, options) => options.method === "GET" ? notSaved : saved);
  await b.advance(1000);
  assert.deepEqual(b.calls, live ? [undefined, undefined, old, "name=New"] : [old, undefined, undefined, old, "name=New"]);
  assert.deepEqual(b.queue(), []);
}

async function replayKeepsCredentialPolicy() {
  const storage = sharedStorage();
  const first = browser(false, storage);
  const form = { "hx-post": "https://other.example.test/save", "data-autosave": "1" };
  first.navigator.onLine = false;
  for (const withCredentials of [false, true]) {
    await first.sendRequest(first.configureRequest(form, { credentials: String(withCredentials) },
      {}, {}, { withCredentials }));
  }
  const next = browser(false, storage);
  next.credentials((url) => url === form["hx-post"] ? {"X-CSRF-Token":"fresh-csrf"} : {});
  const credentials = [];
  next.fetch(async (url, options) => {
    assert.equal(url, form["hx-post"]);
    credentials.push(options.credentials);
    return saved;
  });
  await next.api.flush();
  assert.deepEqual(credentials, ["same-origin", "include"]);
  assert.deepEqual(next.queue(), []);
}

async function quotaDoesNotShortenRetryAfter(storage, storageRecovers, live = false, ordinary = false) {
  const first = browser(false, storage);
  const second = browser(false, storage);
  const commits = [];
  const start = first.now();
  const blockedWrite = deferred();
  const old = live ? "name=Old&csrf=csrf" : "name=Old";
  const response = { status: ordinary ? 503 : 429, headers: new Headers({ "Retry-After": "5" }) };
  const save = async (url, { method, body }) => {
    if (method === "GET") return notSaved;
    commits.push([body, first.now() - start]);
    return saved;
  };
  second.fetch(save);
  storage.write = (key, value) => {
    if (key.startsWith("togavsu-forms:entry:") && JSON.parse(value)?.retryAt) {
      blockedWrite.resolve();
      throw new Error("QuotaExceededError");
    }
  };
  let turn;
  if (live) {
    const form = { "hx-post": "/save", "data-autosave": "1", ...ordinary && { "data-autosave-response": "" } };
    turn = first.sendRequest(first.configureRequest(form, { name: "Old" }), async () => response);
  } else {
    await first.api.enqueue("/save", old, {}, undefined, undefined, ordinary ? "" : undefined);
    first.fetch(async () => response);
    turn = first.api.flush();
  }
  await blockedWrite.promise;
  first.fetch(save);
  await second.api.enqueue("/save", "name=New");
  const next = second.api.flush();
  await new Promise(setImmediate);
  assert.deepEqual(live ? first.liveCalls : first.calls, [old]);
  assert.deepEqual(second.calls, [], "the other tab cannot replay before the retry time is shared");
  if (storageRecovers) {
    delete storage.write;
    await first.advance(1000);
    await Promise.all([turn, next]);
    assert.equal(first.queue()[0].retryAt, start + 5000);
    assert.deepEqual(commits, []);
    await first.advance(3999);
  } else {
    await first.advance(4999);
  }
  await new Promise(setImmediate);
  assert.deepEqual(commits, []);
  await first.advance(1);
  await Promise.all([turn, next, first.api.flush()]);
  assert.deepEqual(commits, [[old, 5000], ["name=New", 5000]]);
  assert.deepEqual(first.queue(), []);
  assert.equal((await first.api.heldDrafts()).length, 0);
}

async function maskedDraftStaysInMemory() {
  const storage = sharedStorage();
  const tab = browser(false, storage);
  const other = browser(false, storage);
  const writes = [];
  storage.write = (_, value) => writes.push(value);
  const form = { "hx-post": "/save", "data-autosave": "1", "data-autosave-response": "" };
  const field = "people[0].masked";
  const answer = "fixture-sensitive-value";
  const controls = { "[data-autosave-masked='1']": [{ name: field, value: answer }] };
  let send;
  await tab.sendRequest(tab.configureRequest(form, { [field]: answer }, controls), async (body) => {
    send = body;
    assert.equal(new URLSearchParams(body).get(field), answer);
    assert.equal(tab.queue().length, 0, "the live POST has no durable body");
    return { status: 503 };
  });
  assert.equal(other.queue().length, 0, "backoff leaves only a shared position");
  tab.fetch(async () => ({ status: 422 }));
  await tab.advance(1000);
  assert.deepEqual(tab.calls, [send]);
  assert.deepEqual(Array.from(await tab.api.heldDrafts(), ({ body, heldStatus }) => [body, heldStatus]), [[storedBody(send), 422]]);
  assert.equal((await other.api.heldDrafts()).length, 0);
  assert.ok(writes.length > 0, "the queue reserved a shared position");
  assert.ok(writes.every((value) => !value.includes(answer)), "no storage write contains the masked answer");
}

async function abortAfterMarkingPendingBeforePost() {
  const storage = sharedStorage();
  const tab = browser(false, storage);
  const form = { "hx-post": "/save", "data-autosave": "1", "data-autosave-response": "" };
  const request = tab.configureRequest(form, { name: "Cancelled before sending" });
  storage.write = (key, value) => {
    if (!key.startsWith("togavsu-forms:entry:") || JSON.parse(value)?.prepared !== 2) return;
    delete storage.write;
    tab.listeners["htmx:abort"]({ detail: { elt: request.elt } });
  };
  await tab.sendRequest(request);
  assert.deepEqual(tab.liveCalls, []);
  assert.equal((await tab.api.heldDrafts()).length, 0, "an unsent ordinary POST needs no recovery");
  await tab.sendRequest(tab.configureRequest(form, { name: "Next" }));
  assert.deepEqual(tab.liveCalls, ["name=Next&csrf=csrf"]);
}

async function previousPerEntryDraftKeepsItsPlace() {
  const storage = sharedStorage();
  storage.now = () => 1000;
  const b = browser(false, storage);
  const id = "old-id-0";
  storage.values.set(`togavsu-forms:entry:${JSON.stringify(b.api.key)}:${id}`,
    JSON.stringify({ id, at: 5000, url: "/save", body: "name=Old", heldStatus: null }));
  await b.api.enqueue("/save", "name=New");
  await b.api.flush();
  assert.deepEqual(b.calls, ["name=Old", "name=New"], "existing per-entry drafts predate newly positioned saves");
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
  b.fetch(async () => saved);
  await b.advance(1000);
  assert.deepEqual(b.queue(), []);
  assert.deepEqual(b.calls.slice(-2).map((body) => new URLSearchParams(body).get("kids[0].__row")), ["one", "two"]);
  assert.deepEqual(b.liveCalls, []);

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
  b.prepare((url, options) => fetch(url, options));
  const replayStatuses = [];
  b.fetch(async (url, options) => {
    const res = await post(url, options);
    replayStatuses.push(res.status);
    return res;
  });
  const clear = b.configureRequest(form, { ...row, "kids[0].masked": "__clear__" });
  await b.sendRequest(clear, async (body) => {
    const res = await post(url, { headers: { "Content-Type": "application/x-www-form-urlencoded" }, body });
    assert.equal(res.status, 503);
    return res.status;
  });
  await b.advance(1000);
  assert.deepEqual(replayStatuses, [503]);
  assert.deepEqual(b.queue().map(({ body }) => body), b.liveCalls.map(storedBody));
  assert.equal(new URLSearchParams(b.queue()[0].body).get("csrf"), "", "persisted draft must not retain CSRF credentials");
  assert.equal((await b.api.heldDrafts()).length, 0);
  const unknown = b.configureRequest(form, { ...row, "kids[0].masked.__unknown": ["0", "1"] });
  await b.sendRequest(unknown);
  await b.advance(2000);
  assert.equal(b.liveCalls.length, 1, "the newer edit joined the queue");
  assert.deepEqual(replayStatuses, [503, 204, 204]);
  assert.equal(b.calls.length, 3);
  assert.equal(b.calls[1], b.calls[0]);
  assert.ok(b.calls.every(body => new URLSearchParams(body).get("csrf") === "csrf"), "replay must restore the live CSRF credential");
  assert.equal(new URLSearchParams(b.calls[0]).get("kids[0].masked"), "__clear__");
  assert.equal(new URLSearchParams(b.calls[2]).getAll("kids[0].masked.__unknown").at(-1), "1");
  assert.deepEqual(b.queue(), []);
  assert.equal((await b.api.heldDrafts()).length, 0);
}

async function publicProxyRejectionIsHeld(baseURI) {
  const storage = sharedStorage();
  storage.baseURI = baseURI;
  const b = browser(true, storage);
  const old = "name=" + "x".repeat(32);
  const removed = "name=Removed";
  const newer = "name=New";
  const statuses = [];
  const exposed = [];
  async function throughProxy(url, options) {
    const headers = new Headers(options.headers);
    const preflight = await fetch(url, { method: "OPTIONS", headers: {
      Origin: "null",
      "Access-Control-Request-Method": options.method,
      "Access-Control-Request-Headers": Array.from(headers.keys()).join(", "),
    } });
    const allowed = preflight.headers.get("Access-Control-Allow-Headers")?.toLowerCase().split(", ") ?? [];
    if (!preflight.ok || Array.from(headers.keys()).some((name) => !allowed.includes(name))) {
      throw new TypeError("Preflight failed");
    }
    headers.set("Origin", "null");
    const response = await fetch(url, { ...options, headers });
    // Node fetch does not enforce the browser's credentialed CORS check.
    if (response.headers.get("Access-Control-Allow-Origin") !== "null" ||
        response.headers.get("Access-Control-Allow-Credentials") !== "true") {
      await response.arrayBuffer();
      throw new TypeError("Response failed CORS");
    }
    statuses.push(response.status);
    exposed.push(response.headers.get("Access-Control-Expose-Headers"));
    return response;
  }
  b.fetch(throughProxy);
  // The oversized POST reaches the real public proxy before it needs a
  // module database. The fixture grants preparation for that POST.
  b.prepare((url, options) => new URL(url).pathname === "/p/forms/save" ? prepared : throughProxy(url, options));
  await b.api.enqueue("/p/forms/save", old);
  await b.api.enqueue("/p/forms/removed", removed, { "If-Match": '"1"' });
  await b.api.enqueue("/m/missing/save", "name=Removed+frame");
  await b.api.enqueue("/m/forms/save", newer);
  await b.api.flush();
  assert.deepEqual(statuses, [413, 404, 404, 204, 204]);
  assert.deepEqual(exposed, Array(5).fill("Retry-After, X-Togavsu-Autosave, X-Togavsu-Autosave-Revision, HX-Redirect, HX-Refresh, HX-Location, HX-Trigger, HX-Trigger-After-Swap, HX-Trigger-After-Settle"));
  assert.deepEqual(b.calls, [old, newer]);
  assert.deepEqual(Array.from(await b.api.heldDrafts(), ({ body, heldStatus }) => [body, heldStatus]), [[old, 413], [removed, 404], ["name=Removed+frame", 404]]);
  await b.advance(1000);
  assert.deepEqual(b.calls, [old, newer], "the acknowledgment settled the save");
}

async function main() {
  if (process.argv[2] === "--public-proxy") {
    await publicProxyRejectionIsHeld(process.argv[3]);
    return;
  }
  if (process.argv[2]) {
    await maskedRepeatingRowThroughHandler(process.argv[2]);
    return;
  }
  const both = storageWithIndexedDB();
  both.locks = sharedStorage().locks;
  const fallback = { ...both, locks: { request: async () => { throw new Error("Web Locks unavailable"); } } };
  const review = await Promise.allSettled([
    retriesUncoveredFields(), sharedFormTemplate(), failedLockBackend(), liveJoinsFailedReplay(),
    dropsOldFormatBeforeSaving(), liveBodyIsStoredUntilConfirmed(),
    liveSendPersistsDraftWhenStorageRecoversDuringPreparation(), customAutosaveMarkup(),
    onlyMatchingFormRefreshesToken(), queuedResponseMustMatchBeforeRefreshingCredentials(),
    credentialRefreshChecksFormAfterPreparation(), queuedHTMXUsesOnlyACurrentUniqueForm(),
    credentialsCannotOverrideOfflineMarker(), recoveredIndexedDBStillWaitsForLiveSend(),
    csrfRefreshPrefersFormHeaders(), waitingSaveKeepsRequestHeaders(),
    waitingSaveKeepsRequestHeaders({ values: new Map() }), opaqueDraftShowsStorageFailure(),
    liveRejectionIsHeldWithoutRetry(), invalidReplayDoesNotBlockNextDraft(),
    quotaKeepsOrderAcrossTabs(sharedStorage(), false), quotaKeepsOrderAcrossTabs(storageWithIndexedDB(), true),
    quotaWithoutPlaceholderSignalsFailureAndWaits(), closedQuotaOwnerDoesNotBlockQueue(),
    closedWaitingOwnerLeavesSanitizedDraftInOrder(),
    quotaWithoutSharedLocksDoesNotStrandOtherTabs(),
    staleCSRFAndHeldDrafts(false), staleCSRFAndHeldDrafts(true),
    identifiedAndUnidentifiedReplayInOrder(false), identifiedAndUnidentifiedReplayInOrder(true),
    stalledReplayLetsOtherFormsQueue(sharedStorage()), stalledReplayLetsOtherFormsQueue(storageWithIndexedDB()),
    stalledReplayLetsOtherFormsQueue(sharedStorage(), true),
    maskedUnknownClearStaysPending(), recoversAfterStorageFailure(), repeatingRowRemovalReplaysInOrder(),
    unreadableDraftsStillGetSharedPositions(), unpublishedDraftBlocksLaterPublication(),
    completeAcrossTabsWhenDraftCleanupFails(sharedStorage()), completeAcrossTabsWhenDraftCleanupFails(storageWithIndexedDB()),
    completeAcrossTabsWhenDraftCleanupFails(sharedStorage(), true),
    draftKeepsItsTurnWhenPlaceholderBecomesWritable(),
    offlineKeepsSaveInFlight(true), offlineKeepsSaveInFlight(false), previousPerEntryDraftKeepsItsPlace(),
    retriesWithoutNewEdits(true, "75"), retriesWithoutNewEdits(false, "date"), retriesWithoutNewEdits(false),
    interruptedResponseKeepsItsStatus(true), interruptedResponseKeepsItsStatus(false),
    acknowledgmentReleasesReplayWithOpenBody(), replayNavigationWaitsForMemoryDraft(), replayNavigationWaitsForMemoryDraft(true),
    replayNavigationStaysWithCurrentRequest(), navigationKeepsHeldDraftThroughCleanup(),
    ...["saved", "not saved", "failed", "hung", "landed after check"].map(checksHungReplay),
    checksUseFreshCredentialsAndHoldPermanentRejections(false, 404),
    checksUseFreshCredentialsAndHoldPermanentRejections(true, 403),
    reloadFindsACommittedDraftBeforeSending(), reloadKeepsTheOriginalReservation(), reloadChecksAnInterruptedPost(), ordinaryOfflineAutosaveUsesOnlyPost(),
    ordinaryReplayStopsAtRedirect(), ordinaryHungSaveHoldsLaterEdits(false), ordinaryHungSaveHoldsLaterEdits(true),
    queuedHTMXStopsAtRedirect(307), queuedHTMXStopsAtRedirect(308),
    ordinaryInterruptedPostSurvivesReload(false), ordinaryInterruptedPostSurvivesReload(true),
    ordinaryGatewayErrorHoldsLaterEdits(502), ordinaryGatewayErrorHoldsLaterEdits(504), ordinaryHoldRequiresExplicitRecovery(),
    deniedPreparationDoesNotBlockLaterDrafts(), receiptBackoffLetsOtherResponsesSave(false), receiptBackoffLetsOtherResponsesSave(true),
    ...[undefined, "0", "not-a-revision", "9223372036854775808"].map(invalidPreparationKeepsDraft),
    interruptedRevisionlessDraftNeverSendsAgain(),
    ...[false, true].flatMap((live) => ["saved", "not saved", "legacy"].map((outcome) => checksBareSave(live, outcome))),
    checksBareSave(true, "saved", true), checksBareSave(false, "saved", true),
    checksBareSave(false, "hung"), checksBareSave(false, "bad status"), checksBareSave(false, "retry after"),
    resumesAnUnconfirmedSave(true), resumesAnUnconfirmedSave(false),
    errorResponsesReleaseReplayWithOpenBody(), enqueueDropsCredentialHeaders(),
    unsuccessfulAcknowledgmentKeepsDraft(true, { status: 200, url: "https://forms.example.test/sign-in" }),
    unsuccessfulAcknowledgmentKeepsDraft(true, { ...saved, url: "https://forms.example.test/other-save" }),
    unsuccessfulAcknowledgmentKeepsDraft(true, { status: 204, url: "https://forms.example.test/sign-in" }),
    unsuccessfulAcknowledgmentKeepsDraft(true, { status: 204, url: "https://forms.example.test/save" }),
    unsuccessfulAcknowledgmentKeepsDraft(false, { status: 200, url: "https://forms.example.test/sign-in" }),
    unsuccessfulAcknowledgmentKeepsDraft(false, { ...saved, url: "https://forms.example.test/other-save" }),
    unsuccessfulAcknowledgmentKeepsDraft(false, { ...saved, redirected: true, url: "https://forms.example.test/save" }),
    unsuccessfulAcknowledgmentKeepsDraft(false, { status: 0, type: "opaqueredirect" }),
    unsuccessfulAcknowledgmentKeepsDraft(false, { status: 204, redirected: true, url: "https://forms.example.test/save" }),
    unsuccessfulAcknowledgmentKeepsDraft(false, { status: 204 }),
    unsuccessfulAcknowledgmentKeepsDraft(false, { status: 204, url: "https://forms.example.test/save" }),
    unsuccessfulAcknowledgmentKeepsDraft(false, { status: 204, url: "https://forms.example.test/save", headers: new Headers({ "X-Togavsu-Autosave": "pending" }) }),
    quotaDoesNotShortenRetryAfter(sharedStorage(), true),
    quotaDoesNotShortenRetryAfter(sharedStorage(), true, true),
    quotaDoesNotShortenRetryAfter(storageWithIndexedDB(), false), replayKeepsCredentialPolicy(),
    quotaDoesNotShortenRetryAfter(sharedStorage(), false, false, true),
    quotaDoesNotShortenRetryAfter(sharedStorage(), false, true, true), maskedDraftStaysInMemory(),
    abortAfterMarkingPendingBeforePost(),
    liveAndReplayShareOrder(sharedStorage(), false), liveAndReplayShareOrder(sharedStorage(), true),
    liveAndReplayShareOrder(storageWithIndexedDB(), false), liveAndReplayShareOrder(storageWithIndexedDB(), true),
    liveAndReplayShareOrder(both, false, fallback),
  ]);
  const failures = review.filter((result) => result.status === "rejected");
  if (failures.length) throw new AggregateError(failures.map((result) => result.reason));
  await ordinaryUnacknowledgedSuccessIsHeld();
  await opaqueOnlineSaveDoesNotReportStorageFailure();
  await checks(false);
  await checks(true);
  await overlappingTabs(sharedStorage());
  await overlappingTabs(storageWithIndexedDB());
  // JSON bodies can be partial patches, so each stays queued and replays in order.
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
  jsonRetry.fetch(async (url, { body }) => body === newerPatch ? saved : { status: 503 });
  await jsonRetry.api.flush();
  jsonRetry.fetch(async () => saved);
  await jsonRetry.advance(1000);
  assert.deepEqual(jsonRetry.calls, [olderPatch, olderPatch, newerPatch]);
  assert.deepEqual(jsonRetry.queue(), []);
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
