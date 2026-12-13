#!/usr/bin/env node
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { webcrypto: crypto } = require("node:crypto");

const source = fs.readFileSync(path.join(__dirname, "autosave.go"), "utf8");
const queue = source.split("const OfflineQueueJS = `")[1].split("`\n\n// RepeatingJS")[0];
const htmx = fs.readFileSync(path.join(__dirname, "../../../web/static/thirdparty/htmx-2.0.11.min.js"), "utf8");

// HTMX supplies the debounce, request admission, form serialization and headers.
// The test DOM only supplies the browser primitives used by this fixture.
class BrowserEvent {
  constructor(type, init = {}) { Object.assign(this, { type }, init); }
  preventDefault() { if (this.cancelable) this.defaultPrevented = true; }
}

class EventTarget {
  listeners = new Map();
  addEventListener(type, listener, options = {}) {
    if (!this.listeners.has(type)) this.listeners.set(type, new Map());
    this.listeners.get(type).set(listener, { capture: options === true || !!options.capture, once: options.once });
  }
  removeEventListener(type, listener) { this.listeners.get(type)?.delete(listener); }
  runListeners(event, capture) {
    const listeners = this.listeners.get(event.type);
    for (const [listener, options] of listeners ?? []) {
      if (options.capture !== capture) continue;
      const { once } = options;
      if (once) listeners.delete(listener);
      listener.call(this, event);
    }
    if (!capture) this["on" + event.type]?.(event);
  }
  dispatchEvent(event) {
    event.target = this;
    const ancestors = [];
    for (let parent = this.parentNode; parent; parent = parent.parentNode) ancestors.push(parent);
    for (let i = ancestors.length - 1; i >= 0; i--) ancestors[i].runListeners(event, true);
    this.runListeners(event, true);
    this.runListeners(event, false);
    if (event.bubbles) for (const target of ancestors) target.runListeners(event, false);
    return !event.defaultPrevented;
  }
}

