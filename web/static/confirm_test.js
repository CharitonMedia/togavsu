#!/usr/bin/env node
// Behavioural check for app.js's question before a form that can't be undone (go test
// ./web/static runs this file with node).
"use strict";
const fs = require("fs");
const path = require("path");
const vm = require("vm");
const assert = require("assert");

const listeners = {};
let asked = [];
let answer = true;
const document = {
  body: { getAttribute: () => null, classList: { contains: () => false } },
  documentElement: { hasAttribute: () => false },
  querySelector: () => null,
  querySelectorAll: () => [],
  getElementById: () => null,
  addEventListener: (type, fn) => { (listeners[type] = listeners[type] || []).push(fn); },
};
const window = { matchMedia: () => ({ matches: false, addEventListener() {} }), confirm: (words) => { asked.push(words); return answer; }, location: { pathname: "/" }, addEventListener() {} };
vm.runInNewContext(fs.readFileSync(path.join(__dirname, "app.js"), "utf8"), { document, window, setInterval() {}, setTimeout() {}, clearTimeout() {}, fetch() {}, console });

// form is a form with its attributes and, when set, the question on its picked option.
function submit(attrs, choice) {
  asked = [];
  let stopped = false;
  const form = {
    getAttribute: (k) => (k in attrs ? attrs[k] : null),
    hasAttribute: (k) => k in attrs,
    querySelector: (sel) => {
      assert.strictEqual(sel, "option[data-confirm-choice]:checked");
      return choice ? { getAttribute: () => choice } : null;
    },
    // files.js and the browser use these; the question needs none of them.
    closest: () => null, matches: () => false,
  };
  listeners.submit.forEach((fn) => fn({ target: form, preventDefault() { stopped = true; } }));
  return { stopped, asked };
}

answer = false;
assert.deepStrictEqual(submit({ "data-confirm": "Delete it?" }), { stopped: true, asked: ["Delete it?"] });
assert.deepStrictEqual(submit({}, "Turn this client away?"), { stopped: true, asked: ["Turn this client away?"] });
assert.deepStrictEqual(submit({}), { stopped: false, asked: [] }, "a form with no question goes straight through");
assert.deepStrictEqual(submit({ "data-confirm": "Delete it?", "hx-post": "/x" }), { stopped: false, asked: [] }, "htmx asks for its own forms");
answer = true;
assert.deepStrictEqual(submit({ "data-confirm": "Delete it?" }), { stopped: false, asked: ["Delete it?"] });
assert.deepStrictEqual(submit({}, "Turn this client away?"), { stopped: false, asked: ["Turn this client away?"] });
