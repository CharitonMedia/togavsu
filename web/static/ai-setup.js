// The AI screen: connect a provider, then choose which model does which job.
(function () {
  "use strict";
  var root = document.querySelector("[data-ai-setup]");
  if (!root) return;
  var endpoint = "/api/v1/ai/setup";
  var csrf = (document.querySelector('meta[name="csrf-token"]') || {}).content || "";
  var stateEl = root.querySelector("[data-ai-state]");
  var connectedEl = root.querySelector("[data-ai-connected]");
  var cardsEl = root.querySelector("[data-ai-cards]");
  var jobsCard = root.querySelector("[data-ai-jobs-card]");
  var jobsState = root.querySelector("[data-ai-jobs-state]");
  var dialog = root.querySelector("[data-ai-dialog]");
  var dialogTitle = dialog.querySelector("h2");
  var dialogBody = root.querySelector("[data-ai-dialog-body]");
  var setup = null;
  var first = true;
  var undo = false; // a model choice waits for an answer in the dialog
  var opener = null; // where the keyboard was when the dialog opened
  var flow = null; // the sign-in that the dialog shows
  var looks = 3; // how often the screen looks again for names and lists still on their way
  var starting = root.hasAttribute("data-first"); // the setup page: one pick, and Pasu can work
  var mainJobs = ["everyday", "check", "backup", "chat", "assistant", "picture", "video", "voice", "speech", "decision"];

  async function api(method, path, body) {
    var options = { method: method, credentials: "same-origin", headers: { Accept: "application/json" } };
    if (method !== "GET") {
      options.headers["Content-Type"] = "application/json";
      options.headers["X-CSRF-Token"] = csrf;
      options.body = JSON.stringify(body || {});
    }
    var res;
    try { res = await fetch(endpoint + path, options); } catch (e) { throw new Error("Togavsu did not answer. Check your connection, then try again."); }
    var out = await res.json().catch(function () { return {}; });
    if (!res.ok) throw new Error(out.message || (out.error && out.error.message) || "That did not work. Try again.");
    return out;
  }

  function el(tag, attrs, children) {
    var node = document.createElement(tag);
    Object.keys(attrs || {}).forEach(function (k) {
      if (k === "text") node.textContent = attrs[k];
      else if (k === "on") Object.keys(attrs.on).forEach(function (n) { node.addEventListener(n, attrs.on[n]); });
      else if (attrs[k] === true) node.setAttribute(k, "");
      else if (attrs[k] !== false && attrs[k] != null) node.setAttribute(k, attrs[k]);
    });
    (children || []).forEach(function (c) { if (c) node.append(c); });
    return node;
  }

  function button(label, action, primary) {
    return el("button", { type: "button", "class": primary ? "primary" : null, text: label, on: { click: action } });
  }

  // busy runs one action at a time for a button and shows what went wrong beside it.
  function busy(control, show, action) {
    return async function (event) {
      if (event) event.preventDefault();
      if (control.disabled) return;
      control.disabled = true;
      show("");
      try { await action(); } catch (e) { show(e.message); } finally { control.disabled = false; }
    };
  }

  function say(text) { stateEl.textContent = text; }

  function count(n) { return n === 1 ? "1 model" : n + " models"; }

  async function load() {
    var at = place(document.activeElement);
    setup = await api("GET", "");
    render();
    restore(at);
    // Account names and model lists that were only just asked for have arrived by then.
    var late = setup.refreshing || setup.connections.some(function (c) { return c.signed_in && !c.account; });
    if (late && looks > 0) {
      looks--;
      setTimeout(function () { if (!dialog.open && !root.contains(document.activeElement)) load().catch(function () {}); }, 8000);
    }
  }

  // Rendering replaces every row, so the control in use is found again by its row and its
  // place in that row; otherwise the keyboard would start over at the top of the page.
  function place(node) {
    var row = node && node.closest && node.closest("[data-connection], [data-job], [data-card]");
    if (!row || !root.contains(row)) return null;
    var name = ["data-connection", "data-job", "data-card"].find(function (n) { return row.hasAttribute(n); });
    return { row: "[" + name + '="' + CSS.escape(row.getAttribute(name)) + '"]', index: controls(row).indexOf(node), open: !!node.closest("details[open]") };
  }

  function controls(row) { return Array.prototype.slice.call(row.querySelectorAll("summary, button, input, select")); }

  function restore(at) {
    var row = at && root.querySelector(at.row);
    if (!row || (document.activeElement && document.activeElement !== document.body)) return;
    var all = controls(row).filter(function (n) { return n.checkVisibility(); });
    var again = controls(row)[at.index];
    (again && again.checkVisibility() ? again : all[0] || row).focus();
  }

  // ------------------------------------------------------------ connections

  function render() {
    var list = setup.connections;
    say(list.length ? "" : starting ? "Sign in to one you use, or paste a key. You can skip this and do it later." : "Nothing is connected yet. Sign in to a provider, or use a key.");
    stateEl.hidden = list.length > 0;
    connectedEl.replaceChildren.apply(connectedEl, list.map(connectionRow));
    var add = root.querySelector("[data-ai-add]");
    if (first || !list.length) add.open = !list.length;
    first = false;
    cardsEl.replaceChildren.apply(cardsEl, setup.cards.map(card));
    renderJobs();
  }

  function connectionRow(c) {
    var note = el("p", { "class": "ai-problem", role: "alert", hidden: !c.problem, text: c.problem });
    function show(text) { note.textContent = text; note.hidden = !text; }
    // Each way to put something else in this connection's place, in plain view.
    var ways = {
      sign_in: ["Switch account", function () { signIn(cardOf(c.card), c); }],
      file: ["Replace file", function () { importDialog(c); }],
      key: ["Replace key", function () { keyDialog(cardOf(c.card), c); }],
      add_key: ["Add a key", function () { keyDialog(cardOf(c.card), c); }]
    };
    function act(label, action, look) {
      var b = button(label, action, look === "primary");
      if (look === "danger") b.className = "danger";
      b.setAttribute("aria-label", label + ": " + c.name);
      return b;
    }
    var refresh = button("Refresh models");
    refresh.addEventListener("click", busy(refresh, show, async function () {
      await api("POST", "/connections/" + encodeURIComponent(c.id) + "/refresh");
      await load();
    }));
    var menu = el("details", { "class": "menu ai-menu" }, [
      el("summary", { "class": "button", "aria-label": "More for " + c.name, text: "More" }),
      el("div", { "class": "panel" }, [refresh, button("Rename", function () { renameDialog(c); })])
    ]);
    menu.addEventListener("focusout", function (e) { if (e.relatedTarget && !menu.contains(e.relatedTarget)) menu.open = false; });
    menu.addEventListener("keydown", function (e) { if (e.key === "Escape") { menu.open = false; menu.firstChild.focus(); } });
    var actions = el("div", { "class": "ai-actions" }, c.replace.map(function (way, i) {
      return act(ways[way][0], ways[way][1], c.problem && i === 0 ? "primary" : "");
    }).concat(c.card === "opencode" && c.signed_in ? act("Bring in local models", function () { importDialog(); }) : [],
      c.signed_in && cardOf(c.card).key && !hasKey(c.card) ? act("Add an API key", function () { keyDialog(cardOf(c.card)); }) : [], act("Remove", function () { removeDialog(c); }, "danger"), menu));
    return el("li", { "data-connection": c.id }, [
      el("div", {}, [
        el("div", { "class": "ai-name", text: c.name }),
        c.account ? el("p", { "class": "ai-account" }, ["Account: ", el("strong", { text: c.account })]) : null,
        el("p", { "class": "ai-sub", text: [c.how, count(c.models.length), c.jobs.length ? "Does: " + c.jobs.join(", ") : ""].filter(Boolean).join(" · ") })
      ]),
      actions, note, c.card === "opencode" && c.signed_in && !broughtIn() ? el("p", { "class": "ai-sub ai-hint", text: localHint }) : null, filesChoice(c, show)
    ]);
  }

  // A sign-in brings only what OpenCode itself sells, which is easy to mistake for all of it.
  var localHint = "The sign-in brings OpenCode's own models. Model servers of your own come from OpenCode's settings file: press Bring in local models.";
  function broughtIn() { return setup.connections.some(function (c) { return c.replace[0] === "file"; }); }

  // The one choice about client files, the same wherever it shows.
  function filesChoice(c, show) {
    var box = el("input", { type: "checkbox", checked: c.client_files });
    box.addEventListener("change", async function () {
      box.disabled = true;
      show("");
      try {
        await api("PATCH", "/connections/" + encodeURIComponent(c.id), { client_files: box.checked });
        await load();
      } catch (e) { box.checked = !box.checked; show(e.message); }
      box.disabled = false;
    });
    return el("label", { "class": "ai-files" }, [box, el("span", { text: c.name + " may read client files" })]);
  }

  // hasKey reports whether a provider already has a connection by key, beside any sign-in.
  function hasKey(id) { return setup.connections.some(function (x) { return x.card === id && !x.signed_in; }); }

  function cardOf(id) { return setup.cards.find(function (c) { return c.id === id; }) || setup.cards.find(function (c) { return c.id === "other"; }); }

  function card(c) {
    var actions = el("div", { "class": "ai-actions" });
    if (c.import) actions.append(button("Bring in my setup", function () { importDialog(); }, true));
    var has = function (way) { return setup.connections.some(function (x) { return x.card === c.id && x.replace[0] === way; }); };
    if (c.sign_in) actions.append(button(has("sign_in") ? "Add another account" : "Sign in", function () { signIn(c); }, !c.import));
    if (c.key || c.address) actions.append(button(!c.key ? "Add" : has("key") && !c.address ? "Add another key" : "Use a key", function () { keyDialog(c); }, !c.sign_in && !c.import));
    Array.prototype.forEach.call(actions.children, function (b) { b.setAttribute("aria-label", b.textContent + ": " + c.name); });
    return el("li", { "data-card": c.id }, [el("div", { "class": "ai-name", text: c.name }), el("p", { "class": "ai-sub", text: c.about }), actions]);
  }

  // ----------------------------------------------------------------- dialogs

  function open(title, children) {
    dialogTitle.textContent = title;
    dialogBody.replaceChildren.apply(dialogBody, children);
    if (!dialog.open) {
      opener = place(document.activeElement);
      dialog.showModal();
    }
    var first = dialogBody.querySelector("[data-first]") || dialogBody.querySelector("input, textarea, a.button, button");
    if (first) first.focus();
  }

  function close() { dialog.close(); }

  document.addEventListener("click", function (e) {
    connectedEl.querySelectorAll(".ai-menu[open]").forEach(function (m) { if (!m.contains(e.target)) m.open = false; });
  });

  dialog.addEventListener("close", function () {
    dialogBody.replaceChildren();
    if (undo) { undo = false; renderJobs(); }
    restore(opener);
    opener = null;
    stopSignIn();
  });

  function stopSignIn() {
    if (!flow) return;
    api("DELETE", "/sign-ins/" + encodeURIComponent(flow)).catch(function () {});
    flow = null;
  }

  function errorLine() {
    var line = el("p", { "class": "ai-error", role: "alert", hidden: true });
    return { node: line, show: function (text) { line.textContent = text; line.hidden = !text; } };
  }

  // connected ends every way of connecting: what is ready, and the one choice to make.
  // was is the connection as it stood before its account was switched.
  async function connected(name, id, was) {
    await load();
    var c = setup.connections.find(function (x) { return x.id === id; });
    var line = errorLine();
    var twin = c && c.account && (was && was.account === c.account ? c : setup.connections.find(function (x) { return x.id !== c.id && x.card === c.card && x.account === c.account; }));
    open((c ? c.name : name) + " is connected", [
      c && c.account ? el("p", {}, ["Account: ", el("strong", { text: c.account })]) : null,
      twin ? el("p", { "class": "ai-error", role: "alert", text: (twin === c ? "This is the same account as before." : "This is the same account as " + twin.name + ".") + " The provider's page remembered it. To use another one, switch the account and open the page in a private window." }) : null,
      el("p", { text: c ? count(c.models.length) + (c.models.length === 1 ? " is ready." : " are ready.") + " Choose what each one does under Which model does what." : "It is ready." }),
      c ? filesChoice(c, line.show) : null, line.node,
      c && c.card === "opencode" && c.signed_in && !broughtIn() ? el("p", { "class": "ai-sub", text: localHint }) : null,
      el("div", { "class": "ai-actions" }, [
        c && c.card === "opencode" && c.signed_in && !broughtIn() ? button("Bring in local models", function () { importDialog(); }) : null,
        twin ? button("Switch account", function () { signIn(cardOf(c.card), c); }, true) : null, button("Done", close, !twin)
      ])
    ].filter(Boolean));
  }

  function keyDialog(c, existing) {
    var line = errorLine();
    var address = el("input", { name: "address", type: "text", autocomplete: "off", inputmode: "url", required: true, placeholder: c.key ? "https://api.example.com/v1" : "http://192.168.1.20:8000/v1" });
    var key = el("input", { name: "key", type: "password", autocomplete: "off", required: c.key });
    var name = el("input", { name: "name", type: "text", autocomplete: "off", maxlength: "60" });
    var asksAddress = c.address && !existing;
    var go = el("button", { type: "submit", "class": "primary", text: existing ? "Save key" : "Connect" });
    var form = el("form", { novalidate: true }, [
      !existing && setup.connections.some(function (x) { return x.card === c.id && x.signed_in; }) ? el("p", { text: "The key comes in as a connection of its own, beside your sign-in. Nothing you have now changes." }) : null,
      existing && existing.replace.indexOf("add_key") === -1 ? el("p", { text: "The new key takes the place of the saved one. The connection keeps its name and its jobs." }) : null,
      c.id === "gemini" ? el("p", { text: "For client files, use a key from a paid Gemini plan. Google uses what the free plan sends to improve its products." }) : null,
      c.key_page ? el("p", {}, [el("a", { href: c.key_page, target: "_blank", rel: "noopener noreferrer", text: "Get a key from " + c.name })]) : null,
      asksAddress ? el("label", {}, ["Address", address]) : null,
      el("label", {}, [c.key ? "API key" : "API key, if the server asks for one", key]),
      asksAddress ? el("label", {}, ["Name, if you want your own", name]) : null,
      line.node,
      el("div", { "class": "ai-actions" }, [go, button("Cancel", close)])
    ]);
    form.addEventListener("submit", busy(go, line.show, async function () {
      go.textContent = "Checking…";
      try {
        var out = await api("POST", "/keys", { card: c.id, key: key.value.trim(), address: address.value.trim(), name: name.value.trim(), connection_id: existing ? existing.id : "" });
        key.value = "";
        if (existing) { await load(); close(); } else await connected(name.value.trim() || c.name, out.connection_id);
      } finally { go.textContent = existing ? "Save key" : "Connect"; }
    }));
    open(existing ? (existing.replace.indexOf("add_key") !== -1 ? "Add a key to " : "Replace the key for ") + existing.name : c.sign_in ? "Add an API key for " + c.name : "Connect " + c.name, [form]);
  }

  function renameDialog(c) {
    var line = errorLine();
    var name = el("input", { name: "name", type: "text", autocomplete: "off", maxlength: "60", value: c.name });
    var go = el("button", { type: "submit", "class": "primary", text: "Save" });
    var form = el("form", { novalidate: true }, [el("label", {}, ["Name", name]), line.node, el("div", { "class": "ai-actions" }, [go, button("Cancel", close)])]);
    form.addEventListener("submit", busy(go, line.show, async function () {
      await api("PATCH", "/connections/" + encodeURIComponent(c.id), { name: name.value.trim() });
      await load(); // first, so no row changes under a click once the dialog is gone
      close();
    }));
    open("Rename " + c.name, [form]);
  }

  // removeDialog asks once. It names the jobs that lose their model, and only those are left
  // without one.
  function removeDialog(c) {
    var line = errorLine();
    var doing = setup.jobs.filter(function (job) { return setup.choices[job.id] && setup.choices[job.id].connection_id === c.id; });
    var go = button("Remove", null);
    go.className = "danger";
    go.addEventListener("click", busy(go, line.show, async function () {
      try {
        await api("DELETE", "/connections/" + encodeURIComponent(c.id) + "?leave_jobs=" + encodeURIComponent(doing.map(function (job) { return job.id; }).join(",")));
      } finally { await load(); }
      close();
    }));
    var cancel = button("Cancel", close);
    cancel.setAttribute("data-first", "");
    var whose = c.account ? " (" + c.account + ")" : "";
    open("Remove " + c.name + "?", [
      el("p", { text: c.signed_in ? "Togavsu signs out of this account" + whose + " here and deletes its saved sign-in. The account itself stays as it is." : "Togavsu deletes this connection and its saved key." }),
      doing.length ? el("p", {}, ["These use its models and will wait until you choose another: ", el("strong", { text: c.jobs.join(", ") }),
        "." + (doing.some(function (job) { return job.id === "everyday"; }) ? " So will every job that uses Everyday work's model." : "")]) : null,
      line.node, el("div", { "class": "ai-actions" }, [go, cancel])
    ].filter(Boolean));
  }

  // existing is a connection from an earlier file that this one replaces.
  function importDialog(existing) {
    var line = errorLine();
    var file = el("input", { type: "file", accept: ".json,.jsonc,application/json" });
    var text = el("textarea", { rows: "6", spellcheck: "false" });
    var go = el("button", { type: "submit", "class": "primary", text: "Bring it in" });
    file.addEventListener("change", async function () { if (file.files[0]) text.value = await file.files[0].text(); });
    var form = el("form", { novalidate: true }, [
      el("p", { text: "Choose OpenCode's settings file from the computer that runs it. Every model server in it comes in, local ones too." +
        (existing ? " " + existing.name + " takes its new address and models from it, and keeps its name and its jobs." : "") }),
      el("p", { "class": "ai-sub" }, ["It is ", el("code", { text: "opencode.jsonc" }), " (or .json), in the folder ", el("code", { text: ".config/opencode" }), " of your user folder. On Windows that is ", el("code", { text: "C:\\Users\\you\\.config\\opencode" }), ". A server that is off comes in too, and works once it is on."]),
      el("label", {}, ["Settings file", file]), el("label", {}, ["Or paste what is in it", text]), line.node,
      el("div", { "class": "ai-actions" }, [go, button("Cancel", close)])
    ]);
    form.addEventListener("submit", busy(go, line.show, async function () {
      if (!text.value.trim()) throw new Error("Choose the file, or paste what is in it.");
      go.textContent = "Checking each server…";
      try {
        var out = await api("POST", "/opencode", { settings: text.value, connection_id: existing ? existing.id : "" });
        await load();
        var missing = existing && !out.results.some(function (r) { return r.connection_id === existing.id; });
        open("Your OpenCode setup", [
          missing ? el("p", { text: existing.name + " is not in this file, so it stays as it was. Remove it if you no longer use it." }) : null,
          el("ul", {}, out.results.map(function (r) {
            var c = setup.connections.find(function (x) { return x.id === r.connection_id; });
            return el("li", { text: (c ? c.name + ": " + count(c.models.length) + ". Added." : r.name + ": not added.") + (r.note ? " " + r.note : "") });
          })),
          el("div", { "class": "ai-actions" }, [button("Done", close, true)])
        ].filter(Boolean));
      } finally { go.textContent = "Bring it in"; }
    }));
    open(existing ? "Replace the file for " + existing.name : "Bring in your OpenCode setup", [form]);
  }

  // ----------------------------------------------------------------- sign-in

  // was is the connection whose account is switched; without it, an account is added.
  function signInTitle(c, was) { return was ? "Switch the account for " + was.name : "Sign in to " + c.name; }

  async function signIn(c, was) {
    open(signInTitle(c, was), [el("p", { role: "status", text: "Starting…" })]);
    try {
      var started = await api("POST", "/sign-ins", { service: c.sign_in, connection_id: was ? was.id : "" });
      if (!dialog.open) { api("DELETE", "/sign-ins/" + encodeURIComponent(started.id)).catch(function () {}); return; }
      flow = started.id;
      watch(c, started, "", was);
    } catch (e) { failed(c, e.message, was); }
  }

  function failed(c, message, was) {
    flow = null;
    var line = errorLine();
    line.show(message || "The sign-in did not finish.");
    open(signInTitle(c, was), [line.node, el("div", { "class": "ai-actions" }, [button("Start again", function () { signIn(c, was); }, true), keyInstead(c), button("Close", close)].filter(Boolean))]);
  }

  function watch(c, f, shown, was) {
    if (flow !== f.id) return;
    if (f.phase === "succeeded") { flow = null; connected(c.name, f.connection_id, was); return; }
    if (["failed", "expired", "cancelled"].indexOf(f.phase) !== -1) { failed(c, f.message, was); return; }
    if (f.phase !== shown) {
      if (f.phase === "waiting") waiting(c, f, was);
      else open(signInTitle(c, was), [
        el("p", { role: "status", text: f.phase === "verifying" ? "Checking the sign-in and reading your models…" : "Starting. The first time, Togavsu downloads the sign-in program, which can take a minute or two." }),
        el("div", { "class": "ai-actions" }, [button("Cancel", close)])
      ]);
    }
    setTimeout(async function () {
      if (flow !== f.id) return;
      try { watch(c, await api("GET", "/sign-ins/" + encodeURIComponent(f.id)), f.phase, was); }
      catch (e) { if (flow === f.id) failed(c, e.message, was); }
    }, 1500);
  }

  function copyButton(label, text) {
    var copy = button(label, async function () {
      try { await navigator.clipboard.writeText(text); copy.textContent = "Copied"; } catch (e) { copy.textContent = "Could not copy"; }
    });
    return copy;
  }

  function waiting(c, f, was) {
    var line = errorLine();
    var steps = el("ol", {}, [
      el("li", {}, [el("a", { "class": "button primary", href: f.url, target: "_blank", rel: "noopener noreferrer", text: "Open " + c.name + "'s sign-in page" }), " ", copyButton("Copy the link", f.url)])
    ]);
    if (f.code) {
      var copy = copyButton("Copy", f.code);
      steps.append(el("li", {}, ["Enter this code there: ", el("div", { "class": "ai-code", text: f.code }), copy]));
      steps.append(el("li", { text: "Come back here. This page goes on by itself." }));
    }
    if (f.paste) {
      var code = el("input", { type: "text", autocomplete: "off", spellcheck: "false" });
      var go = el("button", { type: "submit", "class": "primary", text: "Continue" });
      var form = el("form", { novalidate: true }, [el("label", {}, ["Paste the code that the last page shows", code]), line.node, el("div", { "class": "ai-actions" }, [go])]);
      form.addEventListener("submit", busy(go, line.show, async function () {
        if (!code.value.trim()) throw new Error("Paste the code first.");
        await api("POST", "/sign-ins/" + encodeURIComponent(f.id) + "/code", { code: code.value.trim() });
        code.value = "";
      }));
      steps.append(el("li", {}, [form]));
    }
    open(signInTitle(c, was), [
      was ? el("p", {}, [was.account ? "Connected now: " : "", was.account ? el("strong", { text: was.account }) : null, (was.account ? ". It" : "The account you have now") + " stays in use until the new one is in."]) : null,
      steps,
      el("p", { "class": "ai-sub", text: "Does that page open with the wrong account? Copy the link and open it in a private window, or sign out on that page first." }),
      el("div", { "class": "ai-actions" }, [keyInstead(c), button("Cancel", close)].filter(Boolean))
    ].filter(Boolean));
  }

  // keyInstead is the way from a sign-in to a key, for a provider that takes both.
  function keyInstead(c) {
    return c.key ? button("Use an API key instead", function () { stopSignIn(); keyDialog(c); }) : null;
  }

  // -------------------------------------------------------------------- jobs

  function other(id) { return /embed|tts|dall-e|image|imagen|veo|sora|moderation|realtime|rerank|guard|nano-banana|gemini-omni|lyria/i.test(id); }

  function used(connection, model) {
    return Object.keys(setup.choices).some(function (j) { return setup.choices[j].connection_id === connection && setup.choices[j].model === model; });
  }

  function hears(job) { return job.id === "speech" || job.id === "speech_again"; }

  function decides(job) { return job.id === "decision"; }

  function makes(job) { return job.id === "picture" || job.id === "video"; }

  function options(job) {
    var out = [];
    setup.connections.forEach(function (c) {
      c.models.forEach(function (m) {
        // A server with one model may give it any name, so nothing is hidden there.
        var fits = makes(job) ? m[job.id] : job.id === "voice" ? m.voice || c.card === "local" : decides(job) && m.decision || (c.card === "local" ? m.writes || hears(job) : hears(job) ? m.speech : m.writes && !other(m.id));
        if (fits) out.push({ connection_id: c.id, connection_revision: 1, connection_name: c.name, model: m.id, model_name: m.name, efforts: m.efforts, availability: "available", assigned: used(c.id, m.id),
          best: decides(job) && /(^|\/)gemini-decision-2$/.test(m.id),
          first: makes(job) ? /^gemini-(nano-banana-3|omni-1\.2-flash)$/.test(m.id) : job.id === "voice" ? /^gpt-transcribe/.test(m.id) : hears(job) ? /^(x-ai\/)?grok-/.test(m.id) : decides(job) && m.decision });
      });
    });
    if (decides(job)) return out.sort(function (a, b) { return b.best - a.best; });
    if (makes(job)) return out.sort(function (a, b) { return b.first - a.first; }); // Google's newest on top
    // Grok's own service hears a whole recording at once, so it goes before a reseller of it.
    return out.sort(function (a, b) { return a.first && b.first ? /^x-ai/.test(a.model) - /^x-ai/.test(b.model) : 0; });
  }

  // speechHelp says which connections can't take recordings, and offers what is missing.
  // Grok comes first: it hears a whole recording at once and keeps its speakers apart.
  function speechHelp() {
    var grok = setup.connections.some(function (c) { return c.card === "grok" && c.models.some(function (m) { return m.speech; }); });
    var card = setup.cards.find(function (c) { return c.id === "grok"; });
    var any = setup.connections.some(function (c) { return !c.no_speech; });
    var out = [];
    if (!grok && card) {
      out.push(el("p", { "class": "ai-sub", text: "Best for recordings: Grok itself, which hears a whole recording at once and tells the speakers apart. It takes an xAI key." }));
      out.push(button("Add an xAI key", function () { keyDialog(card); }));
    }
    var not = setup.connections.filter(function (c) { return c.no_speech; });
    if (not.length) {
      out.push(el("details", { open: !any }, [el("summary", { text: "Connections that can't take recordings" }),
        el("ul", {}, not.map(function (c) { return el("li", { text: c.no_speech }); }))]));
    }
    return out.length ? el("div", { "class": "ai-job-help" }, out) : null;
  }

  // voiceHelp says what happens in a client's chat when the connection may not read client files.
  function voiceHelp(from) {
    if (!from || from.client_files) return null;
    return el("p", { "class": "ai-sub", text: from.name + " may not read client files, so the microphone is off in chats about a matter or with a file. It works in office chats. To use it everywhere, allow client files for " + from.name + " above." });
  }

  // makerHelp says what these need, and what the key's plan means for client work.
  function makerHelp(job) {
    var some = options(job).length > 0;
    var card = setup.cards.find(function (c) { return c.id === "gemini"; });
    return el("div", { "class": "ai-job-help" }, [
      el("p", { "class": "ai-sub", text: (some ? "" : (job.id === "video" ? "Gemini Omni Flash" : "Nano Banana") + " takes a Gemini API key; the Google sign-in doesn't include it. ") +
        "A key on Google's free plan isn't for client material: Google uses what it is sent to improve its products." }),
      !some && card ? button("Add a Gemini key", function () { keyDialog(card); }) : null
    ].filter(Boolean));
  }

  // ------------------------------------------------------- the decision model

  var answer = ""; // what a test of the decision model came to, kept when the page redraws

  function said(text) {
    answer = text;
    var line = root.querySelector("[data-ai-tried]");
    if (line) { line.hidden = !text; line.textContent = text; }
  }

  // decisionHelp says what decides now, and holds what goes with the job: how sure the model
  // must be, and the service of the firm's own that can do it in place of a connection's model.
  function decisionHelp(chosen) {
    var d = setup.decision;
    var made = chosen && modelOf(chosen);
    var plain = made && !made.decision;
    var state = chosen ? "" :
      !d.address ? "Off. The model for sorting documents decides." :
      d.answers ? "Your own service is on: " + d.model + " answers at " + d.address + "." : "";
    var card = setup.cards.find(function (c) { return c.id === "gemini"; });
    var gemini = options({ id: "decision" }).some(function (o) { return o.best; });
    var tried = el("p", { "class": "ai-sub", role: "status", "data-ai-tried": true, hidden: !chosen || !answer, text: answer });
    var ask = button("Try it", null);
    ask.addEventListener("click", busy(ask, said, async function () {
      ask.textContent = "Trying…";
      try {
        var out = await api("POST", "/decision/try", {});
        said("It answers. It filed a made-up letter under " + out.category.replace(/_/g, " ") + ", " + Math.round(out.confidence * 100) + "% sure" + (plain ? " by its own estimate." : "."));
      } finally { ask.textContent = "Try it"; }
    }));
    return el("div", { "class": "ai-job-help" }, [
      state ? el("p", { text: state }) : null,
      plain ? el("p", { "class": "ai-sub", text: made.name + " wasn't made for decisions. It estimates its own certainty, so its score is less reliable." }) :
        !chosen && !d.address ? el("p", { "class": "ai-sub", text: "Models made for decisions come first in the list. Any other text model works too, but it estimates its own certainty, so its score is less reliable." }) : null,
      tried,
      !chosen && d.address && !d.answers ? el("p", { "class": "ai-problem", text: "Nothing answers at " + d.address + ". Until it does, the model for sorting documents decides." }) : null,
      !gemini && card ? el("p", { "class": "ai-sub", text: "Gemini Decision 2 comes with an OpenCode account, an OpenRouter key, or a Gemini key from a paid plan." }) : null,
      !gemini && card ? button("Add a Gemini key", function () { keyDialog(card); }) : null,
      el("div", { "class": "ai-actions" }, [
        chosen ? ask : null,
        chosen || d.address ? button("How sure: " + d.confidence, sureDialog) : null,
        button(d.address && !chosen ? "Change my own service" : "Use my own service", decisionDialog),
        d.address && !d.answers && !chosen ? button("Check again", load) : null,
        el("a", { href: "/admin/doc-tender#decision-model", text: "Train one with your AI" })
      ].filter(Boolean))
    ].filter(Boolean));
  }

  function sureDialog() {
    var line = errorLine();
    var sure = el("input", { name: "confidence", type: "number", min: "0", max: "1", step: "any", required: true, value: setup.decision.confidence });
    var save = el("button", { type: "submit", "class": "primary", text: "Save" });
    var form = el("form", {}, [
      el("p", { text: "The decision model's pick counts when it is at least this sure. Below that, the model for sorting documents decides." }),
      el("label", {}, ["How sure it must be, from 0 to 1", sure]), line.node, el("div", { "class": "ai-actions" }, [save, button("Cancel", close)])
    ]);
    form.addEventListener("submit", busy(save, line.show, async function () {
      await api("PUT", "/decision", { confidence: sure.value });
      await load();
      close();
    }));
    open("Decision model", [form]);
  }

  function decisionDialog() {
    var d = setup.decision;
    var line = errorLine();
    function choice(value, text, hint) {
      return el("label", { "class": "ai-radio" }, [el("input", { type: "radio", name: "use", value: value }), el("span", {}, [text, el("span", { "class": "ai-sub", text: hint })])]);
    }
    var address = el("input", { name: "address", type: "url", autocomplete: "off", placeholder: "https://…" });
    var where = el("label", {}, ["Address", address]);
    var save = el("button", { type: "submit", "class": "primary", text: "Save" });
    var form = el("form", {}, [
      choice("off", "No service of my own", "A model from your connections decides, or the model for sorting documents."),
      choice("own", "Togavsu's own decision model", "The laya service of this install, once it is started with a trained model."),
      choice("other", "Another service inside this install", "One that answers the same way."),
      where, line.node,
      el("div", { "class": "ai-actions" }, [save, button("Cancel", close)])
    ]);
    var now = !d.address ? "off" : d.address === d.own ? "own" : "other";
    form.querySelector('[value="' + now + '"]').checked = true;
    if (now === "other") address.value = d.address;
    function picked() { return form.querySelector('[name="use"]:checked').value; }
    function sync() { where.hidden = picked() !== "other"; address.required = picked() === "other"; }
    form.addEventListener("change", sync);
    sync();
    form.addEventListener("submit", busy(save, line.show, async function () {
      var use = picked();
      await api("PUT", "/decision", { address: use === "off" ? "" : use === "own" ? d.own : address.value.trim() });
      // Only one of them decides, so the service takes the place of a connection's model.
      if (use !== "off" && setup.choices.decision) await api("PUT", "/jobs", { choices: { decision: null }, allow_client_files: [] });
      await load();
      close();
    }));
    open("Your own decision service", [form]);
  }

  function renderJobs() {
    jobsCard.hidden = !setup.connections.length && !Object.keys(setup.choices).length && !setup.waiting.length;
    var older = root.querySelector("[data-ai-older]");
    older.hidden = !setup.older;
    older.textContent = "Until you choose a model for Everyday work, your earlier settings still decide: " + setup.older + ".";
    var main = root.querySelector("[data-ai-jobs]");
    var more = root.querySelector("[data-ai-more-jobs]");
    main.replaceChildren();
    more.replaceChildren();
    var checks = el("div", {});
    setup.jobs.forEach(function (job) {
      (mainJobs.indexOf(job.id) !== -1 ? main : /^check_/.test(job.id) ? checks : more).append(jobRow(job));
    });
    more.append(el("details", {}, [el("summary", { text: "Second opinions, job by job" }), checks]));
  }

  function modelOf(choice) {
    var c = setup.connections.find(function (x) { return x.id === choice.connection_id; });
    return c && c.models.find(function (x) { return x.id === choice.model; });
  }

  function describe(choice) {
    var c = setup.connections.find(function (x) { return x.id === choice.connection_id; });
    var m = modelOf(choice);
    return (c ? c.name : choice.connection_id) + " · " + (m ? m.name : choice.model);
  }

  function jobRow(job) {
    var choice = setup.choices[job.id];
    var waits = setup.waiting.indexOf(job.id) !== -1;
    var follows = !waits && job.follows && setup.choices[job.follows];
    var from = choice && setup.connections.find(function (x) { return x.id === choice.connection_id; });
    var lost = waits ? "Waits for a model: you removed the connection it used." :
      from && !from.models.some(function (m) { return m.id === choice.model; }) ? from.name + " no longer offers this model. Choose another." : "";
    var pick = el("div", { "class": "ai-job-pick" });
    var followed = job.follows && setup.jobs.find(function (x) { return x.id === job.follows; }).name;
    var row = el("div", { "class": "ai-job", "data-job": job.id }, [
      el("div", {}, [el("h3", { text: starting && job.id === "everyday" ? "The model Pasu uses" : job.name }), el("p", { "class": "ai-sub", text: starting && job.id === "everyday" ? "For everything, until you pick others on the admin page." : job.about })]), pick,
      lost ? el("p", { "class": "ai-problem", text: lost }) : null,
      job.id === "voice" ? voiceHelp(from) : job.id === "speech" ? speechHelp() : job.id === "decision" ? decisionHelp(choice) : makes(job) ? makerHelp(job) : null
    ]);
    var picker = window.PasuPicker.create({
      mount: pick, label: "Model for " + job.name,
      empty: follows || /^check_/.test(job.id) ? "Same as " + followed : "Choose a model",
      loading: "Loading models…",
      none: makes(job) ? "No connection here makes these yet." : job.id === "voice" ? "No connection here can type what you say yet. An OpenAI API key can." : hears(job) ? "No connection here can take recordings yet." : "Connect a provider first.",
      lead: decides(job) ? "Made for decisions" : "",
      rest: decides(job) ? "Other text models" : "",
      load: function () { return options(job); },
      onChange: function (sel) {
        if (sel) save(job, { connection_id: sel.connection_id, model: sel.model, effort: sel.effort || "" });
      }
    });
    if (waits && job.follows && setup.choices[job.follows]) {
      pick.append(button("Use " + followed + "'s", function () { save(job, null); }));
    }
    if (choice) {
      picker.setSavedSelection({ connection_id: choice.connection_id, connection_revision: 1, model: choice.model, effort: choice.effort }, options(job));
      if (job.id !== "everyday") pick.append(button(job.follows ? "Use " + followed + "'s" : "Clear", function () { save(job, null); }));
    } else if (follows) {
      pick.append(el("span", { "class": "ai-sub", text: describe(follows) }));
    }
    return row;
  }

  function save(job, choice) {
    var c = choice && setup.connections.find(function (x) { return x.id === choice.connection_id; });
    if (c && job.client_files && !c.client_files) {
      var line = errorLine();
      var go = button("Allow and use it", null, true);
      go.addEventListener("click", busy(go, line.show, async function () {
        await put(job, choice, [c.id]);
        undo = false;
        close();
      }));
      undo = true;
      open("Let " + c.name + " read client files?", [
        el("p", { text: job.name + " reads client files. Using " + c.name + " for it sends them to that provider." }),
        c.card === "gemini" && c.how === "API key" ? el("p", { text: "Allow this only if the key is from a paid Gemini plan. Google uses what the free plan sends to improve its products." }) : null,
        line.node, el("div", { "class": "ai-actions" }, [go, button("Cancel", close)])
      ].filter(Boolean));
      return;
    }
    put(job, choice, []).catch(function (e) { jobsState.textContent = e.message; renderJobs(); });
  }

  async function put(job, choice, allow) {
    var choices = {};
    choices[job.id] = choice;
    if (starting && choice) ["chat", "assistant"].forEach(function (id) { if (!setup.choices[id]) choices[id] = choice; });
    if (job.id === "decision") answer = "";
    await api("PUT", "/jobs", { choices: choices, allow_client_files: allow });
    await load();
    jobsState.textContent = "Saved: " + job.name + (choice ? " uses " + describe(choice) + "." : " has no model of its own now.");
  }

  load().catch(function (e) { say(e.message); });
})();
