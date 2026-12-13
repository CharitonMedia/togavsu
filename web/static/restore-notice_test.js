#!/usr/bin/env node
// Behavioural check for restore-notice.js: runs the script in a small DOM stand-in with a
// clock and fetch the test drives (go test ./web/static runs this file with node).
"use strict";
const fs = require("fs");
const path = require("path");
const vm = require("vm");
const assert = require("assert");

const src = fs.readFileSync(path.join(__dirname, "restore-notice.js"), "utf8");
assert.ok(!/innerHTML|insertAdjacentHTML|outerHTML/.test(src), "restore-notice.js must build text with textContent only");

// ---- DOM stand-in -------------------------------------------------------------------
class Text {
  constructor(t) { this.nodeType = 3; this.data = String(t); this.parentNode = null; }
  get textContent() { return this.data; }
}
class Element {
  constructor(doc, tag) {
    this.ownerDocument = doc; this.nodeType = 1; this.tagName = tag.toUpperCase();
    this.childNodes = []; this.parentNode = null; this.attrs = {}; this.listeners = {}; this.className = ""; this.id = "";
    const self = this;
    this.classList = {
      add(c) { if (!this.contains(c)) self.className = (self.className + " " + c).trim(); },
      remove(c) { self.className = self.className.split(/\s+/).filter((x) => x && x !== c).join(" "); },
      contains(c) { return self.className.split(/\s+/).indexOf(c) >= 0; },
    };
  }
  appendChild(n) { if (n.parentNode) n.parentNode.removeChild(n); n.parentNode = this; this.childNodes.push(n); return n; }
  removeChild(n) { const i = this.childNodes.indexOf(n); if (i >= 0) this.childNodes.splice(i, 1); n.parentNode = null; return n; }
  get children() { return this.childNodes.filter((n) => n.nodeType === 1); }
  get textContent() { return this.childNodes.map((n) => n.textContent).join(""); }
  set textContent(v) { this.childNodes.forEach((n) => { n.parentNode = null; }); this.childNodes = []; if (v !== "") this.appendChild(new Text(v)); }
  setAttribute(k, v) { this.attrs[k] = String(v); }
  getAttribute(k) { return Object.prototype.hasOwnProperty.call(this.attrs, k) ? this.attrs[k] : null; }
  hasAttribute(k) { return Object.prototype.hasOwnProperty.call(this.attrs, k); }
  removeAttribute(k) { delete this.attrs[k]; }
  addEventListener(type, fn) { (this.listeners[type] = this.listeners[type] || []).push(fn); }
  dispatch(type, extra) { const e = event(type, this, extra); (this.listeners[type] || []).forEach((fn) => fn(e)); return e; }
  focus() { this.ownerDocument.activeElement = this; }
  all() { let out = []; this.children.forEach((c) => { out.push(c); out = out.concat(c.all()); }); return out; }
  getElementsByTagName(tag) { return this.all().filter((e) => e.tagName === tag.toUpperCase()); }
  find(pred) { return this.all().find(pred) || null; }
}
function event(type, target, extra) {
  return Object.assign({
    type, target, defaultPrevented: false, stopped: false,
    preventDefault() { this.defaultPrevented = true; },
    stopImmediatePropagation() { this.stopped = true; },
  }, extra || {});
}

// ---- One page load --------------------------------------------------------------------
function load(opts) {
  opts = opts || {};
  const doc = {
    activeElement: null, listeners: {},
    createElement(tag) { return new Element(doc, tag); },
    createTextNode(t) { return new Text(t); },
    addEventListener(type, fn) { (this.listeners[type] = this.listeners[type] || []).push(fn); },
    getElementById(id) { return this.body.id === id ? this.body : this.body.find((e) => e.id === id); },
    querySelectorAll(sel) {
      if (sel !== "iframe.module-frame, iframe.staff-banner-frame") throw new Error("unexpected selector " + sel);
      return this.body.all().filter((e) => e.tagName === "IFRAME" && (e.className === "module-frame" || e.className === "staff-banner-frame"));
    },
  };
  doc.body = new Element(doc, "body");
  doc.documentElement = new Element(doc, "html");
  doc.written = [];
  doc.open = () => { doc.written.push("open"); };
  doc.write = (t) => { doc.written.push(t); };
  doc.close = () => { doc.written.push("close"); };
  const winListeners = {};
  doc.dispatch = function (type, extra) {
    const e = event(type, doc.body, extra);
    for (const fn of doc.listeners[type] || []) { fn(e); if (e.stopped) break; }
    // Then the window's own listeners, as the event bubbles past the document.
    if (!e.stopped) for (const fn of winListeners[type] || []) { fn(e); if (e.stopped) break; }
    return e;
  };
  const main = doc.body.appendChild(new Element(doc, "main"));
  let box = null;
  if (opts.withBox !== false) {
    box = main.appendChild(new Element(doc, "div"));
    box.id = "restore-notice"; box.className = "restore-notice";
    box.setAttribute("role", "status"); box.setAttribute("aria-live", "polite"); box.setAttribute("hidden", "");
  }

  // Clock and timers the test drives.
  const t = { now: opts.now || 0, timers: [], seq: 0 };
  function addTimer(fn, ms, every) { const id = ++t.seq; t.timers.push({ id, fn, at: t.now + Math.max(0, ms), every: every ? ms : 0 }); return id; }
  function clear(id) { t.timers = t.timers.filter((x) => x.id !== id); }
  class FakeDate extends Date {
    constructor(...a) { if (a.length) super(...a); else super(t.now); }
    static now() { return t.now; }
  }

  const page = { requests: [], respond: () => ({ status: 200, body: { state: "none" } }), reloaded: 0, assigned: [], pushed: [] };
  const answer = (url, x) => ({
    status: x.status, redirected: !!x.redirected, url: x.url || url,
    headers: { get: (k) => ((x.headers || {})[k.toLowerCase()] || null) },
    json: () => (x.body === "html" ? Promise.reject(new Error("not json")) : Promise.resolve(x.body)),
    text: () => (x.text === "drop" ? Promise.reject(new Error("connection dropped")) : Promise.resolve(x.text || "")),
    blob: () => (x.text === "drop" ? Promise.reject(new Error("connection dropped")) : Promise.resolve(x.text || "")),
  });
  function fetch(url, init) {
    page.requests.push({ url, init, at: t.now });
    const r = page.respond(t.now, url, init);
    if (r === "network") return Promise.reject(new Error("network"));
    if (r && typeof r.then === "function") return r.then((x) => answer(url, x));
    return Promise.resolve(answer(url, r));
  }
  const storage = opts.storage || new Map();
  const window = {
    localStorage: { getItem: (k) => (storage.has(k) ? storage.get(k) : null), setItem: (k, v) => storage.set(k, String(v)) },
    location: { href: "https://firm.example/matters/1", reload() { page.reloaded++; }, assign(u) { page.assigned.push(u); } },
    addEventListener(type, fn) { (winListeners[type] = winListeners[type] || []).push(fn); },
    history: { pushState(state, title, u) { page.pushed.push(u); } },
  };
  class FormData {
    constructor(f, by) { this.list = (f.fields || []).slice(); if (by && by.name) this.list.push([by.name, by.value || ""]); }
    append(k, v) { this.list.push([k, v]); }
    forEach(fn) { this.list.forEach(([k, v]) => fn(v, k)); }
  }
  if (opts.respond) page.respond = opts.respond;
  vm.runInNewContext(src, {
    window, document: doc, fetch, Date: FakeDate, console, FormData, URLSearchParams, URL,
    setTimeout: (fn, ms) => addTimer(fn, ms, false), clearTimeout: clear,
    setInterval: (fn, ms) => addTimer(fn, ms, true), clearInterval: clear,
  });

  async function flush() { for (let i = 0; i < 10; i++) await new Promise((r) => setImmediate(r)); }
  async function advance(ms) {
    const end = t.now + ms;
    await flush();
    for (;;) {
      t.timers.sort((a, b) => a.at - b.at || a.id - b.id);
      const next = t.timers[0];
      if (!next || next.at > end) break;
      t.now = next.at;
      if (next.every) next.at += next.every; else clear(next.id);
      next.fn();
      await flush();
    }
    t.now = end;
  }
  // A module frame: what the page posts to it, and a way to post from it.
  function addFrame(cls) {
    const f = main.appendChild(new Element(doc, "iframe"));
    f.className = cls || "module-frame";
    const got = [];
    f.contentWindow = { postMessage(m, origin) { got.push({ m, origin }); } };
    f.got = got;
    f.ask = (data) => { for (const fn of winListeners.message || []) fn({ type: "message", data, source: f.contentWindow }); };
    return f;
  }
  const fromStranger = (data) => { const got = []; for (const fn of winListeners.message || []) fn({ type: "message", data, source: { postMessage(m) { got.push(m); } } }); return got; };
  Object.assign(page, {
    doc, box, storage, t, flush, advance, addFrame, fromStranger,
    overlay: () => doc.getElementById("restore-overlay"),
    lines: () => (box ? box.getElementsByTagName("p").map((p) => p.textContent) : []),
  });
  return page;
}

