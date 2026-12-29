// F02 chat UI contract: searchable authorized card picker, HTML board links,
// office filing without an empty matter folder, conversation restore, and the
// Round 1 review regressions for filing destination, picker selection, linked
// cards, pagination, and closed-matter eligibility.
import assert from "node:assert/strict";
import fs from "node:fs";
import vm from "node:vm";

const chatSrc = fs.readFileSync(process.argv[2], "utf8");
const pageSrc = fs.readFileSync(process.argv[3], "utf8");

const chatStart = pageSrc.indexOf("data-pasu-chat");
const chatEnd = pageSrc.indexOf('{{define "pasu-form-nav"}}');
const chatSrcPage = pageSrc.slice(chatStart, chatEnd === -1 ? undefined : chatEnd);
assert.equal(chatSrcPage.includes('name="task_id"'), false, "template still has a raw task ID field");
assert.equal(chatSrcPage.includes("Task ID"), false, "template still labels a raw task ID field");
assert.match(pageSrc, /data-chat-task-search/);
assert.match(pageSrc, /data-chat-task-results/);
assert.match(pageSrc, /data-chat-filing-matter-missing/);

assert.equal(chatSrc.includes("/api/v1/pasu/tasks/"), false, "linked cards still navigate to the JSON task API");
assert.match(chatSrc, /task-candidates/);
assert.match(chatSrc, /view=firm/);
assert.match(chatSrc, /[?&]card=/);
assert.match(chatSrc, /return=/);
assert.match(chatSrc, /conversation=/);
assert.match(chatSrc, /missing matter|no matter context|office conversation/i);
assert.match(chatSrc, /Choose a matter folder before filing/);

class ClassList {
  constructor(el) { this.el = el; }
  _names() { return (this.el.attrs.class || "").split(/\s+/).filter(Boolean); }
  contains(name) { return this._names().includes(name); }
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
    this._value = attrs.value || "";
    this.textContent = attrs.textContent || "";
    this.dataset = {};
    this.classList = new ClassList(this);
  }
  get value() {
    if (this.tag === "select") {
      const opts = this.querySelectorAll("option");
      if (!opts.length) return "";
      if (opts.some((o) => o.value === this._value)) return this._value;
      return opts[0].value;
    }
    return this._value;
  }
  set value(v) { this._value = v == null ? "" : String(v); }
  getAttribute(name) { return this.attrs[name] ?? null; }
  setAttribute(name, value) {
    this.attrs[name] = String(value);
    if (name.startsWith("data-")) {
      const key = name.slice(5).replace(/-([a-z])/g, (_, c) => c.toUpperCase());
      this.dataset[key] = String(value);
    }
  }
  removeAttribute(name) { delete this.attrs[name]; }
  addEventListener(type, fn) {
    (this.handlers[type] ||= []).push(fn);
  }
  removeEventListener(type, fn) {
    this.handlers[type] = (this.handlers[type] || []).filter((h) => h !== fn);
  }
  dispatch(type, event = {}) {
    for (const fn of this.handlers[type] || []) fn({ preventDefault() {}, target: this, ...event });
  }
  matches(selector) {
    const attr = selector.match(/^([a-z0-9-]*)\[([^\]]+)\]$/i);
    if (attr) {
      if (attr[1] && this.tag !== attr[1]) return false;
      selector = "[" + attr[2] + "]";
    }
    if (selector.startsWith("[") && selector.endsWith("]")) {
      const body = selector.slice(1, -1);
      const eq = body.indexOf("=");
      if (eq === -1) {
        return this.getAttribute(body) !== null
          || this.dataset[body.replace(/^data-/, "").replace(/-([a-z])/g, (_, c) => c.toUpperCase())] != null
          || Object.prototype.hasOwnProperty.call(this.attrs, body);
      }
      const key = body.slice(0, eq);
      const want = body.slice(eq + 1).replace(/^["']|["']$/g, "");
      return this.getAttribute(key) === want;
    }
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
    assert.ok(i >= 0);
    this.children.splice(i, 1);
    node.parentNode = null;
    return node;
  }
  replaceChildren(...nodes) {
    for (const child of this.children) child.parentNode = null;
    this.children = [];
    if (this.tag === "select") this._value = "";
    for (const node of nodes) this.appendChild(node);
  }
  replaceWith(node) {
    const parent = this.parentNode;
    const at = parent.children.indexOf(this);
    this.remove();
    if (node.parentNode) node.parentNode.removeChild(node);
    parent.children.splice(at, 0, node);
    node.parentNode = parent;
  }
  contains(node) { return node === this || this.children.some((c) => c.contains(node)); }
  focus() {}
  add(option) { this.appendChild(option); }
  remove() {
    if (this.parentNode) this.parentNode.removeChild(this);
  }
}

