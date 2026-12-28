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
  var mainJobs = ["everyday", "check", "backup", "chat", "assistant", "speech"];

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
    say(list.length ? "" : "Nothing is connected yet. Sign in to a provider, or use a key.");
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
    function again() {
      if (c.signed_in) signIn(setup.cards.find(function (x) { return x.sign_in === c.card; }));
      else keyDialog(cardOf(c.card), c);
    }
    var fix = c.signed_in ? "Sign in again" : "New key";
    var refresh = button("Refresh models");
    refresh.addEventListener("click", busy(refresh, show, async function () {
      await api("POST", "/connections/" + encodeURIComponent(c.id) + "/refresh");
      await load();
    }));
    var menu = el("details", { "class": "menu ai-menu" }, [
      el("summary", { "class": "button", "aria-label": "Manage " + c.name, text: "Manage" }),
      el("div", { "class": "panel" }, [
        refresh, button(fix, again), button("Rename", function () { renameDialog(c); }), button("Disconnect", function () { disconnectDialog(c); })
      ])
    ]);
    menu.addEventListener("focusout", function (e) { if (e.relatedTarget && !menu.contains(e.relatedTarget)) menu.open = false; });
    menu.addEventListener("keydown", function (e) { if (e.key === "Escape") { menu.open = false; menu.firstChild.focus(); } });
    var actions = el("div", { "class": "ai-actions" }, [c.problem ? button(fix, again, true) : null, menu]);
    return el("li", { "data-connection": c.id }, [
      el("div", {}, [
        el("div", { "class": "ai-name", text: c.name }),
        el("p", { "class": "ai-sub", text: [c.how, count(c.models.length), c.jobs.length ? "Does: " + c.jobs.join(", ") : ""].filter(Boolean).join(" · ") })
      ]),
      actions, note, filesChoice(c, show)
    ]);
  }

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

  function cardOf(id) { return setup.cards.find(function (c) { return c.id === id; }) || setup.cards.find(function (c) { return c.id === "other"; }); }

  function card(c) {
    var actions = el("div", { "class": "ai-actions" });
    if (c.import) actions.append(button("Bring in my setup", function () { importDialog(); }, true));
    if (c.sign_in) actions.append(button("Sign in", function () { signIn(c); }, !c.import));
    if (c.key || c.address) actions.append(button(c.key ? "Use a key" : "Add", function () { keyDialog(c); }, !c.sign_in && !c.import));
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
    var first = dialogBody.querySelector("input, textarea, a.button, button");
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
    if (flow) {
      api("DELETE", "/sign-ins/" + encodeURIComponent(flow)).catch(function () {});
      flow = null;
    }
  });

  function errorLine() {
    var line = el("p", { "class": "ai-error", role: "alert", hidden: true });
    return { node: line, show: function (text) { line.textContent = text; line.hidden = !text; } };
  }

  // connected ends every way of connecting: what is ready, and the one choice to make.
  async function connected(name, id) {
    await load();
    var c = setup.connections.find(function (x) { return x.id === id; });
    var line = errorLine();
    open(name + " is connected", [
      el("p", { text: c ? count(c.models.length) + (c.models.length === 1 ? " is ready." : " are ready.") + " Choose what each one does under Which model does what." : "It is ready." }),
      c ? filesChoice(c, line.show) : null, line.node,
      el("div", { "class": "ai-actions" }, [button("Done", close, true)])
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
        if (existing) { close(); await load(); } else await connected(name.value.trim() || c.name, out.connection_id);
      } finally { go.textContent = existing ? "Save key" : "Connect"; }
    }));
    open(existing ? "New key for " + existing.name : "Connect " + c.name, [form]);
  }

  function renameDialog(c) {
    var line = errorLine();
    var name = el("input", { name: "name", type: "text", autocomplete: "off", maxlength: "60", value: c.name });
    var go = el("button", { type: "submit", "class": "primary", text: "Save" });
    var form = el("form", { novalidate: true }, [el("label", {}, ["Name", name]), line.node, el("div", { "class": "ai-actions" }, [go, button("Cancel", close)])]);
    form.addEventListener("submit", busy(go, line.show, async function () {
      await api("PATCH", "/connections/" + encodeURIComponent(c.id), { name: name.value.trim() });
      close();
      await load();
    }));
    open("Rename " + c.name, [form]);
  }

  function disconnectDialog(c) {
    var line = errorLine();
    var doing = setup.jobs.filter(function (job) { return setup.choices[job.id] && setup.choices[job.id].connection_id === c.id; });
    var go = button("Disconnect", null, true);
    go.addEventListener("click", busy(go, line.show, async function () {
      if (doing.length) {
        // Work with client files has no place to go once Everyday work has no model.
        var everyday = doing.some(function (job) { return job.id === "everyday"; });
        var cleared = {};
        setup.jobs.forEach(function (job) { if (doing.indexOf(job) !== -1 || (everyday && job.client_files)) cleared[job.id] = null; });
        await api("PUT", "/jobs", { choices: cleared });
      }
      try { await api("DELETE", "/connections/" + encodeURIComponent(c.id)); } finally { await load(); }
      close();
    }));
    open("Disconnect " + c.name + "?", [
      el("p", { text: c.signed_in ? "Togavsu signs out of this account and stops using its models." : "Togavsu deletes the saved key and stops using its models." }),
      doing.length ? el("p", { text: "It still does: " + c.jobs.join(", ") + ". " + (doing.some(function (job) { return job.id === "everyday"; }) ? "Until you choose another model, your earlier AI settings decide again, or the work waits." : "These wait until you choose another model.") }) : null,
      line.node, el("div", { "class": "ai-actions" }, [go, button("Cancel", close)])
    ].filter(Boolean));
  }

  function importDialog() {
    var line = errorLine();
    var file = el("input", { type: "file", accept: ".json,.jsonc,application/json" });
    var text = el("textarea", { rows: "6", spellcheck: "false" });
    var go = el("button", { type: "submit", "class": "primary", text: "Bring it in" });
    file.addEventListener("change", async function () { if (file.files[0]) text.value = await file.files[0].text(); });
    var form = el("form", { novalidate: true }, [
      el("p", { text: "Choose OpenCode's settings file from the computer that runs it. Every model server in it comes in, local ones too." }),
      el("p", { "class": "ai-sub" }, ["It is ", el("code", { text: "opencode.jsonc" }), " (or .json), in the folder ", el("code", { text: ".config/opencode" }), " of your user folder."]),
      el("label", {}, ["Settings file", file]), el("label", {}, ["Or paste what is in it", text]), line.node,
      el("div", { "class": "ai-actions" }, [go, button("Cancel", close)])
    ]);
    form.addEventListener("submit", busy(go, line.show, async function () {
      if (!text.value.trim()) throw new Error("Choose the file, or paste what is in it.");
      go.textContent = "Checking each server…";
      try {
        var out = await api("POST", "/opencode", { settings: text.value });
        await load();
        open("Your OpenCode setup", [
          el("ul", {}, out.results.map(function (r) {
            var c = setup.connections.find(function (x) { return x.id === r.connection_id; });
            return el("li", { text: (c ? c.name + ": " + count(c.models.length) + "." : r.name + ": not added.") + (r.note ? " " + r.note : "") });
          })),
          el("div", { "class": "ai-actions" }, [button("Done", close, true)])
        ]);
      } finally { go.textContent = "Bring it in"; }
    }));
    open("Bring in your OpenCode setup", [form]);
  }

  // ----------------------------------------------------------------- sign-in

  async function signIn(c) {
    open("Sign in to " + c.name, [el("p", { role: "status", text: "Starting…" })]);
    try {
      var started = await api("POST", "/sign-ins", { service: c.sign_in });
      if (!dialog.open) { api("DELETE", "/sign-ins/" + encodeURIComponent(started.id)).catch(function () {}); return; }
      flow = started.id;
      watch(c, started, "");
    } catch (e) { failed(c, e.message); }
  }

  function failed(c, message) {
    flow = null;
    var line = errorLine();
    line.show(message || "The sign-in did not finish.");
    open("Sign in to " + c.name, [line.node, el("div", { "class": "ai-actions" }, [button("Start again", function () { signIn(c); }, true), button("Close", close)])]);
  }

  function watch(c, f, shown) {
    if (flow !== f.id) return;
    if (f.phase === "succeeded") { flow = null; connected(c.name, f.connection_id); return; }
    if (["failed", "expired", "cancelled"].indexOf(f.phase) !== -1) { failed(c, f.message); return; }
    if (f.phase !== shown) {
      if (f.phase === "waiting") waiting(c, f);
      else open("Sign in to " + c.name, [
        el("p", { role: "status", text: f.phase === "verifying" ? "Checking the sign-in and reading your models…" : "Starting. The first time, Togavsu downloads the sign-in program, which can take a minute or two." }),
        el("div", { "class": "ai-actions" }, [button("Cancel", close)])
      ]);
    }
    setTimeout(async function () {
      if (flow !== f.id) return;
      try { watch(c, await api("GET", "/sign-ins/" + encodeURIComponent(f.id)), f.phase); }
      catch (e) { if (flow === f.id) failed(c, e.message); }
    }, 1500);
  }

  function waiting(c, f) {
    var line = errorLine();
    var steps = el("ol", {}, [
      el("li", {}, [el("a", { "class": "button primary", href: f.url, target: "_blank", rel: "noopener noreferrer", text: "Open " + c.name + "'s sign-in page" })])
    ]);
    if (f.code) {
      var copy = button("Copy", async function () {
        try { await navigator.clipboard.writeText(f.code); copy.textContent = "Copied"; } catch (e) { copy.textContent = "Select it and copy"; }
      });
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
    open("Sign in to " + c.name, [steps, el("div", { "class": "ai-actions" }, [button("Cancel", close)])]);
  }

  // -------------------------------------------------------------------- jobs

  function speech(id) { return /whisper|transcribe|speech|voxtral|parakeet|canary/i.test(id); }
  function other(id) { return /embed|tts|dall-e|image|imagen|veo|sora|moderation|realtime|rerank|guard/i.test(id); }

  function options(job) {
    var out = [];
    setup.connections.forEach(function (c) {
      if (job.id === "speech" && c.signed_in) return;
      c.models.forEach(function (m) {
        // A server with one model may give it any name, so nothing is hidden there.
        var fits = c.card === "local" || (job.id === "speech" ? speech(m.id) : !speech(m.id) && !other(m.id));
        if (fits) out.push({ connection_id: c.id, connection_revision: 1, connection_name: c.name, model: m.id, model_name: m.name, efforts: m.efforts, availability: "available" });
      });
    });
    return out;
  }

  function renderJobs() {
    jobsCard.hidden = !setup.connections.length && !Object.keys(setup.choices).length;
    var older = root.querySelector("[data-ai-older]");
    older.hidden = !!setup.choices.everyday || !setup.older;
    older.textContent = "Until you choose a model for Everyday work, your earlier settings still decide: " + setup.older + ".";
    var main = root.querySelector("[data-ai-jobs]");
    var more = root.querySelector("[data-ai-more-jobs]");
    main.replaceChildren();
    more.replaceChildren();
    setup.jobs.forEach(function (job) { (mainJobs.indexOf(job.id) !== -1 ? main : more).append(jobRow(job)); });
  }

  function describe(choice) {
    var c = setup.connections.find(function (x) { return x.id === choice.connection_id; });
    var m = c && c.models.find(function (x) { return x.id === choice.model; });
    return (c ? c.name : choice.connection_id) + " · " + (m ? m.name : choice.model);
  }

  function jobRow(job) {
    var choice = setup.choices[job.id];
    var follows = job.follows && setup.choices[job.follows];
    var pick = el("div", { "class": "ai-job-pick" });
    var row = el("div", { "class": "ai-job", "data-job": job.id }, [
      el("div", {}, [el("h3", { text: job.name }), el("p", { "class": "ai-sub", text: job.about })]), pick
    ]);
    var picker = window.PasuPicker.create({
      mount: pick, label: "Model for " + job.name,
      empty: follows ? "Same as Everyday work" : "Choose a model",
      loading: "Loading models…",
      none: job.id === "speech" ? "No connection offers a speech model. Add one with a key, or your own server." : "Connect a provider first.",
      load: function () { return options(job); },
      onChange: function (sel) {
        if (sel) save(job, { connection_id: sel.connection_id, model: sel.model, effort: sel.effort || "" });
      }
    });
    if (choice) {
      picker.setSavedSelection({ connection_id: choice.connection_id, connection_revision: 1, model: choice.model, effort: choice.effort }, options(job));
      if (job.id !== "everyday") pick.append(button(job.follows ? "Use Everyday work's" : "Clear", function () { save(job, null); }));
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
        line.node, el("div", { "class": "ai-actions" }, [go, button("Cancel", close)])
      ]);
      return;
    }
    put(job, choice, []).catch(function (e) { jobsState.textContent = e.message; renderJobs(); });
  }

  async function put(job, choice, allow) {
    var choices = {};
    choices[job.id] = choice;
    await api("PUT", "/jobs", { choices: choices, allow_client_files: allow });
    await load();
    jobsState.textContent = "Saved: " + job.name + (choice ? " uses " + describe(choice) + "." : " has no model of its own now.");
  }

  load().catch(function (e) { say(e.message); });
})();