const timeOf = (iso) => new Date(iso).toLocaleString([], { hour: "numeric", minute: "2-digit" });
const dateOf = (iso) => new Date(iso).toLocaleString([], { month: "short", day: "numeric", year: "numeric" });
const RUNNING = "Keep this page open. Anything you typed stays on it. This box goes away when Togavsu is back.";
const BLOCKED = "This can't save while the restore runs. Press it again when Togavsu is back.";
const SAVE = "Save what you're working on now. Nobody can use Togavsu while the restore runs.";

const tests = [];
function test(name, fn) { tests.push({ name, fn }); }

test("no notice element: no poll", async () => {
  const p = load({ withBox: false });
  await p.advance(120000);
  assert.strictEqual(p.requests.length, 0);
});

test("none: hidden, polled at load and every 30 s with JSON accept and same-origin", async () => {
  const p = load();
  await p.flush();
  assert.strictEqual(p.requests.length, 1);
  assert.strictEqual(p.requests[0].url, "/api/v1/restore-notice");
  assert.strictEqual(p.requests[0].init.credentials, "same-origin");
  assert.strictEqual(p.requests[0].init.headers.Accept, "application/json");
  assert.ok(p.box.hasAttribute("hidden"));
  await p.advance(29999);
  assert.strictEqual(p.requests.length, 1);
  await p.advance(1);
  assert.strictEqual(p.requests.length, 2);
});

const startsAt = "2026-12-10T15:40:00Z";
const backup = "2026-12-09T03:00:00Z";
const reason = "Bad import <b>fix</b> & retry";
// The browser clock is far from starts_at on purpose: the countdown runs from seconds_left.
function scheduledServer(startMs) {
  return (now) => {
    const left = Math.ceil((startMs - now) / 1000);
    if (left > 0) return { status: 200, body: { state: "scheduled", starts_at: startsAt, seconds_left: left, reason, backup_made_at: backup, outcome: null, at: null, restore_id: null } };
    return { status: 200, body: { state: "running", starts_at: startsAt, seconds_left: null, reason, backup_made_at: backup, outcome: null, at: null, restore_id: null } };
  };
}

test("scheduled: banner text, reason as text, backup line, ticking countdown, 10 s polls", async () => {
  const p = load({ respond: scheduledServer(600000) });
  await p.flush();
  assert.ok(!p.box.hasAttribute("hidden"));
  assert.deepStrictEqual(p.lines(), [
    "Togavsu restore starts at " + timeOf(startsAt) + " (in 10:00).",
    SAVE,
    "Reason: " + reason,
    "Togavsu goes back to the backup from " + dateOf(backup) + " at " + timeOf(backup) + ". Anything saved after that won't be in it. Togavsu backs up the current data first, so an admin can get it back.",
  ]);
  assert.strictEqual(p.box.getElementsByTagName("strong").length, 1);
  assert.strictEqual(p.box.getElementsByTagName("b").length, 0, "the reason must not become markup");
  assert.ok(!p.box.classList.contains("urgent"));
  await p.advance(1000);
  assert.strictEqual(p.lines()[0], "Togavsu restore starts at " + timeOf(startsAt) + " (in 9:59).");
  await p.advance(9000);
  assert.strictEqual(p.requests.length, 2, "polls every 10 s while scheduled");
  assert.strictEqual(p.lines()[0], "Togavsu restore starts at " + timeOf(startsAt) + " (in 9:50).");
});

test("times show in the firm's time zone, named when it isn't this computer's, and the backup date has its year", async () => {
  const firm = Intl.DateTimeFormat().resolvedOptions().timeZone === "America/Chicago" ? "Asia/Tokyo" : "America/Chicago";
  const at = (iso) => new Date(iso).toLocaleString([], { hour: "numeric", minute: "2-digit", timeZone: firm, timeZoneName: "short" });
  const day = (iso) => new Date(iso).toLocaleString([], { month: "short", day: "numeric", year: "numeric", timeZone: firm });
  const p = load({ respond: () => ({ status: 200, body: { state: "scheduled", starts_at: startsAt, seconds_left: 600, reason: "", backup_made_at: backup, outcome: null, at: null, restore_id: null, time_zone: firm } }) });
  await p.flush();
  assert.strictEqual(p.lines()[0], "Togavsu restore starts at " + at(startsAt) + " (in 10:00).");
  assert.ok(p.lines()[2].startsWith("Togavsu goes back to the backup from " + day(backup) + " at " + at(backup) + "."), p.lines()[2]);
  assert.ok(/\d{4}/.test(day(backup)), "the backup date carries its year");
});

test("an unknown time zone falls back to this computer's", async () => {
  const p = load({ respond: () => ({ status: 200, body: { state: "scheduled", starts_at: startsAt, seconds_left: 600, reason: "", backup_made_at: null, outcome: null, at: null, restore_id: null, time_zone: "Not/AZone" } }) });
  await p.flush();
  assert.strictEqual(p.lines()[0], "Togavsu restore starts at " + new Date(startsAt).toLocaleString([], { hour: "numeric", minute: "2-digit" }) + " (in 10:00).");
});

test("scheduled without reason or backup: two lines; over an hour shows h:mm:ss", async () => {
  const p = load({ respond: () => ({ status: 200, body: { state: "scheduled", starts_at: startsAt, seconds_left: 3725, reason: "", backup_made_at: null } }) });
  await p.flush();
  assert.deepStrictEqual(p.lines(), ["Togavsu restore starts at " + timeOf(startsAt) + " (in 1:02:05).", SAVE]);
});