function el(tag, attrs = {}) {
  const node = new Element(tag, attrs);
  for (const [k, v] of Object.entries(attrs)) {
    if (k.startsWith("data-")) node.setAttribute(k, v);
  }
  return node;
}

function chatDom() {
  const nodes = {
    notice: el("p", { "data-chat-notice": "", hidden: true }),
    list: el("ul", { "data-chat-list": "" }),
    loadMore: el("button", { "data-chat-load-more": "", hidden: true }),
    listEmpty: el("p", { "data-chat-list-empty": "", hidden: true }),
    thread: el("section", { "data-chat-thread": "", hidden: true }),
    threadTitle: el("h3", { "data-chat-thread-title": "" }),
    threadMeta: el("p", { "data-chat-thread-meta": "" }),
    messages: el("ol", { "data-chat-messages": "" }),
    threadEmpty: el("p", { "data-chat-thread-empty": "", hidden: true }),
    composer: el("form", { "data-chat-composer": "", hidden: true }),
    blocked: el("p", { "data-chat-blocked": "", hidden: true }),
    conflict: el("div", { "data-chat-conflict": "", hidden: true }),
    conflictMsg: el("p", { "data-chat-conflict-message": "" }),
    conflictPreview: el("p", { "data-chat-conflict-preview": "" }),
    conflictKeep: el("button", { "data-chat-conflict-keep": "" }),
    conflictLoad: el("button", { "data-chat-conflict-load": "" }),
    text: el("textarea", { "data-chat-text": "" }),
    picker: el("span", { "data-chat-picker": "" }),
    send: el("button", { "data-chat-send": "" }),
    shareForm: el("form", { "data-chat-share": "", hidden: true }),
    shared: el("input", { "data-chat-shared": "" }),
    shareUser: el("select", { "data-chat-share-user": "" }),
    shares: el("ul", { "data-chat-shares": "" }),
    filing: el("form", { "data-chat-filing": "", hidden: true }),
    filingDest: el("select", { "data-chat-filing-destination": "", value: "office" }),
    filingMatterMissing: el("p", { "data-chat-filing-matter-missing": "", hidden: true }),
    filingMatterIneligible: el("p", { "data-chat-filing-matter-ineligible": "", hidden: true }),
    filingFolder: el("select", { "data-chat-filing-folder": "" }),
    folderField: el("label", { "data-chat-folder-field": "", hidden: true }),
    filingSubmit: el("button", { "data-chat-filing-submit": "" }),
    newMatter: el("select", { "data-chat-new-matter": "" }),
    filingState: el("span", { "data-chat-filing-state": "" }),
    taskLink: el("details", { "data-chat-tasklink": "", hidden: true }),
    taskLinkForm: el("form", { "data-chat-tasklink-form": "" }),
    taskSearch: el("input", { "data-chat-task-search": "" }),
    taskId: el("input", { "data-chat-task-id": "" }),
    taskResults: el("ul", { "data-chat-task-results": "" }),
    taskMore: el("button", { "data-chat-task-more": "", hidden: true }),
    taskLinks: el("ul", { "data-chat-tasklinks": "" }),
    refresh: el("button", { "data-chat-refresh": "" }),
    create: el("button", { "data-chat-new": "" }),
    shareAdd: el("button", { "data-chat-share-add": "" }),
    taskSubmit: el("button", { type: "submit" }),
  };
  nodes.filingDest.appendChild(el("option", { value: "office" }));
  nodes.taskLinkForm.appendChild(nodes.taskSearch);
  nodes.taskLinkForm.appendChild(nodes.taskId);
  nodes.taskLinkForm.appendChild(nodes.taskSubmit);
  const root = el("div", { "data-pasu-chat": "" });
  for (const node of Object.values(nodes)) root.appendChild(node);
  const document = {
    hidden: false,
    documentElement: { getAttribute() { return "UTC"; } },
    querySelector(selector) {
      if (selector === "[data-pasu-chat]") return root;
      if (selector === 'meta[name="csrf-token"]') return { content: "synthetic-csrf" };
      return root.querySelector(selector);
    },
    querySelectorAll(selector) { return root.querySelectorAll(selector); },
    createElement(tag) { return new Element(tag); },
    addEventListener() {},
  };
  return { document, nodes, root };
}

