// Pasu native chat panel (PASU-06). The template renders the shell; this
// controller drives the /api/v1/pasu/chat endpoints. The reusable Model·Effort
// picker lives in pasu-picker.js and owns both model and effort selection.
//
// Behaviour notes:
// - Drafts save automatically (debounced, on blur, and before switching) with
//   the conversation's optimistic version; a blocked selection blocks Send but
//   never discards the draft text.
// - Pending replies are refreshed by polling the conversation detail while a
//   reply is pending. This is message-state refresh only: the model list is
//   fetched when the picker opens, never polled, and sending never health
//   checks a provider.
// - A send that the catalog refuses (409) keeps the draft and requires a fresh
//   pick before the next send; there is no fallback model.
(function () {
  "use strict";
  var root = document.querySelector("[data-pasu-chat]");
  if (!root) return;
  var csrf = (document.querySelector('meta[name="csrf-token"]') || {}).content || "";
  var base = "/api/v1/pasu/chat";
  var staffRoles = ["admin", "attorney", "staff"];

  var noticeEl = root.querySelector("[data-chat-notice]");
  var listEl = root.querySelector("[data-chat-list]");
  var loadMoreBtn = root.querySelector("[data-chat-load-more]");
  var listEmptyEl = root.querySelector("[data-chat-list-empty]");
  var threadEl = root.querySelector("[data-chat-thread]");
  var threadTitleEl = root.querySelector("[data-chat-thread-title]");
  var threadMetaEl = root.querySelector("[data-chat-thread-meta]");
  var messagesEl = root.querySelector("[data-chat-messages]");
  var threadEmptyEl = root.querySelector("[data-chat-thread-empty]");
  var composerEl = root.querySelector("[data-chat-composer]");
  var blockedEl = root.querySelector("[data-chat-blocked]");
  var conflictEl = root.querySelector("[data-chat-conflict]");
  var conflictMsgEl = root.querySelector("[data-chat-conflict-message]");
  var conflictPreviewEl = root.querySelector("[data-chat-conflict-preview]");
  var conflictKeepBtn = root.querySelector("[data-chat-conflict-keep]");
  var conflictLoadBtn = root.querySelector("[data-chat-conflict-load]");
  var textEl = root.querySelector("[data-chat-text]");
  var pickerMount = root.querySelector("[data-chat-picker]");
  var sendBtn = root.querySelector("[data-chat-send]");
  var shareForm = root.querySelector("[data-chat-share]");
  var sharedEl = root.querySelector("[data-chat-shared]");
  var shareUserEl = root.querySelector("[data-chat-share-user]");
  var sharesListEl = root.querySelector("[data-chat-shares]");
  var filingForm = root.querySelector("[data-chat-filing]");
  var filingDestEl = root.querySelector("[data-chat-filing-destination]");
  var filingMatterMissingEl = root.querySelector("[data-chat-filing-matter-missing]");
  var filingMatterIneligibleEl = root.querySelector("[data-chat-filing-matter-ineligible]");
  var filingFolderEl = root.querySelector("[data-chat-filing-folder]");
  var filingFolderField = root.querySelector("[data-chat-folder-field]");
  var filingSubmitEl = root.querySelector("[data-chat-filing-submit]");
  var newMatterEl = root.querySelector("[data-chat-new-matter]");
  var filingStateEl = root.querySelector("[data-chat-filing-state]");
  var taskLinkEl = root.querySelector("[data-chat-tasklink]");
  var taskLinkForm = root.querySelector("[data-chat-tasklink-form]");
  var taskSearchEl = root.querySelector("[data-chat-task-search]");
  var taskIdEl = root.querySelector("[data-chat-task-id]");
  var taskResultsEl = root.querySelector("[data-chat-task-results]");
  var taskMoreEl = root.querySelector("[data-chat-task-more]");
  var taskSubmitEl = taskLinkForm ? taskLinkForm.querySelector("[data-chat-task-submit], button[type=submit]") : null;
  var taskLinksEl = root.querySelector("[data-chat-tasklinks]");
  var taskSearchTimer = null;
  var taskCards = {};
  var taskSearchSequence = 0;
  var taskNextCursor = null;
  var taskLinkRender = 0;
  var matterFilingEligible = false;
  var matterFilingReason = "";
  var folderSelectionInvalidated = false;
  var taskSearchAbort = null;

  var me = null;
  var current = null;
  var isOwner = false;
  var pollTimer = null;
  var draftTimer = null;
  var draftDirty = false;
  var draftSave = null;
  var draftVersion = null;
  var draftConflict = null;
  var navSequence = 0;
  var openSequence = 0;
  var blocked = false;
  var needsPick = false;
  var listNextCursor = null;
  var listNextBefore = null;
  var listSequence = 0;
  var listEpoch = 0;
  var usersCache = null;
  var picker = null;

  async function api(method, path, body, apiBase, signal) {
    var options = {method: method, credentials: "same-origin", headers: {Accept: "application/json"}};
    // The session gate requires the CSRF token on every unsafe method, with or
    // without a body (cancel, retry and share revocation send none).
    if (method !== "GET" && method !== "HEAD" && method !== "OPTIONS") {
      options.headers["X-CSRF-Token"] = csrf;
    }
    if (body !== undefined) {
      options.headers["Content-Type"] = "application/json";
      options.body = JSON.stringify(body);
    }
    if (signal) options.signal = signal;
    var res = await fetch((apiBase || base) + path, options);
    var out = await res.json().catch(function () { return null; });
    if (!res.ok) {
      var err = new Error((out && (out.message || (out.error && out.error.message))) || "The request could not be completed.");
      err.status = res.status;
      throw err;
    }
    return out;
  }

  async function resourceList(path) {
    var out = [];
    var cursor = "";
    do {
      var query = cursor ? (path.indexOf("?") >= 0 ? "&" : "?") + "cursor=" + encodeURIComponent(cursor) : "";
      var page = await api("GET", path + query, undefined, "/api/v1");
      out = out.concat(page.data || page.items || []);
      var next = (page.page && page.page.next_cursor) || page.next_cursor || "";
      if (next && next === cursor) throw new Error("The list did not advance.");
      cursor = next;
    } while (cursor);
    return out;
  }

  function syncFilingDestination() {
    var thread = current;
    var hasMatter = !!(thread && thread.matter_id);
    var canMatterFile = hasMatter && matterFilingEligible;
    if (filingMatterMissingEl) filingMatterMissingEl.hidden = hasMatter;
    if (filingMatterIneligibleEl) {
      filingMatterIneligibleEl.hidden = !hasMatter || matterFilingEligible;
      if (hasMatter && !matterFilingEligible) {
        filingMatterIneligibleEl.textContent = matterFilingReason || "This matter is closed or archived. File the transcript to the office library.";
      }
    }
    var matterOpt = filingDestEl.querySelector("[data-chat-filing-matter]");
    if (canMatterFile && !matterOpt) {
      matterOpt = new Option("This conversation's matter", "matter");
      matterOpt.setAttribute("data-chat-filing-matter", "");
      filingDestEl.add(matterOpt);
    }
    if (!canMatterFile && matterOpt) matterOpt.remove();
    if (!canMatterFile) filingDestEl.value = "office";
    var matterFiling = canMatterFile && filingDestEl.value === "matter";
    filingFolderField.hidden = !matterFiling;
    if (!matterFiling) filingFolderEl.replaceChildren();
    if (filingSubmitEl) filingSubmitEl.disabled = matterFiling && !filingFolderEl.value;
  }

  async function refreshMatterFilingEligibility() {
    var thread = current;
    matterFilingEligible = false;
    matterFilingReason = "";
    if (!thread || !thread.matter_id) return;
    try {
      var matter = await api("GET", "/matters/" + encodeURIComponent(thread.matter_id), undefined, "/api/v1");
      if (!current || current.id !== thread.id) return;
      if (matter && matter.archived) {
        matterFilingReason = "This matter is archived. File the transcript to the office library.";
        return;
      }
      if (!matter || matter.status !== "open") {
        matterFilingReason = "This matter is closed. File the transcript to the office library.";
        return;
      }
      matterFilingEligible = true;
    } catch (e) {
      if (!current || current.id !== thread.id) return;
      matterFilingReason = "This matter is not available for filing. File the transcript to the office library.";
    }
  }

  async function loadFilingFolders() {
    var thread = current;
    var previousDest = filingDestEl.value;
    var previousFolder = filingFolderEl.value;
    await refreshMatterFilingEligibility();
    if (!current || (thread && current.id !== thread.id)) return;
    if (previousDest) filingDestEl.value = previousDest;
    syncFilingDestination();
    var active = !!thread && !!thread.matter_id && matterFilingEligible && filingDestEl.value === "matter";
    filingFolderField.hidden = !active;
    filingFolderEl.replaceChildren();
    if (!active) return;
    var folders = await resourceList("/folders?matter_id=" + encodeURIComponent(thread.matter_id));
    if (!current || current.id !== thread.id || filingDestEl.value !== "matter") return;
    var stillThere = false;
    folders.forEach(function (folder) {
      filingFolderEl.add(new Option(folder.name, folder.id));
      if (previousFolder && folder.id === previousFolder) stillThere = true;
    });
    if (previousFolder && stillThere) {
      filingFolderEl.value = previousFolder;
      folderSelectionInvalidated = false;
    } else if ((previousFolder && !stillThere) || folderSelectionInvalidated) {
      folderSelectionInvalidated = true;
      filingFolderEl.replaceChildren();
      filingFolderEl.add(new Option("Choose a matter folder", ""));
      folders.forEach(function (folder) {
        filingFolderEl.add(new Option(folder.name, folder.id));
      });
      filingFolderEl.value = "";
      notice("The previously selected folder is no longer available. Choose a folder before filing.");
    }
    if (!folders.length) notice("This matter has no available folders.");
    syncFilingDestination();
  }

  newMatterEl.addEventListener("focus", async function loadMatters() {
    try {
      var matters = await resourceList("/matters");
      var selected = newMatterEl.value;
      newMatterEl.replaceChildren(new Option("Office", ""));
      matters.forEach(function (matter) {
        newMatterEl.add(new Option(matter.name || matter.number || matter.id, matter.id));
      });
      newMatterEl.value = selected;
      newMatterEl.removeEventListener("focus", loadMatters);
    } catch (e) {
      notice(e.message);
    }
  });
  filingDestEl.addEventListener("change", function () { loadFilingFolders().catch(function (e) { notice(e.message); }); });

  function notice(message) {
    noticeEl.textContent = message;
    noticeEl.hidden = !message;
  }

  function fmtTime(value) {
    var d = new Date(value);
    var zone = document.documentElement.getAttribute("data-time-zone") || undefined; // the firm's
    return Number.isFinite(d.getTime()) ? d.toLocaleString([], {timeZone: zone}) : value;
  }

  function selection() {
    return picker ? picker.getSelection() : null;
  }

  function draftSnapshot() {
    var sel = selection();
    return JSON.stringify({
      text: textEl.value,
      connection_id: sel ? sel.connection_id : null,
      connection_revision: sel && sel.connection_revision ? sel.connection_revision : null,
      model: sel ? sel.model : null,
      effort: sel ? (sel.effort || "") : null
    });
  }

  function clearDraftConflict() {
    draftConflict = null;
    if (conflictEl) conflictEl.hidden = true;
    if (conflictMsgEl) conflictMsgEl.textContent = "";
    if (conflictPreviewEl) conflictPreviewEl.textContent = "";
  }

  function showDraftConflict(fresh) {
    draftConflict = {id: fresh.id, fresh: fresh};
    if (!conflictEl) {
      notice("This conversation was updated elsewhere. Both your local draft and the newer saved draft were kept; resolve before saving.");
      return;
    }
    var newer = (fresh && fresh.draft) || {};
    conflictMsgEl.textContent = "This conversation changed in another tab or session. Your local draft is preserved below; choose whether to keep yours or load the newer saved draft.";
    var parts = [];
    if (newer.text) parts.push("Newer saved text: " + newer.text);
    else parts.push("Newer saved text: (empty)");
    if (newer.model) {
      parts.push("model " + newer.model + (newer.effort ? " · effort " + newer.effort : ""));
    }
    conflictPreviewEl.textContent = parts.join(" — ");
    conflictEl.hidden = false;
  }

  function updateSendState() {
    var sel = selection();
    sendBtn.disabled = blocked || needsPick || !sel || sel.blocked;
  }

  function showBlocked(message) {
    blocked = !!message;
    blockedEl.textContent = message || "";
    blockedEl.hidden = !message;
    updateSendState();
  }

  async function loadModels() {
    var params = [];
    if (current && current.id) params.push("conversation_id=" + encodeURIComponent(current.id));
    else if (current && current.matter_id) params.push("matter_id=" + encodeURIComponent(current.matter_id));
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

  // ---------------------------------------------------------------- messages

  function messageNode(m) {
    var li = document.createElement("li");
    li.className = "pasu-chat-message";
    li.dataset.messageId = m.id;
    var head = document.createElement("header");
    var who = document.createElement("strong");
    who.textContent = m.role === "user" ? "You" : "Assistant";
    var when = document.createElement("time");
    when.dateTime = m.created_at;
    when.textContent = fmtTime(m.created_at);
    head.appendChild(who);
    head.appendChild(when);
    if (m.retry_of) {
      var retryNote = document.createElement("span");
      retryNote.className = "muted";
      retryNote.textContent = "retry of " + m.retry_of;
      head.appendChild(retryNote);
    }
    li.appendChild(head);
    var note = document.createElement("p");
    note.className = "pasu-chat-state muted";
    if (m.state === "pending") note.textContent = "Waiting for the model's reply…";
    else if (m.state === "failed") note.textContent = "The reply failed.";
    else if (m.state === "cancelled") note.textContent = "The reply was cancelled.";
    else note.hidden = true;
    li.appendChild(note);
    if (m.body) {
      var body = document.createElement("p");
      body.textContent = m.body;
      li.appendChild(body);
    }
    if (m.connection_id) {
      var route = document.createElement("p");
      route.className = "pasu-chat-route muted";
      var parts = ["route: " + m.connection_id + " · " + (m.model || "")];
      if (m.effort) parts.push("effort " + m.effort);
      if (m.provider) parts.push("provider " + m.provider);
      if (m.marker) parts.push("marker " + m.marker);
      route.textContent = parts.join(" · ");
      li.appendChild(route);
    }
    (m.attachments || []).forEach(function (ref) {
      var att = document.createElement("p");
      att.className = "muted";
      att.textContent = "attachment: file " + ref.file_id + " version " + ref.version_id;
      li.appendChild(att);
    });
    if (isOwner && (m.state === "pending" || m.state === "failed" || m.state === "cancelled")) {
      var actions = document.createElement("p");
      actions.className = "pasu-chat-message-actions";
      if (m.state === "pending") {
        var cancel = document.createElement("button");
        cancel.type = "button";
        cancel.textContent = "Cancel reply";
        cancel.addEventListener("click", async function () {
          cancel.disabled = true;
          try {
            await api("POST", "/messages/" + encodeURIComponent(m.id) + "/cancel");
            notice("Reply cancelled.");
            await refreshThread();
          } catch (e) {
            notice(e.message);
            cancel.disabled = false;
          }
        });
        actions.appendChild(cancel);
      }
      if (m.state === "failed" || m.state === "cancelled") {
        var retry = document.createElement("button");
        retry.type = "button";
        retry.textContent = "Retry with the recorded model";
        retry.addEventListener("click", async function () {
          retry.disabled = true;
          try {
            await api("POST", "/messages/" + encodeURIComponent(m.id) + "/retry");
            notice("Retry started with the recorded selection.");
            await refreshThread();
          } catch (e) {
            notice(e.message);
            retry.disabled = false;
          }
        });
        actions.appendChild(retry);
      }
      li.appendChild(actions);
    }
    return li;
  }

  function pendingIds(view) {
    return (view.messages || []).filter(function (m) { return m.state === "pending"; }).map(function (m) { return m.id; });
  }

  function renderThread() {
    var view = current;
    messagesEl.replaceChildren();
    (view.messages || []).forEach(function (m) { messagesEl.appendChild(messageNode(m)); });
    threadEmptyEl.hidden = (view.messages || []).length > 0;
    threadTitleEl.textContent = view.owner_id === (me && me.id) ? "Conversation" : "Shared conversation";
    var meta = [];
    meta.push(view.visibility === "shared" ? "Shared" : "Private");
    if (view.matter_id) meta.push("matter conversation");
    meta.push("updated " + fmtTime(view.updated_at));
    threadMetaEl.textContent = meta.join(" · ");
    filingStateEl.textContent = view.filing ? "Last filed " + fmtTime(view.filing.created_at) + " to " + (view.filing.destination === "matter" ? "the matter folder" : "the office library") + "." : "";
    if (view.matter_id) loadFilingFolders().catch(function (e) { notice(e.message); });
    else {
      matterFilingEligible = false;
      matterFilingReason = "";
      syncFilingDestination();
    }
    renderShares();
    renderTaskLinks();
    schedulePoll();
  }

  function renderShares() {
    sharesListEl.replaceChildren();
    if (!isOwner) return;
    (current.shares || []).forEach(function (s) {
      var li = document.createElement("li");
      var name = document.createElement("span");
      name.textContent = (usersCache && usersCache[s.user_id] ? usersCache[s.user_id].name : s.user_id);
      var revoke = document.createElement("button");
      revoke.type = "button";
      revoke.textContent = "Revoke access";
      revoke.setAttribute("aria-label", "Revoke access from " + name.textContent);
      revoke.addEventListener("click", async function () {
        revoke.disabled = true;
        try {
          await api("DELETE", "/shares/" + encodeURIComponent(s.id));
          notice("Access revoked.");
          await refreshThread();
        } catch (e) {
          notice(e.message);
          revoke.disabled = false;
        }
      });
      li.appendChild(name);
      li.appendChild(revoke);
      sharesListEl.appendChild(li);
    });
  }

  function conversationReturnPath(id) {
    return "/pasu?view=chat&conversation=" + encodeURIComponent(id);
  }

  function boardCardPath(taskId, conversationId) {
    return "/pasu?view=firm&card=" + encodeURIComponent(taskId) + "&return=" + encodeURIComponent(conversationReturnPath(conversationId));
  }

  function syncTaskSubmit() {
    if (!taskSubmitEl) return;
    var selected = taskIdEl && taskIdEl.value;
    var visible = selected && taskResultsEl.querySelector('button[data-card-id="' + selected + '"]');
    taskSubmitEl.disabled = !visible;
  }

  function clearTaskSelection() {
    if (taskIdEl) taskIdEl.value = "";
    if (taskResultsEl) {
      Array.prototype.forEach.call(taskResultsEl.querySelectorAll("button"), function (b) {
        b.removeAttribute("aria-selected");
      });
    }
    syncTaskSubmit();
  }

  function selectedCardVisible(cards) {
    var selected = taskIdEl && taskIdEl.value;
    if (!selected) return false;
    return (cards || []).some(function (card) { return card.id === selected; });
  }

  async function renderTaskLinks() {
    var gen = ++taskLinkRender;
    taskLinksEl.replaceChildren();
    var thread = current;
    if (!thread) return;
    var ids = thread.task_links || [];
    var seen = {};
    for (var i = 0; i < ids.length; i++) {
      var id = ids[i];
      if (!id || seen[id]) continue;
      seen[id] = true;
      var li = document.createElement("li");
      li.dataset.taskId = id;
      var link = document.createElement("a");
      link.href = boardCardPath(id, thread.id);
      var card = taskCards[id];
      if (!card) {
        try {
          var task = await api("GET", "/tasks/" + encodeURIComponent(id), undefined, "/api/v1/pasu");
          if (gen !== taskLinkRender || !current || current.id !== thread.id) return;
          card = {id: id, title: task.title, owner_name: ""};
          taskCards[id] = card;
        } catch (e) {
          if (gen !== taskLinkRender || !current || current.id !== thread.id) return;
          card = {id: id, title: "Board card", owner_name: ""};
        }
      }
      if (gen !== taskLinkRender || !current || current.id !== thread.id) return;
      if (taskLinksEl.querySelector('[data-task-id="' + id + '"]')) continue;
      link.textContent = card.owner_name ? (card.title + " · " + card.owner_name) : card.title;
      li.appendChild(link);
      taskLinksEl.appendChild(li);
    }
  }

  function renderTaskResults(cards, append) {
    if (!append) taskResultsEl.replaceChildren();
    (cards || []).forEach(function (card) {
      taskCards[card.id] = card;
      var li = document.createElement("li");
      var button = document.createElement("button");
      button.type = "button";
      button.setAttribute("role", "option");
      button.setAttribute("data-card-id", card.id);
      button.textContent = card.title + " · " + (card.owner_name || "Unassigned") + " · " + (card.matter_name || "General office");
      button.addEventListener("click", function () {
        taskIdEl.value = card.id;
        Array.prototype.forEach.call(taskResultsEl.querySelectorAll("button"), function (b) {
          b.removeAttribute("aria-selected");
        });
        button.setAttribute("aria-selected", "true");
        syncTaskSubmit();
      });
      li.appendChild(button);
      taskResultsEl.appendChild(li);
    });
    if (!selectedCardVisible(Array.prototype.map.call(taskResultsEl.querySelectorAll("button"), function (b) {
      return {id: b.getAttribute("data-card-id")};
    }))) {
      clearTaskSelection();
    } else {
      syncTaskSubmit();
    }
  }

  function invalidateTaskSearch() {
    taskSearchSequence++;
    if (taskSearchAbort) {
      taskSearchAbort.abort();
      taskSearchAbort = null;
    }
    if (taskResultsEl) taskResultsEl.replaceChildren();
    if (taskMoreEl) taskMoreEl.hidden = true;
  }

  async function searchTaskCards(append) {
    if (!current || !isOwner) return;
    var thread = current;
    var seq = ++taskSearchSequence;
    if (taskSearchAbort) {
      taskSearchAbort.abort();
      taskSearchAbort = null;
    }
    var signal;
    if (typeof AbortController === "function") {
      taskSearchAbort = new AbortController();
      signal = taskSearchAbort.signal;
    }
    try {
      var q = taskSearchEl.value.trim();
      var path = "/conversations/" + encodeURIComponent(thread.id) + "/task-candidates?q=" + encodeURIComponent(q);
      if (append && taskNextCursor) path += "&cursor=" + encodeURIComponent(taskNextCursor);
      var out = await api("GET", path, undefined, undefined, signal);
      if (seq !== taskSearchSequence || !current || current.id !== thread.id) return;
      renderTaskResults(out.cards || [], !!append);
      taskNextCursor = out.next_cursor || null;
      if (taskMoreEl) taskMoreEl.hidden = !taskNextCursor;
    } catch (e) {
      if (seq !== taskSearchSequence) return;
      if (e && e.name === "AbortError") return;
      if (current && current.id === thread.id) notice(e.message);
    }
  }

  // ---------------------------------------------------------------- polling

  function applyBackgroundRefresh(view) {
    // Keep draftVersion decoupled from background message/thread refreshes so
    // an edit made in another tab is never silently overwritten on the next
    // autosave. Surface a conflict immediately if the server draft moved ahead.
    var remoteMoved = draftVersion != null && view.version > draftVersion;
    current = view;
    isOwner = viewIsOwner(view);
    renderThread();
    if (remoteMoved && isOwner && !draftConflict) {
      showDraftConflict(view);
    }
  }

  function schedulePoll() {
    if (pollTimer) { clearInterval(pollTimer); pollTimer = null; }
    if (!current || !pendingIds(current).length) return;
    var polledId = current.id;
    var polledOpen = openSequence;
    pollTimer = setInterval(async function () {
      if (document.hidden) return;
      if (!current || current.id !== polledId || polledOpen !== openSequence) {
        clearInterval(pollTimer);
        pollTimer = null;
        return;
      }
      try {
        var view = await api("GET", "/conversations/" + encodeURIComponent(polledId));
        if (!current || current.id !== polledId || polledOpen !== openSequence) return;
        if (view.version < current.version) return;
        applyBackgroundRefresh(view);
      } catch (e) {
        if (!current || current.id !== polledId || polledOpen !== openSequence) return;
        if (conversationUnavailable(e)) {
          dropUnavailableConversation();
          return;
        }
        // A transient poll failure must not spam: stop and let the user retry.
        clearInterval(pollTimer);
        pollTimer = null;
        notice("Reply updates stopped: " + e.message);
      }
    }, 2500);
  }

  async function refreshThread() {
    if (!current) return;
    var id = current.id;
    var opened = openSequence;
    try {
      var next = await api("GET", "/conversations/" + encodeURIComponent(id));
      if (!current || current.id !== id || opened !== openSequence || next.version < current.version) return;
      applyBackgroundRefresh(next);
    } catch (e) {
      if (!current || current.id !== id || opened !== openSequence) return;
      if (conversationUnavailable(e)) {
        dropUnavailableConversation();
        return;
      }
      throw e;
    }
  }

  function viewIsOwner(view) {
    return view.owner_id === (me && me.id) && !!view.draft;
  }

  function conversationUnavailable(err) {
    return err && (err.status === 404 || err.status === 403);
  }

  function dropUnavailableConversation() {
    navSequence++;
    openSequence++;
    if (pollTimer) { clearInterval(pollTimer); pollTimer = null; }
    if (draftTimer) { clearTimeout(draftTimer); draftTimer = null; }
    current = null;
    isOwner = false;
    draftDirty = false;
    draftVersion = null;
    needsPick = false;
    clearDraftConflict();
    showBlocked("");
    if (picker) picker.reset();
    messagesEl.replaceChildren();
    threadTitleEl.textContent = "Conversation";
    threadMetaEl.textContent = "";
    threadEmptyEl.hidden = true;
    threadEl.hidden = true;
    composerEl.hidden = true;
    shareForm.hidden = true;
    filingForm.hidden = true;
    taskLinkEl.hidden = true;
    if (taskResultsEl) taskResultsEl.replaceChildren();
    if (taskIdEl) taskIdEl.value = "";
    if (taskSearchEl) taskSearchEl.value = "";
    if (taskMoreEl) taskMoreEl.hidden = true;
    taskNextCursor = null;
    invalidateTaskSearch();
    taskLinkRender++;
    matterFilingEligible = false;
    matterFilingReason = "";
    folderSelectionInvalidated = false;
    textEl.value = "";
    sharedEl.checked = false;
    sharesListEl.replaceChildren();
    taskLinksEl.replaceChildren();
    filingStateEl.textContent = "";
    filingFolderEl.replaceChildren();
    filingFolderField.hidden = true;
    Array.prototype.forEach.call(listEl.querySelectorAll("button"), function (b) {
      b.removeAttribute("aria-current");
    });
    notice("This conversation is no longer available.");
  }

  async function reconcileActiveConversation(seq) {
    if (!current) return;
    var id = current.id;
    var opened = openSequence;
    try {
      var view = await api("GET", "/conversations/" + encodeURIComponent(id));
      if (seq !== listSequence || !current || current.id !== id || opened !== openSequence) return;
      // Access remains, including a still-shared thread that is off the first
      // page. Keep the open transcript and any unrelated owner draft.
      if (view.version >= current.version) applyBackgroundRefresh(view);
    } catch (e) {
      if (seq !== listSequence || opened !== openSequence) return;
      if (conversationUnavailable(e)) {
        dropUnavailableConversation();
        return;
      }
      notice(e.message);
    }
  }

  // ---------------------------------------------------------------- drafts

  function markDraftDirty() {
    draftDirty = true;
    if (draftConflict) return;
    if (draftTimer) clearTimeout(draftTimer);
    draftTimer = setTimeout(function () { saveDraft(); }, 1200);
  }

  async function saveDraft(forceVersion) {
    if (draftTimer) { clearTimeout(draftTimer); draftTimer = null; }
    if (draftSave) return draftSave;
    if (!isOwner || !current) return true;
    if (draftConflict && forceVersion == null) return false;
    if (!draftDirty && forceVersion == null) return true;
    var id = current.id;
    var path = "/conversations/" + encodeURIComponent(id);
    var sel = selection();
    // Send empty string (not null) when a model is selected without efforts so
    // any effort saved for a previous model is explicitly cleared.
    var effort = sel ? (sel.effort || "") : null;
    var snap = draftSnapshot();
    var body = {
      version: forceVersion != null ? forceVersion : (draftVersion != null ? draftVersion : current.version),
      draft_text: textEl.value,
      draft_connection_id: sel ? sel.connection_id : null,
      draft_connection_revision: sel && sel.connection_revision ? sel.connection_revision : null,
      draft_model: sel ? sel.model : null,
      draft_effort: effort
    };
    draftSave = (async function () {
      try {
        var view = await api("PATCH", path, body);
        if (current && current.id === id) {
          if (view.version >= current.version) {
            current = view;
            draftVersion = view.version;
            clearDraftConflict();
          }
          if (draftSnapshot() === snap) draftDirty = false;
        }
        return true;
      } catch (err) {
        if (!current || current.id !== id) return false;
        draftDirty = true;
        if (err.status === 409) {
          // Never silently overwrite a newer saved draft: fetch it and keep
          // both the local composer state and the newer saved draft until the
          // user explicitly resolves the conflict.
          try {
            var fresh = await api("GET", path);
            if (current && current.id === id) {
              showDraftConflict(fresh);
            }
          } catch (fetchErr) {
            notice("Draft conflict: this conversation changed elsewhere and could not be reloaded. Your local draft is preserved.");
          }
          return false;
        }
        notice("Draft could not be saved: " + err.message);
        return false;
      }
    })();
    try { return await draftSave; }
    finally { draftSave = null; }
  }

  async function flushDraft() {
    if (draftConflict) {
      throw new Error("Resolve the draft conflict before continuing; both your local draft and the newer saved draft are preserved.");
    }
    do {
      if (!await saveDraft()) throw new Error("Could not save the draft. It is still here.");
    } while (draftDirty && isOwner && current);
  }

  async function applyDraftSelection(draft, opening, id) {
    picker.reset();
    if (!draft || !draft.connection_id || !draft.model) return;
    if (opening !== openSequence || !current || current.id !== id) return;
    // Hydrate from server-computed stored metadata only; provider catalog
    // refresh is reserved strictly for opening the Model·Effort picker (P05-02).
    picker.setSavedSelection(draft, null);
    var reason = picker.blockedReason();
    if (draft.blocked) {
      showBlocked(reason || "The saved model or effort choice is no longer approved or available at the revision it was saved with. Choose a current option to send; your draft text is kept.");
    } else if (reason) {
      showBlocked(reason + " Your draft text is kept.");
    }
  }

  if (conflictKeepBtn) {
    conflictKeepBtn.addEventListener("click", async function () {
      if (!draftConflict || !current || draftConflict.id !== current.id) return;
      var targetVersion = draftConflict.fresh.version;
      conflictKeepBtn.disabled = true;
      try {
        draftDirty = true;
        var ok = await saveDraft(targetVersion);
        if (ok) notice("Kept your local draft.");
      } finally {
        conflictKeepBtn.disabled = false;
      }
    });
  }

  if (conflictLoadBtn) {
    conflictLoadBtn.addEventListener("click", async function () {
      if (!draftConflict || !current || draftConflict.id !== current.id) return;
      var fresh = draftConflict.fresh;
      var opening = openSequence;
      clearDraftConflict();
      current = fresh;
      draftVersion = fresh.version;
      isOwner = viewIsOwner(fresh);
      draftDirty = false;
      needsPick = false;
      showBlocked("");
      textEl.value = fresh.draft ? fresh.draft.text : "";
      sharedEl.checked = fresh.visibility === "shared";
      renderThread();
      if (isOwner) await applyDraftSelection(fresh.draft || {}, opening, fresh.id);
      updateSendState();
      notice("Loaded the newer saved draft.");
    });
  }

  // ---------------------------------------------------------------- thread

  async function openConversation(id) {
    var nav = ++navSequence;
    var listed = listSequence;
    var epoch = listEpoch;
    try {
      await flushDraft();
      if (nav !== navSequence) return;
      var view = await api("GET", "/conversations/" + encodeURIComponent(id));
      if (nav !== navSequence) return;
      if (!view || view.id !== id) return;
      await flushDraft();
      if (nav !== navSequence) return;
      while (listed !== listSequence || epoch !== listEpoch) {
        // A list refresh started or finished while this open was in flight.
        // Re-read membership so a late response cannot restore a revoked thread
        // from the list snapshot that refresh already replaced.
        listed = listSequence;
        epoch = listEpoch;
        view = await api("GET", "/conversations/" + encodeURIComponent(id));
        if (nav !== navSequence) return;
        if (!view || view.id !== id) return;
        // The previous conversation's composer stays editable during the
        // reread. Flush those edits, then recheck so a newer open or another
        // list refresh still wins before the destination replaces the thread.
        await flushDraft();
        if (nav !== navSequence) return;
      }
      var opening = ++openSequence;
      if (pollTimer) { clearInterval(pollTimer); pollTimer = null; }
      clearDraftConflict();
      filingDestEl.value = "office";
      filingFolderEl.replaceChildren();
      filingFolderField.hidden = true;
      matterFilingEligible = false;
      matterFilingReason = "";
      folderSelectionInvalidated = false;
      taskNextCursor = null;
      invalidateTaskSearch();
      clearTaskSelection();
      current = view;
      draftVersion = view.version;
      isOwner = viewIsOwner(view);
      needsPick = false;
      showBlocked("");
      textEl.value = view.draft ? view.draft.text : "";
      picker.reset();
      threadEl.hidden = false;
      composerEl.hidden = !isOwner;
      shareForm.hidden = !isOwner;
      filingForm.hidden = !isOwner;
      taskLinkEl.hidden = !isOwner;
      sharedEl.checked = view.visibility === "shared";
      renderThread();
      if (isOwner) {
        loadShareUsers();
        await applyDraftSelection(view.draft || {}, opening, id);
        searchTaskCards();
      }
      if (opening !== openSequence || !current || current.id !== id) return;
      updateSendState();
      Array.prototype.forEach.call(listEl.querySelectorAll("button"), function (b) {
        if (b.dataset.conversationId === id) b.setAttribute("aria-current", "true");
        else b.removeAttribute("aria-current");
      });
      notice("");
    } catch (e) {
      if (nav === navSequence) notice(e.message);
    }
  }

  // ---------------------------------------------------------------- list

  function conversationListItem(c, keepSelection) {
    var li = document.createElement("li");
    var b = document.createElement("button");
    b.type = "button";
    b.dataset.conversationId = c.id;
    if (keepSelection && current && c.id === current.id) b.setAttribute("aria-current", "true");
    var parts = [c.owner_id === (me && me.id) ? "My conversation" : "Shared conversation"];
    parts.push(c.matter_id ? "matter" : "office");
    parts.push(c.visibility);
    if (c.draft && c.draft.text) parts.push("draft saved");
    parts.push("updated " + fmtTime(c.updated_at));
    b.textContent = parts.join(" · ");
    b.addEventListener("click", function () { openConversation(c.id); });
    li.appendChild(b);
    return li;
  }

  async function loadList(keepSelection, append) {
    var seq = append ? listSequence : ++listSequence;
    var epoch = listEpoch;
    try {
      var path = "/conversations";
      if (append) {
        if (!listNextCursor || listNextBefore == null) return;
        path += "?before=" + encodeURIComponent(String(listNextBefore)) + "&cursor=" + encodeURIComponent(listNextCursor);
      }
      var out = await api("GET", path);
      // A refresh that started or finished after this request must win. Load
      // more reuses listSequence, so listEpoch is what discards an append that
      // began while Refresh list was already in flight.
      if (seq !== listSequence || epoch !== listEpoch) return;
      var rows = out.conversations || [];
      if (!append) listEl.replaceChildren();
      rows.forEach(function (c) {
        listEl.appendChild(conversationListItem(c, keepSelection));
      });
      var page = out.page || {};
      listNextCursor = page.next_cursor || null;
      listNextBefore = page.next_before != null ? page.next_before : null;
      if (loadMoreBtn) loadMoreBtn.hidden = !(listNextCursor && listNextBefore != null);
      listEmptyEl.hidden = listEl.children.length > 0;
      if (!append) listEpoch++;
      if (!append && keepSelection) await reconcileActiveConversation(seq);
    } catch (e) {
      if (seq !== listSequence || epoch !== listEpoch) return;
      notice(e.message);
    }
  }

  // ---------------------------------------------------------------- actions

  root.querySelector("[data-chat-new]").addEventListener("click", async function () {
    var button = this;
    button.disabled = true;
    try {
      await flushDraft();
      var view = await api("POST", "/conversations", newMatterEl.value ? {matter_id: newMatterEl.value} : {});
      await loadList(false, false);
      await openConversation(view.id);
    } catch (e) {
      notice(e.message);
    } finally {
      button.disabled = false;
    }
  });

  root.querySelector("[data-chat-refresh]").addEventListener("click", function () { loadList(true, false); });
  if (loadMoreBtn) {
    loadMoreBtn.addEventListener("click", async function () {
      loadMoreBtn.disabled = true;
      try { await loadList(true, true); }
      finally { loadMoreBtn.disabled = false; }
    });
  }

  textEl.addEventListener("input", markDraftDirty);
  textEl.addEventListener("blur", function () { saveDraft(); });

  composerEl.addEventListener("submit", async function (e) {
    e.preventDefault();
    var sel = selection();
    if (!sel) { notice("Choose an approved model before sending."); return; }
    if (sel.blocked) { showBlocked(sel.blocked_reason + " Your draft text is kept."); return; }
    if (!current) return;
    var threadID = current.id;
    var endpoint = "/conversations/" + encodeURIComponent(threadID);
    sendBtn.disabled = true;
    try {
      var body = {
        text: textEl.value,
        connection_id: sel.connection_id,
        connection_revision: sel.connection_revision,
        model: sel.model,
        effort: sel.effort
      };
      await flushDraft();
      if (!current || current.id !== threadID) return;
      await api("POST", endpoint + "/messages", body);
      if (!current || current.id !== threadID || textEl.value !== body.text) return;
      textEl.value = "";
      draftDirty = false;
      needsPick = false;
      showBlocked("");
      // The send carries the text, so the stored draft no longer needs it.
      try {
        var updated = await api("PATCH", endpoint, {version: draftVersion != null ? draftVersion : current.version, draft_text: ""});
        if (current && current.id === threadID && updated.version >= current.version) {
          current = updated;
          draftVersion = updated.version;
        }
      } catch (e2) { /* the draft clearing is best-effort; the message is sent */ }
      notice("");
      await refreshThread();
      loadList(true, false);
    } catch (e) {
      // A refused selection keeps the draft exactly as typed; the user picks
      // a current model (or effort) before the next send. No fallback happens.
      if (!current || current.id !== threadID) return;
      notice(e.message);
      if (e.status === 409) needsPick = true;
      updateSendState();
    } finally {
      updateSendState();
    }
  });

  sharedEl.addEventListener("change", async function () {
    if (!current) return;
    var threadId = current.id;
    var opened = openSequence;
    var visibility = sharedEl.checked ? "shared" : "private";
    try {
      await flushDraft();
      if (!current || current.id !== threadId || opened !== openSequence) return;
      var updated = await api("PATCH", "/conversations/" + encodeURIComponent(threadId), {version: draftVersion != null ? draftVersion : current.version, visibility: visibility});
      if (!current || current.id !== threadId || opened !== openSequence) return;
      current = updated;
      draftVersion = updated.version;
      notice(visibility === "private" ? "Conversation is private again; every share was revoked." : "Conversation is shared. Add colleagues below.");
      renderThread();
      loadList(true, false);
    } catch (e) {
      if (current && current.id === threadId && opened === openSequence) {
        sharedEl.checked = !sharedEl.checked;
        notice(e.message);
      }
    }
  });

  shareForm.addEventListener("submit", function (e) { e.preventDefault(); });
  root.querySelector("[data-chat-share-add]").addEventListener("click", async function () {
    var userId = shareUserEl.value;
    if (!userId) { notice("Choose a colleague to share with."); return; }
    try {
      await api("POST", "/conversations/" + encodeURIComponent(current.id) + "/shares", {user_id: userId});
      shareUserEl.value = "";
      notice("Conversation shared.");
      await refreshThread();
    } catch (e) {
      notice(e.message);
    }
  });

  filingForm.addEventListener("submit", async function (e) {
    e.preventDefault();
    var thread = current;
    if (!thread) return;
    var body = {destination: filingDestEl.value};
    if (body.destination === "matter") {
      if (!thread.matter_id) { notice("This office conversation has no matter context. File the transcript to the office library."); return; }
      if (!filingFolderEl.value) { notice("Choose a matter folder before filing."); return; }
      body.matter_id = thread.matter_id;
      body.folder_id = filingFolderEl.value;
    }
    try {
      var out = await api("POST", "/conversations/" + encodeURIComponent(thread.id) + "/filing", body);
      if (!current || current.id !== thread.id) return;
      filingStateEl.textContent = out.created
        ? "Transcript filed " + fmtTime(out.filing.created_at) + "."
        : "Transcript is unchanged; the existing filing already holds it.";
      await refreshThread();
    } catch (e2) {
      notice(e2.message);
    }
  });

  if (taskSearchEl) {
    taskSearchEl.addEventListener("input", function () {
      clearTaskSelection();
      taskNextCursor = null;
      invalidateTaskSearch();
      if (taskSearchTimer) clearTimeout(taskSearchTimer);
      taskSearchTimer = setTimeout(function () { searchTaskCards(false); }, 200);
    });
    taskSearchEl.addEventListener("focus", function () { searchTaskCards(false); });
  }
  if (taskMoreEl) {
    taskMoreEl.addEventListener("click", function () { searchTaskCards(true); });
  }
  if (filingFolderEl) {
    filingFolderEl.addEventListener("change", function () {
      if (filingFolderEl.value) folderSelectionInvalidated = false;
      syncFilingDestination();
    });
  }

  taskLinkForm.addEventListener("submit", async function (e) {
    e.preventDefault();
    var taskId = (taskIdEl && taskIdEl.value || "").trim();
    var visible = taskId && taskResultsEl.querySelector('button[data-card-id="' + taskId + '"]');
    if (!taskId || !visible) { notice("Search by title or owner, then choose a board card."); return; }
    try {
      await api("POST", "/conversations/" + encodeURIComponent(current.id) + "/task-links", {task_id: taskId});
      clearTaskSelection();
      if (taskSearchEl) taskSearchEl.value = "";
      notice("Card linked.");
      await refreshThread();
    } catch (e2) {
      notice(e2.message);
    }
  });

  async function loadShareUsers() {
    if (usersCache || !isOwner) return;
    try {
      // Colleagues come from the staff directory (CORE-19), which every firm
      // role may read. /api/v1/users is administrator-only and refuses the
      // ordinary owner, so it cannot feed this selector.
      var cache = {};
      var cursor = "";
      var pages = 0;
      for (;;) {
        var q = "?active=true" + (cursor ? "&cursor=" + encodeURIComponent(cursor) : "");
        var res = await fetch("/api/v1/user-directory" + q, {credentials: "same-origin", headers: {Accept: "application/json"}});
        var out = await res.json().catch(function () { return null; });
        if (!res.ok) throw new Error((out && (out.message || (out.error && out.error.message))) || "Colleagues could not be loaded.");
        ((out && out.data) || []).forEach(function (u) {
          if (!u.active) return;
          if (!(u.roles || []).some(function (r) { return staffRoles.indexOf(r) !== -1; })) return;
          cache[u.id] = u;
        });
        cursor = (out && out.page && out.page.next_cursor) || "";
        pages += 1;
        if (!cursor || pages > 100) break;
      }
      usersCache = cache;
      shareUserEl.replaceChildren();
      var placeholder = document.createElement("option");
      placeholder.value = "";
      placeholder.textContent = "Choose a colleague";
      shareUserEl.appendChild(placeholder);
      Object.keys(cache).forEach(function (id) {
        if (id === current.owner_id) return;
        var el = document.createElement("option");
        el.value = id;
        el.textContent = cache[id].name;
        shareUserEl.appendChild(el);
      });
      renderShares();
    } catch (e) {
      notice(e.message);
    }
  }

  // ---------------------------------------------------------------- start

  picker = window.PasuPicker;
  if (!picker) { notice("The model picker could not be loaded."); return; }
  picker = picker.create({
    mount: pickerMount,
    label: "Model",
    load: loadModels,
    onChange: function (sel) {
      needsPick = false;
      var reason = sel ? sel.blocked_reason : "";
      showBlocked(reason ? reason + " Your draft text is kept." : "");
      markDraftDirty();
      updateSendState();
    },
    onRefresh: function (sel) {
      var reason = sel ? sel.blocked_reason : "";
      if (reason) {
        showBlocked(reason + " Your draft text is kept.");
      } else if (!needsPick) {
        showBlocked("");
      }
      updateSendState();
    }
  });

  (async function init() {
    try {
      var res = await fetch("/api/v1/me", {credentials: "same-origin", headers: {Accept: "application/json"}});
      me = await res.json();
    } catch (e) {
      me = null;
    }
    await loadList(false, false);
    var wanted = new URLSearchParams(window.location.search).get("conversation");
    if (wanted) await openConversation(wanted);
  })();
})();