test("countdown: urgent in the last 60 s, overlay at 0, saves blocked, back after 200", async () => {
  let down = false, finished = null;
  const sched = scheduledServer(61000);
  const p = load({ respond: (now) => (finished ? finished : down ? down : sched(now)) });
  await p.flush();
  assert.ok(!p.box.classList.contains("urgent"));
  await p.advance(1000);
  assert.ok(p.box.classList.contains("urgent"), "urgent at 60 s");
  assert.strictEqual(p.lines()[0], "Togavsu restore starts in 1:00. Save now.");
  assert.strictEqual(p.lines()[1], SAVE);
  await p.advance(30000);
  assert.strictEqual(p.lines()[0], "Togavsu restore starts in 0:30. Save now.");
  assert.strictEqual(p.overlay(), null);

  await p.advance(30000);
  const o = p.overlay();
  assert.ok(o, "overlay at 0");
  assert.strictEqual(o.parentNode, p.doc.body);
  assert.strictEqual(o.getAttribute("role"), "alertdialog");
  assert.strictEqual(o.getAttribute("aria-modal"), "true");
  assert.strictEqual(o.getElementsByTagName("h2")[0].textContent, "Togavsu is restoring a backup");
  assert.ok(o.getElementsByTagName("p").some((x) => x.textContent === RUNNING));
  assert.ok(p.doc.activeElement && p.doc.activeElement.className === "restore-card", "focus moves into the overlay");
  assert.ok(p.box.parentNode, "the page under the overlay stays");

  // A save is blocked, with the blocked text inside the overlay.
  const blockedLine = () => o.find((x) => x.className === "restore-blocked");
  assert.ok(blockedLine().hasAttribute("hidden"));
  const sub = p.doc.dispatch("submit");
  assert.ok(sub.defaultPrevented, "form submit blocked");
  assert.ok(!blockedLine().hasAttribute("hidden"));
  assert.strictEqual(blockedLine().textContent, BLOCKED);
  assert.ok(p.doc.dispatch("htmx:beforeRequest").defaultPrevented, "htmx request blocked");

  // Escape does not close it while it runs; Tab stays inside.
  p.doc.dispatch("keydown", { key: "Escape" });
  assert.ok(p.overlay(), "Escape must not close the running overlay");
  p.doc.dispatch("keydown", { key: "Tab" });
  assert.strictEqual(p.doc.activeElement.className, "restore-card");

  // The core stops: failures keep the overlay and poll every 5 s.
  down = "network";
  let n = p.requests.length;
  await p.advance(5000);
  assert.strictEqual(p.requests.length, n + 1, "polls every 5 s while the overlay is up");
  down = { status: 502, body: null };
  await p.advance(5000);
  down = { status: 503, body: { code: "restore_in_progress" } };
  await p.advance(5000);
  assert.strictEqual(p.overlay().getElementsByTagName("h2")[0].textContent, "Togavsu is restoring a backup");

  // Back: 200 with the finished notice.
  finished = { status: 200, body: { state: "finished", starts_at: null, seconds_left: null, reason: "", backup_made_at: backup, outcome: "completed", at: "2026-12-10T15:44:00Z", restore_id: "r-1" } };
  await p.advance(5000);
  const back = p.overlay();
  assert.strictEqual(back.getElementsByTagName("h2")[0].textContent, "Togavsu is back");
  assert.ok(back.getElementsByTagName("p").some((x) => x.textContent === "Copy anything you typed that didn't save, then reload the page. You may need to sign in again."));
  const buttons = back.getElementsByTagName("button");
  assert.deepStrictEqual(buttons.map((b) => b.textContent), ["Reload page", "Close"]);
  buttons.forEach((b) => assert.strictEqual(b.getAttribute("type"), "button"));
  assert.strictEqual(p.doc.activeElement, buttons[0]);
  assert.ok(p.doc.dispatch("submit").defaultPrevented, "still blocked until Close");
  buttons[0].dispatch("click");
  assert.strictEqual(p.reloaded, 1);
  buttons[1].dispatch("click");
  assert.strictEqual(p.overlay(), null);
  assert.ok(!p.doc.dispatch("submit").defaultPrevented, "Close lifts the block");
  assert.ok(!p.doc.dispatch("htmx:beforeRequest").defaultPrevented);
  assert.ok(!p.box.classList.contains("urgent"));
  assert.strictEqual(p.lines()[0], "Togavsu was restored at " + timeOf("2026-12-10T15:44:00Z") + " from the backup made " + dateOf(backup) + " at " + timeOf(backup) + ". Anything saved after that backup isn't here. Ask an admin if something is missing.");
  n = p.requests.length;
  await p.advance(30000);
  assert.strictEqual(p.requests.length, n + 1, "back to 30 s polls");
});

test("running at load: overlay; a 200 still running keeps it; 401 switches to back", async () => {
  let r = { status: 200, body: { state: "running", starts_at: startsAt, seconds_left: null, reason: "", backup_made_at: null } };
  const p = load({ respond: () => r });
  await p.flush();
  assert.ok(p.overlay());
  assert.ok(p.box.hasAttribute("hidden"));
  await p.advance(5000);
  assert.strictEqual(p.overlay().getElementsByTagName("h2")[0].textContent, "Togavsu is restoring a backup");
  r = { status: 401, body: { code: "unauthorized" } };
  await p.advance(5000);
  assert.strictEqual(p.overlay().getElementsByTagName("h2")[0].textContent, "Togavsu is back");
  p.doc.dispatch("keydown", { key: "Escape" });
  assert.strictEqual(p.overlay(), null, "Escape closes the back box");
  assert.ok(!p.doc.dispatch("submit").defaultPrevented);
});

test("a failed poll after scheduled shows the overlay", async () => {
  let r = scheduledServer(600000);
  const p = load({ respond: (now) => r(now) });
  await p.flush();
  assert.strictEqual(p.overlay(), null);
  r = () => ({ status: 504, body: null });
  await p.advance(10000);
  assert.ok(p.overlay(), "504 after scheduled opens the overlay");
  r = scheduledServer(600000);
  await p.advance(5000);
  assert.strictEqual(p.overlay(), null, "the core answering scheduled with time left takes the box away");
  assert.ok(!p.doc.dispatch("submit").defaultPrevented, "saves work again during the countdown");
  assert.ok(!p.doc.dispatch("htmx:beforeRequest").defaultPrevented, "htmx requests go again");
});

test("a poll that gets no answer with nothing scheduled shows nothing", async () => {
  const p = load({ respond: () => "network" });
  await p.advance(60000);
  assert.strictEqual(p.overlay(), null);
  assert.ok(p.box.hasAttribute("hidden"));
});

test("an immediate restore with no warning: the first 503 blocks saves at once", async () => {
  let r = () => ({ status: 200, body: { state: "none" } });
  const p = load({ respond: (now) => r(now) });
  await p.flush();
  assert.strictEqual(p.overlay(), null);
  // Caddy answers for a stopped core with code unavailable.
  r = () => ({ status: 503, body: { code: "unavailable" } });
  await p.advance(30000);
  assert.ok(p.overlay(), "the outage box opens on the first failed poll");
  assert.strictEqual(p.overlay().getElementsByTagName("h2")[0].textContent, "Togavsu isn't answering right now");
  const sub = p.doc.dispatch("submit");
  assert.ok(sub.defaultPrevented, "a native form submit is stopped");
  assert.ok(p.doc.dispatch("htmx:beforeRequest").defaultPrevented);
  assert.ok(p.overlay().getElementsByTagName("p").some((x) => x.textContent === "This can't save until Togavsu answers. Try again when this box goes away." && !x.hasAttribute("hidden")));
  // The core comes back holding requests for the restore: the box says so.
  r = () => ({ status: 503, body: { code: "restore_in_progress" } });
  await p.advance(5000);
  assert.strictEqual(p.overlay().getElementsByTagName("h2")[0].textContent, "Togavsu is restoring a backup");
  // It finishes: the back box, as after a warned restore.
  r = () => ({ status: 200, body: { state: "finished", starts_at: null, seconds_left: null, reason: "", backup_made_at: null, outcome: "completed", at: "2026-12-10T15:44:00Z", restore_id: "r-9" } });
  await p.advance(5000);
  assert.strictEqual(p.overlay().getElementsByTagName("h2")[0].textContent, "Togavsu is back");
});

test("restore_in_progress with no warning opens the restoring box", async () => {
  const p = load({ respond: () => ({ status: 503, body: { code: "restore_in_progress" } }) });
  await p.flush();
  assert.strictEqual(p.overlay().getElementsByTagName("h2")[0].textContent, "Togavsu is restoring a backup");
  assert.ok(p.doc.dispatch("submit").defaultPrevented);
});

test("an outage with no restore: the box goes quietly when Togavsu answers", async () => {
  let r = () => ({ status: 502, body: null });
  const p = load({ respond: (now) => r(now) });
  await p.flush();
  assert.strictEqual(p.overlay().getElementsByTagName("h2")[0].textContent, "Togavsu isn't answering right now");
  let n = p.requests.length;
  await p.advance(5000);
  assert.strictEqual(p.requests.length, n + 1, "polls every 5 s while the box is up");
  r = () => ({ status: 200, body: { state: "none" } });
  await p.advance(5000);
  assert.strictEqual(p.overlay(), null, "no back box: nothing was restored");
  assert.ok(!p.doc.dispatch("submit").defaultPrevented, "saves go again");
  n = p.requests.length;
  await p.advance(30000);
  assert.strictEqual(p.requests.length, n + 1, "back to 30 s polls");
});

test("finished: closable, remembered per restore_id", async () => {
  const storage = new Map();
  const fin = (id, extra) => () => ({ status: 200, body: Object.assign({ state: "finished", starts_at: null, seconds_left: null, reason: "", backup_made_at: null, outcome: "completed", at: "2026-12-10T15:44:00Z", restore_id: id }, extra || {}) });
  const p = load({ storage, respond: fin("r-7") });
  await p.flush();
  assert.deepStrictEqual(p.lines(), ["Togavsu was restored from a backup at " + timeOf("2026-12-10T15:44:00Z") + ". Anything saved after that backup isn't here. Ask an admin if something is missing."]);
  const close = p.box.getElementsByTagName("button")[0];
  assert.strictEqual(close.getAttribute("aria-label"), "Close the restore notice");
  close.dispatch("click");
  assert.ok(p.box.hasAttribute("hidden"));
  assert.strictEqual(storage.get("togavsu.restoreNoticeClosed"), "r-7");
  await p.advance(30000);
  assert.ok(p.box.hasAttribute("hidden"), "stays closed on the next poll");

  const again = load({ storage, respond: fin("r-7") });
  const frame = again.addFrame();
  await again.flush();
  assert.ok(again.box.hasAttribute("hidden"), "stays closed on the next page");
  assert.ok(frame.got.some((g) => g.m.type === "togavsu:restore.notice" && g.m.state === "finished"), "a closed banner still tells module frames the restore finished");
  const other = load({ storage, respond: fin("r-8", { outcome: "failed" }) });
  await other.flush();
  assert.ok(!other.box.hasAttribute("hidden"), "another restore shows again");
  assert.deepStrictEqual(other.lines(), ["A Togavsu restore at " + timeOf("2026-12-10T15:44:00Z") + " didn't finish. An admin has the details."]);
});