function jsonResponse(status, body) {
  return {
    ok: status >= 200 && status < 300,
    status,
    async json() { return body; },
  };
}

async function tick() {
  await new Promise((resolve) => setImmediate(resolve));
}

async function waitFor(fn, label) {
  for (let i = 0; i < 80; i++) {
    if (fn()) return;
    await tick();
    await new Promise((resolve) => setTimeout(resolve, 15));
  }
  throw new Error("timed out waiting for " + label);
}

function conversation(id, extra = {}) {
  return {
    id,
    owner_id: extra.owner_id || "owner-1",
    visibility: extra.visibility || "private",
    version: extra.version || 2,
    matter_id: extra.matter_id || "",
    created_at: "2026-04-05T00:00:00Z",
    updated_at: extra.updated_at || "2026-04-05T00:00:00Z",
    messages: extra.messages || [],
    shares: extra.shares || [],
    draft: extra.draft || { text: "", blocked: false },
    filing: extra.filing,
    task_links: extra.task_links || [],
  };
}

async function boot(world) {
  const { document, nodes, root } = chatDom();
  async function fetch(path, options = {}) {
    const url = String(path);
    const method = String(options.method || "GET").toUpperCase();
    if (options.signal && options.signal.aborted) {
      const err = new Error("aborted");
      err.name = "AbortError";
      throw err;
    }
    if (world.delay) await world.delay(url, method, options);
    if (options.signal && options.signal.aborted) {
      const err = new Error("aborted");
      err.name = "AbortError";
      throw err;
    }
    if (url.startsWith("/api/v1/pasu/chat/start")) return jsonResponse(200, { text: "", blocked: false });
    if (url === "/api/v1/me") return jsonResponse(200, { id: world.me });
    if (url.startsWith("/api/v1/user-directory")) {
      return jsonResponse(200, { data: world.users || [], page: {} });
    }
    if (url.startsWith("/api/v1/matters/") && method === "GET") {
      const id = decodeURIComponent(url.slice("/api/v1/matters/".length).split("?")[0]);
      const matter = (world.matters || {})[id] || { id, status: "open", archived: false };
      return jsonResponse(200, matter);
    }
    if (url.startsWith("/api/v1/folders")) {
      return jsonResponse(200, { data: world.folders || [], page: { next_cursor: null } });
    }
    if (url.includes("/task-candidates")) {
      const parsed = new URL(url, "https://pasu.test");
      const q = parsed.searchParams.get("q") || "";
      const cursor = parsed.searchParams.get("cursor") || "";
      const page = world.candidates ? world.candidates(q, cursor) : { cards: world.cards || [], next_cursor: null };
      world.candidateRequests = world.candidateRequests || [];
      world.candidateRequests.push({ q, cursor });
      return jsonResponse(200, page);
    }
    if (url.startsWith("/api/v1/pasu/tasks/")) {
      const id = decodeURIComponent(url.split("/").pop());
      world.taskLookups = (world.taskLookups || 0) + 1;
      const task = (world.tasks || {})[id] || { id, title: "Board card " + id };
      return jsonResponse(200, task);
    }
    if (url === "/api/v1/pasu/chat/conversations" || url.startsWith("/api/v1/pasu/chat/conversations?")) {
      return jsonResponse(200, { conversations: world.list(), page: { next_cursor: null, next_before: null } });
    }
    const filing = url.match(/^\/api\/v1\/pasu\/chat\/conversations\/([^/?]+)\/filing$/);
    if (filing && method === "POST") {
      world.filings = world.filings || [];
      world.filings.push(JSON.parse(options.body || "{}"));
      return jsonResponse(200, { created: true, filing: { created_at: "2026-04-05T00:00:00Z", destination: "matter" } });
    }
    const link = url.match(/^\/api\/v1\/pasu\/chat\/conversations\/([^/?]+)\/task-links$/);
    if (link && method === "POST") {
      world.links = world.links || [];
      world.links.push(JSON.parse(options.body || "{}"));
      return jsonResponse(201, { task_id: JSON.parse(options.body || "{}").task_id, created_at: "2026-04-05T00:00:00Z" });
    }
    const detail = url.match(/^\/api\/v1\/pasu\/chat\/conversations\/([^/?]+)$/);
    if (detail && method === "PATCH") {
      return jsonResponse(200, world.detail(decodeURIComponent(detail[1])));
    }
    if (detail) {
      const view = world.detail(decodeURIComponent(detail[1]));
      if (!view) return jsonResponse(404, { message: "conversation not found" });
      return jsonResponse(200, view);
    }
    throw new Error("unexpected fetch " + method + " " + url);
  }
  const context = {
    document,
    window: { location: { search: "" } },
    URLSearchParams,
    URL,
    fetch,
    console,
    setTimeout,
    clearTimeout,
    setInterval,
    clearInterval,
    AbortController,
    Option: function Option(text, value) {
      const option = new Element("option", { value });
      option.textContent = text;
      return option;
    },
  };
  context.window.PasuPicker = {
    create() {
      return {
        getSelection() { return world.selection || null; },
        setSavedSelection() {},
        blockedReason() { return ""; },
        reset() {},
      };
    },
  };
  context.window.document = document;
  vm.runInNewContext(chatSrc, context);
  await waitFor(() => nodes.list.children.length > 0 || !nodes.listEmpty.hidden, "initial list");
  return { nodes, root };
}

