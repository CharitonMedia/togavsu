// Unit check of edit.js's open path without a browser: with stand-ins for the DOM,
// fetch and the editor frame, wordcraft:ready makes the page send the current version,
// then each command from /edit/context as its own togavsu:run job, so one command the
// editor refuses cannot drop the ones after it. Prints the posted messages as JSON.
// Run by internal/editor TestEditPageSendsEachOpenCommandAsItsOwnJob.
//
// usage: node open-commands.mjs EDIT_JS CONTEXT_JSON
import fs from "node:fs";
import vm from "node:vm";

const [script, contextFile] = process.argv.slice(2);
const context = JSON.parse(fs.readFileSync(contextFile, "utf8"));
const posted = [];
const listeners = {};
const el = (extra) => Object.assign({ hidden: false, textContent: "", className: "", dataset: {} }, extra);
const frameWindow = { postMessage: (msg) => posted.push(msg) };
const elements = {
  editor: el({ dataset: { mode: "edit", fileId: "f1", fileName: "Letter.docx" } }),
  frame: el({ contentWindow: frameWindow }),
  state: el(),
  "queue-choice": el({hidden:true}),
  "resume-queue": el({addEventListener: (_, fn) => { listeners.resume = fn; }}),
  "discard-queue": el({addEventListener: (_, fn) => { listeners.discard = fn; }}),
  "stop-waiting": el({ hidden: true, addEventListener: (_, fn) => { listeners.stop = fn; } }),
  close: el({ addEventListener: (_, fn) => { listeners.close = fn; } }),
  message: el(),
};
const respond = (body, headers) => ({
  ok: true,
  headers: { get: (k) => (headers || {})[k] || null },
  arrayBuffer: async () => new ArrayBuffer(1),
  json: async () => body,
});
const versionID = n => "01900000-0000-7000-8000-" + String(n).padStart(12, "0");
const versionBody = n => JSON.stringify({number:n, id:versionID(n)});
const sandbox = {
  document: { getElementById: (id) => elements[id] || null, querySelector: () => null },
  window: { addEventListener: (type, fn) => { listeners[type] = fn; } },
  location: { origin: "https://firm.example" },
  fetch: async (url) => (String(url).endsWith("/edit/context") ? respond(context) : respond({}, { "X-File-Name": "Letter.docx", "X-Editor-Base": versionID(1) })),
  XMLHttpRequest: class {
    upload = {};
    controller = new AbortController();
    open(_, path) { this.responseURL = sandbox.location.origin + path; }
    setRequestHeader(key, value) { if (key === "X-Editor-Base") this.base = value; }
    getResponseHeader(k) { return this.headers.get(k); }
    abort() { this.controller.abort(); this.onabort(); }
    async send(body) {
      listeners.request = this;
      try {
        const res = await sandbox.fetch(this.responseURL, {body, signal: this.controller.signal, base:this.base});
        this.headers = res.headers;
        this.status = res.status;
        this.responseText = await res.text();
        this.onload();
      } catch (_) { this.onerror(); }
    }
  },
  Blob, AbortController,
  setInterval: fn => { listeners.renew = fn; },
  setTimeout: fn => { listeners.deadline = fn; return 1; },
  clearTimeout: () => { delete listeners.deadline; },
  console,
};
vm.runInNewContext(fs.readFileSync(script, "utf8"), sandbox);
listeners.message({ origin: "https://firm.example", source: frameWindow, data: { type: "wordcraft:ready" } });
await new Promise((r) => setImmediate(r));
await new Promise((r) => setTimeout(r, 50));
listeners.message({ origin: "https://firm.example", source: frameWindow, data: { type: "togavsu:result", id: 2, error: "law.profiles.create: refused" } });
console.log(JSON.stringify({ posted: posted.map((m) => ({ type: m.type, id: m.id, commands: m.commands })), message: elements.message.textContent }));