test("called off: plain notice for each outcome, no close button", async () => {
  const off = (outcome) => () => ({ status: 200, body: { state: "called_off", starts_at: startsAt, seconds_left: null, reason: "", backup_made_at: null, outcome, at: "2026-12-10T15:30:00Z", restore_id: null } });
  const a = load({ respond: off("cancelled") });
  await a.flush();
  assert.deepStrictEqual(a.lines(), ["The Togavsu restore set for " + timeOf(startsAt) + " was called off. Keep working."]);
  assert.strictEqual(a.box.getElementsByTagName("button").length, 0);
  const b = load({ respond: off("did_not_start") });
  await b.flush();
  assert.deepStrictEqual(b.lines(), ["The Togavsu restore set for " + timeOf(startsAt) + " didn't start. Keep working. An admin has the details."]);
});

test("scheduled then called off: countdown stops, banner changes, no overlay", async () => {
  let r = scheduledServer(15000);
  const p = load({ respond: (now) => r(now) });
  await p.flush();
  r = () => ({ status: 200, body: { state: "called_off", starts_at: startsAt, outcome: "cancelled", at: "2026-12-10T15:30:00Z" } });
  await p.advance(10000);
  await p.advance(20000);
  assert.strictEqual(p.overlay(), null);
  assert.deepStrictEqual(p.lines(), ["The Togavsu restore set for " + timeOf(startsAt) + " was called off. Keep working."]);
});

// A plain form on the page: requestSubmit fires submit again, and a submit nobody
// stopped leaves the page (navigated).
function form(p, attrs) {
  const f = p.doc.body.appendChild(new Element(p.doc, "form"));
  Object.entries(attrs || {}).forEach(([k, v]) => f.setAttribute(k, v));
  f.navigated = 0;
  f.requestSubmit = (by) => {
    const e = p.doc.dispatch("submit", { target: f, submitter: by });
    if (!e.defaultPrevented) f.navigated++;
  };
  return f;
}

test("a plain form submit reads the notice first, then goes once", async () => {
  const p = load();
  await p.flush();
  const f = form(p);
  const n = p.requests.length;
  const by = new Element(p.doc, "button");
  by.form = f;
  assert.ok(p.doc.dispatch("submit", { target: f, submitter: by }).defaultPrevented, "held for the check");
  await p.flush();
  assert.strictEqual(p.requests.length, n + 1);
  assert.strictEqual(f.navigated, 1, "the submit goes on after a clear answer");
  assert.strictEqual(p.overlay(), null);
  assert.ok(p.doc.dispatch("submit", { target: f }).defaultPrevented, "the next submit is checked again");
});

test("a plain form submit during an immediate restore keeps the page", async () => {
  let r = () => ({ status: 200, body: { state: "none" } });
  const p = load({ respond: (now) => r(now) });
  await p.flush();
  const f = form(p);
  // Between polls: the core stopped for a restore with no warning.
  r = () => ({ status: 503, body: { code: "restore_in_progress" } });
  assert.ok(p.doc.dispatch("submit", { target: f }).defaultPrevented);
  await p.flush();
  assert.strictEqual(f.navigated, 0, "the page stays");
  assert.strictEqual(p.overlay().getElementsByTagName("h2")[0].textContent, "Togavsu is restoring a backup");
  assert.ok(p.overlay().getElementsByTagName("p").some((x) => x.textContent === BLOCKED && !x.hasAttribute("hidden")));
  assert.ok(p.doc.dispatch("submit", { target: f }).defaultPrevented, "blocked while the box is up");
});

test("a plain form submit that gets no answer keeps the page", async () => {
  let r = () => ({ status: 200, body: { state: "none" } });
  const p = load({ respond: (now) => r(now) });
  await p.flush();
  const f = form(p);
  r = () => "network";
  p.doc.dispatch("submit", { target: f });
  await p.flush();
  assert.strictEqual(f.navigated, 0);
  assert.strictEqual(p.overlay().getElementsByTagName("h2")[0].textContent, "Togavsu isn't answering right now");
  r = () => ({ status: 200, body: { state: "none" } });
  await p.advance(5000);
  assert.strictEqual(p.overlay(), null, "the box goes when Togavsu answers");
  assert.strictEqual(f.navigated, 0, "nothing is sent on its own; the user presses save again");
});

test("a plain form submit while the restore is running shows the box", async () => {
  let r = () => ({ status: 200, body: { state: "none" } });
  const p = load({ respond: (now) => r(now) });
  await p.flush();
  const f = form(p);
  r = () => ({ status: 200, body: { state: "running", starts_at: startsAt, seconds_left: null, reason: "", backup_made_at: null } });
  p.doc.dispatch("submit", { target: f });
  await p.flush();
  assert.strictEqual(f.navigated, 0);
  assert.strictEqual(p.overlay().getElementsByTagName("h2")[0].textContent, "Togavsu is restoring a backup");
});

test("pressing save again while the check runs sends the form once", async () => {
  let r = () => ({ status: 200, body: { state: "none" } });
  const p = load({ respond: (now) => r(now) });
  await p.flush();
  const f = form(p);
  let answer;
  r = () => new Promise((res) => { answer = res; });
  const n = p.requests.length;
  for (let i = 0; i < 3; i++) assert.ok(p.doc.dispatch("submit", { target: f }).defaultPrevented, "press " + i + " held");
  await p.flush();
  assert.strictEqual(p.requests.length, n + 1, "one check for three presses");
  answer({ status: 200, body: { state: "none" } });
  await p.flush();
  assert.strictEqual(f.navigated, 1, "sent once");
});

test("the box holds the page against the idle sign-out until it closes", async () => {
  let r = () => ({ status: 503, body: { code: "unavailable" } });
  const p = load({ respond: (now) => r(now) });
  await p.flush();
  assert.ok(p.doc.documentElement.hasAttribute("data-restore-hold"), "held while the box is up");
  r = () => ({ status: 200, body: { state: "none" } });
  await p.advance(5000);
  assert.strictEqual(p.overlay(), null);
  assert.ok(!p.doc.documentElement.hasAttribute("data-restore-hold"), "released when it closes");
});

const isPost = (init) => init && init.method === "POST";

test("a checked POST is sent by fetch and follows Togavsu's redirect", async () => {
  const p = load({ respond: (now, url, init) => (isPost(init)
    ? { status: 200, redirected: true, url: "https://firm.example/matters/1?notice=Saved", headers: { "content-type": "text/html", "content-security-policy": keptPolicy }, text: "<!doctype html><html><head></head><body>ok</body></html>" }
    : { status: 200, body: { state: "none" } }) });
  await p.flush();
  const f = form(p, { method: "post", action: "/matters/1/notes" });
  f.action = "https://firm.example/matters/1/notes";
  f.fields = [["csrf", "t"], ["note", "Called the client"]];
  assert.ok(p.doc.dispatch("submit", { target: f }).defaultPrevented);
  await p.flush();
  const post = p.requests.find((r) => isPost(r.init));
  assert.ok(post, "the save went by fetch");
  assert.strictEqual(post.url, "https://firm.example/matters/1/notes");
  assert.strictEqual(String(post.init.body), "csrf=t&note=Called+the+client");
  assert.strictEqual(f.navigated, 0, "the page never left on its own");
  assert.deepStrictEqual(p.assigned, []);
  assert.deepStrictEqual(p.pushed, ["https://firm.example/matters/1?notice=Saved"]);
  assert.ok(p.doc.written.some(x => x.includes("<body>ok</body>")));
});