async function openFirst(nodes, id) {
  const button = nodes.list.querySelectorAll("button").find((b) => b.dataset.conversationId === id);
  assert.ok(button, "conversation " + id + " is listed");
  button.dispatch("click");
  await waitFor(() => !nodes.thread.hidden, "thread opened");
}

async function testRefreshPreservesNonFirstFolder() {
  const thread = conversation("matter-thread", { matter_id: "matter-1" });
  const world = {
    me: "owner-1",
    folders: [
      { id: "folder-a", name: "Alpha pleadings" },
      { id: "folder-b", name: "Beta exhibits" },
    ],
    matters: { "matter-1": { id: "matter-1", status: "open", archived: false } },
    list() { return [thread]; },
    detail() { return thread; },
  };
  const { nodes } = await boot(world);
  await openFirst(nodes, thread.id);
  nodes.filingDest.value = "matter";
  nodes.filingDest.dispatch("change");
  await waitFor(() => nodes.filingFolder.querySelectorAll("option").length >= 2, "matter folders");
  nodes.filingFolder.value = "folder-b";
  nodes.filingFolder.dispatch("change");
  nodes.refresh.dispatch("click");
  await waitFor(() => nodes.filingFolder.value === "folder-b" || nodes.filingFolder.querySelectorAll("option").length >= 2, "folders after refresh");
  await tick();
  await tick();
  assert.equal(nodes.filingDest.value, "matter", "refresh reset the filing destination");
  assert.equal(nodes.filingFolder.value, "folder-b", "refresh reset the selected matter folder to the first folder");
  nodes.filing.dispatch("submit");
  await waitFor(() => (world.filings || []).length === 1, "filing posted");
  assert.equal(world.filings[0].folder_id, "folder-b", "filing posted the wrong folder after refresh");
}