// A frame marking its local buffer clean is not an acknowledgement from Core.
const send = (data) => listeners.message({ origin: sandbox.location.origin, source: frameWindow, data });
for (const [reply, expected] of [
  [() => Promise.reject(new Error("offline")), "Save unconfirmed"],
  [() => new Response("", {status: 503}), "Save unconfirmed"],
  [() => new Response("{", {status: 201}), "Save unconfirmed"],
  [() => new Response("{}", {status: 201}), "Save unconfirmed"],
  [() => new Response('{"code":"restore_in_progress"}', {status: 503}), "Not saved"],
  [() => new Response("", {status: 503, headers: {"Togavsu-Unavailable": "held"}}), "Not saved"],
  [() => new Response("{}", {status: 409}), "Not saved"],
  [() => new Response('{"number":3}', {status: 201}), "Save unconfirmed"],
  [() => new Response('{"number":3,"id":"invalid"}', {status: 201}), "Save unconfirmed"],
  [() => new Response(versionBody(3), {status: 201}), "Saved as version 3"],
]) {
  let calls = 0;
  sandbox.confirm = () => true;
  sandbox.fetch = async () => { calls++; return reply(); };
  send({type: "wordcraft:save", bytes: new ArrayBuffer(1)});
  send({type: "wordcraft:dirty", dirty: false});
  await new Promise(r => setImmediate(r));
  if (elements.state.textContent !== expected || calls !== 1) throw Error("Expected " + expected + ", got " + elements.state.textContent);
  if (expected === "Save unconfirmed") {
    send({type: "wordcraft:dirty", dirty: false});
    let warned = false;
    listeners.beforeunload({preventDefault() { warned = true; }});
    sandbox.confirm = () => false;
    listeners.close();
    if (!warned || sandbox.location.href || elements.frame.hidden) throw Error("Unconfirmed draft left without warning");
    send({type: "wordcraft:save", bytes: new ArrayBuffer(1)});
    if (calls !== 1 || !elements.message.textContent.includes("check version history")) throw Error("Unconfirmed save retried or warning lost");
  }
}

// A later explicit save waits for the preceding version to be confirmed.
let finish;
const versions = [];
sandbox.fetch = async (_, options) => {
  if (options.base !== versionID(versions.length + 3)) throw Error("Missing previous version ID");
  versions.push(options.body.size);
  if (versions.length === 1) await new Promise(resolve => { finish = resolve; });
  return new Response(versionBody(versions.length + 3), {status: 201});
};
send({type: "wordcraft:save", bytes: new ArrayBuffer(4)});
send({type: "wordcraft:save", bytes: new ArrayBuffer(5)});
if (versions.join() !== "4") throw Error("Overlapping version writes");
finish();
await new Promise(r => setImmediate(r));
if (versions.join() !== "4,5" || elements.state.textContent !== "Saved as version 5") throw Error("Queued save lost");

// An unresponsive server can stall either before or after sending headers.
for (const body of [false, true]) {
  let attempts = 0;
  sandbox.confirm = () => true;
  sandbox.fetch = async (_, {body: snapshot}) => {
    attempts++;
    if (attempts === 2) {
      if (snapshot.size !== 7) throw Error("Wrong queued snapshot");
      return new Response(versionBody(7), {status:201});
    }
    const stalled = new Promise(resolve => { finish = resolve; });
    return body ? {status: 201, text: () => stalled} : stalled;
  };
  send({type: "wordcraft:save", bytes: new ArrayBuffer(6)});
  send({type: "wordcraft:save", bytes: new ArrayBuffer(7)});
  await new Promise(r => setImmediate(r));
  listeners.deadline();
  await new Promise(r => setImmediate(r));
  if (body) send({type: "wordcraft:save", bytes: new ArrayBuffer(8)});
  send({type: "wordcraft:dirty", dirty: false});
  if (attempts !== 1 || elements.state.textContent !== "Save unconfirmed" || elements.frame.hidden) throw Error("Stalled version not protected");
  finish(body ? versionBody(6) : new Response(versionBody(6), {status: 201}));
  await new Promise(r => setImmediate(r));
  if (body) send({type: "wordcraft:dirty", dirty: false});
  let warned = false;
  listeners.beforeunload({preventDefault() { warned = true; }});
  if (warned !== body || attempts !== 2 || elements.state.textContent !== (body ? "Unsaved changes" : "Saved as version 7")) throw Error("Late response cleared the newer draft");
}
// Progress resets the inactivity deadline throughout a long upload.
sandbox.fetch = () => new Promise(resolve => { finish = resolve; });
send({type: "wordcraft:save", bytes: new ArrayBuffer(8)});
for (let i = 1; i <= 5; i++) {
  const prior = listeners.deadline;
  listeners.request.upload.onprogress({loaded: i});
  if (listeners.deadline === prior) throw Error("Progress did not extend deadline");
}
listeners.request.upload.onload();
listeners.deadline();
if (listeners.request.controller.signal.aborted || elements.state.textContent !== "Save unconfirmed") throw Error("Processing was cancelled");
finish(new Response(versionBody(6), {status: 201}));
await new Promise(r => setImmediate(r));
if (elements.state.textContent !== "Saved as version 6") throw Error("Slow upload failed");
sandbox.fetch = async () => { throw Error("offline"); };
send({type: "wordcraft:save", bytes: new ArrayBuffer(9)});
await new Promise(r => setImmediate(r));
sandbox.fetch = () => new Promise(resolve => { finish = resolve; });
listeners.renew();
sandbox.fetch = async () => new Response("{}", {status: 409});
listeners.renew();
await new Promise(r => setImmediate(r));
const warning = elements.message.textContent;
if (!warning.includes("check version history") || !warning.includes("edit lock") || warning.includes("Download")) throw Error("Lost recovery guidance");