test("an ordinary redirect preserves the form if its GET is interrupted", async () => {
  for (const destination of [{ status: 200, url: "https://firm.example/login" }, "network", { status: 503, headers: { "togavsu-unavailable": "1" } }, { status: 502 }, { status: 200, headers: { "content-type": "text/html", "content-security-policy": keptPolicy }, text: "drop" }]) {
    const p = load({ respond: (now, url, init) => isPost(init)
      ? { status: 204, headers: { "togavsu-location": "/matters/1?error=Invalid" } }
      : url.includes("error=Invalid") ? destination : { status: 200, body: { state: "none" } } });
    await p.flush();
    const f = form(p, { method: "post", action: "/matters/1/notes" });
    f.fields = [["note", "Keep my text"]];
    p.doc.dispatch("submit", { target: f });
    await p.flush();
    assert.deepStrictEqual(p.pushed, []);
    assert.deepStrictEqual(p.assigned, []);
    assert.deepStrictEqual(p.doc.written, []);
    assert.strictEqual(f.fields[0][1], "Keep my text");
    assert.strictEqual(p.requests.filter(r => isPost(r.init)).length, 1);
    assert.match(p.overlay().textContent, /next page could not load/);
    assert.doesNotMatch(p.overlay().textContent, /may have saved/);
  }
});

test("a redirect response that cannot finish preserves the form without following or repeating it", async () => {
  for (const kept of [false, true]) {
    const headers = { "togavsu-location": "/matters/1?notice=Saved" };
    if (kept) headers["togavsu-answer"] = "1";
    const p = load({ respond: (now, url, init) => isPost(init)
      ? { status: 204, headers, text: "drop" }
      : { status: 200, body: { state: "none" } } });
    await p.flush();
    const f = form(p, { method: "post", action: "/matters/1/notes" });
    f.fields = [["note", "Keep my text"]];
    p.doc.dispatch("submit", { target: f });
    await p.flush();
    assert.strictEqual(p.requests.filter(r => isPost(r.init)).length, 1);
    assert.strictEqual(p.requests.filter(r => r.url.includes("notice=Saved")).length, 0);
    assert.deepStrictEqual(p.doc.written, []);
    assert.deepStrictEqual(p.pushed, []);
    assert.deepStrictEqual(p.assigned, []);
    assert.strictEqual(f.fields[0][1], "Keep my text");
    assert.match(p.overlay().textContent, /next page could not load/);
  }
});

test("an ordinary redirect reads and displays its destination without another GET", async () => {
  const p = load({ respond: (now, url, init) => isPost(init)
    ? { status: 204, headers: { "togavsu-location": "/matters/1?error=Invalid" } }
    : url.includes("error=Invalid") ? { status: 200, headers: { "content-type": "text/html", "content-security-policy": keptPolicy }, text: "<!doctype html><html><head></head><body>Validation error</body></html>" } : { status: 200, body: { state: "none" } } });
  await p.flush();
  const f = form(p, { method: "post", action: "/matters/1/notes" });
  p.doc.dispatch("submit", { target: f });
  await p.flush();
  assert.deepStrictEqual(p.assigned, []);
  assert.deepStrictEqual(p.pushed, ["https://firm.example/matters/1?error=Invalid"]);
  assert.ok(p.doc.written.some(x => x.includes("Validation error")));
  assert.strictEqual(p.requests.filter(r => r.url.includes("error=Invalid")).length, 1);
});

test("a refused Details edit stays in place even if its destination is unavailable", async () => {
  const p = load({respond: (now, url, init) => isPost(init)
    ? {status: 204, headers: {"togavsu-location": "/practice/matters/abc?field_error=Fix+court#details"}}
    : url.includes("field_error") ? {status: 503} : {status: 200, body: {state: "none"}}});
  await p.flush();
  const f = form(p, {method: "post", action: "/practice/matters/abc/field"});
  f.fields = [["value", "original draft"]];
  p.doc.dispatch("submit", {target: f});
  await p.flush();
  assert.match(f.textContent, /Fix court/);
  assert.strictEqual(f.fields[0][1], "original draft");
  assert.deepStrictEqual(p.assigned, []);
  assert.deepStrictEqual(p.doc.written, []);
  assert.ok(!p.requests.some(r => r.url.includes("field_error")));
});

test("confirmed Files layout saves navigate to the destination policy", async () => {
  const target = "/practice/matters/abc/files";
  const p = load({ respond: (now, url, init) => isPost(init)
    ? {status: 204, headers: {"togavsu-location": target}}
    : url.endsWith(target) ? {status: 200, headers: {"content-type": "text/html", "content-security-policy": "default-src 'self'"}, text: "files"}
    : {status: 200, body: {state: "none"}} });
  await p.flush();
  p.doc.dispatch("submit", {target: form(p, {method: "post", action: target + "/layout"})});
  await p.flush();
  assert.deepStrictEqual(p.assigned, ["https://firm.example" + target]);
  assert.strictEqual(p.overlay(), null);
  assert.deepStrictEqual(p.doc.written, []);
});

test("a save that sends staff to the payment provider goes there, as a native submit would", async () => {
  // The card authorization answers 303 to another site; Togavsu hands that back as an
  // address, because the shell's fetch can't follow a redirect off the site.
  const p = load({ respond: (now, url, init) => (isPost(init)
    ? { status: 204, headers: { "togavsu-location": "https://pay.example.test/authorize?plan=9" } }
    : { status: 200, body: { state: "none" } }) });
  await p.flush();
  const f = form(p, { method: "post", action: "/practice/plans/9/card" });
  f.fields = [["token_id", "tok"], ["authorize", "true"]];
  p.doc.dispatch("submit", { target: f });
  await p.flush();
  const post = p.requests.find((r) => isPost(r.init));
  assert.strictEqual(post.init.headers["Togavsu-Save"], "1", "the save says it came by fetch");
  assert.deepStrictEqual(p.assigned, ["https://pay.example.test/authorize?plan=9"]);
  assert.deepStrictEqual(p.doc.written, []);
  assert.strictEqual(p.overlay(), null, "no outage box");
});

test("pressing save again while the save is still on its way sends it once", async () => {
  let answer;
  const p = load({ respond: (now, url, init) => (isPost(init)
    ? new Promise((res) => { answer = res; })
    : { status: 200, body: { state: "none" } }) });
  await p.flush();
  const f = form(p, { method: "post", action: "/matters/1/notes" });
  f.fields = [["note", "Called the client"]];
  p.doc.dispatch("submit", { target: f });
  await p.flush();
  assert.strictEqual(p.requests.filter((r) => isPost(r.init)).length, 1, "the first save is out");
  for (let i = 0; i < 3; i++) assert.ok(p.doc.dispatch("submit", { target: f }).defaultPrevented, "press " + i + " held");
  await p.flush();
  assert.strictEqual(p.requests.filter((r) => isPost(r.init)).length, 1, "no second save while the first is out");
  answer({ status: 200, redirected: true, url: "https://firm.example/matters/1?notice=Saved", headers: { "content-type": "text/html", "content-security-policy": keptPolicy }, text: "<!doctype html><html><head></head><body>ok</body></html>" });
  await p.flush();
  assert.deepStrictEqual(p.assigned, []);
  assert.deepStrictEqual(p.pushed, ["https://firm.example/matters/1?notice=Saved"]);
  assert.ok(p.doc.written.some(x => x.includes("<body>ok</body>")));
  p.doc.dispatch("submit", { target: f });
  await p.flush();
  assert.strictEqual(p.requests.filter((r) => isPost(r.init)).length, 2, "a later press saves again");
});

test("a save from a tab whose sign-in is gone keeps the page", async () => {
  // Checked first: the notice answers 401, so nothing is sent.
  let signedIn = true;
  const p = load({ respond: (now, url, init) => (isPost(init)
    ? { status: 204, headers: { "togavsu-location": "https://firm.example/login" } }
    : signedIn ? { status: 200, body: { state: "none" } } : { status: 401, body: { code: "unauthenticated" } }) });
  await p.flush();
  const f = form(p, { method: "post", action: "/matters/1/notes" });
  f.action = "https://firm.example/matters/1/notes";
  signedIn = false;
  assert.ok(p.doc.dispatch("submit", { target: f }).defaultPrevented);
  await p.flush();
  assert.strictEqual(p.requests.filter((r) => isPost(r.init)).length, 0, "nothing sent once the check says signed out");
  assert.strictEqual(f.navigated, 0);
  assert.strictEqual(p.overlay().getElementsByTagName("h2")[0].textContent, "Sign in to save");
  assert.deepStrictEqual(p.assigned, []);
  p.overlay().getElementsByTagName("button")[1].dispatch("click");
  assert.strictEqual(p.overlay(), null, "the box closes");

  // Signed out between the check and the save: Togavsu sends the save to sign in.
  signedIn = true;
  p.doc.dispatch("submit", { target: f });
  await p.flush();
  assert.strictEqual(p.requests.filter((r) => isPost(r.init)).length, 1);
  assert.deepStrictEqual(p.assigned, [], "the page stays");
  assert.deepStrictEqual(p.doc.written, []);
  assert.strictEqual(p.overlay().getElementsByTagName("h2")[0].textContent, "Sign in to save");
});

