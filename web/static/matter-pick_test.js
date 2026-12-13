#!/usr/bin/env node
// Behavioural check for matter-pick.js on a small fake DOM: the search box asks the
// lookup with the typed text, its hits replace the list, Enter picks the first hit into
// the picker's own field, clearing the box brings the starting list back with the choice
// kept, a full list's matter id box becomes a select with the same name, a failed
// lookup puts that matter id box back, and neither a reply for text the user has since
// changed nor a failed lookup leaves a match that Enter can pick, and an Enter waiting
// for a lookup never replaces a matter the user has since picked by hand. Two pickers
// that share a list id (the Log time form and the Quick create popout) each use only
// their list, and each id box's list attribute names its list only, since a browser
// finds a list by id across the whole page. When the select takes the place of an id box
// that has focus (a popout focuses its first field before the picker runs), the select
// takes the focus, and the id box takes it back when a failed lookup restores it.
// Changing the search text takes the old matches off the list at once, keeping the
// matter chosen, and a loading indicator shows until the answer comes.
const fs = require("fs");
const path = require("path");
const vm = require("vm");

const src = fs.readFileSync(path.join(__dirname, "matter-pick.js"), "utf8");

class El {
  constructor(tag) {
    this.tagName = tag.toUpperCase();
    this.attrs = {};
    this.children = [];
    this.parentNode = null;
    this.listeners = {};
    this.textContent = "";
    this._value = "";
    this.selected = false;
    this.required = false;
  }
  setAttribute(n, v) { this.attrs[n] = String(v); if (n === "value") this._value = String(v); }
  getAttribute(n) { return n in this.attrs ? this.attrs[n] : null; }
  hasAttribute(n) { return n in this.attrs; }
  removeAttribute(n) { delete this.attrs[n]; }
  get id() { return this.getAttribute("id") || ""; }
  set className(v) { this.attrs.class = v; }
  get className() { return this.attrs.class || ""; }
  appendChild(c) { c.parentNode = this; this.children.push(c); return c; }
  insertBefore(c, ref) {
    c.parentNode = this;
    const i = ref ? this.children.indexOf(ref) : -1;
    if (i < 0) this.children.push(c); else this.children.splice(i, 0, c);
    return c;
  }
  replaceChild(n, old) { const i = this.children.indexOf(old); n.parentNode = this; this.children[i] = n; old.parentNode = null; return old; }
  removeChild(c) { this.children.splice(this.children.indexOf(c), 1); c.parentNode = null; return c; }
  get nextSibling() { const s = this.parentNode.children; return s[s.indexOf(this) + 1] || null; }
  all() { return this.children.reduce((a, c) => a.concat([c], c.all()), []); }
  querySelectorAll(sel) { return this.all().filter((e) => matches(e, sel)); }
  querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
  addEventListener(t, f) { (this.listeners[t] = this.listeners[t] || []).push(f); }
  dispatchEvent(e) { (this.listeners[e.type] || []).forEach((f) => f(e)); return true; }
  focus() { doc.activeElement = this; }
  // select
  get options() { return this.children.filter((c) => c.tagName === "OPTION"); }
  get selectedIndex() { return this.options.findIndex((o) => o.selected); }
  set selectedIndex(i) { this.options.forEach((o, j) => { o.selected = i === j; }); }
  add(o) { this.appendChild(o); if (o.selected) this.selectedIndex = this.options.length - 1; }
  remove(i) { this.removeChild(this.options[i]); }
  get value() {
    if (this.tagName === "SELECT") { const o = this.options[this.selectedIndex] || this.options[0]; return o ? o.value : ""; }
    return this._value;
  }
  set value(v) { this._value = v; }
}

function matches(e, sel) {
  const m = /^([a-z]*)((?:\.[a-z-]+)*)((?:\[[a-z-]+\])*)$/.exec(sel);
  if (!m) throw new Error("selector " + sel);
  if (m[1] && e.tagName !== m[1].toUpperCase()) return false;
  const classes = e.className.split(/\s+/);
  if (m[2] && !m[2].split(".").slice(1).every((c) => classes.includes(c))) return false;
  if (m[3] && !m[3].slice(1, -1).split("][").every((a) => e.hasAttribute(a))) return false;
  return true;
}