async function testSearchClearsSelectionAndIgnoresStaleResults() {
  const thread = conversation("picker-thread");
  let releaseFirst;
  const firstHeld = new Promise((resolve) => { releaseFirst = resolve; });
  const world = {
    me: "owner-1",
    cards: [],
    list() { return [thread]; },
    detail() { return thread; },
    candidates(q) {
      if (q === "alpha") {
        return { cards: [{ id: "card-a", title: "Alpha card", owner_name: "Sam Staff", matter_name: "General office" }], next_cursor: null };
      }
      if (q === "beta") {
        return { cards: [{ id: "card-b", title: "Beta card", owner_name: "Sam Staff", matter_name: "General office" }], next_cursor: null };
      }
      return { cards: [], next_cursor: null };
    },
    async delay(url) {
      if (url.includes("/task-candidates") && url.includes("q=alpha") && !world.alphaReleased) {
        world.alphaStarted = true;
        await firstHeld;
      }
    },
  };
  const { nodes } = await boot(world);
  await openFirst(nodes, thread.id);
  nodes.taskSearch.value = "alpha";
  nodes.taskSearch.dispatch("input");
  await waitFor(() => world.alphaStarted, "held alpha search");
  nodes.taskSearch.value = "beta";
  nodes.taskSearch.dispatch("input");
  await waitFor(() => nodes.taskResults.querySelectorAll("button").some((b) => (b.textContent || "").includes("Beta")), "beta results");
  releaseFirst();
  world.alphaReleased = true;
  await tick();
  await tick();
  await tick();
  const visible = nodes.taskResults.querySelectorAll("button").map((b) => b.textContent || "").join(" | ");
  assert.equal(visible.includes("Alpha card"), false, "stale alpha search overwrote the current beta results");
  assert.equal(visible.includes("Beta card"), true, "current beta search results were lost");

  const alphaButton = nodes.taskResults.querySelectorAll("button").find((b) => (b.textContent || "").includes("Alpha"));
  assert.equal(!!alphaButton, false, "stale alpha card remained selectable");

  nodes.taskSearch.value = "alpha";
  nodes.taskSearch.dispatch("input");
  await waitFor(() => nodes.taskResults.querySelectorAll("button").some((b) => (b.textContent || "").includes("Alpha")), "alpha results");
  nodes.taskResults.querySelectorAll("button").find((b) => (b.textContent || "").includes("Alpha")).dispatch("click");
  assert.equal(nodes.taskId.value, "card-a");
  nodes.taskSearch.value = "beta";
  nodes.taskSearch.dispatch("input");
  await waitFor(() => nodes.taskResults.querySelectorAll("button").some((b) => (b.textContent || "").includes("Beta")), "beta-only results");
  nodes.taskLinkForm.dispatch("submit");
  await tick();
  await tick();
  assert.equal((world.links || []).some((row) => row.task_id === "card-a"), false, "submit posted the previously selected card after the search changed");
}

