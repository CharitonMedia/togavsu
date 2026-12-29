// The administrator's settings for bots: how many jobs, how long, whether they learn, and the
// steps that the firm wrote down for them.
(function () {
  "use strict";
  var panel = document.querySelector("[data-bots-admin-panel]");
  if (!panel) return;
  var csrf = (document.querySelector('meta[name="csrf-token"]') || {}).content || "";

  async function api(method, path, body) {
    var options = {method: method, credentials: "same-origin", headers: {Accept: "application/json"}};
    if (body !== undefined) {
      options.headers["X-CSRF-Token"] = csrf;
      options.headers["Content-Type"] = "application/json";
      options.body = JSON.stringify(body);
    }
    var res = await fetch("/api/v1/pasu/bots" + path, options);
    var out = await res.json().catch(function () { return null; });
    if (!res.ok) throw new Error((out && (out.message || (out.error && out.error.message))) || "That could not be done.");
    return out;
  }

  async function pages(route, key, mark) {
    var rows = [], cursor = "";
    for (;;) {
      var page = (await api("GET", route + (cursor ? "&cursor=" + encodeURIComponent(cursor) : "")))[key] || [];
      if (!page.length) return rows;
      rows.push.apply(rows, page);
      var next = page[page.length - 1][mark];
      if (!next || next === cursor) return rows;
      cursor = next;
    }
  }

  // ---------------------------------------------------------------- limits

  var now = panel.querySelector("[data-bots-now]");
  var limits = panel.querySelector("[data-bots-limits]");
  var said = limits.querySelector("output");
  var policy = null;
  var numbers = ["max_concurrent_jobs", "max_run_seconds", "max_tokens_per_run", "memory_warn_mb", "memory_budget_mb", "vram_budget_mb"];

  function some(n, one, more) { return n + " " + (n === 1 ? one : more); }

  async function load() {
    try {
      var rt = await api("GET", "/runtime");
      var c = rt.counts || {}, used = Math.round(((rt.footprint || {}).heap_alloc_bytes || 0) / (1024 * 1024));
      policy = rt.policy || {};
      now.textContent = some(c.active_bots || 0, "bot", "bots") + " ready" + (c.disabled_bots ? ", " + c.disabled_bots + " paused" : "") + (c.archived_bots ? ", " + c.archived_bots + " archived" : "") + ". " +
        some(c.active_runs || 0, "job", "jobs") + " running, " + (c.queued_runs || 0) + " waiting. Togavsu uses " + used + " MB of memory. A bot with nothing to do uses none." +
        (rt.warnings && rt.warnings.length ? " " + rt.warnings.join(" ") : "");
      numbers.forEach(function (name) { limits.elements[name].value = policy[name]; });
      limits.elements.skill_learning.value = policy.skill_learning || "automatic";
      limits.elements.allow_background.checked = !!policy.allow_background;
    } catch (e) {
      now.textContent = e.message;
      limits.querySelector("button").disabled = true; // saving would write over what isn't shown
    }
  }

  limits.addEventListener("submit", async function (e) {
    e.preventDefault();
    if (!policy) return;
    var body = {
      expected_version: policy.version, max_cpu_percent: policy.max_cpu_percent, max_personal_bots_warning: policy.max_personal_bots_warning,
      allowed_tools: policy.allowed_tools, allowed_scopes: policy.allowed_scopes,
      skill_learning: limits.elements.skill_learning.value, allow_background: limits.elements.allow_background.checked
    };
    numbers.forEach(function (name) { body[name] = Number(limits.elements[name].value); });
    try {
      policy = await api("PUT", "/policy", body);
      said.textContent = "Saved.";
      await load();
    } catch (err) { said.textContent = err.message; }
  });

  // ---------------------------------------------------------------- steps

  var card = document.querySelector("[data-bot-skills]");
  var editor = card.querySelector("[data-skill-form]");
  var f = editor.elements;
  var told = editor.querySelector("output");
  var list = editor.querySelector("[data-skill-bots]");
  var skills = new Map();
  var bots = [];

  function busy(on) { editor.querySelectorAll("button, input, textarea, select").forEach(function (field) { field.disabled = on; }); }

  function show() {
    var doc = skills.get(f.library.value);
    f.slug.value = doc ? doc.path.split("/")[1] : "";
    f.slug.readOnly = !!doc;
    f.markdown.value = doc ? doc.content : "";
    f.upload.value = "";
    var ids = new Set(doc && doc.skill_bot_ids || []);
    list.replaceChildren();
    bots.forEach(function (b) {
      var label = document.createElement("label");
      var check = document.createElement("input");
      check.type = "checkbox";
      check.value = b.id;
      check.checked = ids.delete(b.id);
      label.append(check, " " + b.name + (b.kind === "firm" ? "" : ", yours") +
        ((b.effective_read_namespaces || []).includes("firm") ? "" : " (can't read the firm's notes now)"));
      list.appendChild(label);
    });
    f.extra.value = Array.from(ids).join("\n");
  }

  function name(doc) { return doc.path.split("/")[1] + " · " + some((doc.skill_bot_ids || []).length, "bot", "bots"); }

  async function loadSteps() {
    busy(true);
    try {
      var got = await Promise.all([pages("/icm?namespace=firm", "documents", "path"), pages("?include_archived=false", "bots", "id")]);
      bots = got[1];
      skills.clear();
      f.library.replaceChildren(new Option("New", ""));
      got[0].forEach(function (doc) {
        if (!/^skills\/[a-z0-9][a-z0-9_-]*\/SKILL\.md$/.test(doc.path)) return;
        skills.set(doc.path, doc);
        f.library.add(new Option(name(doc), doc.path));
      });
      show();
    } catch (e) { told.textContent = e.message; }
    busy(false);
  }

  f.library.addEventListener("change", function () { told.textContent = ""; show(); });
  f.upload.addEventListener("change", async function () {
    var file = f.upload.files[0];
    if (!file) return;
    var text = file.size > 128000 ? "" : await file.text();
    if (f.upload.files[0] !== file) return;
    if (file.name !== "SKILL.md" || !text || Array.from(text).length > 32000) {
      told.textContent = "Pick a file named SKILL.md with up to 32,000 characters.";
      return;
    }
    f.markdown.value = text;
    told.textContent = "Read it over before you save it.";
  });
  editor.addEventListener("submit", async function (e) {
    e.preventDefault();
    var doc = skills.get(f.library.value);
    var path = "skills/" + f.slug.value + "/SKILL.md";
    var ids = f.extra.value.trim().split(/\s+/).filter(Boolean);
    list.querySelectorAll("input:checked").forEach(function (c) { ids.push(c.value); });
    var body = {namespace: "firm", path: path, content: f.markdown.value, expected_version: doc ? doc.version : 0, skill_bot_ids: ids};
    busy(true);
    try {
      var saved = await api("PUT", "/icm", body);
      skills.set(path, saved);
      var of = Array.from(f.library.options).find(function (o) { return o.value === path; });
      if (!of) { of = new Option("", path); f.library.add(of); }
      of.text = name(saved);
      f.library.value = path;
      show();
      told.textContent = "Saved. " + (ids.length ? some(ids.length, "bot follows", "bots follow") + " it." : "No bot follows it.");
    } catch (err) { told.textContent = err.message; }
    busy(false);
  });

  load();
  loadSteps();
})();