const body = new El("body");
const doc = {
  activeElement: null,
  createElement: (t) => new El(t),
  querySelectorAll: (s) => body.querySelectorAll(s),
  getElementById: (id) => body.all().find((e) => e.id === id) || null,
  addEventListener() {},
};

function opt(value, text, selected) { const o = new El("option"); o.value = value; o.textContent = text; o.selected = !!selected; return o; }

// A select picker with two matters, and a full list drawn as a matter id box.
const wrapA = body.appendChild(new El("span"));
wrapA.className = "matter-pick";
wrapA.setAttribute("data-matter-lookup", "/api/v1/matters/lookup?pickable=true");
const sel = wrapA.appendChild(new El("select"));
sel.setAttribute("id", "entry-matter");
sel.setAttribute("name", "matter_id");
sel.appendChild(opt("", "Select matter", true));
sel.appendChild(opt("m-1", "2026-0001 · New"));
sel.appendChild(opt("m-2", "2026-0002 · Newer"));

const wrapB = body.appendChild(new El("span"));
wrapB.className = "matter-pick";
wrapB.setAttribute("data-matter-lookup", "/api/v1/matters/lookup");
const idBox = wrapB.appendChild(new El("input"));
idBox.setAttribute("id", "filter-matter");
idBox.setAttribute("name", "matter");
idBox.setAttribute("list", "filter-matter-choices");
idBox.setAttribute("placeholder", "All matters");
idBox.required = true;
idBox.value = "m-9";
const dl = wrapB.appendChild(new El("datalist"));
dl.setAttribute("id", "filter-matter-choices");
dl.appendChild(opt("m-1", "2026-0001 · New"));
const note = wrapB.appendChild(new El("span"));
note.className = "muted";

// A full list whose lookup fails: the matter id box must come back.
const wrapC = body.appendChild(new El("span"));
wrapC.className = "matter-pick";
wrapC.setAttribute("data-matter-lookup", "/broken/lookup");
const idBoxC = wrapC.appendChild(new El("input"));
idBoxC.setAttribute("id", "trust-matter");
idBoxC.setAttribute("name", "matter_id");
idBoxC.setAttribute("list", "trust-matter-choices");
idBoxC.value = "m-1";
const dlC = wrapC.appendChild(new El("datalist"));
dlC.setAttribute("id", "trust-matter-choices");
dlC.appendChild(opt("m-1", "2026-0001 · New"));
const noteC = wrapC.appendChild(new El("span"));
noteC.className = "muted";

// A select picker for the stale answer checks: a reply for text the user has since
// changed, and a failed lookup, must never leave a match that Enter can pick.
const wrapD = body.appendChild(new El("span"));
wrapD.className = "matter-pick";
wrapD.setAttribute("data-matter-lookup", "/api/v1/matters/lookup?pickable=true");
const selD = wrapD.appendChild(new El("select"));
selD.setAttribute("id", "timer-matter");
selD.setAttribute("name", "matter_id");
selD.appendChild(opt("", "Select matter", true));
selD.appendChild(opt("m-d1", "2026-0101 · First"));
selD.appendChild(opt("m-d2", "2026-0102 · Second"));
let changesD = 0;
selD.addEventListener("change", () => { changesD++; });

// A select picker for a pick by hand while an Enter waits for a lookup: the hand pick
// stands when the answer comes.
const wrapE = body.appendChild(new El("span"));
wrapE.className = "matter-pick";
wrapE.setAttribute("data-matter-lookup", "/api/v1/matters/lookup?pickable=true");
const selE = wrapE.appendChild(new El("select"));
selE.setAttribute("id", "card-matter");
selE.setAttribute("name", "matter_id");
selE.appendChild(opt("", "Select matter", true));
selE.appendChild(opt("m-e1", "2026-0201 · Card one"));
selE.appendChild(opt("m-e2", "2026-0202 · Card two"));
let changesE = 0;
selE.addEventListener("change", () => { changesE++; });

// The inline Log time form: a full list whose lookup fails, so its matter id box and
// its list come back. The Quick create popout opened later draws the same ids.
function idPicker(lookup, value, text) {
  const w = new El("span");
  w.className = "matter-pick";
  w.setAttribute("data-matter-lookup", lookup);
  const input = w.appendChild(new El("input"));
  input.setAttribute("id", "log-matter");
  input.setAttribute("name", "matter_id");
  input.setAttribute("list", "log-matter-choices");
  const list = w.appendChild(new El("datalist"));
  list.setAttribute("id", "log-matter-choices");
  list.appendChild(opt(value, text));
  const n = w.appendChild(new El("span"));
  n.className = "muted";
  return { wrap: w, input, list };
}
const formF = body.appendChild(new El("form"));
const pickF = idPicker("/broken/lookup", "m-f1", "2026-0301 · Inline");
formF.appendChild(pickF.wrap);