async function testRefreshDoesNotDuplicateLinkedCards() {
  const thread = conversation("linked-thread", { task_links: ["task-1"] });
  let releaseLookup;
  const held = new Promise((resolve) => { releaseLookup = resolve; });
  const world = {
    me: "owner-1",
    tasks: { "task-1": { id: "task-1", title: "Linked harbor card" } },
    list() { return [thread]; },
    detail() { return thread; },
    async delay(url) {
      if (url.startsWith("/api/v1/pasu/tasks/task-1") && !world.lookupReleased) {
        world.lookupStarted = true;
        await held;
      }
    },
  };
  const { nodes } = await boot(world);
  const button = nodes.list.querySelectorAll("button").find((b) => b.dataset.conversationId === thread.id);
  button.dispatch("click");
  await waitFor(() => world.lookupStarted, "held task lookup");
  nodes.refresh.dispatch("click");
  await tick();
  releaseLookup();
  world.lookupReleased = true;
  await waitFor(() => nodes.taskLinks.children.length > 0, "linked card rendered");
  await tick();
  await tick();
  const titles = nodes.taskLinks.children.map((li) => (li.children[0] && li.children[0].textContent) || li.textContent || "");
  assert.equal(titles.filter((text) => text.includes("Linked harbor card") || text.includes("Board card")).length, 1, "refresh duplicated the linked card: " + titles.join(" | "));
  assert.equal(nodes.taskLinks.children.length, 1, "linked card list rendered more than once");
}

async function testClosedMatterFallsBackToOfficeFiling() {
  const thread = conversation("closed-thread", { matter_id: "matter-closed" });
  const world = {
    me: "owner-1",
    folders: [{ id: "folder-a", name: "Closed folder" }],
    matters: { "matter-closed": { id: "matter-closed", status: "closed", archived: false } },
    list() { return [thread]; },
    detail() { return thread; },
  };
  const { nodes } = await boot(world);
  await openFirst(nodes, thread.id);
  await tick();
  await tick();
  const matterOpt = nodes.filingDest.querySelector("[data-chat-filing-matter]");
  assert.equal(!!matterOpt, false, "closed matter remained a filing destination");
  assert.equal(nodes.filingDest.value, "office", "closed matter conversation did not fall back to office filing");
  const explanation = (nodes.filingMatterIneligible.textContent || "") + (nodes.filingMatterMissing.textContent || "") + (nodes.notice.textContent || "");
  assert.match(explanation, /closed|archiv|office/i, "closed matter filing gave no explanation");
}

async function testDeletedFolderStaysClearedAcrossTwoRefreshes() {
  const thread = conversation("matter-thread-deleted-folder", { matter_id: "matter-1" });
  const world = {
    me: "owner-1",
    folders: [
      { id: "folder-a", name: "Alpha pleadings" },
      { id: "folder-b", name: "Beta exhibits" },
    ],
    matters: { "matter-1": { id: "matter-1", status: "open", archived: false } },
    list() { return [thread]; },
    detail() { return thread; },
  };
  const { nodes } = await boot(world);
  await openFirst(nodes, thread.id);
  nodes.filingDest.value = "matter";
  nodes.filingDest.dispatch("change");
  await waitFor(() => nodes.filingFolder.querySelectorAll("option").length >= 2, "matter folders");
  nodes.filingFolder.value = "folder-b";
  nodes.filingFolder.dispatch("change");
  assert.equal(nodes.filingFolder.value, "folder-b");
  assert.equal(nodes.filingSubmit.disabled, false, "filing stayed disabled after choosing a folder");

  world.folders = [{ id: "folder-a", name: "Alpha pleadings" }];
  nodes.refresh.dispatch("click");
  await waitFor(() => nodes.filingFolder.value === "" || !nodes.filingFolder.querySelectorAll("option").some((o) => o.value === "folder-b"), "first refresh after folder delete");
  await tick();
  await tick();
  assert.equal(nodes.filingFolder.value, "", "first refresh kept the deleted folder selected");
  assert.equal(nodes.filingSubmit.disabled, true, "first refresh re-enabled filing after the selected folder disappeared");

  nodes.refresh.dispatch("click");
  await waitFor(() => nodes.filingFolder.querySelectorAll("option").length >= 1, "second refresh after folder delete");
  await tick();
  await tick();
  assert.equal(nodes.filingFolder.value, "", "second refresh silently auto-selected the first remaining folder");
  assert.equal(nodes.filingSubmit.disabled, true, "second refresh re-enabled filing without a replacement folder");
  nodes.filing.dispatch("submit");
  await tick();
  await tick();
  assert.equal((world.filings || []).length, 0, "filing posted after the selected folder disappeared");

  nodes.filingFolder.value = "folder-a";
  nodes.filingFolder.dispatch("change");
  assert.equal(nodes.filingFolder.value, "folder-a");
  assert.equal(nodes.filingSubmit.disabled, false, "choosing a replacement folder did not re-enable filing");
}

