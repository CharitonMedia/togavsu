#!/usr/bin/env node
// Behavioural check for files.js on a small fake page: a form with data-api sends its
// named fields to the files API and shows a refusal beside its button, never in an alert
// box; and Move to folder with five files ticked, one of which the server refuses, sends
// one request a file, moves the other four and names the fifth.
const fs = require("fs");
const path = require("path");
const vm = require("vm");
const assert = require("assert");

const src = fs.readFileSync(path.join(__dirname, "files.js"), "utf8");

function field(name, value, attrs) {
  return {name, value, hasAttribute: a => Boolean(attrs && a in attrs)};
}

function form(attrs, elements) {
  const out = {textContent: "", hidden: true};
  const button = {disabled: false};
  const f = {
    attrs, out, button, elements,
    getAttribute: n => (n in attrs ? attrs[n] : null),
    hasAttribute: n => n in attrs,
    querySelector: sel => (sel === ".act-error" ? out : null),
    querySelectorAll: sel => (sel === "button" ? [button] : []),
  };
  f.closest = () => f;
  return f;
}

async function run(theForm, boxes, answers) {
  const listeners = {};
  const calls = [];
  const win = {alerts: [], confirms: [], reloaded: 0, went: "",
    alert: m => win.alerts.push(m), confirm: m => { win.confirms.push(m); return true; }};
  win.location = {reload: () => { win.reloaded++; }, assign: to => { win.went = to; }};
  const doc = {
    querySelector: () => null,
    getElementById: () => null,
    querySelectorAll: sel => (sel === "input[data-pick-file]" ? boxes : []),
    addEventListener: (name, fn) => { (listeners[name] = listeners[name] || []).push(fn); },
  };
  const fetch = (url, opts) => {
    calls.push({url, method: opts.method, body: opts.body, csrf: opts.headers["X-CSRF-Token"]});
    const a = answers(url, opts) || {status: 200, body: {}};
    return Promise.resolve({ok: a.status < 300, status: a.status, statusText: "refused",
      text: () => Promise.resolve(a.status === 204 ? "" : JSON.stringify(a.body))});
  };
  vm.runInNewContext(src, {document: doc, window: win, fetch, Blob: function () {}, FormData: function () {}, Promise, setTimeout, Object, Array, JSON, Math, Error});
  let prevented = false;
  for (const fn of listeners.submit) { fn({target: theForm, preventDefault: () => { prevented = true; }}); }
  for (let i = 0; i < 50; i++) { await new Promise(ok => setImmediate(ok)); }
  assert.ok(prevented, "the form is not posted by the browser");
  assert.deepStrictEqual(win.alerts, [], "nothing is shown in an alert box");
  return {calls, win};
}

(async () => {
  // A plain form: fields as JSON, an empty data-empty-null field as null, then a reload.
  let f = form({"data-api": "POST /api/v1/files/f1/move"}, [field("folder_id", "", {"data-empty-null": ""}), field("", "ignored")]);
  let r = await run(f, [], () => null);
  assert.deepStrictEqual(r.calls.map(c => [c.method, c.url, c.body]), [["POST", "/api/v1/files/f1/move", '{"folder_id":null}']]);
  assert.strictEqual(r.win.reloaded, 1);
  assert.strictEqual(f.out.hidden, true);

  // A refusal: the server's message beside the button, the button usable again, no reload.
  f = form({"data-api": "DELETE /api/v1/folders/d1", "data-ask": "Delete the folder Letters?", "data-after": "/practice/matters/m1/files"}, []);
  r = await run(f, [], () => ({status: 409, body: {message: "move the folder's files out before deleting it"}}));
  assert.deepStrictEqual(r.win.confirms, ["Delete the folder Letters?"]);
  assert.strictEqual(r.calls[0].body, undefined);
  assert.strictEqual(f.out.textContent, "move the folder's files out before deleting it");
  assert.strictEqual(f.out.hidden, false);
  assert.strictEqual(f.button.disabled, false);
  assert.strictEqual(r.win.reloaded + r.win.went.length, 0);

  // The same form accepted goes where data-after says.
  f = form({"data-api": "DELETE /api/v1/folders/d1", "data-after": "/practice/matters/m1/files"}, []);
  r = await run(f, [], () => ({status: 204}));
  assert.strictEqual(r.win.went, "/practice/matters/m1/files");

  // Five files ticked and one left alone; the server refuses the third.
  const box = (id, checked) => ({checked, getAttribute: n => ({"data-pick-file": id, "data-name": id + ".pdf"})[n]});
  const boxes = [box("a", true), box("b", true), box("c", true), box("skip", false), box("d", true), box("e", true)];
  f = form({"data-bulk-move": "/api/v1/files/"}, {folder_id: {value: "folder-1"}});
  r = await run(f, boxes, url => (url === "/api/v1/files/c/move" ? {status: 409, body: {message: "that folder belongs to another matter"}} : null));
  assert.deepStrictEqual(r.calls.map(c => c.url), ["a", "b", "c", "d", "e"].map(id => "/api/v1/files/" + id + "/move"));
  for (const c of r.calls) { assert.deepStrictEqual([c.method, c.body], ["POST", '{"folder_id":"folder-1"}']); }
  assert.strictEqual(f.out.textContent, "Not moved: c.pdf: that folder belongs to another matter. The other 4 moved. Reload the page to see them.");
  assert.strictEqual(r.win.reloaded, 0);
  assert.strictEqual(f.button.disabled, false);

  // All five accepted: the page reloads. None ticked: a line says so and nothing is sent.
  f = form({"data-bulk-move": "/api/v1/files/"}, {folder_id: {value: ""}});
  r = await run(f, boxes, () => null);
  assert.strictEqual(r.win.reloaded, 1);
  assert.strictEqual(r.calls[0].body, '{"folder_id":null}');
  f = form({"data-bulk-move": "/api/v1/files/"}, {folder_id: {value: ""}});
  r = await run(f, [box("a", false)], () => null);
  assert.deepStrictEqual(r.calls, []);
  assert.strictEqual(f.out.textContent, "Tick the files to move first.");
  console.log("files.js behaviour: ok");
})().catch(err => { console.error(err); process.exit(1); });
