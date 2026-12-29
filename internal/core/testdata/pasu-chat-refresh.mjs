// Behavioral harness for Pasu chat list refresh. It drives the real
// pasu-chat.js controller against a synthetic conversation list and asserts
// rendered thread state after access changes.
import assert from "node:assert/strict";
import fs from "node:fs";
import vm from "node:vm";

const chatSrc = fs.readFileSync(process.argv[2], "utf8");

class ClassList {
  constructor(el) { this.el = el; }
  _names() { return (this.el.attrs.class || "").split(/\s+/).filter(Boolean); }
  contains(name) { return this._names().includes(name); }
  add(name) {
    const names = this._names();
    if (!names.includes(name)) names.push(name);
    this.el.attrs.class = names.join(" ");
  }
  remove(name) {
    this.el.attrs.class = this._names().filter((n) => n !== name).join(" ");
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
    if (attrs["data-conversation-id"]) this.dataset.conversationId = attrs["data-conversation-id"];
  }
  getAttribute(name) { return this.attrs[name] ?? null; }
  setAttribute(name, value) {
    this.attrs[name] = String(value);
    if (name.startsWith("data-")) {
      const key = name.slice(5).replace(/-([a-z])/g, (_, c) => c.toUpperCase());
      this.dataset[key] = String(value);
    }
  }
  removeAttribute(name) { delete this.attrs[name]; }
  remove() {
    if (this.parentNode) this.parentNode.removeChild(this);
  }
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
    if (selector.startsWith("[") && selector.endsWith("]")) {
      const body = selector.slice(1, -1);
      const eq = body.indexOf("=");
      if (eq === -1) return this.getAttribute(body) !== null || this.dataset[body.replace(/^data-/, "").replace(/-([a-z])/g, (_, c) => c.toUpperCase())] != null || Object.prototype.hasOwnProperty.call(this.attrs, body);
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
  contains(node) {
    for (let el = node; el; el = el.parentNode) if (el === this) return true;
    return false;
  }
  get elements() {
    const task = this.querySelector("[name=task_id]") || { value: "" };
    return { task_id: task };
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
    taskLinks: el("ul", { "data-chat-tasklinks": "" }),
    refresh: el("button", { "data-chat-refresh": "" }),
    create: el("button", { "data-chat-new": "" }),
    shareAdd: el("button", { "data-chat-share-add": "" }),
  };
  nodes.filingDest.appendChild(el("option", { value: "office" }));
  nodes.taskLinkForm.appendChild(nodes.taskSearch);
  nodes.taskLinkForm.appendChild(nodes.taskId);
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
    createTextNode(text) { return { tag: "#text", textContent: text, children: [], parentNode: null }; },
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
  for (let i = 0; i < 50; i++) {
    if (fn()) return;
    await tick();
  }
  throw new Error("timed out waiting for " + label);
}

function conversation(id, extra = {}) {
  return {
    id,
    owner_id: extra.owner_id || "owner-1",
    visibility: extra.visibility || "shared",
    version: extra.version || 2,
    matter_id: extra.matter_id || "",
    created_at: "2026-04-05T00:00:00Z",
    updated_at: extra.updated_at || "2026-04-05T00:00:00Z",
    messages: extra.messages || [],
    shares: extra.shares || [],
    draft: extra.draft,
    filing: extra.filing,
    task_links: extra.task_links || [],
  };
}

async function boot(world) {
  const { document, nodes, root } = chatDom();
  const pending = [];
  async function fetch(path, options = {}) {
    const url = String(path);
    const method = String(options.method || "GET").toUpperCase();
    const detail = url.match(/^\/api\/v1\/pasu\/chat\/conversations\/([^/?]+)$/);
    const stale = !!world.staleDetail;
    const captured = detail ? world.detail(decodeURIComponent(detail[1])) : undefined;
    const listURL = url.startsWith("/api/v1/pasu/chat/conversations?") || url === "/api/v1/pasu/chat/conversations";
    const capturedRows = listURL ? world.list(url) : undefined;
    const capturedPage = listURL ? (world.page || { next_cursor: null, next_before: null }) : undefined;
    if (world.delay) await world.delay(url, method);
    if (url.startsWith("/api/v1/pasu/chat/start")) return jsonResponse(200, { text: "", blocked: false });
    if (url === "/api/v1/me") return jsonResponse(200, { id: world.me });
    if (url.startsWith("/api/v1/user-directory")) {
      return jsonResponse(200, { data: world.users || [], page: {} });
    }
    if (url.includes("/task-candidates")) {
      return jsonResponse(200, { cards: world.cards || [] });
    }
    if (url.startsWith("/api/v1/pasu/tasks/")) {
      return jsonResponse(200, { id: url.split("/").pop(), title: "Board card" });
    }
    if (listURL) {
      const rows = world.staleList ? capturedRows : world.list(url);
      const page = world.staleList ? capturedPage : (world.page || { next_cursor: null, next_before: null });
      world.listResponses = (world.listResponses || 0) + 1;
      return jsonResponse(200, { conversations: rows, page });
    }
    if (detail && method === "PATCH") {
      const id = decodeURIComponent(detail[1]);
      const body = options.body ? JSON.parse(options.body) : {};
      world.patches = world.patches || [];
      world.patches.push({
        id,
        draft_text: body.draft_text,
        composer: nodes.text.value,
        destinationInstalled: world.destinationInstalled ? world.destinationInstalled() : false,
      });
      const view = world.patch ? world.patch(id, body) : world.detail(id);
      if (!view) return jsonResponse(404, { message: "conversation not found" });
      return jsonResponse(200, view);
    }
    if (detail) {
      const view = stale ? captured : world.detail(decodeURIComponent(detail[1]));
      world.detailResponses = (world.detailResponses || 0) + 1;
      if (!view) return jsonResponse(404, { message: "conversation not found" });
      return jsonResponse(200, view);
    }
    const sent = url.match(/^\/api\/v1\/pasu\/chat\/conversations\/([^/?]+)\/messages$/);
    if (sent && method === "POST" && world.send) {
      const [status, body] = await world.send(decodeURIComponent(sent[1]), JSON.parse(options.body));
      return jsonResponse(status, body);
    }
    throw new Error("unexpected fetch " + method + " " + url);
  }
  const context = {
    document,
    window: { location: { search: "" } },
    URLSearchParams,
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
  if (world.EventSource) context.window.EventSource = world.EventSource;
  context.window.document = document;
  vm.runInNewContext(chatSrc, context);
  await waitFor(() => nodes.list.children.length > 0 || !nodes.listEmpty.hidden, "initial list");
  return { nodes, root, pending };
}

function listIds(nodes) {
  return nodes.list.querySelectorAll("button").map((b) => b.dataset.conversationId);
}

function threadText(nodes) {
  return nodes.messages.children.map((li) => li.children.map((c) => c.textContent).join(" ")).join("\n");
}

async function openFirst(nodes, id) {
  const button = nodes.list.querySelectorAll("button").find((b) => b.dataset.conversationId === id);
  assert.ok(button, "conversation " + id + " is listed");
  button.dispatch("click");
  await waitFor(() => !nodes.thread.hidden, "thread opened");
}

const sunflower = conversation("shared-sunflower", {
  messages: [{
    id: "msg-1", seq: 1, role: "user", body: "SUNFLOWER", state: "complete",
    created_at: "2026-04-05T00:00:00Z", updated_at: "2026-04-05T00:00:00Z",
    attachments: [{ file_id: "file-1", version_id: "ver-1" }],
  }],
});
const ownDraft = conversation("own-draft", {
  owner_id: "recipient-1",
  visibility: "private",
  draft: { text: "UNRELATED_DRAFT", blocked: false },
  messages: [],
});

async function testRevokedRefreshClearsThread() {
  const world = {
    me: "recipient-1",
    shared: true,
    list() {
      return this.shared ? [sunflower] : [];
    },
    detail(id) {
      if (id === sunflower.id && this.shared) return sunflower;
      return null;
    },
  };
  const { nodes } = await boot(world);
  await openFirst(nodes, sunflower.id);
  assert.match(threadText(nodes), /SUNFLOWER/);
  assert.equal(nodes.thread.hidden, false);
  world.shared = false;
  nodes.refresh.dispatch("click");
  await waitFor(() => nodes.list.children.length === 0, "revoked list empty");
  await tick();
  await tick();
  assert.equal(nodes.thread.hidden, true, "revoked thread stayed visible after Refresh list");
  assert.equal(threadText(nodes).includes("SUNFLOWER"), false, "revoked transcript stayed on screen");
  assert.equal(nodes.composer.hidden, true);
  assert.equal(nodes.shareForm.hidden, true);
  assert.equal(nodes.filing.hidden, true);
  assert.equal(nodes.taskLink.hidden, true);
}

async function testStillSharedAndUnrelatedDraftSurvive() {
  const world = {
    me: "recipient-1",
    shared: true,
    list() {
      const rows = [ownDraft];
      if (this.shared) rows.unshift(sunflower);
      return rows;
    },
    detail(id) {
      if (id === sunflower.id && this.shared) return sunflower;
      if (id === ownDraft.id) return ownDraft;
      return null;
    },
  };
  const { nodes } = await boot(world);
  await openFirst(nodes, sunflower.id);
  nodes.refresh.dispatch("click");
  await waitFor(() => listIds(nodes).includes(sunflower.id), "still-shared remains listed");
  await tick();
  assert.equal(nodes.thread.hidden, false, "still-shared thread disappeared");
  assert.match(threadText(nodes), /SUNFLOWER/);
  world.shared = false;
  nodes.refresh.dispatch("click");
  await waitFor(() => !listIds(nodes).includes(sunflower.id), "revoked thread left the list");
  await waitFor(() => nodes.thread.hidden, "revoked thread cleared");
  await openFirst(nodes, ownDraft.id);
  assert.equal(nodes.text.value, "UNRELATED_DRAFT");
}

async function testPaginationKeepsOffPageSelection() {
  const older = conversation("older-shared", {
    messages: [{
      id: "msg-2", seq: 1, role: "user", body: "OLDER_SHARED", state: "complete",
      created_at: "2026-04-04T00:00:00Z", updated_at: "2026-04-04T00:00:00Z",
    }],
  });
  const world = {
    me: "recipient-1",
    page: { next_cursor: "older-shared", next_before: 1 },
    list() { return [sunflower]; },
    detail(id) {
      if (id === sunflower.id) return sunflower;
      if (id === older.id) return older;
      return null;
    },
  };
  const { nodes } = await boot(world);
  await openFirst(nodes, sunflower.id);
  world.list = () => [older];
  world.page = { next_cursor: null, next_before: null };
  nodes.refresh.dispatch("click");
  await waitFor(() => listIds(nodes).includes(older.id), "refreshed first page");
  await tick();
  await tick();
  assert.equal(nodes.thread.hidden, false, "paginated still-shared thread was cleared");
  assert.match(threadText(nodes), /SUNFLOWER/);
}

async function testSlowRefreshDoesNotRestoreRevokedThread() {
  let release;
  const gate = new Promise((resolve) => { release = resolve; });
  let armed = false;
  const world = {
    me: "recipient-1",
    shared: true,
    async delay(url) {
      if (armed && url.startsWith("/api/v1/pasu/chat/conversations") && !url.includes("/conversations/")) await gate;
    },
    list() { return this.shared ? [sunflower] : []; },
    detail(id) { return id === sunflower.id && this.shared ? sunflower : null; },
  };
  const { nodes } = await boot(world);
  await openFirst(nodes, sunflower.id);
  armed = true;
  world.shared = false;
  nodes.refresh.dispatch("click");
  await tick();
  release();
  await waitFor(() => nodes.list.children.length === 0, "slow refresh finished");
  await tick();
  await tick();
  assert.equal(nodes.thread.hidden, true, "slow refresh left the revoked thread visible");
  assert.equal(threadText(nodes).includes("SUNFLOWER"), false);
}

async function testLateOpenDoesNotRestoreRevokedThread() {
  let release;
  const gate = new Promise((resolve) => { release = resolve; });
  let holdDetail = false;
  const world = {
    me: "recipient-1",
    shared: true,
    async delay(url) {
      if (holdDetail && url.includes("/conversations/" + sunflower.id)) await gate;
    },
    list() { return this.shared ? [sunflower] : []; },
    detail(id) { return id === sunflower.id && this.shared ? sunflower : null; },
  };
  const { nodes } = await boot(world);
  holdDetail = true;
  world.staleDetail = true;
  const button = nodes.list.querySelectorAll("button")[0];
  button.dispatch("click");
  await tick();
  world.shared = false;
  holdDetail = false;
  nodes.refresh.dispatch("click");
  await waitFor(() => nodes.list.children.length === 0, "list refreshed during late open");
  world.staleDetail = false;
  release();
  // The first open response is the stale authorized snapshot; the controller
  // must re-read and refuse to restore the revoked thread.
  await tick();
  await tick();
  await tick();
  await tick();
  assert.equal(nodes.thread.hidden, true, "late conversation response restored a revoked thread");
  assert.equal(threadText(nodes).includes("SUNFLOWER"), false);
}

async function testOpenDuringInFlightRefreshDoesNotRestoreRevokedThread() {
  let releaseList;
  let releaseDetail;
  const listGate = new Promise((resolve) => { releaseList = resolve; });
  const detailGate = new Promise((resolve) => { releaseDetail = resolve; });
  let holdList = false;
  let holdDetail = false;
  const world = {
    me: "recipient-1",
    shared: true,
    async delay(url) {
      if (holdList && (url === "/api/v1/pasu/chat/conversations" || url.startsWith("/api/v1/pasu/chat/conversations?"))) await listGate;
      if (holdDetail && url.includes("/conversations/" + sunflower.id)) await detailGate;
    },
    list() { return this.shared ? [sunflower] : []; },
    detail(id) { return id === sunflower.id && this.shared ? sunflower : null; },
  };
  const { nodes } = await boot(world);
  holdList = true;
  nodes.refresh.dispatch("click");
  await tick();
  holdDetail = true;
  world.staleDetail = true;
  const button = nodes.list.querySelectorAll("button").find((b) => b.dataset.conversationId === sunflower.id);
  assert.ok(button, "conversation is still listed while refresh is in flight");
  button.dispatch("click");
  await tick();
  world.shared = false;
  holdList = false;
  releaseList();
  await waitFor(() => nodes.list.children.length === 0, "in-flight refresh removed the revoked row");
  world.staleDetail = false;
  holdDetail = false;
  releaseDetail();
  await waitFor(() => world.detailResponses >= 1, "late open response finished");
  await tick();
  await tick();
  await tick();
  assert.equal(nodes.thread.hidden, true, "open started during refresh restored a revoked thread");
  assert.equal(threadText(nodes).includes("SUNFLOWER"), false, "open started during refresh restored the revoked transcript");
}

async function testLateLoadMoreDoesNotReinsertRevokedRow() {
  const older = conversation("older-shared", {
    messages: [{
      id: "msg-2", seq: 1, role: "user", body: "OLDER_SHARED", state: "complete",
      created_at: "2026-04-04T00:00:00Z", updated_at: "2026-04-04T00:00:00Z",
    }],
  });
  let releaseMore;
  const moreGate = new Promise((resolve) => { releaseMore = resolve; });
  let holdMore = false;
  const world = {
    me: "recipient-1",
    shared: true,
    page: { next_cursor: "older-shared", next_before: 1 },
    async delay(url) {
      if (holdMore && url.includes("cursor=")) await moreGate;
    },
    list(url) {
      if (url && String(url).includes("cursor=")) return this.shared ? [older, sunflower] : [older];
      return this.shared ? [sunflower] : [];
    },
    detail(id) {
      if (id === sunflower.id && this.shared) return sunflower;
      if (id === older.id) return older;
      return null;
    },
  };
  const { nodes } = await boot(world);
  await waitFor(() => !nodes.loadMore.hidden, "load more available");
  holdMore = true;
  world.staleList = true;
  nodes.loadMore.dispatch("click");
  await tick();
  world.shared = false;
  world.page = { next_cursor: null, next_before: null };
  nodes.refresh.dispatch("click");
  await waitFor(() => nodes.list.children.length === 0, "refresh removed revoked rows");
  world.staleList = false;
  holdMore = false;
  releaseMore();
  await waitFor(() => world.listResponses >= 3, "late Load more response finished");
  await tick();
  await tick();
  assert.equal(listIds(nodes).includes(sunflower.id), false, "late Load more re-inserted a revoked row");
  assert.equal(nodes.list.children.length, 0, "late Load more mutated the refreshed list");
  assert.equal(nodes.loadMore.hidden, true, "late Load more restored a stale pagination cursor");
}

async function testLoadMoreDuringInFlightRefreshDoesNotReinsertRevokedRow() {
  const older = conversation("older-shared", {
    messages: [{
      id: "msg-2", seq: 1, role: "user", body: "OLDER_SHARED", state: "complete",
      created_at: "2026-04-04T00:00:00Z", updated_at: "2026-04-04T00:00:00Z",
    }],
  });
  let releaseRefresh;
  let releaseMore;
  const refreshGate = new Promise((resolve) => { releaseRefresh = resolve; });
  const moreGate = new Promise((resolve) => { releaseMore = resolve; });
  let holdRefresh = false;
  let holdMore = false;
  const world = {
    me: "recipient-1",
    shared: true,
    page: { next_cursor: "older-shared", next_before: 1 },
    async delay(url) {
      const listURL = url === "/api/v1/pasu/chat/conversations" || url.startsWith("/api/v1/pasu/chat/conversations?");
      if (!listURL) return;
      if (holdRefresh && !url.includes("cursor=")) await refreshGate;
      if (holdMore && url.includes("cursor=")) await moreGate;
    },
    list(url) {
      if (url && String(url).includes("cursor=")) return this.shared ? [older, sunflower] : [older];
      return this.shared ? [sunflower] : [];
    },
    detail(id) {
      if (id === sunflower.id && this.shared) return sunflower;
      if (id === older.id) return older;
      return null;
    },
  };
  const { nodes } = await boot(world);
  await waitFor(() => !nodes.loadMore.hidden, "load more available");
  holdRefresh = true;
  nodes.refresh.dispatch("click");
  await tick();
  holdMore = true;
  nodes.loadMore.dispatch("click");
  await tick();
  world.shared = false;
  world.page = { next_cursor: null, next_before: null };
  holdRefresh = false;
  releaseRefresh();
  await waitFor(() => nodes.list.children.length === 0, "in-flight refresh removed revoked rows");
  // The delayed Load more still carries the pre-refresh page, including the
  // revoked row and its pagination cursor.
  world.list = (url) => (url && String(url).includes("cursor=") ? [older, sunflower] : []);
  world.page = { next_cursor: "stale-more", next_before: 2 };
  holdMore = false;
  releaseMore();
  await waitFor(() => world.listResponses >= 3, "Load more started during refresh finished");
  await tick();
  await tick();
  assert.equal(listIds(nodes).includes(sunflower.id), false, "Load more started during refresh re-inserted a revoked row");
  assert.equal(nodes.list.children.length, 0, "Load more started during refresh mutated the refreshed list");
  assert.equal(nodes.loadMore.hidden, true, "Load more started during refresh restored a stale pagination cursor");
}

async function testDraftTypedDuringMembershipRereadIsFlushed() {
  const original = conversation("own-original", {
    owner_id: "owner-1",
    visibility: "private",
    version: 3,
    draft: { text: "", blocked: false },
    messages: [{
      id: "msg-own-1", seq: 1, role: "user", body: "ORIGINAL_THREAD", state: "complete",
      created_at: "2026-04-05T00:00:00Z", updated_at: "2026-04-05T00:00:00Z",
    }],
  });
  const destination = conversation("own-destination", {
    owner_id: "owner-1",
    visibility: "private",
    version: 4,
    draft: { text: "", blocked: false },
    messages: [{
      id: "msg-own-2", seq: 1, role: "user", body: "DESTINATION_THREAD", state: "complete",
      created_at: "2026-04-05T00:00:00Z", updated_at: "2026-04-05T00:00:00Z",
    }],
  });
  const store = {
    [original.id]: original,
    [destination.id]: destination,
  };
  let releaseFirst;
  let releaseReread;
  const firstGate = new Promise((resolve) => { releaseFirst = resolve; });
  const rereadGate = new Promise((resolve) => { releaseReread = resolve; });
  let destGets = 0;
  let holdFirst = false;
  let holdReread = false;
  const world = {
    me: "owner-1",
    patches: [],
    destinationInstalled() {
      return nodesRef && nodesRef.text.value !== "TYPED_DURING_REREAD" && threadText(nodesRef).includes("DESTINATION_THREAD");
    },
    async delay(url) {
      if (!url.includes("/conversations/" + destination.id)) return;
      destGets += 1;
      if (holdFirst && destGets === 1) await firstGate;
      if (holdReread && destGets >= 2) await rereadGate;
    },
    list() { return [store[original.id], store[destination.id]]; },
    detail(id) { return store[id] || null; },
    patch(id, body) {
      const current = store[id];
      if (!current) return null;
      const next = {
        ...current,
        version: (current.version || 1) + 1,
        draft: { text: body.draft_text || "", blocked: false },
      };
      store[id] = next;
      return next;
    },
  };
  let nodesRef = null;
  const { nodes } = await boot(world);
  nodesRef = nodes;
  await openFirst(nodes, original.id);
  assert.match(threadText(nodes), /ORIGINAL_THREAD/);
  holdFirst = true;
  holdReread = true;
  const destButton = nodes.list.querySelectorAll("button").find((b) => b.dataset.conversationId === destination.id);
  assert.ok(destButton, "destination conversation is listed");
  destButton.dispatch("click");
  await waitFor(() => destGets >= 1, "destination open started");
  nodes.refresh.dispatch("click");
  await waitFor(() => world.listResponses >= 2, "list refresh overlapped the open");
  holdFirst = false;
  releaseFirst();
  await waitFor(() => destGets >= 2, "membership reread started");
  nodes.text.value = "TYPED_DURING_REREAD";
  nodes.text.dispatch("input");
  holdReread = false;
  releaseReread();
  await waitFor(() => threadText(nodes).includes("DESTINATION_THREAD"), "destination conversation installed");
  await tick();
  await tick();
  const originalPatch = (world.patches || []).find((p) => p.id === original.id && p.draft_text === "TYPED_DURING_REREAD");
  assert.ok(originalPatch, "draft PATCH was not sent for the original conversation");
  assert.equal(originalPatch.composer, "TYPED_DURING_REREAD", "draft PATCH ran after the destination conversation replaced the composer");
  assert.equal(originalPatch.destinationInstalled, false, "draft PATCH ran after the destination conversation replaced the composer");
  assert.equal(store[original.id].draft.text, "TYPED_DURING_REREAD", "typed draft was not preserved on the original conversation");
}

// A message that is refused after its writer went on to another chat is still theirs.
async function testRefusedMessageWaitsInItsOwnChat() {
  let refuse;
  const world = {
    me: "recipient-1",
    selection: { connection_id: "local", connection_revision: 1, model: "m1", effort: "" },
    list() { return [ownDraft, otherOwn]; },
    detail(id) { return id === ownDraft.id ? { ...ownDraft, draft: { text: "", blocked: false } } : id === otherOwn.id ? otherOwn : null; },
    send() { return new Promise((resolve) => { refuse = () => resolve([409, { message: "This model is no longer approved." }]); }); },
  };
  const otherOwn = conversation("own-other", { owner_id: "recipient-1", visibility: "private", draft: { text: "", blocked: false } });
  const { nodes } = await boot(world);
  const go = async (id, words) => {
    nodes.list.querySelectorAll("button").find((b) => b.dataset.conversationId === id).dispatch("click");
    await waitFor(() => nodes.text.value === words, "opened " + id);
    await tick();
    await tick();
  };
  await openFirst(nodes, ownDraft.id);
  await tick();
  nodes.text.value = "KEEP_THESE_WORDS";
  nodes.text.dispatch("input");
  nodes.composer.dispatch("submit");
  await waitFor(() => !!refuse, "the message went out");
  assert.equal(nodes.text.value, "", "the box is empty once a message goes");
  await go(otherOwn.id, "");
  await waitFor(() => (world.detailResponses || 0) >= 2, "the other chat was read");
  await tick();
  refuse();
  await waitFor(() => /not sent/.test(nodes.notice.textContent), "the refusal is said");
  assert.equal(nodes.text.value, "", "the words went into another chat's box");
  nodes.list.querySelectorAll("button").find((b) => b.dataset.conversationId === ownDraft.id).dispatch("click");
  await waitFor(() => nodes.text.value === "KEEP_THESE_WORDS", "the words are back in their own chat");
}

// A view that was read just before an answer ended doesn't put the answer back to being written.
async function testEndedAnswerStaysEnded() {
  const at = "2026-04-05T00:00:00Z";
  const answer = { id: "msg-2", seq: 2, role: "assistant", body: "", state: "pending", created_at: at, updated_at: at };
  const writing = conversation("own-writing", {
    owner_id: "recipient-1", visibility: "private", draft: { text: "", blocked: false },
    messages: [{ id: "msg-1", seq: 1, role: "user", body: "QUESTION", state: "complete", created_at: at, updated_at: at }, answer],
  });
  const heard = {};
  const world = {
    me: "recipient-1",
    list() { return [writing]; },
    detail(id) { return id === writing.id ? { ...writing, messages: writing.messages.map((m) => ({ ...m })) } : null; },
    EventSource: class { addEventListener(type, fn) { heard[type] = fn; } close() {} },
  };
  const { nodes } = await boot(world);
  await openFirst(nodes, writing.id);
  await waitFor(() => !!heard.done, "the answer is followed");
  const shown = () => nodes.messages.children.map((li) => li.className).join(" | ");
  assert.match(shown(), /is-pending/);
  heard.done({ data: JSON.stringify({ ...answer, body: "ANSWER", state: "complete" }) });
  assert.match(shown(), /is-reply is-complete/);
  const reads = world.detailResponses;
  nodes.refresh.dispatch("click");
  await waitFor(() => world.detailResponses > reads, "the chat was read again");
  await tick();
  await tick();
  assert.match(shown(), /is-reply is-complete/, "the answer went back to being written");
}

const tests = [
  testRevokedRefreshClearsThread,
  testStillSharedAndUnrelatedDraftSurvive,
  testPaginationKeepsOffPageSelection,
  testSlowRefreshDoesNotRestoreRevokedThread,
  testLateOpenDoesNotRestoreRevokedThread,
  testOpenDuringInFlightRefreshDoesNotRestoreRevokedThread,
  testLateLoadMoreDoesNotReinsertRevokedRow,
  testLoadMoreDuringInFlightRefreshDoesNotReinsertRevokedRow,
  testDraftTypedDuringMembershipRereadIsFlushed,
  testRefusedMessageWaitsInItsOwnChat,
  testEndedAnswerStaysEnded,
];

for (const test of tests) {
  await test();
  console.log("ok", test.name);
}