// A select picker whose lookups answer only when the test says, for the checks on old
// matches leaving at once, the loading indicator and replies that come out of order.
const wrapH = body.appendChild(new El("span"));
wrapH.className = "matter-pick";
wrapH.setAttribute("data-matter-lookup", "/slow/lookup");
const selH = wrapH.appendChild(new El("select"));
selH.setAttribute("id", "running-timer-matter");
selH.setAttribute("name", "matter_id");
selH.appendChild(opt("", "Select matter", true));
selH.appendChild(opt("m-h1", "2026-0501 · Running"));
selH.appendChild(opt("m-h2", "2026-0502 · Other"));
let changesH = 0;
selH.addEventListener("change", () => { changesH++; });
const slow = {};

const asked = [];
const timers = [];
const ctx = {
  document: doc,
  window: {},
  Event: function (type) { this.type = type; },
  setTimeout: (f) => { timers.push(f); return timers.length; },
  clearTimeout: () => {},
  fetch: (url, opts) => {
    asked.push({ url, opts });
    if (url.indexOf("/broken/") === 0 || url.indexOf("q=down") >= 0) return Promise.resolve({ ok: false, status: 503 });
    if (url.indexOf("/slow/") === 0) {
      const q = decodeURIComponent(url.split("q=")[1]);
      return new Promise((resolve, reject) => {
        slow[q] = {
          answer: (data) => resolve({ ok: true, json: () => Promise.resolve({ data, more: false }) }),
          fail: () => resolve({ ok: false, status: 503 }),
        };
      });
    }
    const data = url.indexOf("q=old") >= 0
      ? [{ matter_id: "m-old", label: "2019-0042 · Old estate", client: "Avery Sample" }, { matter_id: "m-old2", label: "2018-0001 · Old trust", client: "" }]
      : url.indexOf("q=two") >= 0 ? [{ matter_id: "m-two", label: "2020-0002 · Second", client: "" }] : [];
    return Promise.resolve({ ok: true, json: () => Promise.resolve({ data, more: false }) });
  },
};
ctx.window = ctx;
vm.runInNewContext(src, ctx);

function fail(msg) { console.error(msg); process.exit(1); }
function flush() { return new Promise((r) => setImmediate(r)); }
function key(el, k) { let stopped = false; el.dispatchEvent({ type: "keydown", key: k, preventDefault() {}, stopPropagation() { stopped = true; } }); return stopped; }

