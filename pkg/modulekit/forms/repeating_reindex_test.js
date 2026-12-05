#!/usr/bin/env node
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const src = fs.readFileSync(path.join(__dirname, "autosave.go"), "utf8");
const js = src.split("const RepeatingJS = `")[1].split("`\n\n// AutosavePatch")[0];

// Small DOM fixture: template children belong to a separate DocumentFragment.
// Queries on an element never enter template.content; cloning preserves it.
// This keeps behavioral coverage mandatory without a jsdom dependency.
class Element {
  constructor(tag, attrs = {}, children = []) {
    this.tag = tag;
    this.attrs = { ...attrs };
    this.children = [];
    this.value = attrs.value || "";
    this.classList = { contains: (name) => (this.attrs.class || "").split(" ").includes(name) };
    for (const child of children) this.insertBefore(child, null);
  }
  getAttribute(name) { return this.attrs[name] ?? null; }
  setAttribute(name, value) { this.attrs[name] = String(value); }
  get name() { return this.attrs.name || ""; }
  get id() { return this.attrs.id || ""; }
  set id(value) { this.attrs.id = value; }
  matches(selector) {
    const attr = selector.match(/^\[([^\]]+)\]$/);
    if (attr) return this.getAttribute(attr[1]) !== null;
    const [tag, cls] = selector.split(".");
    return (!tag || this.tag === tag) && (!cls || this.classList.contains(cls));
  }
  querySelectorAll(selector) {
    if (selector.startsWith(":scope > ")) return this.children.filter((c) => c.matches(selector.slice(9)));
    const selectors = selector.split(",").map((s) => s.trim());
    const found = [];
    function visit(root) {
      for (const child of root.children) {
        if (selectors.some((s) => child.matches(s))) found.push(child);
        visit(child);
      }
    }
    visit(this);
    return found;
  }
  querySelector(selector) { return this.querySelectorAll(selector)[0] || null; }
  closest(selector) {
    for (let el = this; el; el = el.parentNode) if (el.matches(selector)) return el;
    return null;
  }
  insertBefore(node, before) {
    if (node.tag === "#fragment") {
      for (const child of [...node.children]) this.insertBefore(child, before);
      return;
    }
    if (node.parentNode) node.parentNode.removeChild(node);
    const index = before === null ? this.children.length : this.children.indexOf(before);
    assert.ok(index >= 0, "insertBefore target must be a child");
    this.children.splice(index, 0, node);
    node.parentNode = this;
  }
  removeChild(node) {
    const index = this.children.indexOf(node);
    assert.ok(index >= 0);
    this.children.splice(index, 1);
    node.parentNode = null;
  }
  cloneNode(deep) {
    const clone = new Element(this.tag, this.attrs, deep ? this.children.map((c) => c.cloneNode(true)) : []);
    clone.value = this.value;
    if (this.content) clone.content = this.content.cloneNode(deep);
    return clone;
  }
}
const el = (tag, attrs, ...children) => new Element(tag, attrs, children);
const input = (name, value, extra = {}) => el("input", { name, value, ...extra });
const button = (action, field) => el("button", { class: "tv-repeat-" + action, "data-field": field });
const idFor = (name) => "f-" + name.replace(/\./g, "-").replace(/\[/g, "-").replace(/\]/g, "");
function template(row) {
  const tpl = el("template", { class: "tv-repeat-template" });
  tpl.content = el("#fragment", {}, row);
  return tpl;
}
function row(prefix, index, identity, ...children) {
  return el("fieldset", { class: "tv-repeat-row", "data-index": String(index) },
    input(prefix + "[" + index + "].__row", identity, { "data-tv-row-id": "1" }),
    ...children, button("remove", prefix));
}
function pet(prefix, index, identity) {
  const name = prefix + "[" + index + "].name";
  return row(prefix, index, identity,
    input("__present", name), input(name, "Pet", { id: idFor(name) }),
    el("span", { id: idFor(name) + "-hint" }),
    // File pickers are unnamed; the label and upload key must follow the row.
    el("label", { for: idFor(prefix + "[" + index + "].photo") }),
    el("input", { type: "file", id: idFor(prefix + "[" + index + "].photo"), "data-field-file": prefix + "[" + index + "].photo" }));
}
function pets(outer, fullField = true) {
  const prefix = "kids[" + outer + "].pets";
  const field = fullField ? prefix : "pets";
  const wrap = el("div", { class: "tv-repeating", "data-name": prefix, "data-field": field, id: idFor(prefix) },
    pet(prefix, 0, "drop"), pet(prefix, 1, "keep"), template(pet(prefix, 2, "")), button("add", field));
  return wrap;
}
const listeners = {};
const document = { addEventListener(type, fn) { listeners[type] = fn; } };
vm.runInNewContext(js, { document, window: {} });
const click = (target) => listeners.click({ target });
const rows = (wrap) => wrap.querySelectorAll(":scope > fieldset.tv-repeat-row");
const remove = (r) => r.children[r.children.length - 1];
const add = (wrap) => wrap.children[wrap.children.length - 1];
const named = (root, name) => root.querySelectorAll("[name]").find((node) => node.name === name);