test("signing out still goes to the sign-in page", async () => {
  const p = load({ respond: (now, url, init) => (isPost(init)
    ? { status: 204, headers: { "togavsu-location": "/login" } }
    : { status: 200, body: { state: "none" } }) });
  await p.flush();
  const f = form(p, { method: "post", action: "/logout" });
  f.action = "https://firm.example/logout";
  p.doc.dispatch("submit", { target: f });
  await p.flush();
  assert.deepStrictEqual(p.assigned, ["/login"]);
  assert.strictEqual(p.overlay(), null);
});

test("a client signing out of the portal still goes to the sign-in page", async () => {
  const p = load({ respond: (now, url, init) => (isPost(init)
    ? { status: 204, headers: { "togavsu-location": "/login" } }
    : { status: 200, body: { state: "none" } }) });
  await p.flush();
  const f = form(p, { method: "post", action: "/portal/sign-out" });
  f.action = "https://firm.example/portal/sign-out";
  p.doc.dispatch("submit", { target: f });
  await p.flush();
  assert.deepStrictEqual(p.assigned, ["/login"]);
  assert.strictEqual(p.overlay(), null);
});

test("a save Togavsu's maintenance page answers keeps the page and what was typed", async () => {
  const p = load({ respond: (now, url, init) => (isPost(init)
    ? { status: 503, body: "html", headers: { "content-type": "text/html", "togavsu-unavailable": "1" }, text: "<h1>Togavsu isn't answering right now</h1>" }
    : { status: 200, body: { state: "none" } }) });
  await p.flush();
  const f = form(p, { method: "post" });
  f.fields = [["note", "Called the client"]];
  p.doc.dispatch("submit", { target: f });
  await p.flush();
  assert.ok(p.requests.some((r) => isPost(r.init)), "the save was tried");
  assert.deepStrictEqual(p.doc.written, [], "the maintenance page did not replace this one");
  assert.deepStrictEqual(p.assigned, []);
  assert.ok(p.overlay(), "the box is up");
  assert.ok(p.doc.documentElement.hasAttribute("data-restore-hold"));
  assert.ok(/may have saved/.test(p.overlay().textContent), "Caddy's answer may follow a save the core made");
});

test("a save the core's restore hold refuses says it didn't save", async () => {
  const p = load({ respond: (now, url, init) => (isPost(init)
    ? { status: 503, body: "html", headers: { "content-type": "text/html", "togavsu-unavailable": "held" }, text: "<h1>Togavsu is finishing a restore</h1>" }
    : { status: 200, body: { state: "none" } }) });
  await p.flush();
  const f = form(p, { method: "post" });
  p.doc.dispatch("submit", { target: f });
  await p.flush();
  assert.deepStrictEqual(p.doc.written, [], "the hold's page did not replace this one");
  assert.ok(p.overlay(), "the box is up");
  assert.ok(!/may have saved/.test(p.overlay().textContent), "the hold refused it, so it didn't save");
});

test("direct module error pages stay in a sandboxed frame", async () => {
  const p = load({respond: (now, url, init) => isPost(init)
    ? {status: 500, headers: {"content-type": "text/html", "content-security-policy": "sandbox"}, text: "<p>Save refused</p>"}
    : {status: 200, body: {state: "none"}}});
  await p.flush();
  p.doc.dispatch("submit", {target: form(p, {method: "post", action: "/billing/timer"})});
  await p.flush();
  assert.deepStrictEqual(p.doc.written, []);
  const frame = p.doc.body.getElementsByTagName("iframe")[0];
  assert.strictEqual(frame.getAttribute("sandbox"), "");
  assert.ok(frame.srcdoc.includes("Save refused"));
});

test("a payment whose outcome is unknown shows its own 502 page", async () => {
  // Not Togavsu being down: the handler's answer tells the payer what to do.
  const p = load({ respond: (now, url, init) => (isPost(init)
    ? { status: 502, headers: { "content-type": "text/html; charset=utf-8", "togavsu-save-response": "1" }, text: "<p>Contact the firm before you try again</p>" }
    : { status: 200, body: { state: "none" } }) });
  await p.flush();
  const f = form(p, { method: "post", action: "/portal/plans/9/authorize" });
  p.doc.dispatch("submit", { target: f });
  await p.flush();
  assert.deepStrictEqual(p.doc.written, ["open", "<p>Contact the firm before you try again</p>", "close"]);
  assert.strictEqual(p.overlay(), null, "no outage box");
});

test("a legacy proxy gateway error preserves the form and never resends", async () => {
  for (const status of [502, 503, 504]) {
    const p = load({ respond: (now, url, init) => (isPost(init)
      ? { status, headers: { "content-type": "text/html" }, text: "<h1>Gateway error</h1>" }
      : { status: 200, body: { state: "none" } }) });
    await p.flush();
    const f = form(p, { method: "post" });
    f.fields = [["note", "Keep this draft"]];
    p.doc.dispatch("submit", { target: f });
    await p.flush();
    assert.deepStrictEqual(p.doc.written, []);
    assert.deepStrictEqual(p.assigned, []);
    assert.ok(p.overlay() && /may have saved/.test(p.overlay().textContent));
    await p.advance(10000);
    assert.strictEqual(p.requests.filter((r) => isPost(r.init)).length, 1);
    assert.deepStrictEqual(f.fields, [["note", "Keep this draft"]]);
  }
});

test("a save that gets no answer at all keeps the page", async () => {
  const p = load({ respond: (now, url, init) => (isPost(init) ? "network" : { status: 200, body: { state: "none" } }) });
  await p.flush();
  const f = form(p, { method: "post" });
  p.doc.dispatch("submit", { target: f });
  await p.flush();
  assert.deepStrictEqual(p.doc.written, []);
  assert.ok(p.overlay(), "the box is up");
  assert.ok(/may have saved/.test(p.overlay().textContent), "the box says the save may have gone through");
  assert.ok(!/Try again/.test(p.overlay().textContent), "the box doesn't ask for the save again");
  // When Togavsu answers again, the box stays and says to check first.
  await p.advance(10000);
  assert.ok(p.overlay() && /check before you send it again/.test(p.overlay().textContent), "the box says to check before sending again");
});

test("a save whose answer drops while it is read keeps the page", async () => {
  for (const headers of [{ "content-type": "text/html" }, { "content-disposition": "attachment; filename=\"a.pdf\"" }]) {
    const p = load({ respond: (now, url, init) => (isPost(init) ? { status: 200, headers, text: "drop" } : { status: 200, body: { state: "none" } }) });
    await p.flush();
    const f = form(p, { method: "post" });
    p.doc.dispatch("submit", { target: f });
    await p.flush();
    assert.deepStrictEqual(p.doc.written, []);
    assert.ok(p.overlay() && /may have saved/.test(p.overlay().textContent), "the box says the save may have gone through");
  }
});

test("a form's own 401 page shows; a 401 error asks to sign in", async () => {
  const page = load({ respond: (now, url, init) => (isPost(init)
    ? { status: 401, headers: { "content-type": "text/html; charset=utf-8" }, text: "<p>Your current password is wrong</p>" }
    : { status: 200, body: { state: "none" } }) });
  await page.flush();
  page.doc.dispatch("submit", { target: form(page, { method: "post", action: "/portal/security" }) });
  await page.flush();
  assert.deepStrictEqual(page.doc.written, ["open", "<p>Your current password is wrong</p>", "close"]);
  assert.strictEqual(page.overlay(), null, "no sign-in box over the form's answer");
  const ended = load({ respond: (now, url, init) => (isPost(init)
    ? { status: 401, headers: { "content-type": "application/problem+json" }, text: "{}" }
    : { status: 200, body: { state: "none" } }) });
  await ended.flush();
  ended.doc.dispatch("submit", { target: form(ended, { method: "post" }) });
  await ended.flush();
  assert.deepStrictEqual(ended.doc.written, []);
  assert.strictEqual(ended.overlay().getElementsByTagName("h2")[0].textContent, "Sign in to save");
});

