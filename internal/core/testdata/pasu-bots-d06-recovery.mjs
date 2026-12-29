// Drive shipped pasu-bots.js renderRunCard through a synthetic bots page and
// assert recovery buttons for paused, failed, cancelled, completed, and running.
import assert from "node:assert/strict";
import fs from "node:fs";
import vm from "node:vm";

const botsSrc = fs.readFileSync(process.argv[2], "utf8");
const fixture = JSON.parse(fs.readFileSync(process.argv[3], "utf8"));

class ClassList {
  constructor(el) { this.el = el; }
  _names() { return String(this.el.attrs.class || this.el.className || "").split(/\s+/).filter(Boolean); }
  contains(name) { return this._names().includes(name); }
  add(name) {
    const names = this._names();
    if (!names.includes(name)) names.push(name);
    this.el.attrs.class = names.join(" ");
    this.el.className = this.el.attrs.class;
  }
}

class Element {
  constructor(tag, attrs = {}) {
    this.tag = tag;
    this.attrs = { ...attrs };
    this.children = [];
    this.parentNode = null;
    this.handlers = {};
    this.hidden = !!attrs.hidden;
    this.disabled = !!attrs.disabled;
    this.checked = !!attrs.checked;
    this.value = attrs.value || "";
    this.textContent = attrs.textContent || "";
    this.className = attrs.class || "";
    this.dataset = {};
    this.classList = new ClassList(this);
    this.elements = {};
  }
  getAttribute(name) { return this.attrs[name] ?? null; }
  setAttribute(name, value) {
    this.attrs[name] = String(value);
    if (name.startsWith("data-")) {
      const key = name.slice(5).replace(/-([a-z])/g, (_, c) => c.toUpperCase());
      this.dataset[key] = String(value);
    }
  }
  addEventListener(type, fn) { (this.handlers[type] ||= []).push(fn); }
  removeEventListener(type, fn) {
    this.handlers[type] = (this.handlers[type] || []).filter((h) => h !== fn);
  }
  async dispatch(type, event = {}) {
    for (const fn of this.handlers[type] || []) await fn({ preventDefault() {}, target: this, ...event });
  }
  matches(selector) {
    if (selector.startsWith("[") && selector.endsWith("]")) {
      const body = selector.slice(1, -1);
      const eq = body.indexOf("=");
      if (eq === -1) return this.getAttribute(body) !== null || Object.prototype.hasOwnProperty.call(this.attrs, body);
      const key = body.slice(0, eq);
      const want = body.slice(eq + 1).replace(/^["']|["']$/g, "");
      return this.getAttribute(key) === want;
    }
    if (selector.startsWith(".")) return this.classList.contains(selector.slice(1)) || String(this.className).split(/\s+/).includes(selector.slice(1));
    const [tag, cls] = selector.split(".");
    return (!tag || this.tag === tag) && (!cls || this.classList.contains(cls));
  }
  querySelectorAll(selector) {
    const found = [];
    const visit = (root) => {
      for (const child of root.children) {
        if (child.matches(selector)) found.push(child);
        visit(child);
      }
    };
    visit(this);
    return found;
  }
  querySelector(selector) { return this.querySelectorAll(selector)[0] || null; }
  appendChild(node) {
    if (node.parentNode) node.parentNode.removeChild(node);
    this.children.push(node);
    node.parentNode = this;
    return node;
  }
  removeChild(node) {
    const i = this.children.indexOf(node);
    if (i >= 0) this.children.splice(i, 1);
    node.parentNode = null;
    return node;
  }
  replaceChildren(...nodes) {
    for (const child of this.children) child.parentNode = null;
    this.children = [];
    for (const node of nodes) this.appendChild(node);
  }
  add(option) { this.appendChild(option); }
}

function el(tag, attrs = {}) {
  const node = new Element(tag, attrs);
  for (const [k, v] of Object.entries(attrs)) {
    if (k.startsWith("data-")) node.setAttribute(k, v);
  }
  return node;
}

const root = el("section", { "data-pasu-bots": "" });
const nodes = {
  notice: el("p", { "data-bots-notice": "", hidden: true }),
  runForm: el("form", { "data-bot-run-form": "" }),
  runInput: el("textarea", { "data-bot-run-input": "" }),
  pick: el("select", { "data-bot-pick": "" }),
  runMatter: el("select", { "data-bot-run-matter": "" }),
  picker: el("span", { "data-bot-picker": "" }),
  runSubmit: el("button", { "data-bot-run-submit": "" }),
  saveOffer: el("label", { "data-bot-save-offer": "" }),
  save: el("input", { "data-bot-run-save": "" }),
  saveWhere: el("div", { "data-bot-save-where": "", hidden: true }),
  saveKind: el("select", { "data-bot-save-kind": "", value: "note" }),
  runNamespace: el("select", { "data-bot-run-namespace": "" }),
  saveName: el("input", { "data-bot-save-name": "" }),
  blocked: el("p", { "data-bot-blocked": "", hidden: true }),
  filter: el("select", { "data-bots-filter": "" }),
  runs: el("ol", { "data-bot-runs": "" }),
  runsEmpty: el("p", { "data-bot-runs-empty": "" }),
  runsMore: el("button", { "data-bot-runs-more": "", hidden: true }),
};
for (const node of Object.values(nodes)) root.appendChild(node);

const document = {
  hidden: false,
  documentElement: { getAttribute() { return "UTC"; } },
  querySelector(selector) {
    if (selector === "[data-pasu-bots]") return root;
    if (selector === 'meta[name="csrf-token"]') return { content: "csrf" };
    return root.querySelector(selector);
  },
  createElement(tag) { return new Element(tag); },
  createTextNode(text) { return { tag: "#text", textContent: String(text), children: [], matches() { return false; }, querySelectorAll() { return []; } }; },
};

const posts = [];
let arrive; // answers the question for the slow bot
function jsonResponse(body, ok = true, status = 200) {
  return {
    ok,
    status,
    json: async () => body,
  };
}

async function fetchImpl(url, options = {}) {
  const path = String(url);
  const method = (options.method || "GET").toUpperCase();
  if (path === "/api/v1/me") return jsonResponse({ id: "staff" });
  if (path.startsWith("/api/v1/pasu/bots/runtime")) {
    return jsonResponse({ counts: {}, footprint: {}, policy: { version: 1, max_concurrent_jobs: 2 } });
  }
  if (path === "/api/v1/pasu/bots" || path.startsWith("/api/v1/pasu/bots?")) {
    return jsonResponse({ bots: [fixture.bot] });
  }
  if (path === "/api/v1/pasu/bots/" + fixture.bot.id) return jsonResponse(fixture.bot);
  if (path === "/api/v1/pasu/bots/slow" || path === "/api/v1/pasu/bots/gone") return new Promise((resolve) => { arrive = resolve; });
  if (path.startsWith("/api/v1/pasu/bots/runs?")) return jsonResponse({ runs: fixture.runs, more: !!fixture.more });
  if (method === "GET" && path.startsWith("/api/v1/pasu/bots/runs/")) return jsonResponse(fixture.now);
  if (path.startsWith("/api/v1/pasu/bots/icm")) return jsonResponse({ documents: [] });
  if (method === "POST") {
    posts.push({ path, body: options.body || "" });
    return jsonResponse({ state: "queued" });
  }
  return jsonResponse({});
}

const picker = {
  create() {
    return {
      reset() {},
      setSavedSelection() {},
      blockedReason() { return ""; },
      getSelection() { return { connection_id: "d06-bot-conn", connection_revision: 1, model: "d06-bot", effort: "" }; },
    };
  },
};

const sandbox = {
  window: { PasuPicker: picker },
  document,
  fetch: fetchImpl,
  Option: function Option(text, value) {
    const option = new Element("option");
    option.textContent = text;
    option.value = value;
    return option;
  },
  URLSearchParams,
  setTimeout() { return 1; },
  clearTimeout() {},
  console,
};
sandbox.window.document = document;
sandbox.globalThis = sandbox;
vm.createContext(sandbox);
vm.runInContext(botsSrc, sandbox);

await new Promise((resolve) => setTimeout(resolve, 30));

function cardButtons(runId) {
  const cards = nodes.runs.children;
  for (const card of cards) {
    const text = collectText(card);
    if (!text.includes(runId) && fixture.runs.length > 1) continue;
    const buttons = [];
    const visit = (node) => {
      if (node.tag === "button") buttons.push(node);
      for (const child of node.children || []) visit(child);
    };
    visit(card);
    return { card, buttons, text };
  }
  return { card: null, buttons: [], text: "" };
}

function collectText(node) {
  let out = node.textContent || "";
  for (const child of node.children || []) out += collectText(child);
  return out;
}

assert.equal(nodes.runs.children.length, fixture.runs.length, "rendered every fixture run");

for (const expect of fixture.expect) {
  const run = fixture.runs.find((r) => r.id === expect.id);
  assert.ok(run, "missing run " + expect.id);
  const cards = nodes.runs.children;
  const index = fixture.runs.findIndex((r) => r.id === expect.id);
  const card = cards[index];
  const buttons = [];
  const visit = (node) => {
    if (node.tag === "button") buttons.push(node);
    for (const child of node.children || []) visit(child);
  };
  visit(card);
  const labels = buttons.map((b) => b.textContent);
  const recovery = labels.filter((label) => label === "Try again" || label === "Carry on where it stopped");
  assert.deepEqual(recovery, expect.button ? [expect.button] : [],
    run.state + " with checkpoints " + run.checkpoints.map((cp) => cp.status).join(","));
  if (expect.button) {
    assert.ok(labels.includes(expect.button), expect.id + " missing " + expect.button + ": " + labels.join(","));
  } else {
    assert.ok(!labels.includes("Carry on where it stopped"), expect.id + " unexpectedly offered Resume: " + labels.join(","));
    assert.ok(!labels.includes("Try again"), expect.id + " unexpectedly offered Retry: " + labels.join(","));
  }
  if (expect.absent) {
    for (const label of expect.absent) {
      assert.ok(!labels.includes(label), expect.id + " unexpectedly offered " + label);
    }
  }
  if (expect.click && expect.path) {
    const btn = buttons.find((b) => b.textContent === expect.button);
    assert.equal(btn.disabled, false, expect.id + " recovery must be actionable");
    posts.length = 0;
    await btn.dispatch("click");
    await new Promise((resolve) => setTimeout(resolve, 10));
    assert.equal(posts.length, 1, expect.id + " click posts once");
    assert.equal(posts[0].path, "/api/v1/pasu/bots/runs/" + expect.id + expect.path);
  }
}

// An older job that was opened shows what became of it, though the newest page doesn't hold it.
const wait = () => new Promise((resolve) => setTimeout(resolve, 10));
const fresh = { ...fixture.runs[0], id: "newest", state: "complete", pending_approval: null, checkpoints: [] };
const old = { ...fresh, id: "older", state: "awaiting_approval", pending_approval: { status: "pending", target_namespace: "user", target_path: "a.md" } };
fixture.runs = [fresh];
fixture.more = true;
await nodes.filter.dispatch("change");
await wait();
fixture.runs = [old];
await nodes.runsMore.dispatch("click");
await wait();
fixture.runs = [fresh];
fixture.now = { ...old, state: "complete", pending_approval: null };
const card = nodes.runs.children.find((c) => collectText(c).includes("Needs you"));
assert.ok(card, "the older job asks");
const yes = [];
(function visit(n) { if (n.tag === "button" && n.textContent === "Yes, save it") yes.push(n); (n.children || []).forEach(visit); })(card);
await yes[0].dispatch("click");
await wait();
assert.equal(nodes.runs.children.length, 2, "the older job stays in the list");
assert.ok(!collectText(nodes.runs).includes("Needs you"), "an older job that was answered no longer asks");

// A job goes to the bot that is picked, and none starts before that bot is here.
nodes.runInput.value = "Write a letter";
nodes.pick.value = "slow";
const picked = nodes.pick.dispatch("change");
await wait();
assert.ok(nodes.runSubmit.disabled, "Start waits for the bot that was picked");
posts.length = 0;
await nodes.runForm.dispatch("submit");
assert.equal(posts.length, 0, "nothing goes to the bot that was picked before");
arrive(jsonResponse({ ...fixture.bot, id: "slow", name: "Slow", enabled: true, archived: false }));
await picked;
await wait();
assert.ok(!nodes.runSubmit.disabled, "Start is ready once the bot is here");
await nodes.runForm.dispatch("submit");
assert.deepEqual(posts.map((p) => p.path), ["/api/v1/pasu/bots/slow/runs"], "the job goes to the bot that was picked");

// When it can't be read, the page shows the one that a job still goes to.
nodes.pick.value = "gone";
const failed = nodes.pick.dispatch("change");
await wait();
arrive(jsonResponse({ message: "Not just now." }, false, 503));
await failed;
await wait();
assert.equal(nodes.pick.value, "slow");
assert.ok(!nodes.runSubmit.disabled && nodes.notice.textContent === "Not just now.", "the page says why");

console.log("pasu-bots paused recovery controls ok");