async function testOverlappingFolderRefreshes(newerFirst) {
  const thread = conversation("race", { matter_id: "matter-1" });
  const other = conversation("other", { matter_id: "matter-1" });
  const a = { id: "a", name: "Alpha" };
  const b = { id: "b", name: "Beta" };
  const c = { id: "c", name: "Gamma" };
  const world = {
    me: "owner-1",
    folders: [a, b],
    filings: [],
    list() { return [thread, other]; },
    detail(id) { return id === thread.id ? thread : other; },
  };
  const { nodes } = await boot(world);
  await openFirst(nodes, thread.id);
  const { filingDest, filingFolder, filingSubmit } = nodes;
  function choose(select, value) {
    select.value = value;
    select.dispatch("change");
  }
  async function holdRefresh(path) {
    let release;
    world.delay = (url) => {
      if (url.startsWith(path)) return new Promise((resolve) => { release = resolve; });
    };
    nodes.refresh.dispatch("click");
    await tick();
    delete world.delay;
    assert.ok(release, "refresh reached " + path);
    return async () => { release(); await tick(); };
  }
  async function assertBlocked() {
    assert.equal(filingFolder.value, "");
    assert.equal(filingFolder.children[0].textContent, "Choose a matter folder");
    assert.equal(filingSubmit.disabled, true);
    nodes.filing.dispatch("submit");
    await tick();
    assert.deepEqual(world.filings, []);
  }
  async function overlap() {
    const first = await holdRefresh("/api/v1/folders?");
    const second = await holdRefresh("/api/v1/folders?");
    assert.equal(filingSubmit.disabled, true);
    nodes.filing.dispatch("submit");
    await tick();
    assert.deepEqual(world.filings, []);
    if (newerFirst) {
      await second();
      await assertBlocked();
      const message = nodes.notice.textContent;
      await first();
      assert.equal(nodes.notice.textContent, message, "stale refresh changed the notice");
    } else {
      await first();
      assert.equal(filingFolder.children.length, 0, "older response rendered while newer one was pending");
      assert.equal(filingSubmit.disabled, true);
      await second();
    }
    await assertBlocked();
  }

  choose(filingDest, "matter");
  await tick();
  choose(filingFolder, b.id);
  assert.equal(filingFolder.value, b.id);
  world.folders = [a];
  await overlap();
  for (let i = 0; i < 2; i++) {
    nodes.refresh.dispatch("click");
    await tick();
    await assertBlocked();
  }
  choose(filingDest, "office");
  await tick();
  assert.equal(filingSubmit.disabled, false);
  choose(filingDest, "matter");
  await tick();
  await assertBlocked();
  choose(filingFolder, a.id);
  assert.equal(filingSubmit.disabled, false);
  choose(filingFolder, "");
  nodes.refresh.dispatch("click");
  await tick();
  await assertBlocked();
  choose(filingFolder, a.id);
  world.folders = [c, a];
  choose(filingDest, "office");
  await tick();
  choose(filingDest, "matter");
  await tick();
  assert.equal(filingFolder.value, a.id, "office round trip forgot the selected folder");
  const staleEligibility = await holdRefresh("/api/v1/matters/");
  nodes.refresh.dispatch("click");
  await tick();
  world.matters = { "matter-1": { status: "closed" } };
  await staleEligibility();
  delete world.matters;
  assert.equal(filingDest.value, "matter");
  assert.equal(filingFolder.value, a.id);
  assert.equal(filingSubmit.disabled, false);
  world.folders = [c];
  await overlap();

  const staleFolders = await holdRefresh("/api/v1/folders?");
  await openFirst(nodes, other.id);
  await tick();
  choose(filingDest, "matter");
  await tick();
  assert.equal(filingFolder.value, c.id);
  assert.equal(filingSubmit.disabled, false);
  world.folders = [a];
  await staleFolders();
  assert.equal(filingFolder.value, c.id);
  nodes.refresh.dispatch("click");
  await tick();
  await assertBlocked(); // The initial default was deleted without a dropdown change.
}