test("a save posts to the form's action even when a control is named action", async () => {
  const p = load({ respond: (now, url, init) => (isPost(init)
    ? { status: 204, headers: { "togavsu-location": "/doctender/items/7" } }
    : url.endsWith("/doctender/items/7") ? { status: 200, headers: { "content-type": "text/html", "content-security-policy": keptPolicy }, text: "<!doctype html><html><head></head><body>ok</body></html>" }
    : { status: 200, body: { state: "none" } }) });
  await p.flush();
  const f = form(p, { method: "post", action: "/doctender/items/7/decide" });
  f.action = new Element(p.doc, "input"); // what a browser gives for <input name="action">
  p.doc.dispatch("submit", { target: f });
  await p.flush();
  const posts = p.requests.filter((r) => isPost(r.init));
  assert.deepStrictEqual(posts.map((r) => r.url), ["https://firm.example/doctender/items/7/decide"]);
  const by = new Element(p.doc, "button");
  by.form = f;
  by.setAttribute("formaction", "../doctender/items/8/decide");
  by.formAction = new Element(p.doc, "input");
  p.doc.dispatch("submit", { target: f, submitter: by });
  await p.flush();
  assert.strictEqual(p.requests.filter((r) => isPost(r.init)).pop().url, "https://firm.example/doctender/items/8/decide");
});

test("a save Togavsu answers with a page shows that page", async () => {
  const p = load({ respond: (now, url, init) => (isPost(init)
    ? { status: 422, headers: { "content-type": "text/html; charset=utf-8" }, text: "<p>Fix the date</p>" }
    : { status: 200, body: { state: "none" } }) });
  await p.flush();
  const f = form(p, { method: "post" });
  p.doc.dispatch("submit", { target: f });
  await p.flush();
  assert.deepStrictEqual(p.doc.written, ["open", "<p>Fix the date</p>", "close"]);
  assert.strictEqual(p.overlay(), null);
});

const keptURL = "/trust/bank/acct-1/import?togavsu_answer=0123456789abcdef0123456789abcdef";
const keptPolicy = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; media-src 'self'; frame-ancestors 'none'; form-action 'self'; base-uri 'none'";
const keptHeaders = { "togavsu-answer": "1", "content-type": "text/html; charset=utf-8", "content-security-policy": keptPolicy };
function keptResponse(next) {
  return (now, url, init) => isPost(init)
    ? { status: 204, headers: { "togavsu-location": keptURL, "togavsu-answer": "1" } }
    : url.includes("togavsu_answer=") ? next : { status: 200, body: { state: "none" } };
}
test("a module validation page loads with its own policy and the draft stays mounted", async () => {
  const p = load({respond: (now, url, init) => isPost(init)
    ? {status: 204, headers: {"togavsu-location": keptURL, "togavsu-answer": "1", "togavsu-frame-answer": "1"}}
    : {status: 200, body: {state: "none"}}});
  await p.flush();
  const f = form(p, {method: "post", action: "/billing/timer"});
  p.doc.dispatch("submit", {target: f});
  await p.flush();
  const frame = p.doc.body.getElementsByTagName("iframe")[0];
  assert.match(frame.src, /togavsu_answer=/);
  assert.match(frame.getAttribute("sandbox"), /allow-forms/);
  assert.doesNotMatch(frame.getAttribute("sandbox"), /allow-same-origin/);
  assert.ok(p.doc.body.getElementsByTagName("form").includes(f));
  frame.parentNode.getElementsByTagName("button")[0].dispatch("click");
  assert.strictEqual(p.doc.body.getElementsByTagName("iframe").length, 0);
});

test("a kept replacement module validation page remains isolated", async () => {
  const p = load({respond: keptResponse({status: 422, headers: {...keptHeaders,
    "content-security-policy": "default-src 'self', sandbox allow-forms"}, text: "<p>Fix the hours</p>"})});
  await p.flush();
  p.doc.dispatch("submit", {target: form(p, {method: "post", action: "/billing/timer"})});
  await p.flush();
  const frame = p.doc.body.getElementsByTagName("iframe")[0];
  assert.strictEqual(frame.getAttribute("sandbox"), "");
  assert.ok(frame.srcdoc.includes("Fix the hours"));
  assert.strictEqual(p.overlay(), null);
  assert.deepStrictEqual(p.doc.written, []);
});

test("a kept answer is fully read before replacing the form", async () => {
  let answer;
  const pending = new Promise(resolve => { answer = resolve; });
  const p = load({ respond: keptResponse(pending) });
  await p.flush();
  const f = form(p, { method: "post", action: "https://firm.example/trust/bank/acct-1/import" });
  f.fields = [["note", "Keep this until the answer arrives"]];
  p.doc.dispatch("submit", { target: f });
  await p.flush();
  assert.deepStrictEqual(p.assigned, []);
  assert.deepStrictEqual(p.doc.written, []);
  assert.deepStrictEqual(p.pushed, []);
  assert.strictEqual(p.requests.filter(r => r.url.includes("togavsu_answer=")).length, 1);
  const page = '<!DOCTYPE html><html lang="en"><head><title>Mapping</title></head><body><p>Map columns</p></body></html>';
  answer({ status: 422, headers: keptHeaders, text: page });
  await p.flush();
  assert.deepStrictEqual(p.assigned, []);
  assert.deepStrictEqual(p.pushed, ["https://firm.example" + keptURL]);
  const meta = '<meta http-equiv="Content-Security-Policy" content="' + keptPolicy.replace("; frame-ancestors 'none'", "") + '">';
  assert.deepStrictEqual(p.doc.written, ["open", page.replace("<head>", "<head>" + meta), "close"]);
});

test("an outage or missing kept answer never replaces or resubmits the populated form", async () => {
  for (const next of [
    "network",
    { status: 503, headers: { "togavsu-unavailable": "held", "content-type": "text/html" }, text: "maintenance" },
    { status: 502, headers: { "togavsu-unavailable": "1" }, text: "maintenance" },
    { status: 200, headers: { "content-type": "text/html" }, text: "bare page after restart" },
    { status: 303, headers: { location: "/login" } },
    { status: 0 },
    { status: 200, headers: keptHeaders, text: "drop" },
    { status: 200, headers: keptHeaders, text: "<p>Not a full shell page</p>" },
    { status: 200, headers: { ...keptHeaders, "content-security-policy": "default-src 'none'" }, text: "different policy" }
  ]) {
    const p = load({ respond: keptResponse(next) });
    await p.flush();
    const f = form(p, { method: "post", action: "/trust/bank/acct-1/import" });
    f.fields = [["note", "Keep my input"]];
    p.doc.dispatch("submit", { target: f });
    await p.flush();
    assert.deepStrictEqual(p.assigned, []);
    assert.deepStrictEqual(p.pushed, []);
    assert.deepStrictEqual(p.doc.written, []);
    assert.deepStrictEqual(f.fields, [["note", "Keep my input"]]);
    assert.ok(p.overlay() && /may have saved/.test(p.overlay().textContent));
    assert.strictEqual(p.requests.filter(r => isPost(r.init)).length, 1);
  }
});

test("a save's answer that takes the page's place stops the old page's timers", async () => {
  const p = load({ respond: (now, url, init) => (isPost(init)
    ? { status: 200, headers: { "content-type": "text/html; charset=utf-8" }, text: "<p>Plan saved</p>" }
    : { status: 200, body: { state: "none" } }) });
  await p.flush();
  // Another script's idle timer, like the shell's sign-out after inactivity.
  let signedOut = false;
  p.t.timers.push({ id: ++p.t.seq, fn: () => { signedOut = true; }, at: p.t.now + 60000, every: 0 });
  const f = form(p, { method: "post" });
  p.doc.dispatch("submit", { target: f });
  await p.flush();
  assert.deepStrictEqual(p.doc.written, ["open", "<p>Plan saved</p>", "close"]);
  const polls = p.requests.length;
  await p.advance(300000);
  assert.strictEqual(signedOut, false, "the old idle timer did not fire");
  assert.strictEqual(p.requests.length, polls, "the old shell stopped asking for the notice");
});

test("a handler that stops the checked submit stops the save too", async () => {
  const p = load();
  await p.flush();
  const f = form(p, { method: "post" });
  p.doc.addEventListener("submit", (e) => { if (e.target === f) e.preventDefault(); });
  p.doc.dispatch("submit", { target: f });
  await p.flush();
  assert.ok(!p.requests.some((r) => isPost(r.init)), "nothing was sent");
});