finish(new Response("{}"));
await new Promise(r => setImmediate(r));
if (elements.message.textContent !== warning) throw Error("Stale renewal hid lock loss");

sandbox.confirm = () => true;
const sent = [];
sandbox.fetch = async (_, opts) => {
  sent.push(opts.body.size);
  if (sent.length === 1) await new Promise(resolve => { finish = resolve; });
  return new Response(versionBody(7), {status: 201});
};
for (let i = 10; i <= 15; i++) send({type: "wordcraft:save", bytes: new ArrayBuffer(i)});
if (!elements.frame.inert) throw Error("Input remained enabled while queued");
finish();
await new Promise(r => setImmediate(r));
if (sent.join() !== "10,11,12,13,14,15" || elements.frame.inert) throw Error("Lost explicit saves or blocked editor");

let pendingCalls = 0;
sandbox.fetch = () => { pendingCalls++; return new Promise(() => {}); };
send({type: "wordcraft:save", bytes: new ArrayBuffer(12)});
listeners.deadline();
if (elements["stop-waiting"].hidden) throw Error("No way to stop waiting");
sandbox.confirm = () => false;
listeners.stop();
if (listeners.request.controller.signal.aborted) throw Error("Cancelled stop aborted request");
sandbox.confirm = () => true;
listeners.stop();
await new Promise(r => setImmediate(r));
if (!elements["stop-waiting"].hidden || pendingCalls !== 1 || elements.state.textContent !== "Save unconfirmed") throw Error("Stop lost uncertainty");
sandbox.fetch = async () => { pendingCalls++; return new Response(versionBody(8), {status:201}); };
sandbox.confirm = () => false;
send({type: "wordcraft:save", bytes: new ArrayBuffer(13)});
if (pendingCalls !== 1) throw Error("Retried without confirmation");
sandbox.confirm = () => true;
send({type: "wordcraft:save", bytes: new ArrayBuffer(14)});
await new Promise(r => setImmediate(r));
if (pendingCalls !== 2 || elements.state.textContent !== "Saved as version 8") throw Error("Explicit retry blocked");

sandbox.fetch = async () => { throw Error("lost reply"); };
send({type: "wordcraft:save", bytes: new ArrayBuffer(15)});
await new Promise(r => setImmediate(r));
let refused = 0;
sandbox.fetch = async () => { refused++; return new Response("{}", {status:409}); };
send({type: "wordcraft:save", bytes: new ArrayBuffer(16)});
await new Promise(r => setImmediate(r));
sandbox.confirm = () => false;
send({type: "wordcraft:save", bytes: new ArrayBuffer(17)});
if (refused !== 1 || !elements.message.textContent.includes("earlier save is unconfirmed")) throw Error("Refusal erased previous uncertainty");

// A rejected newer snapshot remains dirty through an older confirmation.
const requestSave = () => send({type: "wordcraft:save", bytes: new ArrayBuffer(18)});
sandbox.confirm = () => true;
sandbox.fetch = () => new Promise(resolve => { finish = resolve; });
requestSave();
sandbox.confirm = () => false;
requestSave();
send({type: "wordcraft:dirty", dirty: false});
finish(new Response(versionBody(9), {status:201}));
await new Promise(r => setImmediate(r));
let protectedDraft = false;
listeners.beforeunload({preventDefault() { protectedDraft = true; }});
if (!protectedDraft || elements.state.textContent !== "Unsaved changes") throw Error("Declined snapshot was marked saved");

// A slow refusal resolves its own warning when no earlier save is uncertain.
let prompts = 0;
sandbox.confirm = () => { prompts++; return true; };
requestSave();
listeners.deadline();
finish(new Response("{}", {status:409}));
await new Promise(r => setImmediate(r));
if (elements.state.textContent !== "Not saved" || elements.message.textContent.includes("earlier save")) throw Error("Late refusal stayed uncertain");
requestSave();
if (prompts) throw Error("Spurious retry prompt after a late refusal");
finish(new Response(versionBody(10), {status:201}));
await new Promise(r => setImmediate(r));

let resumes = 0;
sandbox.fetch = async () => {
  if (++resumes === 1) throw Error("lost response");
  return new Response(versionBody(11), {status:201});
};
requestSave();
requestSave();
await new Promise(r => setImmediate(r));
if (resumes !== 1 || elements["queue-choice"].hidden) throw Error("Missing explicit choice");
sandbox.confirm = () => false;
listeners.resume();
if (resumes !== 1) throw Error("Resumed without consent");
sandbox.confirm = () => true;
listeners.resume();
await new Promise(r => setImmediate(r));
if (resumes !== 2 || elements.frame.inert || !elements["queue-choice"].hidden) throw Error("Queue did not resume");