class Element extends EventTarget {
  childNodes = [];
  classList = { add() {}, remove() {} };
  attrs = new Map();
  constructor(tag, attrs = {}) {
    super();
    this.tagName = tag.toUpperCase();
    for (const [name, value] of Object.entries(attrs)) this.setAttribute(name, value);
  }
  get parentElement() { return this.parentNode instanceof Element ? this.parentNode : null; }
  get attributes() { return Array.from(this.attrs, ([name, value]) => ({ name, value })); }
  get id() { return this.getAttribute("id") || ""; }
  set id(value) { this.setAttribute("id", value); }
  get name() { return this.getAttribute("name") || ""; }
  get type() { return this.getAttribute("type"); }
  getAttribute(name) { return this.attrs.get(name) ?? null; }
  hasAttribute(name) { return this.attrs.has(name); }
  setAttribute(name, value) { this.attrs.set(name, value); }
  removeAttribute(name) { this.attrs.delete(name); }
  appendChild(child) { child.parentNode = this; this.childNodes.push(child); }
  remove() {
    const siblings = this.parentNode.childNodes;
    siblings.splice(siblings.indexOf(this), 1);
    this.parentNode = null;
  }
  getRootNode() { return this.parentNode?.getRootNode() ?? this; }
  isSameNode(other) { return this === other; }
  matches(selectors) {
    return selectors.split(",").some((selector) => {
      selector = selector.trim();
      if (selector.startsWith("#")) return this.id === selector.slice(1);
      const match = /^([a-z]*)?(?:\[([\w-]+)(?:=['"]?([\w-]+)['"]?)?\])?$/.exec(selector);
      if (!match) return false;
      const [, tag, attr, value] = match;
      return (!tag || this.tagName === tag.toUpperCase()) &&
        (!attr || this.hasAttribute(attr) && (value === undefined || this.getAttribute(attr) === value));
    });
  }
  closest(selectors) { return this.matches(selectors) ? this : this.parentElement?.closest(selectors) ?? null; }
  querySelectorAll(selectors) {
    return this.childNodes.flatMap((node) => [
      ...(node.matches(selectors) ? [node] : []), ...node.querySelectorAll(selectors),
    ]);
  }
  querySelector(selectors) { return this.querySelectorAll(selectors)[0] ?? null; }
}

class Document extends EventTarget {
  createElement(tag) { return new Element(tag); }
  getRootNode() { return this; }
}
class HTMLFormElement extends Element {
  get elements() { return this.querySelectorAll("input"); }
}
class FormData {
  values = new Map();
  constructor(form) {
    for (const control of form?.elements ?? []) this.append(control.name, control.value);
  }
  append(key, value) {
    if (!this.values.has(key)) this.values.set(key, []);
    this.values.get(key).push(String(value));
  }
  has(key) { return this.values.has(key); }
  getAll(key) { return this.values.get(key) ?? []; }
  delete(key) { this.values.delete(key); }
  keys() { return this.values.keys(); }
  forEach(callback) {
    for (const [key, values] of this.values) for (const value of values) callback(value, key);
  }
}

async function checkScriptOrder(inlineQueueFirst) {
  const window = new EventTarget();
  const document = Object.assign(new Document(), {
    baseURI: "https://forms.example.test/page", readyState: "loading",
    body: new Element("body"),
    querySelectorAll(selectors) {
      return this.body.querySelectorAll(selectors);
    },
  });
  document.body.parentNode = document;
  const location = new URL(document.baseURI);
  const form = new HTMLFormElement("form", {
    "data-autosave": "1",
    "data-autosave-id": "response-a:screen-1",
    "data-autosave-response": "response-a",
    "hx-post": "/save",
    "hx-trigger": "change delay:400ms, input delay:400ms",
    "hx-include": "this",
    "hx-swap": "none",
    "hx-headers": '{"x-CsRf-ToKeN":"header-only"}',
  });
  const name = Object.assign(new Element("input", { name: "name" }), { value: "first" });
  const masked = Object.assign(new Element("input", { name: "masked", "data-autosave-masked": "1" }), { value: "" });
  form.appendChild(name);
  form.appendChild(masked);
  document.body.appendChild(form);

  const sent = [];
  const replayedHeaders = [];
  const checks = [];
  const preparations = [];
  let checkAcknowledgment = "saved";
  const saveAcknowledged = { status: 204, headers: new Headers({ "X-Togavsu-Autosave": "saved" }) };
  let replayResponse = () => saveAcknowledged;
  const opened = [];
  const requests = [];
  let live;
  class XMLHttpRequest extends EventTarget {
    headers = {};
    upload = new EventTarget();
    open(verb, url) { this.readyState = 1; this.url = url; opened.push({ verb, url }); }
    setRequestHeader(key, value) {
      key = key.toLowerCase();
      this.headers[key] = this.headers[key] === undefined ? value : `${this.headers[key]}, ${value}`;
    }
    getResponseHeader(name) { return this.responseHeaders?.get(name) ?? null; }
    overrideMimeType() {}
    send(body) {
      requests.push({ ...opened.at(-1), body });
      sent.push({ body, csrf: this.headers["x-csrf-token"] });
      assert.equal(live, undefined);
      live = this;
    }
    abort() {
      this.readyState = 0;
      if (live !== this) return;
      live = undefined;
      this.dispatchEvent(new BrowserEvent("abort"));
      this.dispatchEvent(new BrowserEvent("loadend"));
    }
    fail(type = "error") {
      live = undefined;
      this.readyState = 4;
      this.status = 0;
      this.dispatchEvent(new BrowserEvent(type));
      this.dispatchEvent(new BrowserEvent("loadend"));
    }
    succeed() {
      this.respond(204, new Headers({ "X-Togavsu-Autosave": "saved" }));
    }
    receiveHeaders(status, headers) {
      this.readyState = 2;
      this.status = status;
      this.responseURL = new URL(this.url, document.baseURI).href;
      this.responseHeaders = headers;
      this.dispatchEvent(new BrowserEvent("readystatechange"));
    }
    respond(status, headers, responseURL = new URL(this.url, document.baseURI).href) {
      live = undefined;
      this.readyState = 4;
      this.status = status;
      this.responseURL = responseURL;
      this.responseHeaders = headers;
      this.dispatchEvent(new BrowserEvent("load"));
      this.dispatchEvent(new BrowserEvent("loadend"));
    }
  }
  const values = new Map();
  let rejectStorage = false;
  const localStorage = {
    get length() { return values.size; },
    key(index) { return Array.from(values.keys())[index]; },
    getItem(key) { return values.get(key) ?? null; },
    setItem(key, value) {
      if (rejectStorage) throw new Error("QuotaExceededError");
      values.set(key, value);
    },
    removeItem(key) { values.delete(key); },
  };
  const timers = new Map();
  const start = Date.now();
  let elapsed = 0;
  window.setTimeout = (fn, delay) => { timers.set(fn, elapsed + (delay ?? 0)); return fn; };
  window.clearTimeout = (fn) => timers.delete(fn);
  async function advance(ms) {
    elapsed += ms;
    for (const [run, at] of timers) {
      if (at > elapsed) continue;
      timers.delete(run);
      await run();
    }
    await new Promise(setImmediate);
  }
  const locks = new Map();
  const globals = {
    window, document, location, localStorage, Element, Document, HTMLFormElement,
    HTMLInputElement: Element, HTMLSelectElement: class {}, HTMLAnchorElement: class {},
    DocumentFragment: class {}, ShadowRoot: class {}, File: class {},
    XPathEvaluator: class { createExpression() { return { evaluate: () => ({ iterateNext: () => null }) }; } },
    navigator: { onLine: true, locks: {
      request(name, work) {
        const next = (locks.get(name) || Promise.resolve()).then(work);
        locks.set(name, next.catch(() => {}));
        return next;
      },
    } }, XMLHttpRequest, FormData, URL, URLSearchParams,
    Event: BrowserEvent, CustomEvent: BrowserEvent, Headers, AbortController, crypto,
    btoa,
    Date: class extends Date { static now() { return start + elapsed; } },
    clearTimeout: (fn) => timers.delete(fn),
    fetch: async (url, { method, body, headers, signal, redirect }) => {
      if (headers["X-Togavsu-Autosave-Prepare"]) {
        preparations.push(url);
        return { status: 204, headers: new Headers({ "X-Togavsu-Autosave": "not-saved", "X-Togavsu-Autosave-Revision": "7" }) };
      }
      if (method === "GET") {
        checks.push({ url, headers });
        return { status: 204, headers: new Headers({ "X-Togavsu-Autosave": checkAcknowledgment }) };
      }
      assert.equal(live, undefined, "replay waits for the live HTMX request");
      if (!new Headers(headers).has("X-Togavsu-Forms-Offline")) {
        assert.equal(redirect, "manual", "live autosave must use manual redirect handling");
        requests.push({ ...opened.at(-1), body });
        const requestHeaders = Object.fromEntries(new Headers(headers).entries());
        sent.push({body, csrf:requestHeaders["x-csrf-token"]});
        return new Promise((resolve,reject) => {
          let received = false, resolveBody, rejectBody;
          const bodyPromise = new Promise((done,fail) => {resolveBody=done;rejectBody=fail;});
          // A manual redirect discards its response body; avoid unhandled rejections.
          bodyPromise.catch(() => {});
          const request = {
            headers:requestHeaders, readyState:1,
            receiveHeaders(status, responseHeaders, responseURL = url) {
              received=true; this.readyState=2;
              resolve({status,url:responseURL,headers:responseHeaders || new Headers(),text:() => bodyPromise});
            },
            respond(status,responseHeaders,responseURL) {
              if (!received) this.receiveHeaders(status,responseHeaders,responseURL);
              this.readyState=4; live=undefined; resolveBody("");
            },
            succeed() {this.respond(204,saveAcknowledged.headers);},
            fail() {this.readyState=4;live=undefined;if(received)rejectBody(new Error("lost body"));else reject(new Error("lost response"));},
          };
          live=request;
          signal.addEventListener("abort", () => {
            request.readyState=0;if(live===request)live=undefined;
            if(received)rejectBody(signal.reason);else reject(signal.reason);
          }, {once:true});
        });
      }
      sent.push({ body, csrf: headers["X-CSRF-Token"] });
      replayedHeaders.push(new Headers(headers));
      return replayResponse(body, signal);
    },
    console: { ...console, error(message) {
      if (!/^(htmx:(afterRequest|sendAbort|responseError),|Response Status Error Code (304|503) from \/save,)/.test(message)) console.error(message);
    } },
  };
  vm.createContext(globals);
  if (inlineQueueFirst) vm.runInContext(queue, globals);
  vm.runInContext(htmx, globals);
  window.htmx = globals.htmx;
  if (!inlineQueueFirst) vm.runInContext(queue, globals);
  window.htmx.process(form);
  document.body.setAttribute("data-autosave-credential-headers", "X-Module-Session");
  function setPageHeaders(event) {
    const { xhr } = event.detail;
    xhr.setRequestHeader("If-Match", '"current"');
    xhr.setRequestHeader("if-match", '"other"');
    xhr.setRequestHeader("Authorization", "request-auth");
    xhr.setRequestHeader("Cookie", "request-cookie");
    xhr.setRequestHeader("Proxy-Authorization", "request-proxy-auth");
    xhr.setRequestHeader("x-module-session", "request-session");
    xhr.setRequestHeader("X-Togavsu-Public-Step", "request-step");
    xhr.setRequestHeader("X-Togavsu-Context-Token", "request-context");
  }
  form.addEventListener("htmx:beforeRequest", setPageHeaders);

  async function debounce(type, input) {
    input.dispatchEvent(new BrowserEvent(type, { bubbles: true, cancelable: true }));
    assert.ok(Array.from(timers.values()).includes(elapsed + 400), "HTMX scheduled a debounce");
    await advance(400);
  }
  await debounce("input", name);
  assert.ok(live, "first debounced edit began a live HTMX request");
  let resume;
  function confirmLater(event) {
    event.preventDefault();
    resume = event.detail.issueRequest;
  }
  form.addEventListener("htmx:confirm", confirmLater);
  masked.value = "__clear__";
  await debounce("change", masked);
  await resume(true);
  form.removeEventListener("htmx:confirm", confirmLater);
  masked.value = "";
  name.value = "last";
  await debounce("input", name);

  assert.deepEqual(sent, [{ body: "name=first", csrf: "header-only" }]);
  const drafts = Array.from(values.entries())
    .filter(([key]) => key.startsWith("togavsu-forms:entry:"))
    .map(([, value]) => JSON.parse(value))
    .filter((entry) => entry.body);
  assert.deepEqual(drafts.map(({ body }) => body), ["name=first", "name=first&masked=__clear__", "name=last"]);
  const credentials = ["Authorization", "Cookie", "Proxy-Authorization", "X-Module-Session",
    "X-Togavsu-Public-Step", "X-Togavsu-Context-Token"];
  for (const { headers } of drafts) {
    const captured = new Headers(headers);
    assert.equal(captured.get("If-Match"), '"current", "other"');
    for (const key of credentials) {
      assert.equal(captured.has(key), false, `${key} belongs only on the live XHR`);
    }
  }
  assert.equal(form.getAttribute("hx-sync"), null);
  assert.equal(live.headers.authorization, "request-auth");
  assert.equal(live.headers["x-togavsu-autosave-revision"], "7");
  replayResponse = (body) => body === "name=last" ? { status: 204, headers: new Headers() } : saveAcknowledged;
  checkAcknowledgment = "not-saved";
  live.succeed();
  await window.TogavsuFormsOffline.flush();
  assert.deepEqual(sent, [
    { body: "name=first", csrf: "header-only" },
    { body: "name=first&masked=__clear__", csrf: "header-only" },
    { body: "name=last", csrf: "header-only" },
  ]);
  assert.equal(replayedHeaders.length, 2, "both waiting edits use fetch on the first send");
  assert.equal(checks.length, 1, "the bare 204 starts a status check before backoff");
  assert.equal(Array.from(values.values(), JSON.parse).find((entry) => entry.body)?.body, "name=last");
  replayResponse = () => saveAcknowledged;
  await advance(1000);
  assert.equal(checks.length, 2, "the queue checks again before resending");
  checkAcknowledgment = "saved";
  checks.length = 0;
  assert.equal(replayedHeaders.length, 3);
  for (const headers of replayedHeaders) {
    assert.equal(headers.get("If-Match"), '"current", "other"');
    for (const key of credentials) {
      const firstSend = headers !== replayedHeaders.at(-1);
      assert.equal(headers.has(key), firstSend && key !== "Cookie" && key !== "Proxy-Authorization");
    }
  }
  await resume(true);
  await window.TogavsuFormsOffline.flush();
  assert.equal(sent.length, 4, "the same continuation cannot send a finished edit twice");
  form.removeEventListener("htmx:beforeRequest", setPageHeaders);

  globals.navigator.onLine = false;
  const outcomes = [];
  form.addEventListener("togavsu:autosaveQueued", (event) => outcomes.push(event.detail.queued));
  form.addEventListener("htmx:sendAbort", () => outcomes.push("aborted"));
  form.addEventListener("htmx:sendError", () => outcomes.push("send error"));
  const offline = window.htmx.ajax("POST", "/save", { source: form });
  await offline;
  assert.deepEqual(outcomes, [true], "a queued htmx.ajax resolves and emits the queued outcome");
  assert.equal(live, undefined);
  globals.navigator.onLine = true;
  await window.TogavsuFormsOffline.flush();
  const cancelled = window.htmx.ajax("POST", "/save", { source: form });
  await new Promise(setImmediate);
  const beforeAbort = sent.length;
  window.htmx.trigger(form, "htmx:abort");
  await assert.rejects(cancelled);
  assert.deepEqual(outcomes, [true, "aborted"], "a real cancellation still signals abort");
  await window.TogavsuFormsOffline.flush();
  await advance(1000);
  assert.equal(sent.length, beforeAbort, "an explicit abort retires the draft");
  const beforeSend = window.htmx.ajax("POST", "/save", { source: form });
  window.htmx.trigger(form, "htmx:abort");
  await assert.rejects(beforeSend);
  await window.TogavsuFormsOffline.flush();
  assert.equal(sent.length, beforeAbort, "an abort before the POST retires the draft");
  assert.equal(outcomes.pop(), "aborted");

  for (const tagged of [true, false]) {
    if (!tagged) form.removeAttribute("data-autosave-response");
    const blocker = window.htmx.ajax("POST", "/save", { source: form });
    await new Promise(setImmediate);
    assert.ok(live);
    await window.htmx.ajax("POST", "/save", { source: form });
    assert.equal(outcomes.pop(), true);
    let startReplay;
    const replayStarted = new Promise((resolve) => { startReplay = resolve; });
    let fetchSignal;
    replayResponse = (_, signal) => new Promise((resolve, reject) => {
      fetchSignal = signal;
      signal.addEventListener("abort", () => reject(signal.reason), { once: true });
      startReplay();
    });
    live.succeed();
    await blocker;
    const flushing = window.TogavsuFormsOffline.flush();
    await replayStarted;
    window.htmx.trigger(form, "htmx:abort");
    assert.equal(outcomes.pop(), "aborted");
    await flushing;
    assert.equal(fetchSignal.aborted, true, "HTMX abort cancels the active queued fetch");
    const held = await window.TogavsuFormsOffline.heldDrafts();
    assert.equal(held.length, tagged ? 0 : 1);
    if (!tagged) {
      assert.equal(held[0].heldStatus, 504);
      assert.equal(await window.TogavsuFormsOffline.recoverDraft(held[0].id), true);
    }
  }
  form.setAttribute("data-autosave-response", "response-a");
  replayResponse = () => saveAcknowledged;

  let afterRequest;
  const observeResult = (event) => { afterRequest = event.detail; };
  form.addEventListener("htmx:afterRequest", observeResult);
  const acknowledged = window.htmx.ajax("POST", "/save", { source: form });
  await new Promise(setImmediate);
  const acknowledgedSends = sent.length;
  live.receiveHeaders(200, saveAcknowledged.headers);
  live.fail();
  await acknowledged;
  await window.TogavsuFormsOffline.flush();
  form.removeEventListener("htmx:afterRequest", observeResult);
  assert.equal(afterRequest.successful, true, "a lost response body still completes the HTMX request");
  assert.deepEqual(outcomes, [true, "aborted"], "a saved acknowledgment suppresses the body error");
  assert.equal(values.size, 0);
  await advance(1000);
  assert.equal(sent.length, acknowledgedSends, "the acknowledged POST is never retried");

  const beforeLoss = sent.length;
  const networkFailure = window.htmx.ajax("POST", "/save", { source: form });
  await new Promise(setImmediate);
  live.fail();
  await networkFailure;
  assert.deepEqual(outcomes, [true, "aborted", true], "a network error resolves when the draft is queued");
  await advance(1000);
  assert.equal(sent.length, beforeLoss + 1, "a lost POST response with a saved receipt never resends");
  const hung = window.htmx.ajax("POST", "/save", { source: form });
  await new Promise(setImmediate);
  const stalled = live;
  await advance(59999);
  assert.equal(checks.length, 1, "the failed connection was checked before retry");
  assert.equal(live, stalled);
  await advance(1);
  await hung;
  assert.equal(live, undefined);
  assert.equal(stalled.readyState, 0);
  assert.equal(checks.length, 2);
  assert.deepEqual({ ...checks[1].headers }, {
    "X-Togavsu-Autosave-Check": stalled.headers["x-togavsu-autosave-draft"],
    "X-Togavsu-Autosave-Form": stalled.headers["x-togavsu-autosave-form"],
    "X-Togavsu-Autosave-Revision": "7",
  });
  assert.deepEqual(outcomes, [true, "aborted", true], "recovering a saved draft settles HTMX without a queued or abort event");
  await window.TogavsuFormsOffline.flush();
  assert.equal(values.size, 0);

  const beforeTimeout = sent.length;
  name.value = "Timed out";
  const timedOut = window.htmx.ajax("POST", "/save", { source: form });
  await new Promise(setImmediate);
  live.fail("timeout");
  await timedOut;
  assert.equal(outcomes.pop(), true, "a native XHR timeout resolves when the draft is queued");
  assert.equal(Array.from(values.values(), JSON.parse).find((entry) => entry.body)?.body, "name=Timed%20out");
  await advance(1000);
  assert.equal(sent.length, beforeTimeout + 1, "a saved timed-out request is not posted again");
  assert.equal(values.size, 0);

  form.removeAttribute("data-autosave-response");
  const preparedBeforeLegacy = preparations.length;
  const checkedBeforeLegacy = checks.length;
  const ordinary = window.htmx.ajax("POST", "/save", { source: form });
  await new Promise(setImmediate);
  assert.equal(live.headers["x-togavsu-autosave-draft"], undefined);
  live.respond(204, new Headers());
  await ordinary;
  await window.TogavsuFormsOffline.flush();
  assert.equal(preparations.length, preparedBeforeLegacy, "a POST-only route receives no preparation");
  assert.equal(checks.length, checkedBeforeLegacy, "ordinary success needs no receipt");
  assert.equal(values.size, 0);
  form.setAttribute("data-autosave-response", "response-a");

  const redirected = window.htmx.ajax("POST", "/save", { source: form });
  await new Promise(setImmediate);
  const draft = live.headers["x-togavsu-autosave-draft"];
  const sends = sent.length;
  live.respond(204, new Headers(), new URL("/after-save", document.baseURI).href);
  await redirected;
  await window.TogavsuFormsOffline.flush();
  assert.equal(checks.at(-1).url, new URL("/save", document.baseURI).href);
  assert.equal(checks.at(-1).headers["X-Togavsu-Autosave-Check"], draft);
  assert.equal(values.size, 0);
  await advance(1000);
  assert.equal(sent.length, sends, "a confirmed redirected save does not send again");
  globals.navigator.onLine = false;
  form.setAttribute("hx-request", '{"noHeaders":true}');
  name.value = "without HTMX headers";
  await debounce("input", name);
  const withoutHeaders = Array.from(values.values(), JSON.parse).find((entry) => entry.body);
  assert.deepEqual(withoutHeaders.headers, {}, "capture uses the XHR headers even when HTMX skips its configured headers");
  globals.navigator.onLine = true;
  await window.TogavsuFormsOffline.flush();
  assert.equal(replayedHeaders.at(-1).has("HX-Request"), false);
  form.removeAttribute("hx-request");

  globals.navigator.onLine = false;
  rejectStorage = true;
  form.removeAttribute("data-autosave-id");
  form.id = "screen-1";
  document.body.setAttribute("data-hx-vals", '{"response_id":"response-a"}');
  name.value = "quota edit";
  await debounce("input", name);
  const alert = form.querySelector("[data-autosave-storage-error]");
  assert.match(alert.textContent, /^Save failed\./);
  assert.equal(alert.getAttribute("role"), "alert");
  form.setAttribute("data-new-csrf", "new-header");
  form.setAttribute("hx-headers", 'js:{"X-CSRF-Token":this.getAttribute("data-new-csrf")}');
  globals.navigator.onLine = true;
  rejectStorage = false;
  await window.TogavsuFormsOffline.flush();
  assert.deepEqual(sent.at(-1), { body: "name=quota%20edit&response_id=response-a", csrf: "new-header" });
  assert.equal(form.querySelector("[data-autosave-storage-error]"), null);
  document.body.removeAttribute("data-hx-vals");

  globals.navigator.onLine = false;
  for (const [verb, url] of [["PATCH", "/other"], ["PATCH", "/save"], ["POST", "/other"]]) {
    const unrelated = window.htmx.ajax(verb, url, { source: form });
    assert.ok(live, "a non-autosave request goes straight to XHR");
    assert.deepEqual(requests.at(-1), { verb, url, body: "name=quota%20edit&masked=" });
    assert.equal(form.getAttribute("hx-sync"), null);
    live.succeed();
    await unrelated;
  }
  assert.equal(values.size, 0, "requests with another verb or URL never enter the autosave queue");

  globals.navigator.onLine = true;
  const errors = [];
  form.addEventListener("htmx:beforeSwap", (event) => { event.detail.shouldSwap = false; });
  form.addEventListener("htmx:responseError", (event) => errors.push(event.detail.xhr.status));
  for (const reportInHTMX of [false, true]) {
    if (reportInHTMX) window.htmx.config.responseHandling.unshift({ code: "304", error: true, swap: false });
    name.value = reportInHTMX ? "reported by HTMX" : "reported by the queue";
    const request = window.htmx.ajax("POST", "/save", { source: form });
    await new Promise(setImmediate);
    live.respond(304);
    await request;
    await new Promise(setImmediate);
    assert.equal(errors.length, reportInHTMX ? 2 : 1);
  }
  assert.deepEqual(errors, [304, 304]);
  const held = await window.TogavsuFormsOffline.heldDrafts();
  assert.deepEqual(Array.from(held, ({ heldStatus }) => heldStatus), [304, 304]);

  window.htmx.config.location = location;
  let refreshes = 0;
  location.reload = () => { refreshes++; };
  const navigationHeaders = new Headers({
    "HX-Redirect": "https://forms.example.test/sign-in", "HX-Refresh": "true", "HX-Location": "/sign-in",
  });
  name.value = "unsaved";
  const request = window.htmx.ajax("POST", "/save", { source: form });
  await new Promise(setImmediate);
  const requestsBefore = opened.length;
  if (inlineQueueFirst) {
    form.addEventListener("htmx:beforeSwap", ({ detail: { xhr } }) => {
      for (const header of navigationHeaders.keys()) assert.equal(xhr.getResponseHeader(header), null);
    });
    rejectStorage = true;
  }
  checkAcknowledgment = "not-saved";
  live.respond(inlineQueueFirst ? 503 : 200, navigationHeaders);
  await request;
  if (inlineQueueFirst) {
    assert.deepEqual(errors, [304, 304, 503]);
    assert.ok(Array.from(values.values(), JSON.parse).some(({ body, prepared }) =>
      body === "name=unsaved" && prepared === 2), "the pending body survives a storage failure during the POST");
    rejectStorage = false;
  }
  assert.equal(opened.length, requestsBefore, "HX-Location cannot send another XHR");
  assert.equal(refreshes, 0, "HX-Refresh cannot reload the page");
  await window.TogavsuFormsOffline.flush();
  assert.equal(location.href, document.baseURI, "an unacknowledged save cannot navigate away");
  assert.ok(Array.from(values.values(), (value) => JSON.parse(value)).some(({ body, heldStatus }) =>
    body === "name=unsaved" && !heldStatus), "the unsaved edit is still retryable");
  await advance(1000);
  checkAcknowledgment = "saved";

  for (const [header, value] of [
    ["HX-Redirect", "https://forms.example.test/next"], ["HX-Refresh", "true"],
    ["HX-Location", '{"path":"/next","push":"false"}'],
  ]) {
    const old = window.htmx.ajax("POST", "/save", { source: form });
    await new Promise(setImmediate);
    const first = live;
    rejectStorage = true;
    name.value = "newer for " + header;
    const waiting = window.htmx.ajax("POST", "/save", { source: form });
    await waiting;
    assert.equal(live, first);
    assert.equal(form.querySelector("[data-autosave-storage-error]").getAttribute("role"), "alert");
    const triggered = [];
    let releaseReplay;
    replayResponse = () => new Promise((resolve) => { releaseReplay = resolve; });
    form.addEventListener("autosave-saved", (event) => triggered.push(event.detail.field), { once: true });
    first.respond(204, new Headers({
      "X-Togavsu-Autosave": "saved",
      "HX-Trigger": '{"autosave-saved":{"field":"name"}}',
      [header]: value,
    }));
    await old;
    assert.deepEqual(triggered, ["name"], "HTMX fires HX-Trigger before deferred navigation");
    await new Promise(setImmediate);
    assert.equal(live, undefined);
    assert.equal(typeof releaseReplay, "function");
    assert.equal(location.href, document.baseURI, header + " waited for the newer draft");
    assert.equal(refreshes, 0);

    if (header === "HX-Refresh") {
      // A durable retry is sufficient. The page can reload while the draft waits.
      rejectStorage = false;
      releaseReplay({ status: 503, headers: new Headers() });
    } else {
      rejectStorage = false;
      releaseReplay(saveAcknowledged);
    }
    replayResponse = () => saveAcknowledged;
    await window.TogavsuFormsOffline.flush();
    if (header === "HX-Redirect") {
      assert.equal(location.pathname, "/next");
      location.href = document.baseURI;
    } else if (header === "HX-Refresh") {
      assert.equal(refreshes, 1);
      const draft = Array.from(values.values(), JSON.parse).find(({ body, heldStatus }) => body && !heldStatus);
      assert.match(decodeURIComponent(draft.body), /newer for HX-Refresh/);
      refreshes = 0;
      await advance(1000);
    } else {
      assert.deepEqual(opened.at(-1), { verb: "GET", url: "/next" });
      live.succeed();
    }
  }
}

async function main() {
  await checkScriptOrder(false);
  await checkScriptOrder(true);
}

let completed = false;
process.on("beforeExit", () => {
  if (!completed) {
    console.error("Bundled HTMX autosave check did not finish");
    process.exitCode = 1;
  }
});
main().then(() => { completed = true; }).catch((error) => {
  completed = true;
  console.error(error);
  process.exitCode = 1;
});