test("a pending recovery is visible without preventing work", async () => {
  const p = load({ respond: () => ({ status: 200, body: { state: "recovery_pending", restore_id: "r" } }) });
  await p.flush();
  assert.match(p.lines().join(" "), /restore result is still pending/);
  assert.ok(!p.overlay() && !p.doc.dispatch("htmx:beforeRequest").defaultPrevented);
});

test("an interrupted htmx write warns against repeating a possible commit", async () => {
  for (const status of [0, 502, 503, 504, 204, 422]) {
    const p = load({ respond: () => ({ status: 200, body: { state: "none" } }) });
    await p.flush();
    let end;
    const xhr = { status, getResponseHeader: () => null, addEventListener(type, fn) { if (type === "loadend") end = fn; } };
    p.doc.dispatch("htmx:beforeSend", { detail: { xhr, requestConfig: { verb: "get" } } });
    assert.ok(!end);
    p.doc.dispatch("htmx:beforeSend", { detail: { xhr, requestConfig: { verb: "post" } } });
    end();
    await p.flush();
    if (status === 204 || status === 422) assert.ok(!p.overlay());
    else assert.match(p.overlay().textContent, /may have saved/);
  }
});

test("htmx forms and forms for another window skip the check", async () => {
  const p = load();
  await p.flush();
  const n = p.requests.length;
  for (const attrs of [{ "hx-post": "/x" }, { "data-hx-put": "/x" }, { "hx-post": "/x", "hx-trigger": "submit, change" }, { target: "_blank" }]) {
    assert.ok(!p.doc.dispatch("submit", { target: form(p, attrs) }).defaultPrevented, JSON.stringify(attrs));
  }
  // A plain form's button that htmx sends on its own.
  const by = new Element(p.doc, "button");
  by.setAttribute("hx-post", "/x/pause");
  assert.ok(!p.doc.dispatch("submit", { target: form(p), submitter: by }).defaultPrevented, "a button htmx sends");
  await p.flush();
  assert.strictEqual(p.requests.length, n, "no extra notice reads");
});

test("a form whose htmx fires only on change still checks before a native submit", async () => {
  const p = load();
  await p.flush();
  const n = p.requests.length;
  // The timers page: the form saves its fields on change; its buttons submit natively.
  const f = form(p, { method: "post", "hx-post": "/billing/timers/1/update", "hx-trigger": "change" });
  const by = new Element(p.doc, "button");
  by.form = f;
  assert.ok(p.doc.dispatch("submit", { target: f, submitter: by }).defaultPrevented, "held for the check");
  await p.flush();
  const sent = p.requests.slice(n);
  assert.strictEqual(sent[0].url, "/api/v1/restore-notice", "the notice was read first");
  assert.ok(sent.slice(1).some((r) => isPost(r.init)), "then the save went");
});

test("module frames hear the notice without the reason and can ask before a save", async () => {
  let start = 600000;
  const p = load({ respond: (now, url) => scheduledServer(start)(now, url) });
  const f = p.addFrame();
  await p.flush();
  const told = f.got[f.got.length - 1];
  assert.strictEqual(told.origin, "*");
  assert.deepStrictEqual(Object.keys(told.m).sort(), ["seconds_left", "starts_at", "state", "type"]);
  assert.strictEqual(told.m.type, "togavsu:restore.notice");
  assert.strictEqual(told.m.state, "scheduled");
  assert.strictEqual(told.m.starts_at, startsAt);
  assert.strictEqual(told.m.seconds_left, 600);
  assert.ok(!JSON.stringify(f.got).includes("import"), "the reason never reaches a module");
  // With time left, a save may go.
  f.ask({ type: "togavsu:restore.preflight", request_id: "r1" });
  await p.flush();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(f.got[f.got.length - 1].m)), { type: "togavsu:restore.ready", request_id: "r1", ok: true });
  // Once the restore runs, the frame is told and its save is held.
  start = 0;
  f.ask({ type: "togavsu:restore.preflight", request_id: { not: "a string" } });
  await p.flush();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(f.got[f.got.length - 1].m)), { type: "togavsu:restore.ready", request_id: null, ok: false });
  assert.ok(f.got.some((g) => g.m.type === "togavsu:restore.notice" && g.m.state === "running"));
  // A staff banner is told and answered the same way.
  const b = p.addFrame("staff-banner-frame");
  start = 600000;
  b.ask({ type: "togavsu:restore.preflight", request_id: "b1" });
  await p.flush();
  assert.ok(b.got.some((g) => g.m.type === "togavsu:restore.notice"), "the banner hears the notice");
  assert.deepStrictEqual(JSON.parse(JSON.stringify(b.got[b.got.length - 1].m)), { type: "togavsu:restore.ready", request_id: "b1", ok: true });
  // A window that isn't one of this page's module frames gets nothing.
  assert.deepStrictEqual(p.fromStranger({ type: "togavsu:restore.preflight", request_id: "x" }), []);
});

test("module frames hear that Togavsu stopped answering", async () => {
  let up = true;
  const p = load({ respond: () => (up ? { status: 200, body: { state: "none" } } : { status: 502, body: "html" }) });
  const f = p.addFrame();
  await p.flush();
  assert.strictEqual(f.got[f.got.length - 1].m.state, "none");
  up = false;
  f.ask({ type: "togavsu:restore.preflight", request_id: "r2" });
  await p.flush();
  assert.ok(f.got.some((g) => g.m.state === "unavailable"));
  assert.deepStrictEqual(JSON.parse(JSON.stringify(f.got[f.got.length - 1].m)), { type: "togavsu:restore.ready", request_id: "r2", ok: false });
});

(async () => {
  let failed = 0;
  for (const tc of tests) {
    try { await tc.fn(); } catch (e) { failed++; console.error("FAIL " + tc.name + "\n" + (e && e.stack)); }
  }
  if (failed) process.exit(1);
  console.log("restore-notice behavioural ok (" + tests.length + " cases)");
})();

test("confirmed client password changes navigate to the portal with its own CSP", async () => {
  for (const target of ["/portal", "/portal/signatures/123e4567-e89b-12d3-a456-426614174000"]) {
    const p = load({ respond: (now, url, init) => isPost(init)
      ? { status: 204, headers: { "togavsu-location": target } }
      : { status: 200, body: { state: "none" } } });
    await p.flush();
    const f = form(p, { method: "post", action: "/portal/security" });
    p.doc.dispatch("submit", { target: f });
    await p.flush();
    assert.deepStrictEqual(p.assigned, ["https://firm.example" + target]);
    assert.deepStrictEqual(p.doc.written, []);
    assert.strictEqual(p.overlay(), null);
    assert.strictEqual(p.requests.filter(r => isPost(r.init)).length, 1);
  }
});

test("an uncertain client password change keeps the form without resubmitting", async () => {
  const p = load({ respond: (now, url, init) => isPost(init)
    ? { status: 503, headers: { "togavsu-location": "/portal" } }
    : { status: 200, body: { state: "none" } } });
  await p.flush();
  const f = form(p, { method: "post", action: "/portal/security" });
  f.fields = [["new_password", "synthetic-password"]];
  p.doc.dispatch("submit", { target: f });
  await p.flush();
  assert.deepStrictEqual(p.assigned, []);
  assert.deepStrictEqual(p.doc.written, []);
  assert.deepStrictEqual(f.fields, [["new_password", "synthetic-password"]]);
  assert.ok(p.overlay());
  assert.strictEqual(p.requests.filter(r => isPost(r.init)).length, 1);
});

test("a frame POST without a destination keeps the uncertain save warning after recovery", async () => {
  const p = load({});
  const f = p.addFrame();
  await p.flush();
  f.ask({ type: "togavsu:restore.preflight", request_id: "post" });
  await p.flush();
  await p.advance(10000);
  assert.match(p.overlay().getElementsByTagName("h2")[0].textContent, /may have saved/);
  await p.advance(5000);
  assert.match(p.overlay().getElementsByTagName("p")[0].textContent, /check before/);
});

test("a loaded frame clears its pending submission", async () => {
  const p = load({});
  const f = p.addFrame();
  await p.flush();
  f.ask({ type: "togavsu:restore.preflight", request_id: "post" });
  await p.flush();
  p.doc.dispatch("load", { target: f });
  await p.advance(15000);
  assert.ok(!p.overlay());
});