async function testStaleSearchDuringDebounceIsDiscarded() {
  const thread = conversation("picker-thread-debounce");
  let releaseFirst;
  const firstHeld = new Promise((resolve) => { releaseFirst = resolve; });
  const world = {
    me: "owner-1",
    cards: [],
    list() { return [thread]; },
    detail() { return thread; },
    candidates(q) {
      if (q === "Alpha") {
        return { cards: [{ id: "card-a", title: "Alpha card", owner_name: "Sam Staff", matter_name: "General office" }], next_cursor: null };
      }
      if (q === "Bravo") {
        return { cards: [{ id: "card-b", title: "Bravo card", owner_name: "Sam Staff", matter_name: "General office" }], next_cursor: null };
      }
      return { cards: [], next_cursor: null };
    },
    async delay(url) {
      if (url.includes("/task-candidates") && url.includes("q=Alpha") && !world.alphaReleased) {
        world.alphaStarted = true;
        await firstHeld;
      }
      if (url.includes("/task-candidates") && url.includes("q=Bravo")) {
        world.bravoStarted = true;
      }
    },
  };
  const { nodes } = await boot(world);
  await openFirst(nodes, thread.id);
  nodes.taskSearch.value = "Alpha";
  nodes.taskSearch.dispatch("input");
  await waitFor(() => world.alphaStarted, "held Alpha search");
  nodes.taskSearch.value = "Bravo";
  nodes.taskSearch.dispatch("input");
  await new Promise((resolve) => setTimeout(resolve, 50));
  assert.equal(!!world.bravoStarted, false, "Bravo search started before the 200 ms debounce elapsed");
  releaseFirst();
  world.alphaReleased = true;
  await tick();
  await tick();
  await tick();
  const duringDebounce = nodes.taskResults.querySelectorAll("button").map((b) => b.textContent || "").join(" | ");
  assert.equal(duringDebounce.includes("Alpha card"), false, "stale Alpha search rendered during the Bravo debounce window");
  const alphaButton = nodes.taskResults.querySelectorAll("button").find((b) => (b.textContent || "").includes("Alpha"));
  if (alphaButton) {
    alphaButton.dispatch("click");
    nodes.taskLinkForm.dispatch("submit");
    await tick();
    await tick();
  }
  assert.equal((world.links || []).some((row) => row.task_id === "card-a"), false, "stale Alpha card was linked during the Bravo debounce window");
  await waitFor(() => nodes.taskResults.querySelectorAll("button").some((b) => (b.textContent || "").includes("Bravo")), "Bravo results");
  const visible = nodes.taskResults.querySelectorAll("button").map((b) => b.textContent || "").join(" | ");
  assert.equal(visible.includes("Alpha card"), false, "stale Alpha search remained after Bravo results arrived");
  assert.equal(visible.includes("Bravo card"), true, "current Bravo search results were lost");
}

await testRefreshPreservesNonFirstFolder();
await testSearchClearsSelectionAndIgnoresStaleResults();
await testRefreshDoesNotDuplicateLinkedCards();
await testClosedMatterFallsBackToOfficeFiling();
await testDeletedFolderStaysClearedAcrossTwoRefreshes();
await testOverlappingFolderRefreshes(true);
await testOverlappingFolderRefreshes(false);
await testStaleSearchDuringDebounceIsDiscarded();

console.log("pasu-f02-chat: ok");
