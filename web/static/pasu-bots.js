// Pasu assistant and worker workspace (PASU-07).
// Reuses #363's shared Model·Effort picker (pasu-picker.js) directly in the
// compact bot header with zero chat-specific runtime dependency.
//
// Behaviour guarantees (P07-04):
// - Changing Model or Effort saves only the caller's next-turn preference
//   (PUT /api/v1/pasu/bots/{id}/selection), never altering admin defaults,
//   published profiles, grants, budgets, or queued/running work.
// - Unavailable or revoked saved choices stay visible and blocked: unsent
//   input is preserved, Run is disabled, no inference or enqueue happens,
//   and no fallback model is ever substituted.
(function () {
  "use strict";
  var root = document.querySelector("[data-pasu-bots]");
  if (!root) return;
  var csrf = (document.querySelector('meta[name="csrf-token"]') || {}).content || "";
  var base = "/api/v1/pasu/bots";
  var isAdmin = root.dataset.botsAdmin === "true";

  var noticeEl = root.querySelector("[data-bots-notice]");
  var runtimeEl = root.querySelector("[data-bots-runtime]");
  var listEl = root.querySelector("[data-bots-list]");
  var showArchivedEl = root.querySelector("[data-bots-show-archived]");
  var refreshBtn = root.querySelector("[data-bots-refresh]");
  var createForm = root.querySelector("[data-bots-create-form]");
  var policyForm = root.querySelector("[data-bots-policy-form]");
  var detailEl = root.querySelector("[data-bot-detail]");
  var nameEl = root.querySelector("[data-bot-name]");
  var metaEl = root.querySelector("[data-bot-meta]");
  var pickerMount = root.querySelector("[data-bot-picker]");
  var toggleEnabledBtn = root.querySelector("[data-bot-toggle-enabled]");
  var archiveBtn = root.querySelector("[data-bot-archive]");
  var blockedEl = root.querySelector("[data-bot-blocked]");
  var runForm = root.querySelector("[data-bot-run-form]");
  var runMatterEl = root.querySelector("[data-bot-run-matter]");
  var runInputEl = root.querySelector("[data-bot-run-input]");
  var runActionEl = root.querySelector("[data-bot-run-action]");
  var runNamespaceEl = root.querySelector("[data-bot-run-namespace]");
  var runActionPathEl = root.querySelector("[data-bot-run-action-path]");
  var effectiveEl = root.querySelector("[data-bot-effective]");
  var runSubmitBtn = root.querySelector("[data-bot-run-submit]");
  var runsListEl = root.querySelector("[data-bot-runs]");
  var runsEmptyEl = root.querySelector("[data-bot-runs-empty]");
  var icmForm = root.querySelector("[data-bot-icm-form]");
  var icmNsEl = root.querySelector("[data-bot-icm-ns]");
  var icmListEl = root.querySelector("[data-bot-icm-list]");

  var me = null;
  var bots = [];
  var currentBot = null;
  var policyVersion = 1;
  var loadedPolicy = null;
  var picker = null;
  var pollTimer = null;
  var openSeq = 0;

  async function api(method, path, body, apiBase) {
    var options = {method: method, credentials: "same-origin", headers: {Accept: "application/json"}};
    if (method !== "GET" && method !== "HEAD" && method !== "OPTIONS") {
      options.headers["X-CSRF-Token"] = csrf;
    }
    if (body !== undefined) {
      options.headers["Content-Type"] = "application/json";
      options.body = JSON.stringify(body);
    }
    var res = await fetch((apiBase || base) + path, options);
    var out = await res.json().catch(function () { return null; });
    if (!res.ok) {
      var err = new Error((out && (out.message || (out.error && out.error.message))) || "The request could not be completed.");
      err.status = res.status;
      throw err;
    }
    return out;
  }

  function notice(msg) {
    noticeEl.textContent = msg || "";
    noticeEl.hidden = !msg;
  }

  function showBlocked(msg) {
    blockedEl.textContent = msg || "";
    blockedEl.hidden = !msg;
    updateRunButton();
  }

  function isSelectionBlocked() {
    var sel = picker ? picker.getSelection() : null;
    return !!(sel && sel.blocked) || !blockedEl.hidden;
  }

  function updateRunButton() {
    var sel = picker ? picker.getSelection() : null;
    var unusable = !currentBot || currentBot.archived || !currentBot.enabled;
    var selBlocked = isSelectionBlocked();
    runSubmitBtn.disabled = unusable || !sel || selBlocked;
    if (runsListEl) {
      runsListEl.querySelectorAll(".pasu-bot-resume-btn").forEach(function (btn) {
        btn.disabled = unusable || selBlocked;
      });
    }
  }

  function fmtTime(value) {
    var d = new Date(value);
    var zone = document.documentElement.getAttribute("data-time-zone") || undefined; // the firm's
    return Number.isFinite(d.getTime()) ? d.toLocaleString([], {timeZone: zone}) : value;
  }

  async function loadModels() {
    var params = [];
    if (currentBot && currentBot.id) params.push("bot_id=" + encodeURIComponent(currentBot.id));
    var matterId = runMatterEl ? runMatterEl.value : "";
    if (matterId) params.push("matter_id=" + encodeURIComponent(matterId));
    var q = params.length ? "?" + params.join("&") : "";
    var cursor = "";
    var models = [];
    do {
      var page = await api("GET", "/models" + q + (cursor ? (q ? "&" : "?") + "cursor=" + encodeURIComponent(cursor) : ""));
      models = models.concat(page.models || []);
      var next = (page.page && page.page.next_cursor) || "";
      if (next && next === cursor) throw new Error("The model list did not advance.");
      cursor = next;
    } while (cursor);
    return models;
  }

  async function loadRuntime() {
    try {
      var rt = await api("GET", "/runtime");
      var c = rt.counts || {};
      var fp = rt.footprint || {};
      var pol = rt.policy || {};
      loadedPolicy = pol;
      policyVersion = pol.version || 1;
      var heapMB = Math.round((fp.heap_alloc_bytes || 0) / (1024 * 1024));
      var parts = [
        "Identities: " + (c.active_bots || 0) + " active, " + (c.disabled_bots || 0) + " disabled, " + (c.published_bots || 0) + " published, " + (c.archived_bots || 0) + " archived",
        "Queue: " + (c.active_runs || 0) + "/" + (pol.max_concurrent_jobs || 2) + " active · " + (c.queued_runs || 0) + " queued",
        "Heap: " + heapMB + " MiB · idle per-bot workers: 0"
      ];
      if (rt.warnings && rt.warnings.length) parts.push("Warning: " + rt.warnings.join(" "));
      runtimeEl.textContent = parts.join(" · ");
      if (policyForm && pol.version) {
        policyForm.elements.max_concurrent_jobs.value = pol.max_concurrent_jobs;
        policyForm.elements.memory_warn_mb.value = pol.memory_warn_mb;
        policyForm.elements.memory_budget_mb.value = pol.memory_budget_mb;
        policyForm.elements.vram_budget_mb.value = pol.vram_budget_mb;
        policyForm.elements.max_tokens_per_run.value = pol.max_tokens_per_run;
        policyForm.elements.max_run_seconds.value = pol.max_run_seconds;
        policyForm.elements.skill_learning.value = pol.skill_learning || "automatic";
        policyForm.elements.allow_background.checked = !!pol.allow_background;
      }
    } catch (e) {
      notice(e.message);
    }
  }

  function renderBotList() {
    listEl.replaceChildren();
    bots.forEach(function (b) {
      var li = document.createElement("li");
      var btn = document.createElement("button");
      btn.type = "button";
      btn.dataset.botId = b.id;
      if (currentBot && currentBot.id === b.id) btn.setAttribute("aria-current", "true");
      var tags = [b.kind === "firm" ? "Firm worker" : (b.is_default ? "Default assistant" : "Personal")];
      if (b.archived) tags.push("archived");
      else {
        if (b.kind === "firm") tags.push(b.published ? "published" : "draft");
        if (!b.enabled) tags.push("disabled");
      }
      btn.textContent = b.name + " · " + tags.join(" · ");
      btn.addEventListener("click", function () { openBot(b.id); });
      li.appendChild(btn);
      listEl.appendChild(li);
    });
  }

  async function loadBots(keepSelection) {
    try {
      var q = showArchivedEl && showArchivedEl.checked ? "?include_archived=true" : "";
      var out = await api("GET", q);
      bots = out.bots || [];
      renderBotList();
      if (!keepSelection && bots.length && !currentBot) {
        await openBot(bots[0].id);
      } else if (keepSelection && currentBot) {
        var stillThere = bots.find(function (b) { return b.id === currentBot.id; });
        if (stillThere) {
          currentBot = stillThere;
          renderBotHeader();
        }
      }
    } catch (e) {
      notice(e.message);
    }
  }

  function canEditCurrent() {
    if (!currentBot) return false;
    if (currentBot.kind === "firm") return isAdmin;
    return !me || currentBot.owner_id === me.id;
  }

  function renderBotHeader() {
    if (!currentBot) return;
    nameEl.textContent = currentBot.name;
    var parts = [currentBot.kind === "firm" ? "Firm worker" : "Personal assistant"];
    if (currentBot.role) parts.push(currentBot.role);
    if (currentBot.archived) parts.push("Archived (history preserved)");
    else if (!currentBot.enabled) parts.push("Disabled");
    else parts.push("Active");
    parts.push("tools: " + (currentBot.allowed_tools || []).join(", "));
    parts.push("Bot ID " + currentBot.id);
    metaEl.textContent = parts.join(" · ");
    renderEffective();
    var editable = canEditCurrent();
    toggleEnabledBtn.hidden = !editable || currentBot.archived;
    toggleEnabledBtn.textContent = currentBot.enabled ? "Disable" : "Enable";
    archiveBtn.hidden = !editable || currentBot.archived;
    updateRunButton();
  }

  function renderEffective() {
    if (!effectiveEl || !currentBot) return;
    var tools = currentBot.effective_tools || [];
    var read = currentBot.effective_read_namespaces || [];
    var write = currentBot.effective_write_namespaces || [];
    effectiveEl.textContent = "Effective tools: " + (tools.join(", ") || "none") +
      " · read: " + (read.join(", ") || "none") +
      " · write: " + (write.join(", ") || "none") +
      " · writes still need human approval";
    if (!runNamespaceEl) return;
    var selected = runNamespaceEl.value;
    runNamespaceEl.replaceChildren(new Option("Choose an allowed namespace", ""));
    write.forEach(function (ns) {
      runNamespaceEl.add(new Option(ns, ns));
    });
    if (write.indexOf(selected) >= 0) runNamespaceEl.value = selected;
    else if (write.length === 1) runNamespaceEl.value = write[0];
    var writeOption = runActionEl ? runActionEl.querySelector('option[value="icm_write"]') : null;
    if (writeOption) writeOption.disabled = write.length === 0;
    if (runActionEl && write.length === 0) runActionEl.value = "";
  }

  async function hydrateSelection(bot, seq) {
    picker.reset();
    showBlocked("");
    var sel = bot.selection || null;
    if (!sel || !sel.connection_id || !sel.model) {
      updateRunButton();
      return;
    }
    if (seq !== openSeq || !currentBot || currentBot.id !== bot.id) return;
    // Hydrate from server-computed stored metadata only; provider catalog
    // refresh is reserved strictly for opening the Model·Effort picker (P05-02).
    picker.setSavedSelection(sel, null);
    var reason = picker.blockedReason();
    if (sel.blocked) {
      showBlocked((reason || "The saved model or effort choice is unavailable at the revision it was saved with.") + " Unsent input is kept.");
    } else if (reason) {
      showBlocked(reason + " Unsent input is kept.");
    }
    updateRunButton();
  }

  async function openBot(id) {
    var seq = ++openSeq;
    try {
      var bot = await api("GET", "/" + encodeURIComponent(id));
      if (seq !== openSeq) return;
      currentBot = bot;
      if (learned && learned.open) loadLearning();
      detailEl.hidden = false;
      renderBotList();
      renderBotHeader();
      await hydrateSelection(bot, seq);
      if (seq !== openSeq) return;
      await Promise.all([loadRuns(), loadICM()]);
    } catch (e) {
      if (seq === openSeq) notice(e.message);
    }
  }

  function renderRunCard(r) {
    var li = document.createElement("li");
    li.className = "pasu-bots-run-card";
    var head = document.createElement("p");
    head.innerHTML = "";
    var strong = document.createElement("strong");
    strong.textContent = r.state.toUpperCase();
    head.appendChild(strong);
    head.appendChild(document.createTextNode(" · " + fmtTime(r.created_at) + " · source: " + r.initiator_source));
    li.appendChild(head);

    var route = document.createElement("p");
    route.className = "muted";
    var rParts = ["route: " + r.connection_id + " rev " + r.connection_revision + " · " + r.model];
    if (r.effort) rParts.push("effort " + r.effort);
    if (r.provider) rParts.push("provider " + r.provider);
    if (r.marker) rParts.push("marker " + r.marker);
    rParts.push("checkpoints: " + (r.checkpoints || []).length);
    route.textContent = rParts.join(" · ");
    li.appendChild(route);

    var inputP = document.createElement("p");
    inputP.textContent = "Input: " + r.input;
    li.appendChild(inputP);

    if (r.output) {
      var outP = document.createElement("p");
      outP.textContent = "Output: " + r.output;
      li.appendChild(outP);
    }
    if (r.error) {
      var errP = document.createElement("p");
      errP.className = "muted";
      errP.textContent = "Error: " + r.error;
      li.appendChild(errP);
    }
    if (r.pending_approval && r.pending_approval.status === "pending") {
      var apP = document.createElement("p");
      apP.textContent = "Approval needed: " + r.pending_approval.summary;
      li.appendChild(apP);
    }

    var actions = document.createElement("div");
    actions.className = "pasu-bots-run-actions";
    if (r.state === "queued" || r.state === "running" || r.state === "awaiting_approval") {
      var cancelBtn = document.createElement("button");
      cancelBtn.type = "button";
      cancelBtn.textContent = "Cancel";
      cancelBtn.addEventListener("click", async function () {
        try {
          await api("POST", "/runs/" + encodeURIComponent(r.id) + "/cancel");
          await Promise.all([loadRuns(), loadRuntime()]);
        } catch (e) { notice(e.message); }
      });
      actions.appendChild(cancelBtn);
    }
    if (r.state === "awaiting_approval") {
      var approveBtn = document.createElement("button");
      approveBtn.type = "button";
      approveBtn.textContent = "Approve action";
      approveBtn.addEventListener("click", async function () {
        try {
          await api("POST", "/runs/" + encodeURIComponent(r.id) + "/approve", {decision: "approve"});
          notice("Action approved and applied.");
          await Promise.all([loadRuns(), loadICM(), loadRuntime()]);
        } catch (e) { notice(e.message); }
      });
      var denyBtn = document.createElement("button");
      denyBtn.type = "button";
      denyBtn.textContent = "Deny action";
      denyBtn.addEventListener("click", async function () {
        try {
          await api("POST", "/runs/" + encodeURIComponent(r.id) + "/approve", {decision: "deny"});
          notice("Action denied.");
          await Promise.all([loadRuns(), loadRuntime()]);
        } catch (e) { notice(e.message); }
      });
      actions.appendChild(approveBtn);
      actions.appendChild(denyBtn);
    }
    var approvalDenied = r.pending_approval && r.pending_approval.status === "denied";
    var unfinishedCheckpoint = (r.checkpoints || []).some(function (cp) {
      return cp && cp.status === "started";
    });
    var cancelledRun = r.state === "cancelled";
    var recoverable = !approvalDenied && (r.state === "failed" || r.state === "paused" || cancelledRun);
    if (recoverable) {
      var recoverBtn = document.createElement("button");
      recoverBtn.type = "button";
      recoverBtn.className = "pasu-bot-resume-btn";
      var resumeFromCheckpoint = !cancelledRun && unfinishedCheckpoint;
      recoverBtn.textContent = resumeFromCheckpoint ? "Resume from checkpoint" : "Retry run";
      recoverBtn.disabled = !currentBot || currentBot.archived || !currentBot.enabled || isSelectionBlocked();
      recoverBtn.addEventListener("click", async function () {
        try {
          var sel = picker.getSelection();
          if (isSelectionBlocked()) {
            notice(blockedEl.textContent || "Choose an approved model and effort before retrying.");
            return;
          }
          var payload = sel && sel.connection_id && sel.model ? {
            connection_id: sel.connection_id,
            connection_revision: sel.connection_revision,
            model: sel.model,
            effort: sel.effort
          } : {};
          var path = resumeFromCheckpoint ? "/resume" : "/retry";
          await api("POST", "/runs/" + encodeURIComponent(r.id) + path, payload);
          notice(resumeFromCheckpoint ? "Run resumed from checkpoint." : "Run retried.");
          await Promise.all([loadRuns(), loadRuntime()]);
        } catch (e) { notice(e.message); }
      });
      actions.appendChild(recoverBtn);
    }
    if (actions.children.length) li.appendChild(actions);
    return li;
  }

  function scheduleRunPoll(runs) {
    if (pollTimer) { clearInterval(pollTimer); pollTimer = null; }
    var active = runs.some(function (r) { return r.state === "queued" || r.state === "running"; });
    if (!active || !currentBot) return;
    var botId = currentBot.id;
    pollTimer = setInterval(function () {
      if (document.hidden || !currentBot || currentBot.id !== botId) return;
      loadRuns();
      loadRuntime();
    }, 2500);
  }

  async function loadRuns() {
    if (!currentBot) return;
    var botId = currentBot.id;
    try {
      var out = await api("GET", "/runs?bot_id=" + encodeURIComponent(botId));
      if (!currentBot || currentBot.id !== botId) return;
      var runs = out.runs || [];
      runsListEl.replaceChildren();
      runs.forEach(function (r) { runsListEl.appendChild(renderRunCard(r)); });
      runsEmptyEl.hidden = runs.length > 0;
      scheduleRunPoll(runs);
    } catch (e) {
      notice(e.message);
    }
  }

  // Discover versioned firm documents without exposing other users' private bots.
    async function allPages(route, key, cursorKey) {
      var rows = [], cursor = "";
      do {
        var response = await api("GET", route + (cursor ? "&cursor=" + encodeURIComponent(cursor) : ""));
        var page = response[key] || [];
        if (!page.length) break;
        rows.push.apply(rows, page);
        var next = page[page.length - 1][cursorKey];
        if (!next || next === cursor) throw new Error("Library pagination stopped. Refresh and try again.");
        cursor = next;
      } while (true);
      return rows;
    }
  var learned = root.querySelector("[data-learned]");
  var learningSeq = 0;
  async function loadLearning(action, name, version) {
    if (!currentBot || !learned) return;
    var seq = ++learningSeq, id = currentBot.id;
    var items = learned.querySelector("[data-learned-items]");
    var status = learned.querySelector("[data-learned-status]");
    items.replaceChildren();
    status.textContent = "Loading…";
    try {
      var response = action ? await api("PUT", "/icm", {
        namespace: "learned", scope_id: id, path: name, content: action, expected_version: version
      }) : await api("GET", "/icm?namespace=learned&scope_id=" + encodeURIComponent(id));
      if (seq !== learningSeq || currentBot.id !== id) return;
      var state = response.learning;
      status.textContent = "Learning mode: " + (loadedPolicy && loadedPolicy.skill_learning || "automatic") +
        ". " + (state.status || "No review yet.");
      Object.entries(state.skills).forEach(function (entry) {
        var slug = entry[0], skill = entry[1];
        var card = document.createElement("section");
        function line(tag, text) {
          var el = document.createElement(tag);
          el.textContent = text;
          card.appendChild(el);
          return el;
        }
        function button(label, command) {
          var el = line("button", label);
          el.type = "button";
          el.addEventListener("click", function () {
            if (command === "forget" && !window.confirm("Forget this skill and its history?")) return;
            loadLearning(command, slug, state.version);
          });
        }
        line("h4", slug);
        if (skill.text) line("p", skill.text).style.whiteSpace = "pre-wrap";
        if (skill.pending) {
          line("strong", "Proposed change");
          line("p", skill.pending).style.whiteSpace = "pre-wrap";
          button("Approve", "approve");
          button("Reject", "reject");
        }
        if (skill.history && skill.history.length) {
          var versions = line("details", "");
          var summary = document.createElement("summary");
          summary.textContent = "Earlier versions (newest first)";
          versions.appendChild(summary);
          skill.history.forEach(function (text) {
            var old = document.createElement("p");
            old.textContent = text;
            versions.appendChild(old);
          });
          button("Restore previous version", "rollback");
        }
        button("Forget", "forget");
        items.appendChild(card);
      });
      if (!items.children.length) items.textContent = "No learned skills yet.";
    } catch (err) {
      if (seq === learningSeq) status.textContent = err.message;
    }
  }
  if (learned) {
    learned.addEventListener("toggle", function () { if (learned.open) loadLearning(); });
    learned.querySelector("[data-learned-refresh]").addEventListener("click", function () { loadLearning(); });
  }

  var library = root.querySelector("[data-skills]");
  if (isAdmin && library) {
    var editor = library.querySelector("[data-skill-form]");
    var fields = editor.elements;
    var statusEl = editor.querySelector("output");
    var catalog = new Map();
    var visibleBots = [];
    function lockLibrary(busy) {
      library.querySelectorAll("button, input, textarea, select").forEach(function (field) { field.disabled = busy; });
    }
    function showSkill() {
      var doc = catalog.get(fields.library.value);
      fields.slug.value = doc ? doc.path.split("/")[1] : "";
      fields.slug.readOnly = !!doc;
      fields.markdown.value = doc ? doc.content : "";
      fields.upload.value = "";
      var ids = new Set(doc && doc.skill_bot_ids || []);
      var container = editor.querySelector("[data-skill-bots]");
      container.replaceChildren();
      visibleBots.forEach(function (bot) {
        var label = document.createElement("label");
        var check = document.createElement("input");
        check.type = "checkbox";
        check.value = bot.id;
        check.checked = ids.delete(bot.id);
        var eligible = (bot.effective_read_namespaces || []).includes("firm");
        label.append(check, document.createTextNode(" " + bot.name + " · " + bot.kind +
          (eligible ? "" : " (firm reading currently off)") + " · " + bot.id));
        container.appendChild(label);
      });
      fields.extra.value = Array.from(ids).join("\n");
      statusEl.textContent = doc ? "Version " + doc.version : "";
    }
    async function refreshSkills() {
      var previous = fields.library.value;
      lockLibrary(true);
      try {
        var data = await Promise.all([allPages("/icm?namespace=firm", "documents", "path"),
          allPages("?include_archived=false", "bots", "id")]);
        visibleBots = data[1];
        catalog.clear();
        fields.library.replaceChildren(new Option("New skill", ""));
        data[0].forEach(function (doc) {
          if (!/^skills\/[a-z0-9][a-z0-9_-]*\/SKILL\.md$/.test(doc.path)) return;
          catalog.set(doc.path, doc);
          fields.library.add(new Option(doc.path.split("/")[1] + " · " +
            (doc.skill_bot_ids || []).length + " assigned", doc.path));
        });
        fields.library.value = catalog.has(previous) ? previous : "";
        showSkill();
      } catch (e) { statusEl.textContent = e.message; } finally { lockLibrary(false); }
    }
    library.addEventListener("toggle", function () {
      if (library.open && !visibleBots.length) refreshSkills();
    });
    library.querySelector("[data-skills-refresh]").addEventListener("click", refreshSkills);
    fields.library.addEventListener("change", showSkill);
    fields.upload.addEventListener("change", async function () {
      var file = fields.upload.files[0];
      if (!file) return;
      try {
        if (file.name !== "SKILL.md" || file.size > 128000) throw new Error("Select a SKILL.md of up to 32,000 characters.");
        var content = await file.text();
        if (fields.upload.files[0] !== file) return;
        if (Array.from(content).length > 32000) throw new Error("Skill exceeds 32,000 characters.");
        fields.markdown.value = content;
        statusEl.textContent = "Review the imported instructions and assignments before saving.";
      } catch (e) { statusEl.textContent = e.message; }
    });
    editor.addEventListener("submit", async function (event) {
      event.preventDefault();
      var doc = catalog.get(fields.library.value);
      var ids = fields.extra.value.trim().split(/\s+/).filter(Boolean);
      editor.querySelectorAll("input:checked").forEach(function (el) { ids.push(el.value); });
      var path = "skills/" + fields.slug.value + "/SKILL.md";
      try {
        lockLibrary(true);
        var saved = await api("PUT", "/icm", {namespace:"firm", path:path, content:fields.markdown.value,
          expected_version:doc ? doc.version : 0, skill_bot_ids:ids});
        catalog.set(path, saved);
        var opt = Array.from(fields.library.options).find(function (o) { return o.value === path; });
        if (!opt) { opt = new Option("", path); fields.library.add(opt); }
        opt.text = fields.slug.value + " · " + ids.length + " assigned";
        fields.library.value = path;
        showSkill();
        statusEl.textContent = "Saved version " + saved.version + " for " + ids.length + " bots.";
      } catch (e) { statusEl.textContent = e.message; } finally { lockLibrary(false); }
    });
  }

  var draftBtn = root.querySelector("[data-skill-draft]");
  if (draftBtn) draftBtn.addEventListener("click", function () {
    var slug = root.querySelector("[data-skill-slug]").value.trim();
    if (!/^[a-z0-9][a-z0-9_-]{0,159}$/.test(slug)) { notice("Enter a lowercase skill name without spaces."); return; }
    if (runMatterEl.value) { notice("Choose Office before drafting a reusable skill."); return; }
    var targets = currentBot.effective_write_namespaces || [];
    var personal = targets.includes("user");
    if (!personal && !(isAdmin && targets.includes("firm"))) { notice("This bot needs personal write access or an administrator with firm write access."); return; }
    runActionEl.value = "icm_write";
    runNamespaceEl.value = personal ? "user" : "firm";
    runActionPathEl.value = (personal ? "skills/" : "skill-drafts/") + slug + "/SKILL.md";
    runActionEl.closest("details").open = true;
    runInputEl.value = "Write only reusable SKILL.md Markdown for " + slug + ", including when to use it, steps and verification. Omit private details.\n" + runInputEl.value;
    runInputEl.focus();
    notice("Review and run the prompt. After approval, copy the draft from " + (personal ? "personal" : "firm") + " ICM into the library for administrator review.");
  });
  async function loadICM() {
    if (!icmNsEl || !icmListEl) return;
    var ns = icmNsEl.value;
    var scopeId = ns === "matter" ? (runMatterEl ? runMatterEl.value : "") : "";
    if (ns === "matter" && !scopeId) {
      icmListEl.replaceChildren();
      return;
    }
    try {
      var q = "?namespace=" + encodeURIComponent(ns) + (scopeId ? "&scope_id=" + encodeURIComponent(scopeId) : "");
      var out = { documents: await allPages("/icm" + q, "documents", "path") };
      icmListEl.replaceChildren();
      (out.documents || []).forEach(function (d) {
        var li = document.createElement("li");
        li.textContent = d.path + " (v" + d.version + ") — " + d.content.slice(0, 120);
        if (d.path.endsWith("/SKILL.md")) {
          var copy = document.createElement("textarea");
          copy.readOnly = true;
          copy.setAttribute("aria-label", "Copy " + d.path);
          copy.value = d.content;
          li.appendChild(copy);
        }
        icmListEl.appendChild(li);
      });
    } catch (e) {
      icmListEl.replaceChildren();
    }
  }

  runMatterEl.addEventListener("focus", async function loadMatters() {
    try {
      var page = await api("GET", "/matters", undefined, "/api/v1");
      var selected = runMatterEl.value;
      runMatterEl.replaceChildren(new Option("Office (general)", ""));
      (page.data || []).forEach(function (m) {
        runMatterEl.add(new Option(m.name || m.number || m.id, m.id));
      });
      runMatterEl.value = selected;
      runMatterEl.removeEventListener("focus", loadMatters);
    } catch (e) { notice(e.message); }
  });
  runMatterEl.addEventListener("change", function () { loadICM(); });
  if (icmNsEl) icmNsEl.addEventListener("change", function () { loadICM(); });
  if (showArchivedEl) showArchivedEl.addEventListener("change", function () { loadBots(true); });
  if (refreshBtn) refreshBtn.addEventListener("click", function () { loadBots(true); loadRuntime(); loadRuns(); });

  if (createForm) {
    createForm.addEventListener("submit", async function (e) {
      e.preventDefault();
      var body = {
        name: createForm.elements.name.value,
        role: createForm.elements.role.value,
        instructions: createForm.elements.instructions.value,
        kind: createForm.elements.kind ? createForm.elements.kind.value : "personal",
        published: createForm.elements.published ? createForm.elements.published.checked : false
      };
      try {
        var out = await api("POST", "", body);
        createForm.reset();
        notice(out.warnings && out.warnings.length ? "Bot created. " + out.warnings.join(" ") : "Bot created.");
        await Promise.all([loadBots(true), loadRuntime()]);
        if (out.bot) await openBot(out.bot.id);
      } catch (err) { notice(err.message); }
    });
  }

  if (policyForm) {
    policyForm.addEventListener("submit", async function (e) {
      e.preventDefault();
      try {
        var cur = loadedPolicy || {};
        var saved = await api("PUT", "/policy", {
          expected_version: policyVersion,
          max_concurrent_jobs: Number(policyForm.elements.max_concurrent_jobs.value),
          max_cpu_percent: cur.max_cpu_percent != null ? cur.max_cpu_percent : 80,
          memory_warn_mb: Number(policyForm.elements.memory_warn_mb.value),
          memory_budget_mb: Number(policyForm.elements.memory_budget_mb.value),
          vram_budget_mb: Number(policyForm.elements.vram_budget_mb.value),
          max_tokens_per_run: Number(policyForm.elements.max_tokens_per_run.value),
          max_run_seconds: Number(policyForm.elements.max_run_seconds.value),
          max_personal_bots_warning: cur.max_personal_bots_warning != null ? cur.max_personal_bots_warning : 10,
          allowed_tools: Array.isArray(cur.allowed_tools) ? cur.allowed_tools.slice() : ["icm.read", "icm.write", "task.read"],
          allowed_scopes: Array.isArray(cur.allowed_scopes) ? cur.allowed_scopes.slice() : ["user", "matter", "firm"],
          skill_learning: policyForm.elements.skill_learning.value,
          allow_background: policyForm.elements.allow_background.checked
        });
        loadedPolicy = saved;
        policyVersion = saved.version;
        notice("Runtime budgets saved.");
        await loadRuntime();
      } catch (err) { notice(err.message); }
    });
  }

  toggleEnabledBtn.addEventListener("click", async function () {
    if (!currentBot) return;
    try {
      currentBot = await api("PATCH", "/" + encodeURIComponent(currentBot.id), {
        version: currentBot.version,
        enabled: !currentBot.enabled
      });
      renderBotHeader();
      await Promise.all([loadBots(true), loadRuntime()]);
    } catch (err) { notice(err.message); }
  });

  archiveBtn.addEventListener("click", async function () {
    if (!currentBot) return;
    try {
      currentBot = await api("PATCH", "/" + encodeURIComponent(currentBot.id), {
        version: currentBot.version,
        archived: true
      });
      notice("Bot archived; history preserved.");
      renderBotHeader();
      await Promise.all([loadBots(true), loadRuntime()]);
    } catch (err) { notice(err.message); }
  });

  runForm.addEventListener("submit", async function (e) {
    e.preventDefault();
    if (!currentBot) return;
    var sel = picker.getSelection();
    if (!sel) { notice("Choose an approved model before running a turn."); return; }
    if (sel.blocked) { showBlocked(sel.blocked_reason + " Unsent input is kept."); return; }
    var body = {
      input: runInputEl.value,
      matter_id: runMatterEl.value || "",
      connection_id: sel.connection_id,
      connection_revision: sel.connection_revision,
      model: sel.model,
      effort: sel.effort,
      requested_action: runActionEl.value || "",
      action_namespace: runActionEl.value === "icm_write" && runNamespaceEl ? (runNamespaceEl.value || "") : "",
      action_path: runActionPathEl.value || ""
    };
    if (body.requested_action === "icm_write") {
      if (!body.action_namespace) {
        notice("Choose an allowed write namespace before starting.");
        return;
      }
      if (body.action_namespace === "matter" && !body.matter_id) {
        notice("Choose a matter before writing to the matter namespace.");
        return;
      }
    }
    runSubmitBtn.disabled = true;
    try {
      var run = await api("POST", "/" + encodeURIComponent(currentBot.id) + "/runs", body);
      runInputEl.value = "";
      if (/^(skills|skill-drafts)\//.test(body.action_path)) {
        runActionEl.value = "";
        runActionPathEl.value = "";
      }
      notice(run.warnings && run.warnings.length ? "Turn admitted. " + run.warnings.join(" ") : "Turn admitted (" + run.state + ").");
      await Promise.all([loadRuns(), loadRuntime()]);
    } catch (err) {
      // Preserve unsent input on refusal; never fall back.
      notice(err.message);
      if (err.status === 409) showBlocked(err.message);
    } finally {
      updateRunButton();
    }
  });

  if (icmForm) {
    icmForm.addEventListener("submit", async function (e) {
      e.preventDefault();
      var ns = icmForm.elements.namespace.value;
      var scopeId = ns === "matter" ? (runMatterEl ? runMatterEl.value : "") : "";
      try {
        await api("PUT", "/icm", {
          namespace: ns,
          scope_id: scopeId,
          path: icmForm.elements.path.value,
          content: icmForm.elements.content.value
        });
        notice("ICM document saved.");
        await loadICM();
      } catch (err) { notice(err.message); }
    });
  }

  picker = window.PasuPicker;
  if (!picker) { notice("The model picker could not be loaded."); return; }
  picker = picker.create({
    mount: pickerMount,
    label: "Bot model",
    load: loadModels,
    onChange: async function (sel) {
      var reason = sel ? sel.blocked_reason : "";
      showBlocked(reason ? reason + " Unsent input is kept." : "");
      updateRunButton();
      if (!currentBot || !sel) return;
      // Persist only the caller's next-turn choice; never alters admin defaults,
      // published profiles, grants, resource limits, or queued/running runs.
      try {
        await api("PUT", "/" + encodeURIComponent(currentBot.id) + "/selection", {
          connection_id: sel.connection_id,
          connection_revision: sel.connection_revision,
          model: sel.model,
          effort: sel.effort
        });
      } catch (err) { notice(err.message); }
    },
    onRefresh: function (sel) {
      var reason = sel ? sel.blocked_reason : "";
      showBlocked(reason ? reason + " Unsent input is kept." : "");
      updateRunButton();
    }
  });

  (async function init() {
    try {
      var res = await fetch("/api/v1/me", {credentials: "same-origin", headers: {Accept: "application/json"}});
      me = await res.json();
    } catch (e) { me = null; }
    await Promise.all([loadRuntime(), loadBots(false)]);
  })();
})();