// Inner reindex preserves the outer index and every __row value.
const inner = pets(1);
click(remove(rows(inner)[0]));
assert.equal(rows(inner).length, 1);
assert.equal(named(inner, "kids[1].pets[0].__row").value, "keep");
assert.ok(named(inner, "kids[1].pets[0].name"));
assert.equal(named(inner, "__present").value, "kids[1].pets[0].name");
assert.equal(named(inner, "kids[1].pets[0].name").id, "f-kids-1-pets-0-name");

// Remove outer row zero, then add inside the rebased nested group.
for (const fullField of [true, false]) {
  const nested = pets(1, fullField);
  const outer = el("div", { class: "tv-repeating", "data-name": "kids", "data-field": "kids" },
    row("kids", 0, "kid-a"), row("kids", 1, "kid-b", nested),
    template(row("kids", 2, "", pets(2, fullField))), button("add", "kids"));
  const tpl = nested.querySelector("template.tv-repeat-template");
  // A deeper template verifies traversal through multiple fragment boundaries.
  const deep = template(pet("kids[1].pets[2].toys", 3, "toy-template"));
  tpl.content.children[0].insertBefore(deep, null);
  click(remove(rows(outer)[0]));
  assert.equal(rows(outer).length, 1);
  assert.equal(named(outer, "kids[0].__row").value, "kid-b");
  assert.equal(nested.getAttribute("data-name"), "kids[0].pets");
  assert.equal(nested.getAttribute("data-field"), fullField ? "kids[0].pets" : "pets");
  assert.equal(nested.id, "f-kids-0-pets");
  assert.equal(add(nested).getAttribute("data-field"), fullField ? "kids[0].pets" : "pets");
  assert.equal(remove(rows(nested)[0]).getAttribute("data-field"), "kids[0].pets");
  assert.ok(named(nested, "kids[0].pets[1].name"), "inner index stays unchanged");
  assert.equal(named(tpl.content, "kids[0].pets[2].name").id, "f-kids-0-pets-2-name");
  assert.equal(named(tpl.content, "__present").value, "kids[0].pets[2].name");
  assert.equal(named(deep.content, "kids[0].pets[2].toys[3].__row").value, "toy-template");
  assert.equal(named(deep.content, "kids[0].pets[2].toys[3].name").id, "f-kids-0-pets-2-toys-3-name");
  assert.equal(named(tpl.content, "kids[0].pets[2].__row").value, "");
  assert.equal(nested.querySelectorAll("span")[0].id, "f-kids-0-pets-0-name-hint");
  const picker = nested.querySelectorAll("[data-field-file]")[0];
  assert.equal(picker.id, "f-kids-0-pets-0-photo");
  assert.equal(picker.getAttribute("data-field-file"), "kids[0].pets[0].photo");
  assert.equal(nested.querySelectorAll("[for]")[0].getAttribute("for"), picker.id, "label follows its picker");
  const tplLabel = tpl.content.querySelectorAll("[for]")[0];
  assert.equal(tplLabel.getAttribute("for"), "f-kids-0-pets-2-photo");

  click(add(nested));
  assert.equal(rows(nested).length, 3);
  const newRow = rows(nested)[2];
  assert.ok(named(newRow, "kids[0].pets[2].name"));
  assert.ok(named(newRow, "kids[0].pets[2].__row").value, "added row gets a fresh identity");
  assert.equal(named(nested, "kids[0].pets[1].__row").value, "keep");
  // A subsequent inner delete must still match and reindex the new live controls.
  click(remove(rows(nested)[0]));
  assert.equal(rows(nested).length, 2);
  assert.ok(named(rows(nested)[1], "kids[0].pets[1].name"));
  assert.equal(named(nested, "kids[0].pets[0].__row").value, "keep");

  // Outer Add must rebase nested metadata and its templates as well.
  click(add(outer));
  const addedNested = rows(outer)[1].querySelector(".tv-repeating");
  assert.equal(addedNested.getAttribute("data-name"), "kids[1].pets");
  assert.ok(named(addedNested.querySelector("template.tv-repeat-template").content, "kids[1].pets[2].name"));
  click(add(addedNested));
  assert.ok(named(rows(addedNested)[2], "kids[1].pets[2].name"));
}
console.log("repeating_reindex_test.js: ok (nested remove/add, metadata and template fragments)");