(async () => {
  if (doc.activeElement !== null) fail("a picker without focus took the focus");
  const box = wrapA.querySelector("input");
  if (!box || box.getAttribute("type") === "hidden") fail("no search box beside the select");
  if (box.placeholder !== "Search by matter number, name or client" || box.getAttribute("aria-label") !== "Search matters" || box.getAttribute("aria-controls") !== "entry-matter") fail("search box words or labels");
  if (box.hasAttribute("name")) fail("the search box must not post a field");
  if (!wrapA.hasAttribute("data-ready")) fail("picker not marked ready");

  box.value = "old";
  box.dispatchEvent({ type: "input" });
  if (timers.length !== 1) fail("the search is not debounced");
  key(box, "Enter"); // Enter before the wait runs the search now and picks the first hit
  await flush(); await flush();
  if (asked.length !== 1 || asked[0].url !== "/api/v1/matters/lookup?pickable=true&q=old" || asked[0].opts.credentials !== "same-origin") fail("lookup request: " + JSON.stringify(asked));
  const texts = sel.options.map((o) => o.textContent);
  if (texts.join("|") !== "Select matter|2019-0042 · Old estate · Avery Sample|2018-0001 · Old trust") fail("hits: " + texts.join("|"));
  if (sel.value !== "m-old" || doc.activeElement !== sel) fail("Enter didn't pick the first hit: " + sel.value);
  const status = wrapA.querySelector(".matter-pick-status");
  if (status.textContent !== "2 matters found." || status.getAttribute("role") !== "status") fail("status: " + status.textContent);

  // Enter after the wait ran but before the answer came waits for that answer, so it
  // never picks from the search before.
  box.value = "two";
  box.dispatchEvent({ type: "input" });
  timers[timers.length - 1]();
  key(box, "Enter");
  if (sel.value !== "m-old") fail("Enter picked before the answer came: " + sel.value);
  await flush(); await flush();
  if (asked.length !== 2 || sel.value !== "m-two") fail("Enter during a lookup picked " + sel.value + ", not the first match of the current search");

  // The search box's change event stays inside the picker, so timer cards don't send.
  let changeStopped = false;
  box.dispatchEvent({ type: "change", stopPropagation() { changeStopped = true; } });
  if (!changeStopped) fail("the search box's change event reaches the form");

  box.value = "zzz";
  box.dispatchEvent({ type: "input" });
  timers[timers.length - 1]();
  await flush(); await flush();
  if (status.textContent !== "No matters match.") fail("empty result: " + status.textContent);
  if (sel.value !== "m-two") fail("a search dropped the chosen matter");

  box.value = "old";
  if (!key(box, "Escape") || box.value !== "") fail("Escape didn't clear the search");
  const restored = sel.options.map((o) => o.value).join("|");
  if (restored !== "|m-two|m-1|m-2" || sel.value !== "m-two" || status.textContent !== "") fail("clearing didn't restore the list: " + restored);
  if (asked.length !== 3) fail("an empty search asked the server");

  const conv = wrapB.querySelector("select");
  if (!conv || wrapB.querySelector("input[list]") || wrapB.querySelector("datalist") || note.parentNode) fail("the full list wasn't turned into a select");
  if (conv.getAttribute("name") !== "matter" || conv.id !== "filter-matter" || !conv.required) fail("converted select lost its field");
  if (conv.options.map((o) => o.value + "=" + o.textContent).join("|") !== "=All matters|m-9=Matter m-9|m-1=2026-0001 · New" || conv.value !== "m-9") fail("converted options: " + conv.options.map((o) => o.value).join("|"));

  // A failed lookup on a full list puts the matter id box back, with its list, its note
  // and the matter chosen, so a matter past the cap can still be typed in.
  const boxC = wrapC.querySelectorAll("input").find((e) => e.className === "matter-pick-q");
  const selC = wrapC.querySelector("select");
  if (!selC || !boxC) fail("the failing picker wasn't enhanced");
  selC.selectedIndex = selC.options.findIndex((o) => o.value === "m-1");
  boxC.value = "past";
  boxC.dispatchEvent({ type: "input" });
  timers[timers.length - 1]();
  await flush(); await flush();
  const backC = wrapC.querySelector("input[list]");
  if (wrapC.querySelector("select") || backC !== idBoxC || backC.value !== "m-1") fail("a failed lookup left no matter id box: " + (backC && backC.value));
  if (dlC.parentNode !== wrapC || noteC.parentNode !== wrapC) fail("a failed lookup didn't bring back the list and the note");
  if (wrapC.children.indexOf(idBoxC) > wrapC.children.indexOf(dlC) || wrapC.children.indexOf(dlC) > wrapC.children.indexOf(noteC)) fail("restored fields out of order");
  if (boxC.parentNode) fail("the search box stayed after search stopped working");
  if (wrapC.querySelector(".matter-pick-status").textContent !== "Search isn't working right now. Type the matter id.") fail("failure status: " + wrapC.querySelector(".matter-pick-status").textContent);

  // Enter, then an edit before the answer comes: the answer is for the old text, so it
  // neither redraws the list nor picks a matter, and no change event reaches the form.
  const boxD = wrapD.querySelectorAll("input").find((e) => e.className === "matter-pick-q");
  const statusD = wrapD.querySelector(".matter-pick-status");
  boxD.value = "old";
  boxD.dispatchEvent({ type: "input" });
  key(boxD, "Enter");
  boxD.value = "two";
  boxD.dispatchEvent({ type: "input" });
  await flush(); await flush();
  if (selD.value !== "" || changesD !== 0) fail("a reply for text since changed picked " + selD.value);
  if (selD.options.map((o) => o.value).join("|") !== "") fail("a reply for text since changed redrew the list: " + selD.options.map((o) => o.value).join("|"));
  timers[timers.length - 1]();
  await flush(); await flush();
  if (selD.options.map((o) => o.value).join("|") !== "|m-two" || selD.value !== "" || changesD !== 0) fail("the Enter before the edit still picked: " + selD.value);
  key(boxD, "Enter");
  if (selD.value !== "m-two" || changesD !== 1) fail("Enter after the answer didn't pick the current match: " + selD.value);

  // A failed lookup on a list that isn't capped brings the starting list back, keeping the
  // matter chosen, so Enter has no earlier search's match to pick.
  boxD.value = "old";
  boxD.dispatchEvent({ type: "input" });
  timers[timers.length - 1]();
  await flush(); await flush();
  if (!selD.options.some((o) => o.value === "m-old" && o.hasAttribute("data-hit"))) fail("the old search found nothing");
  boxD.value = "down";
  boxD.dispatchEvent({ type: "input" });
  timers[timers.length - 1]();
  await flush(); await flush();
  if (selD.options.map((o) => o.value).join("|") !== "|m-two|m-d1|m-d2" || selD.value !== "m-two") fail("a failed lookup didn't bring back the starting list: " + selD.options.map((o) => o.value).join("|"));
  if (selD.options.some((o) => o.hasAttribute("data-hit"))) fail("a failed lookup left matches Enter can pick");
  if (statusD.textContent !== "Search isn't working right now. Pick from the list.") fail("failure status: " + statusD.textContent);
  if (statusD.className.split(" ").includes("is-busy") || selD.hasAttribute("aria-busy")) fail("a failed lookup left the loading indicator on");
  key(boxD, "Enter");
  if (selD.value !== "m-two" || changesD !== 1) fail("Enter after a failed lookup picked " + selD.value);
  if (boxD.parentNode !== wrapD) fail("a failed lookup on a list that isn't capped took the search box away");

  // Enter while a lookup is on its way, then a pick by hand from the list before the
  // answer comes: the hand pick is the user's latest choice, so the answer draws its
  // matches but neither replaces that pick nor sends another change event.
  const boxE = wrapE.querySelectorAll("input").find((e) => e.className === "matter-pick-q");
  const pickByHand = (s, value) => {
    const i = s.options.findIndex((o) => o.value === value);
    if (i < 0) fail("no " + value + " to pick by hand");
    s.selectedIndex = i;
    s.dispatchEvent({ type: "input" });
    s.dispatchEvent({ type: "change" });
  };
  // While a lookup is on its way the list holds only the blank choice and the matter
  // chosen, so the pick by hand is one of those two.
  pickByHand(selE, "m-e2");
  boxE.value = "old";
  boxE.dispatchEvent({ type: "input" });
  timers[timers.length - 1]();
  key(boxE, "Enter");
  pickByHand(selE, "");
  if (selE.value !== "" || changesE !== 2) fail("the pick by hand didn't take: " + selE.value);
  await flush(); await flush();
  if (!selE.options.some((o) => o.value === "m-old" && o.hasAttribute("data-hit"))) fail("the answer after a pick by hand drew no matches");
  if (selE.value !== "" || changesE !== 2) fail("the waiting Enter replaced the pick by hand with " + selE.value + " (" + changesE + " change events)");
  // The same with Enter before the wait ran, which starts the lookup at once.
  pickByHand(selE, "m-old2");
  boxE.value = "two";
  boxE.dispatchEvent({ type: "input" });
  key(boxE, "Enter");
  pickByHand(selE, "");
  await flush(); await flush();
  if (selE.value !== "" || changesE !== 4) fail("an early Enter replaced the pick by hand with " + selE.value + " (" + changesE + " change events)");
  // A new Enter after that is a new choice, and picks the first match as always.
  key(boxE, "Enter");
  if (selE.value !== "m-two" || changesE !== 5) fail("Enter after a pick by hand didn't pick the first match: " + selE.value);

  // The inline form's failed lookup puts its list back. The popout then opens with the
  // same list id: each picker must use only its list, and leave the other's in place.
  const boxF = pickF.wrap.querySelectorAll("input").find((e) => e.className === "matter-pick-q");
  boxF.value = "down";
  boxF.dispatchEvent({ type: "input" });
  timers[timers.length - 1]();
  await flush(); await flush();
  if (pickF.list.parentNode !== pickF.wrap || pickF.wrap.querySelector("input[list]") !== pickF.input) fail("the inline form's failed lookup didn't bring back its list");
  const pop = body.appendChild(new El("div"));
  const formG = pop.appendChild(new El("form"));
  const pickG = idPicker("/api/v1/matters/lookup?pickable=true", "m-g1", "2026-0401 · Popout");
  formG.appendChild(pickG.wrap);
  // The popout focuses its first field, the matter id box, before the picker runs.
  pickG.input.focus();
  ctx.TogavsuMatterPick.scan(pop);
  const selG = pickG.wrap.querySelector("select");
  if (!selG) fail("the popout picker wasn't enhanced");
  if (doc.activeElement !== selG) fail("the select that took the focused id box's place didn't take the focus");
  const optsG = selG.options.map((o) => o.value).join("|");
  if (optsG !== "|m-g1") fail("the popout picker took another picker's list: " + optsG);
  if (pickF.list.parentNode !== pickF.wrap || pickF.list.options.length !== 1 || pickF.list.options[0].value !== "m-f1") fail("opening the popout took the inline form's list");
  if (pickG.list.parentNode) fail("the popout kept its list beside its select");
  // A failed lookup in the popout puts its list back in the popout, not in the inline form.
  const boxG = pickG.wrap.querySelectorAll("input").find((e) => e.className === "matter-pick-q");
  boxG.focus();
  boxG.value = "down";
  boxG.dispatchEvent({ type: "input" });
  timers[timers.length - 1]();
  await flush(); await flush();
  if (pickG.list.parentNode !== pickG.wrap || pickG.wrap.querySelector("input[list]") !== pickG.input) fail("the popout's failed lookup didn't bring back its list");
  if (pickF.wrap.querySelectorAll("datalist").length !== 1 || pickG.wrap.querySelectorAll("datalist").length !== 1) fail("a list moved between the pickers");
  if (doc.activeElement !== pickG.input) fail("the restored id box didn't take the focus from the search box");
  // Each id box's list attribute must name its list, and only its list, on the page.
  for (const [name, p] of [["inline form", pickF], ["popout", pickG]]) {
    const listID = p.input.getAttribute("list");
    if (doc.getElementById(listID) !== p.list) fail("the " + name + " id box's list attribute " + listID + " finds another picker's list");
    if (body.all().filter((e) => e.id === listID).length !== 1) fail("the " + name + " list id " + listID + " isn't the only one on the page");
  }

  // The search text changes: the old matches leave the list at once, before the wait
  // runs, keeping the blank choice and the matter chosen, and no change event is sent.
  // The loading indicator shows until the answer comes, and a reply for older text that
  // comes after a newer one changes nothing.
  const boxH = wrapH.querySelectorAll("input").find((e) => e.className === "matter-pick-q");
  const statusH = wrapH.querySelector(".matter-pick-status");
  const valsH = () => selH.options.map((o) => o.value).join("|");
  const busyH = () => statusH.className.split(" ").includes("is-busy") && selH.getAttribute("aria-busy") === "true" && statusH.textContent === "Searching matters.";
  const idleH = () => !statusH.className.split(" ").includes("is-busy") && !selH.hasAttribute("aria-busy");
  selH.selectedIndex = 1; // m-h1, the matter on a running timer
  boxH.value = "old";
  boxH.dispatchEvent({ type: "input" });
  if (valsH() !== "|m-h1" || selH.value !== "m-h1" || changesH !== 0) fail("typing left the old list on show: " + valsH() + " (picked " + selH.value + ")");
  if (!busyH()) fail("no loading indicator while the search waits: " + statusH.className + " " + statusH.textContent);
  timers[timers.length - 1]();
  if (!busyH()) fail("no loading indicator while the lookup is on its way");
  slow.old.answer([{ matter_id: "m-old", label: "2019-0042 · Old estate", client: "" }, { matter_id: "m-old2", label: "2018-0001 · Old trust", client: "" }]);
  await flush(); await flush();
  if (valsH() !== "|m-h1|m-old|m-old2" || selH.value !== "m-h1") fail("the answer didn't draw its matches: " + valsH());
  if (!idleH() || statusH.textContent !== "2 matters found.") fail("the loading indicator stayed after the answer: " + statusH.className + " " + statusH.textContent);
  // New text clears those matches at once, keeping the pick.
  boxH.value = "olde";
  boxH.dispatchEvent({ type: "input" });
  if (valsH() !== "|m-h1" || selH.value !== "m-h1" || changesH !== 0) fail("the matches of the text before stayed on show: " + valsH());
  if (selH.options.some((o) => o.hasAttribute("data-hit"))) fail("the kept pick is marked as a match");
  timers[timers.length - 1]();
  // Newer text before that answer comes: the newer reply draws its matches, and the
  // older reply, coming after, is dropped.
  boxH.value = "two";
  boxH.dispatchEvent({ type: "input" });
  timers[timers.length - 1]();
  slow.two.answer([{ matter_id: "m-two", label: "2020-0002 · Second", client: "" }]);
  await flush(); await flush();
  if (valsH() !== "|m-h1|m-two" || !idleH()) fail("the newer reply didn't draw: " + valsH());
  slow.olde.answer([{ matter_id: "m-stale", label: "2017-0001 · Stale", client: "" }]);
  await flush(); await flush();
  if (valsH() !== "|m-h1|m-two" || selH.value !== "m-h1" || changesH !== 0 || statusH.textContent !== "1 matter found.") fail("a reply for older text was used: " + valsH() + " " + statusH.textContent);
  // Enter used to commit an IME candidate is not a picker shortcut.
  boxH.focus();
  for (const event of [{isComposing:true},{keyCode:229}]) {
    let prevented=false;
    boxH.dispatchEvent({type:"keydown",key:"Enter",...event,preventDefault(){prevented=true;},stopPropagation(){}});
    if (prevented || changesH !== 0 || selH.value !== "m-h1" || doc.activeElement !== boxH) fail("IME Enter changed a running timer or stole composition focus");
  }
  // A composition starting after a normal Enter cancels its pending selection.
  boxH.value="ime";
  boxH.dispatchEvent({type:"input"});
  key(boxH,"Enter");
  boxH.dispatchEvent({type:"compositionstart"});
  slow.ime.answer([{matter_id:"m-ime",label:"IME result",client:""}]);
  await flush(); await flush();
  boxH.dispatchEvent({type:"keydown",key:"Enter",preventDefault(){},stopPropagation(){}});
  if (changesH!==0 || selH.value!=="m-h1") fail("composition did not cancel a pending selection");
  boxH.dispatchEvent({type:"compositionend"});
  timers[timers.length-1]();
  slow.ime.answer([{matter_id:"m-ime",label:"IME result",client:""}]);
  await flush(); await flush();
  key(boxH,"Enter");
  if (changesH!==1 || selH.value!=="m-ime") fail("ordinary Enter after composition did not pick the current result");
  selH.selectedIndex=selH.options.findIndex(o=>o.value==="m-ime");
  // Restore the fixture's original choice for the remaining checks.
  boxH.value="";boxH.dispatchEvent({type:"input"});
  selH.selectedIndex=selH.options.findIndex(o=>o.value==="m-h1");
  // A search that a newer one replaces keeps the indicator for the newer one; clearing
  // the box hides it and brings the starting list back with the pick.
  boxH.value = "slow";
  boxH.dispatchEvent({ type: "input" });
  timers[timers.length - 1]();
  if (!busyH()) fail("no loading indicator for a new search");
  boxH.value = "";
  boxH.dispatchEvent({ type: "input" });
  if (!idleH() || statusH.textContent !== "" || valsH() !== "|m-h1|m-h2") fail("clearing the box left the indicator or the list: " + statusH.className + " " + valsH());
  slow.slow.answer([{ matter_id: "m-late", label: "2016-0001 · Late", client: "" }]);
  await flush(); await flush();
  if (!idleH() || valsH() !== "|m-h1|m-h2") fail("a reply after the box was cleared was used: " + valsH());
  // A failed lookup hides the indicator too.
  boxH.value = "gone";
  boxH.dispatchEvent({ type: "input" });
  timers[timers.length - 1]();
  slow.gone.fail();
  await flush(); await flush();
  if (!idleH() || statusH.textContent !== "Search isn't working right now. Pick from the list.") fail("a failed lookup left the indicator: " + statusH.className + " " + statusH.textContent);

  const boxes = body.querySelectorAll("input").length;
  ctx.TogavsuMatterPick.scan(doc);
  if (body.querySelectorAll("input").length !== boxes) fail("a second scan added another search box");
  console.log("matter-pick.js behaviour ok");
})().catch((e) => fail(e.stack));
