// Moving a firm in. Sends the files in pieces, and draws the card for the step the move is
// on from the server's view of it. Everything is written as text, never as markup, because
// it comes out of someone else's files.
(function () {
  "use strict";
  var root = document.querySelector("[data-move-in]");
  if (!root) return;
  var csrf = (document.querySelector('meta[name="csrf-token"]') || {}).content || "";
  var cards = root.querySelector("[data-move-cards]");
  var say = root.querySelector("[data-move-say]");
  var face = root.querySelector("[data-move-face] .bot-face");
  var wrong = root.querySelector("[data-move-error]");
  var dialog = document.querySelector("[data-move-dialog]");
  var base = "/pasu/move-in";
  var view = null, drawn = "", timer = 0, busy = false;
  var queue = [], sending = 0, total = 0, sent = 0, stopped = "";
  var PIECE = 4 * 1024 * 1024;

  // ---- small helpers
  function h(tag, attrs) {
    var e = document.createElement(tag);
    Object.keys(attrs || {}).forEach(function (k) {
      var v = attrs[k];
      if (v === false || v === null || v === undefined) return;
      if (k.slice(0, 2) === "on") e.addEventListener(k.slice(2), v);
      else if (k === "value") e.value = v;
      else e.setAttribute(k, v === true ? "" : v);
    });
    Array.prototype.slice.call(arguments, 2).forEach(function add(c) {
      if (Array.isArray(c)) c.forEach(add);
      else if (c !== null && c !== undefined && c !== false) e.append(c);
    });
    return e;
  }
  function card(cls) { return h.apply(null, ["section", { "class": "move-card" + (cls ? " " + cls : "") }].concat(Array.prototype.slice.call(arguments, 1))); }
  function num(n) { return Number(n).toLocaleString("en-US"); }
  function cash(c) { return (c < 0 ? "-" : "") + "$" + (Math.abs(c) / 100).toLocaleString("en-US", { minimumFractionDigits: 2, maximumFractionDigits: 2 }); }
  function size(b) { return b > 1e9 ? (b / 1e9).toFixed(1) + " GB" : b > 1e6 ? (b / 1e6).toFixed(1) + " MB" : Math.max(1, Math.round(b / 1000)) + " KB"; }
  function many(n, one, more) { return num(n) + " " + (n === 1 ? one : more); }
  function old() { return view.from && ["Spreadsheets or folders", "Something else"].indexOf(view.from) < 0 ? view.from : "Old program"; }

  async function ask(method, path, body, raw) {
    var set = { method: method, credentials: "same-origin", headers: { Accept: "application/json" } };
    if (method !== "GET") set.headers["X-CSRF-Token"] = csrf;
    if (raw) set.body = raw;
    else if (body) { set.body = JSON.stringify(body); set.headers["Content-Type"] = "application/json"; }
    var res = await fetch(base + path, set);
    if (res.status === 401) { location.href = "/login"; }
    var answer = await res.json().catch(function () { return {}; });
    if (!res.ok) throw new Error((answer.error && answer.error.message) || answer.message || "That didn't go through. Try again in a minute.");
    return answer;
  }
  function trouble(err) { wrong.textContent = err ? err.message || String(err) : ""; wrong.hidden = !err; if (err) wrong.scrollIntoView({ block: "nearest" }); }

  async function act(name, more) {
    if (busy) return;
    busy = true;
    root.classList.add("is-busy");
    trouble(null);
    try { take(await ask("POST", "/do", Object.assign({ act: name }, more || {}))); } catch (err) { trouble(err); }
    busy = false;
    root.classList.remove("is-busy");
  }

  // ---- files
  function collect(list) {
    var got = Array.prototype.map.call(list, function (f) { return { file: f, name: f.webkitRelativePath || f.name }; });
    send(got);
  }
  function walk(entry, into) {
    return new Promise(function (done) {
      if (entry.isFile) {
        entry.file(function (f) { into.push({ file: f, name: entry.fullPath.replace(/^\//, "") }); done(); }, function () { done(); });
        return;
      }
      var reader = entry.createReader(), all = [];
      (function more() {
        reader.readEntries(function (batch) {
          if (!batch.length) { Promise.all(all.map(function (e) { return walk(e, into); })).then(done); return; }
          all = all.concat(batch);
          more();
        }, function () { done(); });
      })();
    });
  }
  async function dropped(event) {
    event.preventDefault();
    event.currentTarget.classList.remove("is-over");
    var items = Array.prototype.slice.call(event.dataTransfer.items || []).map(function (i) { return i.webkitGetAsEntry && i.webkitGetAsEntry(); }).filter(Boolean);
    if (!items.length) { collect(event.dataTransfer.files); return; }
    var into = [];
    await Promise.all(items.map(function (e) { return walk(e, into); }));
    send(into);
  }
  function send(files) {
    if (!files.length) return;
    trouble(null);
    stopped = "";
    queue = queue.concat(files);
    total += files.length;
    while (sending < 4 && sending < queue.length + sending && queue.length) { sending++; worker(); }
    draw(true);
  }
  async function worker() {
    while (queue.length && !stopped) {
      var f = queue.shift();
      try { await one(f); } catch (err) { stopped = f.name + ": " + err.message; queue = []; trouble(new Error(stopped + " The files before it arrived. Add the rest again.")); }
      sent++;
      meter();
    }
    sending--;
    if (!sending) { total = 0; sent = 0; refresh(); }
  }
  async function one(f) {
    var made = await ask("POST", "/files", { name: f.name, size: f.file.size });
    if (!made.id) return;
    for (var at = made.got; at < f.file.size;) {
      var piece = f.file.slice(at, at + PIECE), got = null;
      for (var tries = 0; !got; tries++) {
        try { got = await ask("POST", "/files/" + made.id + "?at=" + at, null, piece); } catch (err) {
          if (tries === 3) throw err;
          await new Promise(function (go) { setTimeout(go, 1500 * (tries + 1)); });
        }
      }
      at = got.got;
      f.part = at / f.file.size;
      meter();
    }
  }
  function meter() {
    var bar = cards.querySelector("[data-sent]"), words = cards.querySelector("[data-sent-words]");
    if (bar) bar.style.width = (total ? 100 * sent / total : 0) + "%";
    if (words) words.textContent = num(sent) + " of " + many(total, "file", "files") + " sent";
  }

  // ---- what each program calls its export, from the makers' own help pages
  var from = {
    MyCase: ["Settings, then Import/Export, then Full Backup. Choose CSV, all cases, and include archived ones.", "Two reports, saved as CSV: Trust Account Summary and Accounts Receivable. They are what I check the money against.", "The backup only lists them, and MyCase gives them one case at a time."],
    Clio: ["Settings, then Export. Get contacts, matters, notes, calendar and time entries. An administrator has to do it.", "Two reports: Trust Listing and Accounts Receivable. They are what I check the money against.", "A ZIP of them, from Clio's documents page."],
    PracticePanther: ["Contacts, matters, notes, events and time entries, each exported from its own list.", "Two reports: the bank account ledger by matter, and accounts receivable aging. They are what I check the money against.", "In a folder for each case."],
    "": ["Whatever lists the old program will give you: people, cases, calendar dates, notes, time. CSV, Excel or a ZIP of them all.", "What is in trust for each client, and what is still owed on each invoice. A second report of either lets me check one against the other.", "In a folder for each case, named for the case or its number."]
  };
  var heads = ["The export", "The money", "Your documents"];

  function handCard() {
    var names = ["MyCase", "Clio", "PracticePanther", "Spreadsheets or folders", "Something else"];
    var steps = from[view.from] || from[""];
    var pick = function (folder) { return h("input", { type: "file", multiple: true, webkitdirectory: folder, hidden: true, onchange: function () { collect(this.files); this.value = ""; } }); };
    var files = pick(false), folder = pick(true);
    var got = view.files.map(function (f) {
      var whole = f.got === f.size;
      return h("li", {}, h("span", { "class": whole ? "move-ok" : "" }, f.name), h("small", {}, whole ? size(f.size) : "Not all here yet"),
        h("button", { type: "button", "class": "link", onclick: function () { act("remove", { id: f.id }); }, "aria-label": "Remove " + f.name }, "Remove"));
    });
    if (view.documents) got.push(h("li", {}, h("span", { "class": "move-ok" }, many(view.documents, "document", "documents")), h("small", {}, many(view.folders, "folder", "folders"))));
    return card("",
      h("h2", {}, "Where are you coming from?"),
      h("div", { "class": "move-chips", role: "group", "aria-label": "Your old program" }, names.map(function (n) {
        return h("button", { type: "button", "class": "move-chip", "aria-pressed": String(view.from === n), onclick: function () { act("from", { value: n }); } }, n);
      })),
      h("ol", { "class": "move-steps" }, steps.map(function (s, i) { return h("li", {}, h("b", {}, heads[i]), h("p", {}, s)); })),
      h("div", { "class": "move-drop", ondragover: function (e) { e.preventDefault(); this.classList.add("is-over"); }, ondragleave: function () { this.classList.remove("is-over"); }, ondrop: dropped },
        h("p", {}, h("b", {}, "Drop files or whole folders here")),
        h("p", {}, h("button", { type: "button", onclick: function () { files.click(); } }, "Choose files"), " ", h("button", { type: "button", onclick: function () { folder.click(); } }, "Choose a folder"), files, folder),
        h("p", { "class": "muted" }, "In any order, as many times as you need. Column headings don't matter.")),
      total ? h("div", { "class": "move-run" }, h("p", { "data-sent-words": true }), h("div", { "class": "move-meter" }, h("i", { "data-sent": true }))) : null,
      got.length ? h("ul", { "class": "move-files" }, got) : null,
      h("div", { "class": "move-go" }, h("button", { type: "button", "class": "move-main", disabled: !got.length || total > 0 || view.sending > 0, onclick: function () { act("ready"); } }, "That's everything"),
        h("span", { "class": "muted" }, view.sending && !total ? "Some files didn't finish. Add them again, or remove them." : "You can add more afterward.")),
      h("p", { "class": "muted move-foot" }, "These files go to your own Togavsu and nowhere else, and are kept locked there."));
  }

  function backToFiles() { return h("button", { type: "button", "class": "link", onclick: function () { act("ready", { value: "no" }); } }, "Add or remove files"); }

  function foundCard() {
    return card("",
      h("h2", {}, "What I found"),
      h("div", { "class": "move-tiles" }, view.tiles.map(function (t) { return h("div", {}, h("b", {}, t.figure), h("span", {}, t.name)); })),
      view.bad.length ? h("p", { "class": "move-bad" }, "I couldn't open " + view.bad.slice(0, 5).join(", ") + (view.bad.length > 5 ? " and " + (view.bad.length - 5) + " more" : "") + ".") : null,
      view.columns ? h("details", { "class": "move-matches", "data-keep": "matches" }, h("summary", {}, h("span", { "class": "move-ok" }, "I worked out " + num(view.matched) + " of the " + num(view.columns) + " columns on my own."), " ", h("u", {}, "See the matches")), view.lists.map(listTable)) : null,
      h("p", { "class": "move-foot" }, backToFiles()));
  }

  function picker(options, now, label, change) {
    return h("select", { "aria-label": label, onchange: function () { change(this.value); } }, options.map(function (o) { return h("option", { value: o.value, selected: o.value === now }, o.label); }));
  }

  function listTable(l) {
    return h("div", { "class": "move-list" },
      h("p", {}, h("b", {}, l.name), " ", h("span", { "class": "muted" }, many(l.rows, "row", "rows")), " ", picker(view.kinds, l.list, "What " + l.name + " is a list of", function (v) { act("answer", { id: "list|" + l.id, value: v }); })),
      l.list === "other" ? null : h("div", { "class": "move-scroll" }, h("table", {}, h("thead", {}, h("tr", {}, h("th", {}, "Column"), h("th", {}, "What it holds"), h("th", {}, "Goes in as"))), h("tbody", {}, l.columns.map(function (c) {
        return h("tr", {}, h("td", {}, c.label), h("td", { "class": "muted" }, c.kind), h("td", {}, picker(l.fields, c.field, c.label + " goes in as", function (v) { act("answer", { id: c.id, value: v }); })));
      })))));
  }

  function rowsTable(q) {
    if (!q.rows || !q.rows.length) return null;
    var width = Math.max.apply(null, q.rows.map(function (r) { return r.length; }));
    var cols = [];
    for (var i = 0; i < width; i++) if (q.rows.some(function (r) { return r[i]; }) || i === q.mark) cols.push(i);
    // A wide list shows the column in question and the few before it.
    if (q.mark >= 0 && cols.length > 5) { var at = cols.indexOf(q.mark); cols = cols.slice(0, 2).concat(cols.slice(Math.max(2, at - 1), Math.max(2, at - 1) + 3)); }
    else cols = cols.slice(0, 7);
    return h("div", { "class": "move-scroll" }, h("table", { "class": "move-rows" }, h("thead", {}, h("tr", {}, cols.map(function (c) { return h("th", { "class": c === q.mark ? "is-mark" : "" }, q.head && q.head[c] || "Column " + (c + 1)); }))),
      h("tbody", {}, q.rows.map(function (r) { return h("tr", {}, cols.map(function (c) { return h("td", { "class": c === q.mark ? "is-mark" : "" }, r[c] || ""); })); }))));
  }

  function questionCard(q, i, n) {
    var answer = function (v) { act("answer", { id: q.id, value: v }); };
    var rest = q.options.slice(q.likely);
    return card("",
      h("h2", {}, (n > 1 ? (i + 1) + " of " + n + ". " : "") + q.text),
      q.why ? h("p", { "class": "muted" }, q.why) : null,
      rowsTable(q),
      h("div", { "class": "move-chips" }, q.options.slice(0, q.likely).map(function (o) {
        var mine = o.value === q.pick;
        return h("button", { type: "button", "class": "move-chip" + (mine ? " is-pick" : ""), onclick: function () { answer(o.value); } }, o.label, mine ? h("small", {}, "My guess") : null);
      }), rest.length ? h("select", { "aria-label": "Another answer", "class": "move-chip", onchange: function () { if (this.value) answer(this.value); } }, h("option", { value: "" }, rest.length > 20 ? "Pick from all " + rest.length : "Something else"), rest.map(function (o) { return h("option", { value: o.value }, o.label); })) : null));
  }

  // One press for every question with a guess, so only the real questions are left.
  function guessCard() {
    var sure = view.questions.filter(function (q) { return q.pick; });
    if (sure.length < 2) return null;
    return h("div", { "class": "move-go move-all" }, h("button", { type: "button", "class": "move-main", onclick: async function () {
      for (var i = 0; i < sure.length; i++) { // an answer can settle another
        if (view.questions.some(function (x) { return x.id === sure[i].id; })) await act("answer", { id: sure[i].id, value: sure[i].pick });
        if (!wrong.hidden) return;
      }
    } }, sure.length === view.questions.length ? "Your guesses are all right" : "Your " + sure.length + " guesses are right"), h("span", { "class": "muted" }, "Or answer them one at a time."));
  }

  function toldCard() {
    if (!view.ai) return h("p", { "class": "muted move-foot" }, "No AI is set up, so nothing was sent to one. Togavsu worked these out on its own.");
    return h("details", { "class": "move-told", "data-keep": "told" }, h("summary", {}, "What the AI got for this"), view.told.length ? h("ul", {}, view.told.map(function (t) { return h("li", {}, t); })) : h("p", {}, "Nothing. These questions name your clients or your files, so they stay here."),
      h("p", {}, "No names, no numbers, and nothing from a document."));
  }

  function figure(l, v) { return l.money ? cash(v) : num(v); }
  function compare(lines, here) {
    return h("div", { "class": "move-scroll" }, h("table", { "class": "move-compare" }, h("thead", {}, h("tr", {}, h("th", {}), h("th", {}, old()), h("th", {}, here), h("th", {}))),
      h("tbody", {}, lines.map(function (l) {
        var off = l.old - l["new"];
        return h("tr", { "class": off ? "is-off" : "" }, h("th", { scope: "row" }, l.name), h("td", {}, figure(l, l.old)), h("td", {}, figure(l, l["new"])),
          h("td", {}, off ? h("span", { "class": "move-no" }, l.money ? "Off by " + cash(Math.abs(off)) : off > 0 ? num(off) + " missing" : num(-off) + " extra") : h("span", { "class": "move-ok" }, "Same")));
      }))));
  }

  function problemsCard(title, list) {
    if (!list || !list.length) return null;
    return card("is-note", h("h2", {}, title), list.map(function (p) {
      var items = p.items || [];
      if (items.length < 2) return h("p", { "class": p.money ? "move-no" : "" }, p.text + (items.length ? ": " + items[0] : "") + ".");
      return h("details", { "data-keep": p.id }, h("summary", { "class": p.money ? "move-no" : "" }, p.text + ". ", h("u", {}, "See all " + items.length)), h("ul", {}, items.slice(0, 300).map(function (i) { return h("li", {}, i); }), items.length > 300 ? h("li", {}, "and " + num(items.length - 300) + " more") : null));
    }));
  }

  function runCard() {
    var j = view.job, part = j.total ? Math.round(100 * j.done / j.total) : 0;
    return card("", h("h2", {}, { practice: "Trying it on a practice copy", people: "Bringing in people, cases, documents and dates", money: "Bringing in the money", out: "Taking it all out" }[j.kind]),
      h("div", { "class": "move-run", role: "status" }, h("p", {}, h("span", { "data-step": true }, j.step), h("span", { "data-part": true }, j.total ? part + "%" : "")), h("div", { "class": "move-meter" + (j.total ? "" : " is-waiting") }, h("i", { "data-bar": true, style: "width:" + part + "%" }))),
      h("p", { "class": "muted" }, j.kind === "out" ? "Togavsu restarts when it is done. Sign in again in a few minutes." : "You can leave this page. It goes on without you."));
  }

  function peopleCard() {
    var bring = view.tiles.length ? null : h("p", {}, "There is nothing to bring in yet.");
    return card("", h("h2", {}, "Bring in the people, cases, documents and dates?"), bring,
      h("p", { "class": "muted" }, "No client hears about it. Togavsu makes a backup first, so all of it can come out again." + (view.balances ? " Money comes after, on its own yes." : "")),
      h("div", { "class": "move-go" }, h("button", { type: "button", "class": "move-main", onclick: function () { act("people"); } }, "Yes, bring them in"), h("a", { "class": "button move-side", href: "/pasu" }, "Not yet")));
  }

  function trustTable() {
    if (!view.trust.length) return null;
    var row = function (t) { return h("tr", {}, h("th", { scope: "row" }, t.name, h("small", {}, t["case"])), h("td", {}, cash(t.old)), h("td", {}, cash(t["new"])), h("td", {}, h("span", { "class": "move-ok" }, "Same"))); };
    var table = function (rows) { return h("table", { "class": "move-compare" }, h("thead", {}, h("tr", {}, h("th", {}, "Trust, client by client"), h("th", {}, old()), h("th", {}, "Goes in"), h("th", {}))), h("tbody", {}, rows.map(row))); };
    return h("div", { "class": "move-scroll" }, table(view.trust.slice(0, 4)), view.trust.length > 4 ? h("details", { "data-keep": "clients" }, h("summary", {}, h("u", {}, many(view.trust.length - 4, "more client", "more clients"))), table(view.trust.slice(4))) : null);
  }

  function bankForm() {
    var b = view.bank || {};
    var field = function (name, label, value, more) { return h("label", {}, label, h("input", Object.assign({ name: name, value: value || "", autocomplete: "off" }, more || {}))); };
    var form = h("form", { "class": "move-bank", onsubmit: function (e) {
      e.preventDefault();
      var v = {};
      Array.prototype.forEach.call(form.elements, function (i) { if (i.name) v[i.name] = i.value.trim(); });
      if (v.account) { v.bank = ""; v.name = ""; v.last_four = ""; }
      act("bank", { bank: v });
    } }, h("h3", {}, "Which bank account holds the trust money?"),
      view.accounts.length ? h("label", {}, "Account", h("select", { name: "account", onchange: function () { form.classList.toggle("is-known", !!this.value); } }, view.accounts.map(function (a) { return h("option", { value: a.value, selected: a.value === b.account }, a.label); }), h("option", { value: "", selected: !!b.bank }, "A different one"))) : null,
      h("div", { "class": "move-new" }, field("bank", "Bank", b.bank), field("name", "What you call the account", b.name || "IOLTA"), field("last_four", "Last four digits", b.last_four, { inputmode: "numeric", maxlength: 4, pattern: "[0-9]{4}" })),
      field("as_of", "The day these balances are from", b.as_of || view.today, { type: "date", max: view.today }),
      h("button", { type: "submit" }, "Save"));
    if (view.accounts.length && !b.bank) form.classList.add("is-known");
    return form;
  }

  function moneyCard() {
    var stop = view.problems.filter(function (p) { return p.money; });
    var lines = (view.practice ? view.practice.lines : []).filter(function (l) { return l.money; });
    if (stop.length || lines.some(function (l) { return l.old !== l["new"]; })) {
      return card("is-bad", h("h2", {}, "Stopped. No money has gone in."), compare(lines, "Goes in"), h("p", {}, "Take the records out, fix this in the old program's export, and hand it over again."));
    }
    var needs = view.trust.length && !(view.bank.account || view.bank.bank);
    return card("", h("h2", {}, "Trust and open balances"), trustTable(), compare(lines, "Goes in"),
      view.trust.length ? h("p", { "class": "muted" }, view.checked ? "I held the trust figures against a second total in your files, and they match." : "Only one of your lists shows trust, so I had nothing to hold it against. Compare it with your bank statement.") : null,
      view.trust.length ? (needs ? bankForm() : h("p", {}, "Into ", h("b", {}, view.bank.bank ? view.bank.bank + ", " + view.bank.name + " ending " + view.bank.last_four : (view.accounts.filter(function (a) { return a.value === view.bank.account; })[0] || {}).label || "your trust account"), ", as of " + view.bank.as_of + ". ", h("button", { type: "button", "class": "link", onclick: function () { view.bank = Object.assign({}, view.bank, { bank: "", account: "" }); draw(true); } }, "Change"))) : null,
      h("p", { "class": "muted" }, "Each client gets one opening trust entry. Each open invoice keeps its number and comes in for what is still owed. No card is charged and nobody gets a message."),
      h("div", { "class": "move-go" }, h("button", { type: "button", "class": "move-main", disabled: needs, onclick: function () { act("money"); } }, "Yes, bring in the money"), h("a", { "class": "button move-side", href: "/pasu" }, "Not yet")));
  }

  function takeOut() {
    var names = { contacts: "contact", matters: "matter", notes: "note", time_entries: "time entry", expenses: "expense", invoices: "invoice", payments: "payment", trust_ledger: "trust entry", files: "document", calendar_events: "calendar date" };
    var since = Object.keys(view.since || {}).map(function (k) { return many(view.since[k], names[k] || k, names[k] ? names[k].replace(/y$/, "ie") + "s" : k); });
    dialog.replaceChildren(h("form", { onsubmit: function (e) { e.preventDefault(); var pass = this.elements.passphrase.value; dialog.close(); act("out", { passphrase: pass }); } },
      h("h2", {}, "Take it all out?"), h("p", {}, "Togavsu goes back to how it was just before the move."),
      h("p", { "class": "move-bad" }, h("b", {}, "This goes too. "), since.length ? "Since the move, your people added " + since.join(", ") + ". Any other change they made is lost as well." : "Nobody has added a record since the move. Any change they made to one is lost."),
      h("label", {}, "Backup passphrase", h("input", { name: "passphrase", type: "password", required: true, autocomplete: "off" })),
      h("p", { "class": "muted" }, "Your export stays here, so you can start again. Everyone is signed out for a few minutes."),
      h("div", { "class": "move-go" }, h("button", { type: "submit", "class": "danger" }, "Take it all out"), h("button", { type: "button", onclick: function () { dialog.close(); } }, "Keep it"))));
    dialog.showModal();
  }

  function outLine() {
    return view.backup && !view.job ? h("p", { "class": "muted move-foot" }, "Changed your mind? ", h("button", { type: "button", "class": "link", onclick: takeOut }, "Take it all out")) : null;
  }

  function doneCards() {
    var lines = (view.people ? view.people.lines : []).concat(view.money ? view.money.lines : []);
    var bad = (view.people && view.people.wrong || []).concat(view.money && view.money.wrong || []);
    return [card(view.same ? "is-good" : "is-note", h("h2", {}, view.same ? "Everything matches" : "It's in, and some of it is different"), compare(lines, "Togavsu"),
      bad.length ? h("ul", {}, bad.slice(0, 50).map(function (b) { return h("li", {}, b); })) : null,
      h("p", { "class": "muted" }, "Read back out of Togavsu and compared one by one. Documents were compared byte for byte."),
      h("div", { "class": "move-go" }, h("a", { "class": "button move-side", href: base + "/report" }, "Save the report"), h("a", { "class": "button move-side", href: "/matters" }, "See your cases"))),
    problemsCard("What came in another way", view.problems),
    view.files.length || view.documents ? h("p", { "class": "muted move-foot" }, "Your export is still stored here. ", h("button", { type: "button", "class": "link", onclick: function () { if (confirm("Delete the export from Togavsu? The records stay. You won't be able to take them out and start again from it.")) act("forget"); } }, "Delete the export")) : null,
    outLine()];
  }

  // ---- what the bot says, and the cards for where things stand
  function words() {
    if (view.job) return { practice: "I'm loading it all into a practice copy first. Nothing goes into your Togavsu.", people: "They're going in now. I read each one back when it's done.", money: "The balances are going in now.", out: "I'm putting Togavsu back to how it was." }[view.job.kind];
    switch (view.stage) {
      case "hand": return view.files.length || view.documents ? "Got it. Anything else, or is that all of it?" : "Hand over whatever your old program gives you, and I'll work out what it is. You see a practice run before anything goes in.";
      case "ask": return view.questions.length === 1 ? "I read all of it. One thing I can't tell on my own." : "I read all of it. " + view.questions.length + " things I can't tell on my own.";
      case "practice": return "Nothing in there looks like people or cases yet.";
      case "people":
        var off = view.practice.lines.filter(function (l) { return l.old !== l["new"]; });
        var money = off.some(function (l) { return l.money; });
        if (money) return "It loaded, but the money is off. See below. Your people and cases can still come in, and the money waits.";
        return (off.length ? "It loaded, and " + (view.balances ? "every dollar matches. " : "") + "A few things are missing, listed below." : "It loaded, and everything matches, to the cent.") + " This was only practice, so nothing is in your Togavsu yet.";
      case "money": return "Your people, cases, documents and dates are in, and I read every one back. Money needs its own yes, from you.";
      default: return view.same ? "You're moved in. I read every record back and compared it with " + (old() === "Old program" ? "your old program" : old()) + "." : "You're in, but some of it read back differently. It's listed below.";
    }
  }

  function parts() {
    if (view.job) return [runCard()];
    var failed = view.failed ? card("is-bad", h("h2", {}, "That step stopped"), h("p", {}, view.failed), h("div", { "class": "move-go" }, retry())) : null;
    switch (view.stage) {
      case "hand": return [failed, handCard()];
      case "ask": return [failed, foundCard(), guessCard(), view.questions.map(function (q, i) { return questionCard(q, i, view.questions.length); }), toldCard()];
      case "practice": return [failed, foundCard(), problemsCard("What comes in another way", view.problems)];
      case "people": return [failed, card("", h("h2", {}, "The practice run"), compare(view.practice.lines, "Practice copy"), view.practice.wrong && view.practice.wrong.length ? h("ul", {}, view.practice.wrong.slice(0, 50).map(function (w) { return h("li", {}, w); })) : null),
        problemsCard("What comes in another way", view.problems), peopleCard(), foundCard()];
      case "money": return [failed, moneyCard(), problemsCard("What came in another way", view.problems), outLine()];
      default: return [failed].concat(doneCards());
    }
  }
  function retry() {
    var next = view.stage === "people" && !view.people ? "people" : view.stage === "money" ? "money" : "practice";
    return h("button", { type: "button", "class": "move-main", onclick: function () { act(next); } }, "Try again");
  }

  function draw(force) {
    if (!view) return;
    var now = JSON.stringify([view, total > 0]);
    if (view.job && drawn && JSON.parse(drawn)[0].job && JSON.parse(drawn)[0].job.kind === view.job.kind && !force) { // only the bar moved
      var j = view.job, part = j.total ? Math.round(100 * j.done / j.total) : 0;
      var step = cards.querySelector("[data-step]");
      if (step) {
        step.textContent = j.step;
        cards.querySelector("[data-part]").textContent = j.total ? part + "%" : "";
        cards.querySelector("[data-bar]").style.width = part + "%";
        cards.querySelector(".move-meter").classList.toggle("is-waiting", !j.total);
        drawn = now;
        return;
      }
    }
    if (now === drawn && !force) return;
    drawn = now;
    var open = Array.prototype.map.call(cards.querySelectorAll("details[open][data-keep]"), function (d) { return d.dataset.keep; });
    say.textContent = words();
    if (face) face.dataset.look = view.job ? "working" : view.stage === "ask" ? "asking" : "idle";
    cards.replaceChildren.apply(cards, parts().flat().filter(Boolean));
    open.forEach(function (k) { var d = cards.querySelector('details[data-keep="' + CSS.escape(k) + '"]'); if (d) d.open = true; });
    meter();
  }

  function take(v) {
    view = v;
    draw();
    clearTimeout(timer);
    if (v.job || v.thinking) timer = setTimeout(refresh, v.job ? 1000 : 1500);
  }
  async function refresh() {
    if (busy) { timer = setTimeout(refresh, 1000); return; }
    try { take(await ask("GET", "/state")); } catch (err) {
      if (view && view.job) timer = setTimeout(refresh, 4000); // a restart is part of taking it out
      else trouble(err);
    }
  }
  window.addEventListener("beforeunload", function (e) { if (total) e.preventDefault(); });
  var came = new URLSearchParams(location.search).get("from"); // the program picked on the setup page
  refresh().then(function () {
    if (!came || !view) return;
    history.replaceState(null, "", base);
    if (view.stage === "hand" && view.from !== came) act("from", { value: came });
  });
})();
