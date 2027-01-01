// Pasu's chat page. The template draws the page; this script drives the
// /api/v1/pasu/chat endpoints. pasu-picker.js picks the model and its effort, and
// pasu-markdown.js draws replies.
//
// Behaviour notes:
// - The page opens on a new chat with the box ready to type in. Nothing is stored on the
//   server until the first message is sent; words not yet sent stay in this tab.
// - A chat that exists keeps its draft on the server (debounced, on blur, and before
//   switching) with the conversation's optimistic version; a blocked selection blocks Send
//   but never discards the text.
// - A reply shows as it is written, over one stream per pending message. The conversation
//   detail is polled beside it, slowly, and faster where no stream can be had. The model
//   list is fetched when the picker opens, never polled, and sending
//   never health checks a provider.
// - A send that the catalog refuses (409) keeps the text and requires a fresh pick before
//   the next send; there is no fallback model.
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
  var matterEl = root.querySelector("[data-chat-matter]");
  var matterButton = root.querySelector("[data-chat-matter-button]");
  var matterNameEl = root.querySelector("[data-chat-matter-name]");
  var matterPanel = root.querySelector("[data-chat-matter-panel]");
  var matterSearchEl = root.querySelector("[data-chat-matter-search]");
  var matterListEl = root.querySelector("[data-chat-matter-list]");
  var matterStatusEl = root.querySelector("[data-chat-matter-status]");
  var noticeAction = root.querySelector("[data-chat-notice-action]");
  var noticeClose = root.querySelector("[data-chat-notice-close]");
  var greetingEl = root.querySelector("[data-chat-greeting]");
  var readonlyEl = root.querySelector("[data-chat-readonly]");
  var scrollEl = root.querySelector("[data-chat-scroll]");
  var downBtn = root.querySelector("[data-chat-down]");
  var stopBtn = root.querySelector("[data-chat-stop]");
  var menuBtn = root.querySelector("[data-chat-menu]");
  var searchEl = root.querySelector("[data-chat-search]");
  var trashBtn = root.querySelector("[data-chat-trash]");
  var trashTitleEl = root.querySelector("[data-chat-trash-title]");
  var renameForm = root.querySelector("[data-chat-rename]");
  var renameTextEl = root.querySelector("[data-chat-rename-text]");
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
  var folderLoadSeq = 0;
  var filingConversationID = "";
  var filingMatterID = "";
  var selectedFilingFolderID = "";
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
  var controls = null; // the panel of pasu-chat-controls.js
  var controlsBtn = root.querySelector("[data-chat-controls-open]");
  var tuning = {}; // what a new chat has set in it: {system_prompt, settings}
  var tuneWaits = {}; // what the open chat has set in it that isn't saved yet
  var tuneTimer = null;
  var tuneSave = null;
  var live = null; // the reply being written: {id, source, text, open, due}
  var saving = 0; // changes to the open chat on their way to the server
  var sending = null; // the message on its way: {id: the chat it goes to, text: ...}
  var unsent = null; // a chat made for a first message that was then refused
  var pickedModel = false; // chosen by hand for the new chat, not the firm's default

  // Asking for a picture or a video in place of a reply (pasu_chat_make.go).
  var kindEl = root.querySelector("[data-chat-kind]");
  var shapeEl = root.querySelector("[data-chat-shape]");
  var lengthEl = root.querySelector("[data-chat-length]");
  var makingEl = root.querySelector("[data-chat-making]");
  var fromEl = root.querySelector("[data-chat-from]");
  var sendLabelEl = root.querySelector("[data-chat-send-label]");
  var making = null; // what makes them in this chat, and what it costs
  var makingLoad = 0;
  var makeFrom = null; // the message to change or to start from
  var shapeNames = {"16:9": "Wide (16:9)", "4:3": "Standard (4:3)", "1:1": "Square (1:1)", "9:16": "Tall (9:16)"};
  var replyHint = textEl.placeholder;

  var trashView = false;
  var searchTimer = null;
  var listedAt = 0;
  var lastDay = "";
  var renaming = "";
  var links = window.PasuConnections && root.querySelector("[data-chat-links]") ? window.PasuConnections.start(root, api, notice) : null;
  var files = null; // what goes with the next message, of pasu-chat-files.js
  var voice = null; // talking instead of typing, of pasu-chat-voice.js
  var newChats = 0; // tells one new chat from the next, before either has an ID
  var prompts = null; // the saved prompts, of pasu-chat-prompts.js
  var addBtn = root.querySelector("[data-chat-add]");
  var folderForm = root.querySelector("[data-chat-folder]");
  var folders = []; // the names of the caller's folders
  var openFolders = {}; // the folders that show their chats, by name
  var editing = ""; // the message that is being rewritten
  var asking = null; // the reply that gets another answer from the model picked next
  var shownOld = {}; // the replaced messages on view, by the first one's id
  var narrow = "(max-width: 55rem)";
  // The page can be about one bot. Then every chat on it is with that bot.
  var bot = root.getAttribute("data-chat-bot") || "";
  var botName = root.getAttribute("data-chat-bot-name") || "";
  var botAway = root.getAttribute("data-chat-bot-away") || "";
  var ofBot = bot || (root.getAttribute("data-chat-bots") !== null ? "none" : ""); // which chats the list holds
  var seen = ""; // the last answer that the server knows was read
  var zone = document.documentElement.getAttribute("data-time-zone") || undefined; // the firm's

  function store(kind) {
    try { return window[kind] || null; } catch (e) { return null; }
  }

  function kept(kind, key) {
    var at = key ? store(kind) : null;
    try { return (at && at.getItem(key)) || ""; } catch (e) { return ""; }
  }

  function keep(kind, key, value) {
    var at = key ? store(kind) : null;
    try {
      if (at && value) at.setItem(key, value);
      else if (at) at.removeItem(key);
    } catch (e) { /* a private window keeps nothing */ }
  }

  function matches(query) {
    return !!(window.matchMedia && window.matchMedia(query).matches);
  }

  function icon(name) {
    if (!document.createElementNS) return null;
    var svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
    svg.setAttribute("class", "chat-i");
    svg.setAttribute("aria-hidden", "true");
    var use = document.createElementNS("http://www.w3.org/2000/svg", "use");
    use.setAttribute("href", "#chat-i-" + name);
    svg.appendChild(use);
    return svg;
  }

  // labeled puts a drawing and words in a button or a link.
  function labeled(node, name, text) {
    var drawn = icon(name);
    if (drawn) node.appendChild(drawn);
    var words = document.createElement("span");
    words.textContent = text;
    node.appendChild(words);
    return node;
  }

  function tool(name, label, action) {
    var b = document.createElement("button");
    b.type = "button";
    b.className = "pasu-chat-tool";
    b.title = label;
    b.setAttribute("aria-label", label);
    var drawn = icon(name);
    if (drawn) b.appendChild(drawn);
    else b.textContent = label;
    b.addEventListener("click", action);
    return b;
  }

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
      filingMatterIneligibleEl.hidden = !hasMatter || !matterFilingReason;
      if (matterFilingReason) filingMatterIneligibleEl.textContent = matterFilingReason;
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
    if (filingSubmitEl) filingSubmitEl.disabled = matterFiling && !hasSelectedFilingFolder();
  }

  function hasSelectedFilingFolder() {
    return !!selectedFilingFolderID && filingFolderEl.value === selectedFilingFolderID;
  }

  function resetFilingContext(thread) {
    folderLoadSeq++;
    filingConversationID = thread ? thread.id : "";
    filingMatterID = thread ? thread.matter_id : "";
    selectedFilingFolderID = "";
    folderSelectionInvalidated = false;
    matterFilingEligible = false;
    matterFilingReason = "";
    filingDestEl.value = "office";
    filingFolderEl.replaceChildren();
    syncFilingDestination();
  }

  async function matterFilingRestriction(matterID) {
    try {
      var matter = await api("GET", "/matters/" + encodeURIComponent(matterID), undefined, "/api/v1");
      if (matter && matter.archived) return "This matter is archived. File the transcript to the office library.";
      if (!matter || matter.status !== "open") return "This matter is closed. File the transcript to the office library.";
      return "";
    } catch (e) {
      return "This matter is not available for filing. File the transcript to the office library.";
    }
  }

  async function loadFilingFolders() {
    var seq = ++folderLoadSeq;
    var matterID = filingMatterID;
    if (!matterID) return;
    // Clearing the options blocks submission during both requests. Keep the
    // choice separately so overlapping refreshes cannot forget a deleted folder.
    filingFolderEl.replaceChildren();
    syncFilingDestination();
    var reason = await matterFilingRestriction(matterID);
    if (seq !== folderLoadSeq) return;
    matterFilingReason = reason;
    matterFilingEligible = !reason;
    syncFilingDestination();
    if (filingDestEl.value !== "matter") return;

    try {
      var folders = await resourceList("/folders?matter_id=" + encodeURIComponent(matterID));
    } catch (e) {
      if (seq === folderLoadSeq) notice(e.message);
      return;
    }
    if (seq !== folderLoadSeq) return;
    if (selectedFilingFolderID && !folders.some(function (folder) { return folder.id === selectedFilingFolderID; })) {
      selectedFilingFolderID = "";
      folderSelectionInvalidated = true;
    }
    if (folderSelectionInvalidated) {
      filingFolderEl.add(new Option("Choose a matter folder", ""));
      notice("The previously selected folder is no longer available. Choose a folder before filing.");
    }
    folders.forEach(function (folder) {
      filingFolderEl.add(new Option(folder.name, folder.id));
    });
    if (selectedFilingFolderID) filingFolderEl.value = selectedFilingFolderID;
    else if (!folderSelectionInvalidated) selectedFilingFolderID = filingFolderEl.value;
    if (!folders.length) notice("This matter has no available folders.");
    syncFilingDestination();
  }

  filingDestEl.addEventListener("change", loadFilingFolders);

  // notice says one thing on the page, and in the open dialog, which covers it.
  function notice(message, action, run) {
    noticeEl.textContent = message;
    noticeEl.hidden = !message;
    if (noticeAction) {
      noticeAction.hidden = !message || !action;
      noticeAction.textContent = action || "";
      noticeAction.onclick = action ? function () { notice(""); run(); } : null;
    }
    var note = root.querySelector("dialog[open] [data-chat-dialog-note]");
    if (note) note.textContent = message;
  }
  if (noticeClose) noticeClose.addEventListener("click", function () { notice(""); });

  function fmtTime(value) {
    var d = new Date(value);
    return Number.isFinite(d.getTime()) ? d.toLocaleString([], {timeZone: zone, dateStyle: "medium", timeStyle: "short"}) : value;
  }

  function fmtClock(value) {
    var d = new Date(value);
    if (!Number.isFinite(d.getTime())) return value;
    if (dayNumber(d) !== dayNumber(new Date())) return fmtTime(value);
    return d.toLocaleTimeString([], {timeZone: zone, hour: "numeric", minute: "2-digit"});
  }

  // dayNumber counts days in the firm's time zone, so that Yesterday is yesterday there.
  function dayNumber(d) {
    var parts = {};
    new Intl.DateTimeFormat("en-US", {timeZone: zone, year: "numeric", month: "numeric", day: "numeric"}).formatToParts(d)
      .forEach(function (p) { parts[p.type] = Number(p.value); });
    return Math.round(Date.UTC(parts.year, parts.month - 1, parts.day) / 86400000);
  }

  function dayGroup(value) {
    var d = new Date(value);
    if (!Number.isFinite(d.getTime())) return "Earlier";
    var ago = dayNumber(new Date()) - dayNumber(d);
    if (ago <= 0) return "Today";
    if (ago === 1) return "Yesterday";
    if (ago <= 7) return "Previous 7 days";
    if (ago <= 30) return "Previous 30 days";
    return d.toLocaleDateString([], {timeZone: zone, month: "long", year: "numeric"});
  }

  // setState says which of its forms the page has: "loading", "new" before a chat exists,
  // "sending" while its first message makes it, "open", or "gone" when it was taken away.
  function setState(state) {
    root.setAttribute("data-chat-state", state);
    if (matterButton) matterButton.disabled = state !== "new";
    if (menuBtn) menuBtn.hidden = state !== "open" || !isOwner;
    if (readonlyEl) {
      var away = awayNow();
      readonlyEl.hidden = !(state === "open" && (!isOwner || away) || state === "new" && away);
      readonlyEl.textContent = away && (isOwner || !current) ? away + (current ? " You can still read this chat." : "") : "Shared with you. Only the person who started this chat can write in it.";
    }
    if (controlsBtn) controlsBtn.hidden = !(state === "new" || state === "sending" || state === "open" && isOwner);
    if (controls && controlsBtn.hidden) showControls(false);
    closeMenu();
    openMatters(false);
    if (links && (state === "new" || state === "open")) links.show(current && current.id, state === "new" || isOwner);
  }

  // awayNow says why the bot of this chat can't answer, or nothing.
  function awayNow() { return current ? (current.bot && current.bot.away) || "" : botAway; }

  // markSeen tells the server that the newest answer is on view, so the list of bots stops
  // counting it.
  function markSeen() {
    if (!current || !current.bot_id || !isOwner || document.hidden) return;
    var done = (current.messages || []).filter(function (m) { return m.role === "assistant" && m.state === "complete"; });
    var last = done.length ? done[done.length - 1].id : "";
    if (!last || last === seen) return;
    seen = last;
    api("POST", "/conversations/" + encodeURIComponent(current.id) + "/seen").then(refreshBots).catch(function () { seen = ""; });
  }

  function refreshBots() { if (window.PasuRail) window.PasuRail.refresh(); }

  function showMatter(name) {
    if (matterNameEl) matterNameEl.textContent = name || "Office";
  }

  // grow fits the box to what is written in it, up to the height the style sheet allows.
  function grow() {
    if (!textEl.style) return;
    textEl.style.height = "auto";
    textEl.style.height = textEl.scrollHeight + "px";
  }

  function setText(text) {
    textEl.value = text;
    grow();
  }

  // newTextKey is empty until the page knows whose words these are.
  function newTextKey() { return me && me.id ? "togavsu-chat-new " + me.id + (bot ? " " + bot : "") : ""; }

  // unsavedKey is where words wait that a closed or reloaded page had no time to save.
  function unsavedKey(id) { return "togavsu-chat-unsaved " + id; }

  // takeUnsaved puts them back, on the version that they were written on, so that a draft
  // saved in another tab since then is not overwritten.
  function takeUnsaved() {
    var held = null;
    try { held = JSON.parse(kept("sessionStorage", unsavedKey(current.id)) || "null"); } catch (e) { held = null; }
    if (!held || held.text === textEl.value) return;
    setText(held.text);
    if (held.version != null) draftVersion = held.version;
    markDraftDirty();
  }

  function atEnd() {
    return !scrollEl || scrollEl.scrollHeight - scrollEl.scrollTop - scrollEl.clientHeight < 80;
  }

  function toEnd() {
    if (scrollEl) scrollEl.scrollTop = scrollEl.scrollHeight;
    showDown();
  }

  function showDown() {
    if (downBtn) downBtn.hidden = atEnd() || threadEl.hidden;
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
    var kind = asksFor();
    // Without a model, Send stays on and says that one is needed.
    var holds = !!files && files.count() > 0;
    var talks = !!voice && voice.busy(); // the words come first, to be read
    sendBtn.disabled = talks || !!sending || !(textEl.value.trim() || holds) || (kind ? !making || !making[kind].ready : blocked || needsPick || !!(sel && sel.blocked));
    var waiting = !sending && !!current && isOwner && pendingIds(current).length > 0;
    if (stopBtn) stopBtn.hidden = !waiting;
    sendBtn.hidden = !!stopBtn && waiting;
  }

  function showBlocked(message) {
    blocked = !!message;
    blockedEl.textContent = message || "";
    blockedEl.hidden = !message || !!asksFor();
    updateSendState();
  }

  // ------------------------------------------------------ pictures and videos

  // asksFor is "picture" or "video", or empty for a reply.
  function asksFor() { return kindEl ? kindEl.value : ""; }

  function money(cents) {
    return cents < 100 ? Math.max(1, Math.round(cents)) + "¢" : "$" + (cents / 100).toFixed(2);
  }

  function changesVideo() { return !!makeFrom && makeFrom.media.kind === "video"; }

  function seconds() { return changesVideo() ? makeFrom.media.seconds : Number(lengthEl.value) || 8; }

  function fill(select, values, name, fallback) {
    var had = select.value;
    select.replaceChildren.apply(select, values.map(function (v) { return new Option(name(v), v); }));
    select.value = values.map(String).indexOf(had) !== -1 ? had : String(fallback);
  }

  // showMaking fits the message box to what is asked for, and says what it costs and what
  // happens to the words before anything is sent.
  function showMaking() {
    if (!kindEl) return;
    var kind = asksFor();
    var m = kind && making ? making[kind] : null;
    var video = kind === "video";
    if (kind) {
      fill(shapeEl, video ? ["16:9", "9:16"] : ["16:9", "4:3", "1:1", "9:16"], function (v) { return shapeNames[v]; }, "16:9");
      fill(lengthEl, (making && making.lengths) || [8], function (v) { return v + " seconds"; }, 8);
    }
    shapeEl.hidden = !kind || changesVideo();
    lengthEl.hidden = !video || changesVideo();
    textEl.placeholder = !kind ? replyHint : makeFrom && makeFrom.media.kind === kind ? "Say what to change" : video ? "Describe the video and its sound" : "Describe the picture";
    fromEl.hidden = !kind || !makeFrom;
    if (makeFrom) {
      root.querySelector("[data-chat-from-text]").textContent = (makeFrom.media.kind === kind ? "Changing" : "Starting from") + " this " + makeFrom.media.kind + ": " + makeFrom.make.text;
    }
    var cost = m && m.ready && m.cents ? " · about " + money(m.cents * (video ? seconds() : 1)) : "";
    var label = kind ? "Make " + kind + cost : "Send";
    sendLabelEl.textContent = kind ? label : "";
    sendLabelEl.hidden = !kind;
    sendBtn.classList.toggle("is-worded", !!kind);
    sendBtn.setAttribute("aria-label", label);
    sendBtn.title = label;
    makingEl.hidden = !kind;
    blockedEl.hidden = !blockedEl.textContent || !!kind;
    if (kind) {
      var says = [];
      if (!m) says.push("Looking up the model…");
      else if (!m.ready) says.push(m.why);
      else {
        says.push("Made by " + m.model_name + ", through " + m.connection_name + "." + (cost ? "" : " Togavsu doesn't know its price."));
        if (!m.client_files) says.push("Keep client details out: " + m.connection_name + " may not read client files, and Google uses what a free key sends to improve its products.");
        says.push("Google puts a hidden mark in it that says AI made it.");
        if (video) says.push("You can leave this page while it works.");
      }
      makingEl.textContent = says.join(" ");
      if (m && !m.ready && making.manage) {
        var link = document.createElement("a");
        link.href = making.manage;
        link.textContent = "Open AI and inference";
        makingEl.append(" ", link);
      }
    }
    updateSendState();
  }

  // loadMaking asks what makes them in the open chat, or in the new one with its matter.
  async function loadMaking() {
    if (!kindEl) return;
    var load = ++makingLoad;
    var path = "/making" + placeQuery();
    if (current) path = "/conversations/" + encodeURIComponent(current.id) + "/making";
    making = null;
    showMaking();
    try {
      var out = await api("GET", path);
      if (load !== makingLoad) return;
      making = out;
      showMaking();
    } catch (e) {
      if (load !== makingLoad) return;
      kindEl.value = "";
      showMaking();
      notice(e.message);
    }
  }

  // resetMaking goes back to asking for a reply, so that the next message costs nothing extra.
  function resetMaking() {
    if (!kindEl) return;
    makingLoad++;
    making = null;
    makeFrom = null;
    kindEl.value = "";
    showMaking();
  }

  function startFrom(m, kind) {
    makeFrom = m;
    kindEl.value = kind;
    loadMaking();
    shapeEl.value = m.make.shape;
    if (!shapeEl.value) shapeEl.value = "16:9";
    textEl.focus();
  }

  if (kindEl) {
    kindEl.addEventListener("change", function () {
      if (!asksFor()) { resetMaking(); return; }
      if (changesVideo() && asksFor() === "picture") makeFrom = null;
      if (making) showMaking();
      else loadMaking();
      textEl.focus();
    });
    lengthEl.addEventListener("change", showMaking);
    root.querySelector("[data-chat-from-clear]").addEventListener("click", function () { makeFrom = null; showMaking(); textEl.focus(); });
  }

  function mediaPath(m) { return base + "/messages/" + encodeURIComponent(m.id) + "/media"; }

  function actionButton(label, action) {
    var b = document.createElement("button");
    b.type = "button";
    b.textContent = label;
    b.addEventListener("click", action);
    return b;
  }

  // madeNode shows a finished picture or video and puts what can be done with it in actions.
  function madeNode(m, actions) {
    var box = document.createElement("div");
    box.className = "pasu-chat-made";
    var show = document.createElement(m.media.kind === "video" ? "video" : "img");
    show.setAttribute("data-shape", m.make.shape);
    show.src = mediaPath(m);
    if (m.media.kind === "video") {
      show.controls = true;
      show.preload = "metadata";
      show.setAttribute("aria-label", "Video: " + m.make.text);
    } else {
      show.alt = m.make.text;
    }
    box.appendChild(show);
    if (isOwner && !m.replaced) {
      actions.appendChild(actionButton("Change it", function () { startFrom(m, m.media.kind); }));
      if (m.media.kind === "picture") actions.appendChild(actionButton("Make a video from it", function () { startFrom(m, "video"); }));
    }
    var get = document.createElement("a");
    get.className = "button";
    get.href = mediaPath(m) + "?download=true";
    get.textContent = "Download";
    actions.appendChild(get);
    if (isOwner) {
      var said = document.createElement("p");
      said.className = "muted";
      said.setAttribute("role", "status");
      var save = actionButton("Save to files", function () {
        save.hidden = true;
        said.textContent = "";
        box.appendChild(saveForm(m, function (text) { save.hidden = false; save.focus(); said.textContent = text || ""; }));
      });
      actions.appendChild(save);
      box.appendChild(said);
    }
    return box;
  }

  // saveForm copies a made picture or video to the office files or to an open matter.
  function saveForm(m, done) {
    var form = document.createElement("form");
    form.className = "pasu-chat-save";
    var where = document.createElement("select");
    where.add(new Option("Office files", ""));
    var whereLabel = document.createElement("label");
    whereLabel.append("Save to", where);
    var folder = document.createElement("select");
    var folderLabel = document.createElement("label");
    folderLabel.append("Folder", folder);
    folderLabel.hidden = true;
    var go = document.createElement("button");
    go.type = "submit";
    go.textContent = "Save";
    form.append(whereLabel, folderLabel, go, actionButton("Close", function () { form.remove(); done(); }));
    var bound = current && current.matter_id;
    resourceList("/matters").then(function (matters) {
      matters.forEach(function (x) {
        if (x.status === "open" && !x.archived && (!bound || x.id === bound)) where.add(new Option(x.name || x.number || x.id, x.id));
      });
    }).catch(function (e) { notice(e.message); });
    where.addEventListener("change", async function () {
      var matter = where.value;
      folder.replaceChildren(new Option("No folder", ""));
      folderLabel.hidden = !matter;
      if (!matter) return;
      try {
        var folders = await resourceList("/folders?matter_id=" + encodeURIComponent(matter));
        if (where.value === matter) folders.forEach(function (f) { folder.add(new Option(f.name, f.id)); });
      } catch (e) { notice(e.message); }
    });
    form.addEventListener("submit", async function (e) {
      e.preventDefault();
      go.disabled = true;
      var body = {destination: where.value ? "matter" : "office"};
      if (where.value) body.matter_id = where.value;
      if (where.value && folder.value) body.folder_id = folder.value;
      try {
        var out = await api("POST", "/messages/" + encodeURIComponent(m.id) + "/media/filing", body);
        notice("");
        form.remove();
        done("Saved to " + where.options[where.selectedIndex].text + " as " + out.name + ".");
      } catch (err) {
        notice(err.message);
        go.disabled = false;
      }
    });
    return form;
  }

  // placeQuery says which chat this is, so that the server knows whether it counts as a client's.
  function placeQuery() {
    var params = [];
    if (current && current.id) params.push("conversation_id=" + encodeURIComponent(current.id));
    else if (!current && newMatterEl.value) params.push("matter_id=" + encodeURIComponent(newMatterEl.value));
    if (!current && bot) params.push("bot_id=" + encodeURIComponent(bot));
    if (files && files.count()) params.push("files=true");
    return params.length ? "?" + params.join("&") : "";
  }

  async function loadModels() {
    var q = placeQuery();
    var out = await window.PasuPicker.pages(function (cursor) {
      return api("GET", "/models" + q + (cursor ? (q ? "&" : "?") + "cursor=" + encodeURIComponent(cursor) : ""));
    });
    return out;
  }

  // ---------------------------------------------------------------- messages

  // copyText puts words on the clipboard. An address without https has no clipboard of its
  // own, so the older way stands in.
  async function copyText(text) {
    try {
      await navigator.clipboard.writeText(text);
      return true;
    } catch (e) { /* tried below */ }
    var box = document.createElement("textarea");
    box.value = text;
    box.className = "visually-hidden";
    root.appendChild(box);
    box.select();
    var ok = false;
    try { ok = document.execCommand("copy"); } catch (e) { ok = false; }
    box.remove();
    return ok;
  }

  function copyTool(text) {
    var b = tool("copy", "Copy", async function () {
      if (!await copyText(text)) { notice("The browser didn't allow copying. Select the text and copy it by hand."); return; }
      b.replaceChildren(icon("done"));
      setTimeout(function () { b.replaceChildren(icon("copy")); }, 1500);
    });
    return b;
  }

  function actOn(m, step, button) {
    return async function () {
      if (button) button.disabled = true;
      try {
        await api("POST", "/messages/" + encodeURIComponent(m.id) + "/" + step);
        notice("");
        await refreshThread();
      } catch (e) {
        notice(e.message);
        if (button) button.disabled = false;
      }
    };
  }

  function fmtDay(day) {
    var d = new Date(day + "T12:00:00Z");
    return Number.isFinite(d.getTime()) ? d.toLocaleDateString([], {timeZone: "UTC", weekday: "short", month: "short", day: "numeric", year: "numeric"}) : day;
  }

  // offerNode is one thing that a bot offered to do: what it is, whole, with yes and no, and
  // afterwards what became of it.
  function offerNode(m, o) {
    var card = document.createElement("section");
    card.className = "pasu-chat-offer is-" + o.state;
    var line = function (tag, text, className) {
      var el = document.createElement(tag);
      if (className) el.className = className;
      el.textContent = text;
      card.appendChild(el);
      return el;
    };
    var states = {open: "to do again", done: "done", waived: "waived"};
    var use = null; // one use of a connection, whose words can be changed first
    if (o.do === "add_task") {
      line("p", current && current.matter_id ? "A new task on this matter, for you" : "A new task for you", "muted");
      line("b", o.title);
      if (o.due) line("p", "Due " + fmtDay(o.due));
      if (o.details) line("p", o.details);
    } else if (o.do === "change_task") {
      line("p", "A change to your task", "muted");
      line("b", o.task_title);
      if (o.task_state) line("p", "Mark it as " + states[o.task_state]);
      if (o.title) line("p", "Call it: " + o.title);
      if (o.due) line("p", "Due " + fmtDay(o.due) + (o.task_due ? ", not " + fmtDay(o.task_due) : ""));
    } else if (o.do === "start_meeting") {
      line("p", "Listen to this meeting, and put each assignment on the board for whoever has to do it", "muted");
      line("b", o.title);
    } else if (o.do === "use_connection") {
      use = window.PasuConnections.offer(card, o);
    } else {
      line("p", current && current.matter_id ? "Remember this about the matter" : "Remember this in every chat with your bots", "muted");
      line("b", o.text);
    }
    var foot = document.createElement("p");
    foot.className = "pasu-chat-offer-foot";
    var say = function (label, decision, className) {
      var b = document.createElement("button");
      b.type = "button";
      b.textContent = label;
      if (className) b.className = className;
      b.addEventListener("click", async function () {
        foot.querySelectorAll("button").forEach(function (x) { x.disabled = true; });
        try {
          var done = await api("POST", "/messages/" + encodeURIComponent(m.id) + "/offers/" + encodeURIComponent(o.id), use && decision === "yes" && use.changed() ? {decision: decision, with: use.changed()} : {decision: decision});
          var made = (done.offers || []).filter(function (x) { return x.id === o.id && x.meeting_id; })[0];
          if (made && decision === "yes") { window.location.href = "/pasu/meetings/" + encodeURIComponent(made.meeting_id) + "?listen=1"; return; }
          notice("");
          await refreshThread();
          if (use && decision === "yes") toEnd(); // the answer comes below
        } catch (e) {
          notice(e.message);
          foot.querySelectorAll("button").forEach(function (x) { x.disabled = false; });
        }
      });
      foot.appendChild(b);
    };
    var words = document.createElement("span");
    if (o.state === "open" && isOwner && !m.replaced) {
      say(use ? use.yes : o.do === "start_meeting" ? "Start listening" : o.do === "add_task" ? "Yes, add it" : o.do === "remember" ? "Yes, remember it" : "Yes, change it", "yes", "pasu-chat-yes");
      if (use && Object.keys(o.with || {}).length) {
        var edit = document.createElement("button");
        edit.type = "button";
        edit.textContent = "Change it";
        edit.addEventListener("click", function () { edit.remove(); use.change(); });
        foot.appendChild(edit);
      }
      say("No", "no");
    } else {
      words.textContent = {open: "Not answered.", done: use ? "You said yes." : o.do === "start_meeting" ? "" : o.do === "add_task" ? "It is on your board." : o.do === "remember" ? "Your bots know it now." : "Changed.",
        declined: "You said no.", undone: o.do === "add_task" ? "Taken back. The task is marked as waived." : "Taken back."}[o.state];
      foot.appendChild(words);
    }
    if (o.state === "done" && isOwner) {
      if (o.meeting_id) {
        var open = document.createElement("a");
        open.href = "/pasu/meetings/" + encodeURIComponent(o.meeting_id);
        open.textContent = "Open the meeting";
        foot.appendChild(open);
      }
      if (o.task_id) {
        var see = document.createElement("a");
        see.href = "/pasu?view=" + (current && current.matter_id ? "firm" : "my") + "&card=" + encodeURIComponent(o.task_id);
        see.textContent = "See it";
        foot.appendChild(see);
      }
      if (o.do !== "start_meeting" && !use) say("Undo", "undo");
    }
    card.appendChild(foot);
    return card;
  }

  // yesToAll answers a list that is right as it stands. Each one is done by itself, so one that
  // can't be done stays open and the others are not lost.
  function yesToAll(m, offers) {
    var foot = document.createElement("p");
    foot.className = "pasu-chat-offer-foot pasu-chat-offer-all";
    var b = document.createElement("button");
    b.type = "button";
    b.className = "pasu-chat-yes";
    b.textContent = "Yes to all " + offers.length;
    b.addEventListener("click", async function () {
      b.closest(".pasu-chat-message").querySelectorAll(".pasu-chat-offer-foot button").forEach(function (x) { x.disabled = true; });
      var wrong = "";
      for (var i = 0; i < offers.length; i++) {
        b.textContent = "Doing " + (i + 1) + " of " + offers.length + "…";
        try {
          await api("POST", "/messages/" + encodeURIComponent(m.id) + "/offers/" + encodeURIComponent(offers[i].id), {decision: "yes"});
        } catch (e) { wrong = e.message; }
      }
      notice(wrong);
      try { await refreshThread(); } catch (e) { notice(e.message); }
    });
    foot.appendChild(b);
    return foot;
  }

  function plainBody(text) {
    var body = document.createElement("p");
    body.className = "pasu-chat-body";
    body.textContent = text;
    return body;
  }

  function replyBody(text) {
    text = text.replace(/(^|\n)[ \t]*```offer[\s\S]*$/, ""); // an offer shows as a card once the answer is whole
    if (!window.PasuMarkdown) return plainBody(text);
    var body = window.PasuMarkdown.render(text);
    body.className += " pasu-chat-body";
    return body;
  }

  // askAgain gets another answer in place of m: from the same model, or from the one given.
  async function askAgain(m, sel) {
    if (sending || !current || !isOwner) return;
    if (pendingIds(current).length) { notice("Wait for the reply, or stop it first."); return; }
    var id = current.id;
    var body = sel ? {connection_id: sel.connection_id, connection_revision: sel.connection_revision, model: sel.model, effort: sel.effort || ""} : undefined;
    try {
      await saveTuning();
      await api("POST", "/messages/" + encodeURIComponent(m.id) + "/retry", body);
      notice("");
      if (current && current.id === id) { await refreshThread(); toEnd(); }
      loadList(true, false);
    } catch (e) {
      notice(e.message);
    }
  }

  function openAgain(anchor, m) {
    var sel = selection();
    var items = [{text: "Same model", icon: "again", run: function () { askAgain(m); }}];
    if (sel && !sel.blocked && !(sel.connection_id === m.connection_id && sel.model === m.model)) {
      items.push({text: sel.model_name || sel.model, icon: "again", run: function () { askAgain(m, sel); }});
    }
    items.push({text: "Another model…", icon: "more", run: function () {
      // The list of models closes on any press outside it, this one included, so it opens after.
      setTimeout(function () {
        var trigger = pickerMount.querySelector("button");
        if (!trigger || !current) return;
        asking = {id: current.id, message: m};
        trigger.focus();
        trigger.click();
      }, 0);
    }});
    openMenu(anchor, items);
  }

  // editNode is a message of the owner's while they rewrite it.
  function editNode(m) {
    var li = document.createElement("li");
    li.className = "pasu-chat-message is-user is-editing";
    li.setAttribute("data-message-id", m.id);
    var form = document.createElement("form");
    form.className = "pasu-chat-edit";
    var box = document.createElement("textarea");
    box.value = m.body;
    box.maxLength = 16000;
    box.setAttribute("aria-label", "Edit your message");
    var fit = function () { if (box.style) { box.style.height = "auto"; box.style.height = box.scrollHeight + "px"; } };
    var stop = function () { editing = ""; renderMessages(); textEl.focus(); };
    var foot = document.createElement("p");
    foot.className = "pasu-chat-message-actions";
    var back = document.createElement("button");
    back.type = "button";
    back.textContent = "Cancel";
    back.addEventListener("click", stop);
    var go = document.createElement("button");
    go.type = "submit";
    go.textContent = "Send";
    foot.appendChild(back);
    foot.appendChild(go);
    form.appendChild(box);
    form.appendChild(foot);
    li.appendChild(form);
    box.addEventListener("input", fit);
    box.addEventListener("keydown", function (e) {
      if (e.key === "Escape") { e.preventDefault(); stop(); }
      if (e.key === "Enter" && (e.ctrlKey || e.metaKey)) { e.preventDefault(); form.requestSubmit(); }
    });
    form.addEventListener("submit", async function (e) {
      e.preventDefault();
      if (!box.value.trim() && !(m.attachments || []).length) return;
      go.disabled = true;
      if (!await sendEdit(m, box.value)) go.disabled = false;
    });
    setTimeout(function () { fit(); box.focus(); }, 0);
    return li;
  }

  // sendEdit sends new words in place of an earlier message. The chat goes on from there, and
  // what stood there before stays to be read.
  async function sendEdit(m, text) {
    var sel = selection();
    if (!sel || needsPick || blocked || sel.blocked) { notice("Choose a model before sending."); return false; }
    if (sending || !current || !isOwner) return false;
    if (pendingIds(current).length) { notice("Wait for the reply, or stop it first."); return false; }
    var id = current.id;
    var body = {text: text, connection_id: sel.connection_id, connection_revision: sel.connection_revision, model: sel.model, effort: sel.effort, replaces: m.id};
    if (m.attachments) body.attachments = m.attachments.map(function (a) { return {file_id: a.file_id, version_id: a.version_id}; });
    try {
      await saveTuning();
      await api("POST", "/conversations/" + encodeURIComponent(id) + "/messages", body);
      editing = "";
      notice("");
      if (current && current.id === id) { await refreshThread(); toEnd(); }
      loadList(true, false);
      return true;
    } catch (e) {
      notice(e.message);
      return false;
    }
  }

  // oldNode stands for messages that an edit or another answer replaced.
  function oldNode(first, count) {
    var li = document.createElement("li");
    li.className = "pasu-chat-old";
    var b = document.createElement("button");
    b.type = "button";
    var open = !!shownOld[first];
    b.setAttribute("aria-expanded", String(open));
    labeled(b, "open", "Earlier version, " + count + (count === 1 ? " message" : " messages"));
    b.addEventListener("click", function () {
      shownOld[first] = !open;
      renderMessages();
    });
    li.appendChild(b);
    return li;
  }

  function took(m) {
    var ms = new Date(m.updated_at) - new Date(m.created_at);
    if (!(ms > 0) || m.state !== "complete") return "";
    return "took " + (ms < 10000 ? (ms / 1000).toFixed(1) : Math.round(ms / 1000)) + " seconds";
  }

  function messageNode(m) {
    var mine = m.role === "user";
    var li = document.createElement("li");
    li.className = "pasu-chat-message " + (mine ? "is-user" : "is-reply") + " is-" + m.state + (m.replaced ? " is-replaced" : "");
    li.setAttribute("data-message-id", m.id);
    if (m.state === "pending") li.setAttribute("aria-busy", "true"); // read out once it is whole
    var head = document.createElement("header");
    var who = document.createElement("strong");
    var by = !mine && current ? current.bot : null;
    who.textContent = mine ? "You" : by ? by.name : bot ? botName : m.model_name || m.model || "Assistant";
    if (!mine && window.PasuRail && (by || bot)) {
      // The face at the top of the page stands in until the chat is made.
      var drawn = by ? window.PasuRail.face(by.face, m.state === "pending" ? "working" : "idle") : root.querySelector("[data-chat-bot-head] .bot-face").cloneNode(true);
      li.className += " has-face";
      head.appendChild(drawn);
    }
    var when = document.createElement("time");
    when.dateTime = m.created_at;
    when.textContent = fmtClock(m.created_at);
    head.appendChild(who);
    head.appendChild(when);
    li.appendChild(head);
    var actions = document.createElement("p");
    actions.className = "pasu-chat-message-actions";
    (m.steps || []).forEach(function (s) { li.appendChild(window.PasuConnections.step(s)); });
    if (m.body) li.appendChild(mine ? plainBody(m.body) : replyBody(m.body));
    if (m.body && !m.media) actions.appendChild(copyTool(m.body));
    if (m.media) li.appendChild(madeNode(m, actions));
    (m.attachments || []).forEach(function (ref) {
      var att = document.createElement("p");
      att.className = "pasu-chat-attachment";
      var file = document.createElement(ref.file_id ? "a" : "span");
      if (ref.file_id) file.href = "/files/" + encodeURIComponent(ref.file_id);
      labeled(file, "clip", ref.name || "Attached file");
      att.appendChild(file);
      li.appendChild(att);
    });
    (m.offers || []).forEach(function (o) { li.appendChild(offerNode(m, o)); });
    var asked = (m.offers || []).filter(function (o) { return o.state === "open" && o.do !== "start_meeting" && o.do !== "use_connection"; });
    if (asked.length > 1 && isOwner && !m.replaced) li.appendChild(yesToAll(m, asked));
    var note = document.createElement("p");
    note.className = "pasu-chat-state muted";
    if (m.state === "pending") note.textContent = m.make ? "Making the " + m.make.kind + "…" + (m.id ? " You can leave this page while it works." : "") : "Thinking…";
    else if (m.state === "failed") note.textContent = m.problem || "The reply failed.";
    else if (m.state === "cancelled") note.textContent = m.problem || "Stopped.";
    else note.hidden = true;
    li.appendChild(note);
    var route = null;
    if (!mine && m.connection_id) {
      route = document.createElement("p");
      route.className = "pasu-chat-route muted";
      var parts = [(m.make ? "Made by " : "Answered by ") + (m.model_name || m.model || "an unnamed model") + ", through " + (m.connection_name || m.connection_id)];
      if (m.effort) parts.push("effort " + m.effort);
      if (m.provider) parts.push("provider " + m.provider);
      if (m.marker) parts.push("privacy " + m.marker);
      if (m.media && m.media.cost_cents) parts.push("cost " + money(m.media.cost_cents));
      parts.push(fmtTime(m.updated_at));
      if (took(m)) parts.push(took(m));
      if (m.input_tokens || m.output_tokens) parts.push((m.input_tokens || 0).toLocaleString() + " tokens read, " + (m.output_tokens || 0).toLocaleString() + " written");
      if (m.retry_of) parts.push("asked again");
      route.textContent = parts.join(" · ");
      route.hidden = true;
      li.appendChild(route);
    }
    if (isOwner && m.id && mine && !m.make && !m.replaced) {
      actions.appendChild(tool("new", "Edit and send again", function () {
        editing = m.id;
        renderMessages();
      }));
    }
    if (isOwner && m.id && !m.replaced && (m.state === "failed" || m.state === "cancelled")) {
      var again = document.createElement("button");
      again.type = "button";
      again.textContent = "Try again";
      again.addEventListener("click", actOn(m, "retry", again));
      actions.appendChild(again);
    }
    if (isOwner && m.id && !mine && !m.make && !m.replaced && m.state !== "pending") {
      var anew = tool("again", "Ask for another answer", function () { openAgain(anew, m); });
      anew.setAttribute("aria-haspopup", "menu");
      anew.setAttribute("aria-expanded", "false");
      actions.appendChild(anew);
    }
    if (route && m.state !== "pending") {
      var about = tool("info", "How this was answered", function () {
        route.hidden = !route.hidden;
        about.setAttribute("aria-expanded", String(!route.hidden));
      });
      about.setAttribute("aria-expanded", "false");
      actions.appendChild(about);
    }
    li.appendChild(actions);
    return li;
  }

  // showSending puts the message on the page before the server has it. The page is drawn
  // again from what the server answers, or as it was when the message is refused.
  function showSending(text, held, by, make) {
    var now = new Date().toISOString();
    threadEl.hidden = false;
    threadEmptyEl.hidden = true;
    [
      {id: "", role: "user", body: text, state: "complete", created_at: now, updated_at: now, attachments: held.map(function (f) { return {name: f.name}; })},
      {id: "", role: "assistant", body: "", state: "pending", model: by.model, model_name: by.model_name, make: make, created_at: now, updated_at: now}
    ].forEach(function (m) { messagesEl.appendChild(messageNode(m)); });
    toEnd();
  }

  function pendingIds(view) {
    return (view.messages || []).filter(function (m) { return m.state === "pending"; }).map(function (m) { return m.id; });
  }

  function renderMessages() {
    var messages = (current && current.messages) || [];
    var rows = [];
    var old = null;
    messages.forEach(function (m) {
      if (!m.replaced) {
        old = null;
        rows.push({key: JSON.stringify([m, isOwner, editing === m.id]), draw: function () { return editing === m.id ? editNode(m) : messageNode(m); }});
        return;
      }
      if (!old) {
        var run = old = {first: m.id, count: 0};
        rows.push(run);
        run.draw = function () { return oldNode(run.first, run.count); };
      }
      old.count++;
      old.key = JSON.stringify([old.first, old.count, !!shownOld[old.first]]);
      if (shownOld[old.first]) rows.push({key: JSON.stringify([m]), draw: function () { return messageNode(m); }});
    });
    // A message that didn't change keeps its place on the page, or each refresh would undo
    // a selection and jump the reader.
    rows.forEach(function (row, i) {
      var there = messagesEl.children[i];
      if (there && there.dataset.key === row.key) return;
      var node = row.draw();
      node.dataset.key = row.key;
      if (there) there.replaceWith(node);
      else messagesEl.appendChild(node);
    });
    while (messagesEl.children.length > rows.length) messagesEl.children[rows.length].remove();
    threadEmptyEl.hidden = messages.length > 0 || isOwner;
  }

  function renderThread() {
    var view = current;
    var follow = atEnd();
    if (!sending || sending.id !== view.id) renderMessages();
    threadTitleEl.textContent = view.title || "New chat";
    threadMetaEl.textContent = !isOwner || view.visibility === "shared" ? "Shared" : "";
    showMatter(view.matter_name || (view.matter_id ? "Linked matter" : ""));
    filingStateEl.textContent = view.filing ? "Last filed " + fmtTime(view.filing.created_at) + " to " + (view.filing.destination === "matter" ? "the matter folder" : "the office library") + "." : "";
    if (view.id !== filingConversationID || view.matter_id !== filingMatterID) resetFilingContext(view);
    loadFilingFolders();
    renderShares();
    renderTaskLinks();
    followReply();
    schedulePoll();
    updateSendState();
    markSeen();
    if (follow) toEnd();
    else showDown();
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

  // An answer that has ended stays so, though a view that was read a moment before says that it
  // is still being written.
  var ended = {}; // message ID -> the message, as its stream gave it at the end

  function upToDate(view) {
    if (view.messages) view.messages = view.messages.map(function (m) { return m.state === "pending" && ended[m.id] || m; });
    return view;
  }

  function applyBackgroundRefresh(view) {
    // Keep draftVersion decoupled from background message/thread refreshes so
    // an edit made in another tab is never silently overwritten on the next
    // autosave. Surface a conflict immediately if the server draft moved ahead.
    // A save of our own that is still on its way is not another tab's.
    var remoteMoved = !saving && !draftSave && draftVersion != null && view.version > draftVersion;
    current = upToDate(view);
    isOwner = viewIsOwner(view);
    renderThread();
    if (remoteMoved && isOwner && !draftConflict) {
      showDraftConflict(view);
    }
  }

  function stopLive() {
    if (!live) return;
    live.source.close();
    live = null;
  }

  // drawLive puts the words that have arrived in the message's own place.
  function drawLive() {
    if (!live) return;
    live.due = false;
    var li = messagesEl.querySelector('li[data-message-id="' + live.id + '"]');
    if (!li || !live.text) return;
    var follow = atEnd();
    var body = replyBody(live.text);
    var there = li.querySelector(".pasu-chat-body");
    if (there) there.replaceWith(body);
    else li.insertBefore(body, li.querySelector(".pasu-chat-state"));
    li.querySelector(".pasu-chat-state").hidden = true;
    if (follow) toEnd();
    else showDown();
  }

  // followReply opens the stream of the reply that is being written.
  function followReply() {
    var ids = current ? pendingIds(current) : [];
    var id = ids[ids.length - 1];
    if (live && live.id === id) { drawLive(); return; }
    stopLive();
    if (!id || !window.EventSource) return;
    var mine = live = {id: id, source: new window.EventSource(base + "/messages/" + encodeURIComponent(id) + "/stream"), text: "", open: false, due: false};
    // The browser connects again by itself, and each connection starts from the first word.
    mine.source.addEventListener("open", function () {
      mine.text = "";
      mine.open = true;
      if (live === mine) schedulePoll();
    });
    mine.source.addEventListener("delta", function (e) {
      if (live !== mine) return;
      mine.text += JSON.parse(e.data).text;
      if (mine.due) return;
      mine.due = true;
      window.requestAnimationFrame(function () { if (live === mine) drawLive(); });
    });
    mine.source.addEventListener("doing", function (e) { // such as a look-up
      var li = live === mine && messagesEl.querySelector('li[data-message-id="' + mine.id + '"]');
      if (!li) return;
      var what = JSON.parse(e.data).text;
      var state = li.querySelector(".pasu-chat-state");
      state.textContent = what || "Thinking…";
      state.hidden = !what && !!mine.text;
    });
    mine.source.addEventListener("done", function (e) {
      if (live !== mine) return;
      stopLive();
      var settled = JSON.parse(e.data);
      ended[settled.id] = settled;
      if (!current) return;
      current.messages = (current.messages || []).map(function (m) { return m.id === settled.id ? settled : m; });
      renderThread();
    });
    mine.source.addEventListener("error", function () {
      if (live !== mine) return;
      mine.open = false;
      if (mine.source.readyState === 2) stopLive(); // refused for good: the poll below finds out why
      schedulePoll();
    });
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
        notice("The reply may still be coming, but this page lost touch: " + e.message, "Look again", function () {
          refreshThread().catch(function (err) { notice(err.message); });
        });
      }
    }, live && live.open ? 15000 : 1500);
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

  // leaveThread takes the open chat off the page.
  function leaveThread() {
    if (tuneTimer) { clearTimeout(tuneTimer); tuneTimer = null; }
    tuneWaits = {};
    tuning = {};
    openSequence++;
    stopLive();
    if (pollTimer) { clearInterval(pollTimer); pollTimer = null; }
    if (draftTimer) { clearTimeout(draftTimer); draftTimer = null; }
    current = null;
    newChats++;
    isOwner = false;
    draftDirty = false;
    draftVersion = null;
    needsPick = false;
    resetMaking();
    clearDraftConflict();
    showBlocked("");
    if (picker) picker.reset();
    messagesEl.replaceChildren();
    editing = "";
    asking = null;
    if (files) files.take();
    threadTitleEl.textContent = "New chat";
    threadMetaEl.textContent = "";
    threadEmptyEl.hidden = true;
    threadEl.hidden = true;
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
    resetFilingContext(null);
    setText("");
    sharedEl.checked = false;
    sharesListEl.replaceChildren();
    taskLinksEl.replaceChildren();
    filingStateEl.textContent = "";
    closeDialogs();
    markCurrent("");
    keepAddress("");
    if (downBtn) downBtn.hidden = true;
  }

  function dropUnavailableConversation() {
    navSequence++;
    leaveThread();
    composerEl.hidden = true;
    setState("gone");
    notice("This conversation is no longer available.", "New chat", function () { startNew(); });
  }

  function markCurrent(id) {
    Array.prototype.forEach.call(listEl.querySelectorAll("button"), function (b) {
      if (id && b.dataset.conversationId === id) b.setAttribute("aria-current", "true");
      else b.removeAttribute("aria-current");
    });
  }

  // keepAddress lets a reload, or a link that was copied, come back to the open chat.
  function keepAddress(id) {
    if (!window.history || !window.history.replaceState) return;
    var at = new URL(window.location.href);
    if (id) at.searchParams.set("conversation", id);
    else at.searchParams.delete("conversation");
    if (bot) at.searchParams.set("bot", bot);
    at.searchParams.set("view", "chat");
    window.history.replaceState(window.history.state, "", at);
  }

  // ---------------------------------------------------------------- a new chat

  // startNew opens the box for a chat that doesn't exist yet.
  async function startNew() {
    var nav = ++navSequence;
    try {
      await flushDraft();
    } catch (e) {
      notice(e.message);
      return;
    }
    if (nav !== navSequence) return;
    var typed = current ? "" : textEl.value;
    leaveThread();
    pickedModel = false;
    newMatterEl.value = "";
    showMatter("");
    setText(kept("sessionStorage", newTextKey()) || typed);
    composerEl.hidden = !!botAway;
    setState("new");
    if (controls) controls.show(tuning);
    notice("");
    showSide(false, true);
    updateSendState();
    if (botAway) return;
    if (!matches("(pointer: coarse)")) textEl.focus();
    loadStart(nav);
  }

  // loadStart puts the model for this kind of work in the picker.
  async function loadStart(nav) {
    var matter = newMatterEl.value;
    try {
      var about = (matter ? ["matter_id=" + encodeURIComponent(matter)] : []).concat(bot ? ["bot_id=" + encodeURIComponent(bot)] : []);
      var draft = await api("GET", "/start" + (about.length ? "?" + about.join("&") : ""));
      if (nav !== navSequence || current || matter !== newMatterEl.value) return;
      if (pickedModel) return;
      await applyDraftSelection(draft, openSequence, "");
    } catch (e) {
      if (nav === navSequence && !current) notice(e.message);
    }
    updateSendState();
  }

  function openMatters(show) {
    if (!matterPanel || matterPanel.hidden === !show) return;
    matterPanel.hidden = !show;
    matterButton.setAttribute("aria-expanded", String(show));
    if (!show) return;
    matterSearchEl.value = "";
    findMatters();
    matterSearchEl.focus();
  }

  var matterSearch = 0;
  async function findMatters() {
    var mine = ++matterSearch;
    var q = matterSearchEl.value.trim();
    matterStatusEl.textContent = "Looking…";
    try {
      var out = await api("GET", "/matters/lookup" + (q ? "?q=" + encodeURIComponent(q) : ""), undefined, "/api/v1");
      if (mine !== matterSearch) return;
      var rows = (out.data || []).map(function (m) { return {id: String(m.matter_id), name: m.label, client: m.client}; });
      matterListEl.replaceChildren();
      if (!q) rows.unshift({id: "", name: "Office", client: "No matter"});
      rows.slice(0, 50).forEach(function (row) {
        var li = document.createElement("li");
        var b = document.createElement("button");
        b.type = "button";
        var name = document.createElement("span");
        name.textContent = row.name;
        b.appendChild(name);
        if (row.client) {
          var client = document.createElement("small");
          client.textContent = row.client;
          b.appendChild(client);
        }
        if (row.id === newMatterEl.value) b.setAttribute("aria-current", "true");
        b.addEventListener("click", function () { chooseMatter(row); });
        li.appendChild(b);
        matterListEl.appendChild(li);
      });
      matterStatusEl.textContent = !rows.length ? "No matter matches." : out.more || rows.length > 50 ? "Type to find the rest." : "";
    } catch (e) {
      if (mine === matterSearch) matterStatusEl.textContent = e.message;
    }
  }

  async function chooseMatter(row) {
    openMatters(false);
    textEl.focus();
    if (current || row.id === newMatterEl.value) return;
    newMatterEl.value = row.id;
    if (files) files.draw();
    showMatter(row.id ? row.name : "");
    showBlocked("");
    needsPick = false;
    if (asksFor()) loadMaking();
    var nav = navSequence;
    if (!pickedModel) { await loadStart(nav); return; }
    // The model picked by hand stays, unless it may not do this kind of work.
    var sel = selection();
    try {
      var out = await loadModels();
      if (nav !== navSequence || current || row.id !== newMatterEl.value || !pickedModel) return;
      if (sel && out.options.some(function (o) { return window.PasuPicker.sameOption(o, sel); })) return;
      pickedModel = false;
      await loadStart(nav);
      var now = selection();
      notice((sel && (sel.model_name || sel.model) || "That model") + " may not be used for this matter." + (now ? " This chat uses " + (now.model_name || now.model) + "." : " Choose another model."));
    } catch (e) { /* the server checks the choice again when the message is sent */ }
  }

  if (matterButton) {
    matterButton.addEventListener("click", function () { openMatters(matterPanel.hidden); });
    matterSearchEl.addEventListener("input", function () {
      if (searchTimer) clearTimeout(searchTimer);
      searchTimer = setTimeout(findMatters, 200);
    });
    matterSearchEl.addEventListener("keydown", function (e) {
      if (e.key === "Enter") {
        e.preventDefault();
        var only = matterListEl.querySelectorAll("button");
        if (only.length && !e.isComposing) only[0].click();
      }
    });
    matterEl.addEventListener("keydown", function (e) {
      if (e.key !== "Escape" || matterPanel.hidden) return;
      e.preventDefault();
      openMatters(false);
      matterButton.focus();
    });
    document.addEventListener("click", function (e) {
      if (!matterPanel.hidden && !matterEl.contains(e.target)) openMatters(false);
    });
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
    if (!current) {
      keep("sessionStorage", newTextKey(), textEl.value);
      return;
    }
    draftDirty = true;
    keep("sessionStorage", unsavedKey(current.id), JSON.stringify({version: draftVersion, text: textEl.value}));
    if (draftConflict) return;
    if (draftTimer) clearTimeout(draftTimer);
    draftTimer = setTimeout(function () { saveDraft(); }, 1200);
  }

  async function saveDraft(forceVersion) {
    if (draftTimer) { clearTimeout(draftTimer); draftTimer = null; }
    while (tuneSave) await tuneSave.catch(function () {}); // two saves at once would look like two tabs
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
            current = upToDate(view);
            draftVersion = view.version;
            clearDraftConflict();
          }
          if (draftSnapshot() === snap) {
            draftDirty = false;
            keep("sessionStorage", unsavedKey(id), "");
          }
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

  // tune takes a change from the controls. A new chat keeps it here until it is made.
  function tune(part) {
    if (!current) { Object.assign(tuning, part); return; }
    Object.assign(tuneWaits, part);
    if (tuneTimer) clearTimeout(tuneTimer);
    tuneTimer = setTimeout(function () { saveTuning().catch(function () {}); }, 600);
  }

  // saveTuning sends what the controls changed, before the next message goes out with it.
  async function saveTuning() {
    if (tuneTimer) { clearTimeout(tuneTimer); tuneTimer = null; }
    // Another caller that waited too may have started the next save, which counts here as well.
    while (tuneSave) await tuneSave.catch(function () {});
    if (!current || !isOwner || !Object.keys(tuneWaits).length) return;
    var id = current.id;
    var path = "/conversations/" + encodeURIComponent(id);
    var part = tuneWaits;
    tuneWaits = {};
    saving++;
    tuneSave = (async function () {
      try {
        if (draftSave) await draftSave;
        for (var again = true; ; again = false) {
          var version = current && current.id === id && again ? (draftVersion != null ? draftVersion : current.version) : (await api("GET", path)).version;
          try {
            var updated = await api("PATCH", path, Object.assign({version: version}, part));
            if (current && current.id === id && updated.version >= current.version) {
              // Another tab's draft, if it is what moved the version, still has to be settled.
              if (again) draftVersion = updated.version;
              current = upToDate(updated);
            }
            if (controls) controls.say("Saved.");
            return;
          } catch (e) {
            if (e.status !== 409 || !again) throw e;
          }
        }
      } catch (e) {
        if (current && current.id === id) tuneWaits = Object.assign({}, part, tuneWaits);
        if (controls) controls.say("Not saved: " + e.message);
        throw e;
      } finally {
        saving--;
        tuneSave = null;
      }
    })();
    return tuneSave;
  }

  // A message that was refused after the person went on to another chat waits for them in its own.
  var refused = {}; // chat ID -> {text, files}; a reload finds the text in the session's store
  function refusedKey(id) { return "togavsu-chat-refused " + id; }

  function holdRefused(id, text, held) {
    var had = refused[id] || {text: kept("sessionStorage", refusedKey(id)) || "", files: []};
    refused[id] = {text: had.text ? had.text + "\n" + text : text, files: had.files.concat(held)};
    keep("sessionStorage", refusedKey(id), refused[id].text);
  }

  function takeRefused() {
    var id = current.id;
    var had = refused[id] || {text: kept("sessionStorage", refusedKey(id)) || "", files: []};
    var text = had.text;
    keep("sessionStorage", refusedKey(id), "");
    delete refused[id];
    if (had.files.length && files) files.put(had.files);
    if (!text) return;
    setText(textEl.value ? text + "\n" + textEl.value : text);
    markDraftDirty();
  }

  async function flushDraft() {
    if (current && isOwner) await saveTuning();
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
    if (opening !== openSequence || (current ? current.id : "") !== id) return;
    // Hydrate from server-computed stored metadata only; provider catalog
    // refresh is reserved strictly for opening the Model·Effort picker (P05-02).
    picker.setSavedSelection(draft, null);
    if (controls) controls.model();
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
      current = upToDate(fresh);
      draftVersion = fresh.version;
      keep("sessionStorage", unsavedKey(fresh.id), "");
      isOwner = viewIsOwner(fresh);
      draftDirty = false;
      needsPick = false;
      showBlocked("");
      setText(fresh.draft ? fresh.draft.text : "");
      sharedEl.checked = fresh.visibility === "shared";
      renderThread();
      if (isOwner) await applyDraftSelection(fresh.draft || {}, opening, fresh.id);
      updateSendState();
      notice("Loaded the newer saved draft.");
    });
  }

  // ---------------------------------------------------------------- thread

  // fresh says that the chat was just made on this page, which already shows its first message.
  async function openConversation(id, fresh) {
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
      stopLive();
      if (pollTimer) { clearInterval(pollTimer); pollTimer = null; }
      clearDraftConflict();
      taskNextCursor = null;
      invalidateTaskSearch();
      clearTaskSelection();
      current = upToDate(view);
      draftVersion = view.version;
      isOwner = viewIsOwner(view);
      needsPick = false;
      showBlocked("");
      editing = "";
      asking = null;
      if (!fresh) {
        resetMaking();
        messagesEl.replaceChildren();
        if (files) files.take();
        setText(view.draft ? view.draft.text : "");
        picker.reset();
      }
      threadEl.hidden = false;
      setState("open");
      tuneWaits = {};
      if (controls) controls.show(view);
      composerEl.hidden = !isOwner || !!awayNow();
      shareForm.hidden = !isOwner;
      filingForm.hidden = !isOwner;
      taskLinkEl.hidden = !isOwner;
      sharedEl.checked = view.visibility === "shared";
      renderThread();
      toEnd();
      keepAddress(id);
      markCurrent(id);
      notice("");
      showSide(false, true);
      if (isOwner) {
        loadShareUsers();
        if (fresh) {
          // The chat goes on with the model that its first message went to, and with what
          // was written while it was made.
          keep("sessionStorage", newTextKey(), "");
          draftDirty = true;
          saveDraft();
        } else {
          await applyDraftSelection(view.draft || {}, opening, id);
          if (opening !== openSequence || !current || current.id !== id) return;
          takeUnsaved();
          takeRefused();
        }
        searchTaskCards();
      }
      if (opening !== openSequence || !current || current.id !== id) return;
      updateSendState();
    } catch (e) {
      if (nav === navSequence) notice(e.message);
    }
  }

  // ---------------------------------------------------------------- list

  function isShared(c) { return c.owner_id !== (me && me.id); }

  // A chat that was opened and never written in says nothing in a list.
  function isBlank(c) {
    return c.message_count === 0 && !isShared(c) && c.visibility !== "shared" && !(c.draft && c.draft.text) && !(current && current.id === c.id);
  }

  function conversationListItem(c, keepSelection) {
    var li = document.createElement("li");
    li.className = "pasu-chat-item";
    var b = document.createElement(trashView ? "span" : "button");
    b.className = "pasu-chat-row";
    if (!trashView) {
      b.type = "button";
      b.dataset.conversationId = c.id;
      if (keepSelection && current && c.id === current.id) b.setAttribute("aria-current", "true");
      b.addEventListener("click", function () { openConversation(c.id); });
    }
    var name = document.createElement("span");
    name.className = "pasu-chat-name";
    name.textContent = c.title || "New chat";
    b.title = name.textContent;
    b.appendChild(name);
    var about = [];
    if (isShared(c)) about.push("Shared with you");
    if (c.matter_id) about.push(c.matter_name || "Linked matter");
    if (c.draft && c.draft.text) about.push("Draft");
    if (c.folder && searchEl && searchEl.value.trim()) about.push(c.folder);
    if (about.length) {
      var line = document.createElement("small");
      line.textContent = about.join(" · ");
      b.appendChild(line);
    }
    li.appendChild(b);
    if (trashView) {
      li.appendChild(tool("again", "Restore " + name.textContent, function () { restoreChat(c.id); }));
    } else if (!isShared(c)) {
      var more = tool("more", "More for " + name.textContent, function () {
        openMenu(more, [
          pinItem(c),
          {text: "Move to a folder", icon: "file", run: function () { openMove(c); }},
          {text: "Rename", icon: "new", run: function () { openRename(c.id, c.title); }},
          {text: "Delete", icon: "trash", danger: true, run: function () { trashChat(c.id); }}
        ]);
      });
      more.setAttribute("aria-haspopup", "menu");
      more.setAttribute("aria-expanded", "false");
      li.appendChild(more);
    }
    return li;
  }

  function heading(text) {
    var head = document.createElement("li");
    head.className = "pasu-chat-day";
    head.textContent = text;
    listEl.appendChild(head);
  }

  // addPlaces lists what is pinned, and the folders, above the days.
  function addPlaces(pinned, inside, keepSelection) {
    if (pinned.length) {
      heading("Pinned");
      pinned.forEach(function (c) { listEl.appendChild(conversationListItem(c, keepSelection)); });
    }
    if (!folders.length) return;
    heading("Folders");
    folders.forEach(function (name) {
      var li = document.createElement("li");
      li.className = "pasu-chat-item pasu-chat-folder";
      var b = document.createElement("button");
      b.type = "button";
      b.className = "pasu-chat-row";
      b.setAttribute("aria-expanded", String(!!openFolders[name]));
      labeled(b, "open", name).lastChild.className = "pasu-chat-name";
      b.addEventListener("click", function () {
        openFolders[name] = !openFolders[name];
        keep("localStorage", "togavsu-chat-folders", JSON.stringify(folders.filter(function (n) { return openFolders[n]; })));
        loadList(true, false);
      });
      li.appendChild(b);
      var more = tool("more", "More for the folder " + name, function () {
        openMenu(more, [
          {text: "Rename the folder", icon: "new", run: function () { renameFolder(name); }},
          {text: "Take all chats out", icon: "file", run: function () { moveFolder(name, ""); }}
        ]);
      });
      more.setAttribute("aria-haspopup", "menu");
      more.setAttribute("aria-expanded", "false");
      li.appendChild(more);
      listEl.appendChild(li);
      (inside[name] || []).forEach(function (c) {
        var item = conversationListItem(c, keepSelection);
        item.className += " is-inside";
        listEl.appendChild(item);
      });
    });
  }

  function addRows(rows, keepSelection) {
    rows.forEach(function (c) {
      if (!trashView && isBlank(c)) return;
      var day = dayGroup(trashView ? c.trashed_at : c.updated_at);
      if (day !== lastDay) {
        heading(day);
        lastDay = day;
      }
      listEl.appendChild(conversationListItem(c, keepSelection));
    });
  }

  async function loadList(keepSelection, append) {
    var seq = append ? listSequence : ++listSequence;
    var epoch = listEpoch;
    try {
      var params = ofBot ? ["bot_id=" + encodeURIComponent(ofBot)] : [];
      var also = params.length ? "&" + params[0] : "";
      var q = searchEl ? searchEl.value.trim() : "";
      if (q) params.push("q=" + encodeURIComponent(q));
      if (trashView) params.push("trashed=true");
      var placed = !q && !trashView;
      if (placed) params.push("place=loose");
      if (append) {
        if (!listNextCursor || listNextBefore == null) return;
        params.push("before=" + encodeURIComponent(String(listNextBefore)), "cursor=" + encodeURIComponent(listNextCursor));
      }
      // ponytail: 200 chats in one folder or pinned is the most that is listed
      var wide = Object.keys(openFolders).filter(function (n) { return openFolders[n]; });
      var got = await Promise.all([
        api("GET", "/conversations" + (params.length ? "?" + params.join("&") : ""))
      ].concat(!placed || append ? [] : [api("GET", "/conversations?place=pinned&limit=200" + also)].concat(wide.map(function (n) {
        return api("GET", "/conversations?limit=200&folder=" + encodeURIComponent(n) + also);
      }))));
      var out = got[0];
      // A refresh that started or finished after this request must win. Load
      // more reuses listSequence, so listEpoch is what discards an append that
      // began while Refresh list was already in flight.
      if (seq !== listSequence || epoch !== listEpoch) return;
      var rows = out.conversations || [];
      if (!append) {
        listEl.replaceChildren();
        lastDay = "";
        listedAt = Date.now();
        folders = out.folders || [];
        if (placed) {
          var inside = {};
          wide.forEach(function (n, i) { inside[n] = (got[i + 2] || {}).conversations || []; });
          addPlaces((got[1] || {}).conversations || [], inside, keepSelection);
        }
      }
      addRows(rows, keepSelection);
      var page = out.page || {};
      listNextCursor = page.next_cursor || null;
      listNextBefore = page.next_before != null ? page.next_before : null;
      if (loadMoreBtn) loadMoreBtn.hidden = !(listNextCursor && listNextBefore != null);
      listEmptyEl.hidden = listEl.children.length > 0;
      if (trashView || q) listEmptyEl.textContent = q ? "No chat matches." : "The trash is empty.";
      else listEmptyEl.textContent = "No chats yet.";
      if (!append) listEpoch++;
      if (!append && keepSelection) await reconcileActiveConversation(seq);
    } catch (e) {
      if (seq !== listSequence || epoch !== listEpoch) return;
      notice(e.message);
    }
  }

  // ---------------------------------------------------------------- actions

  root.querySelector("[data-chat-new]").addEventListener("click", function () { startNew(); });

  root.querySelector("[data-chat-refresh]").addEventListener("click", function () { loadList(true, false); });
  if (loadMoreBtn) {
    loadMoreBtn.addEventListener("click", async function () {
      loadMoreBtn.disabled = true;
      try { await loadList(true, true); }
      finally { loadMoreBtn.disabled = false; }
    });
  }

  textEl.addEventListener("input", function () {
    if (textEl.value === "/" && prompts) { textEl.value = ""; prompts.open(); }
    grow();
    markDraftDirty();
    updateSendState();
  });
  textEl.addEventListener("blur", function () { saveDraft(); });
  // Enter sends and Shift+Enter starts a line. On a phone's keyboard Enter starts a line,
  // since it has no Shift+Enter, and the button sends.
  textEl.addEventListener("keydown", function (e) {
    if (e.key !== "Enter" || e.shiftKey || e.altKey || e.isComposing || e.keyCode === 229) return;
    if (matches("(pointer: coarse)") && !matches("(any-pointer: fine)") && !e.ctrlKey && !e.metaKey) return;
    e.preventDefault();
    send();
  });

  composerEl.addEventListener("submit", function (e) {
    e.preventDefault();
    send();
  });

  if (stopBtn) {
    stopBtn.addEventListener("click", async function () {
      var ids = current ? pendingIds(current) : [];
      if (!ids.length) return;
      stopBtn.disabled = true;
      await actOn({id: ids[ids.length - 1]}, "cancel", null)();
      stopBtn.disabled = false;
      textEl.focus();
    });
  }

  async function send() {
    if (sending) return;
    if (voice && voice.busy()) { notice("Finish talking first. Your words come into the box, where you can fix them."); return; }
    var text = textEl.value;
    if (!text.trim() && !(files && files.count())) return;
    if (files && files.busy()) { notice("Wait until the files are uploaded."); return; }
    if (files && files.failed()) { notice("Leave out the file that was not uploaded, or add it again."); return; }
    var sel = selection();
    var kind = asksFor();
    if (kind) {
      if (!making || !making[kind].ready) return; // the box says why
      if (files && files.count()) { notice("A picture or video can't start from an attached file. Take the file out first."); return; }
    } else {
      if (!sel || needsPick) { notice("Choose a model before sending."); return; }
      if (sel.blocked) { showBlocked(sel.blocked_reason + " Your draft text is kept."); return; }
      if (blocked) return;
    }
    if (current && !isOwner) return;
    if (current && pendingIds(current).length) { notice("Wait for what Pasu is working on, or stop it first."); return; }
    if (draftConflict) { notice("Choose which draft to keep first."); return; }
    var body = {text: text};
    if (kind) {
      body.kind = kind;
      body.shape = changesVideo() ? makeFrom.make.shape : shapeEl.value;
      if (kind === "video") body.seconds = seconds();
      if (makeFrom) body.from = makeFrom.id;
    } else {
      body.connection_id = sel.connection_id;
      body.connection_revision = sel.connection_revision;
      body.model = sel.model;
      body.effort = sel.effort;
    }
    var mine = sending = {id: current ? current.id : "", text: text, kind: kind, files: files ? files.take() : []};
    if (draftTimer) { clearTimeout(draftTimer); draftTimer = null; }
    draftDirty = false;
    setText("");
    keep("sessionStorage", current ? unsavedKey(current.id) : newTextKey(), "");
    notice("");
    showSending(text, mine.files, kind ? making[kind] : sel, kind ? body : undefined);
    if (!current) setState("sending");
    updateSendState();
    try {
      if (current) await sendTo(current.id, body, mine.files);
      else await sendFirst(body, mine.files);
    } catch (e) {
      sending = null;
      sendRefused(mine, e);
    } finally {
      if (sending === mine) sending = null;
      updateSendState();
    }
  }

  // sendRefused puts the words back in the box. Nothing falls back to another model: a
  // refused choice needs a new pick first.
  function sendRefused(mine, e) {
    var here = (current ? current.id : "") === mine.id && !threadEl.hidden;
    if (here && files && mine.files.length) files.put(mine.files);
    if (!here) {
      notice("A message was not sent: " + e.message + (mine.id ? " Its words are back in that chat." : ""));
      if (mine.id) {
        holdRefused(mine.id, mine.text, mine.files);
        return;
      }
      keep("sessionStorage", newTextKey(), mine.text);
      if (!current && !textEl.value) setText(mine.text);
      return;
    }
    if (current) renderMessages();
    else {
      messagesEl.replaceChildren();
      threadEl.hidden = true;
      setState("new");
    }
    setText(textEl.value ? mine.text + "\n" + textEl.value : mine.text);
    markDraftDirty();
    notice(e.message);
    if (e.status === 409 && !mine.kind) needsPick = true;
    if (e.status === 409 && mine.kind && asksFor()) loadMaking();
    textEl.focus();
  }

  async function sendTo(threadID, body, held) {
    var endpoint = "/conversations/" + encodeURIComponent(threadID);
    if (draftSave) await draftSave;
    await saveTuning();
    var sel = selection();
    if (held.length) body.attachments = await files.bind(held, threadID);
    var out = await api("POST", endpoint + (body.kind ? "/making" : "/messages"), body);
    var still = function () { return current && current.id === threadID; };
    refreshBots();
    if (!still()) { loadList(true, false); return; }
    sending = null;
    if (body.kind) {
      out.assistant.model_name = (making && making[body.kind].model_name) || "";
      resetMaking();
    } else {
      needsPick = false;
      showBlocked("");
    }
    if (out && out.assistant) {
      if (!body.kind) out.assistant.model_name = (sel && sel.model === body.model && sel.model_name) || "";
      current.messages = (current.messages || []).concat([out.user, out.assistant]);
      renderThread();
      toEnd();
    }
    // The message carries the words, so the stored draft no longer needs them. It keeps the
    // model for the next message.
    var was = current.draft || {};
    var next = {draft_text: textEl.value};
    if (!body.kind) {
      next.draft_connection_id = body.connection_id;
      next.draft_connection_revision = body.connection_revision;
      next.draft_model = body.model;
      next.draft_effort = body.effort || "";
    }
    if (was.text || !body.kind && (was.connection_id !== body.connection_id || was.connection_revision !== body.connection_revision || was.model !== body.model || (was.effort || "") !== (body.effort || ""))) {
      saving++;
      try {
        next.version = draftVersion != null ? draftVersion : current.version;
        var updated = await api("PATCH", endpoint, next);
        if (still() && updated.version >= current.version) {
          current = upToDate(updated);
          draftVersion = updated.version;
        }
      } catch (e) { /* clearing the draft is best effort; the message is sent */ } finally {
        saving--;
      }
      if (!still()) return;
    }
    try { await refreshThread(); } catch (e) { notice(e.message); } // the message itself is sent
    loadList(true, false);
  }

  // sendFirst makes the chat and sends its first message.
  async function sendFirst(body, held) {
    var nav = navSequence;
    var matter = newMatterEl.value;
    var begin = Object.assign({}, tuning);
    if (matter) begin.matter_id = matter;
    if (bot) begin.bot_id = bot;
    var like = JSON.stringify(begin);
    if (!unsent || unsent.like !== like) unsent = {id: (await api("POST", "/conversations", begin)).id, like: like};
    var id = unsent.id;
    if (links) await links.keep(id);
    if (held.length) body.attachments = await files.bind(held, id);
    await api("POST", "/conversations/" + encodeURIComponent(id) + (body.kind ? "/making" : "/messages"), body);
    unsent = null;
    refreshBots();
    if (nav === navSequence) {
      sending = null;
      resetMaking();
      await openConversation(id, true);
    }
    loadList(true, false);
  }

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
      current = upToDate(updated);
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
      if (!hasSelectedFilingFolder()) { notice("Choose a matter folder before filing."); return; }
      body.matter_id = thread.matter_id;
      body.folder_id = selectedFilingFolderID;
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
      selectedFilingFolderID = filingFolderEl.value;
      folderSelectionInvalidated = !selectedFilingFolderID;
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
      notice("Task linked.");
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
    empty: "Choose a model",
    onChange: function (sel) {
      needsPick = false;
      filesHeld = false;
      var reason = sel ? sel.blocked_reason : "";
      showBlocked(reason ? reason + " Your draft text is kept." : "");
      if (!current) pickedModel = true;
      if (asking && sel && !reason && current && current.id === asking.id) askAgain(asking.message, sel);
      asking = null;
      markDraftDirty();
      updateSendState();
      if (controls) controls.model();
    },
    // A list that closes without a choice asks nobody again.
    onClose: function () { setTimeout(function () { asking = null; }, 0); },
    onRefresh: function (sel) {
      var reason = sel ? sel.blocked_reason : "";
      if (reason && filesHeld) {
        // The reason on view, the file, says more than that the list has no such model.
      } else if (reason) {
        showBlocked(reason + " Your draft text is kept.");
      } else if (!needsPick) {
        showBlocked("");
      }
      updateSendState();
    }
  });

  // ---------------------------------------------------------------- controls

  function showControls(show) {
    controls.open(show);
    controlsBtn.setAttribute("aria-expanded", String(show));
    if (!matches(narrow)) keep("localStorage", "togavsu-chat-controls", show ? "open" : "");
  }

  if (window.PasuChatControls && controlsBtn) {
    controls = window.PasuChatControls.create({
      root: root.querySelector("[data-chat-controls]"),
      bot: bot ? {name: botName, prompt: root.getAttribute("data-chat-bot-prompt") || ""} : null,
      defaults: function () { return api("GET", "/defaults"); },
      models: async function () { return (await loadModels()).options; },
      selection: selection,
      change: tune,
      saveMine: function (all) { return api("PUT", "/defaults", all); },
      saveFirm: function (text) { return api("PUT", "/defaults/firm", {system_prompt: text}); }
    });
    controlsBtn.addEventListener("click", function () { showControls(!controls.isOpen()); });
    root.querySelector("[data-chat-controls-close]").addEventListener("click", function () {
      showControls(false);
      controlsBtn.focus();
    });
  }

  // ---------------------------------------------------------------- menus and dialogs

  var menu = null;

  function closeMenu(back) {
    if (!menu) return;
    var at = menu;
    menu = null;
    at.anchor.setAttribute("aria-expanded", "false");
    at.el.remove();
    if (back) at.anchor.focus();
  }

  function openMenu(anchor, items) {
    var again = menu && menu.anchor === anchor;
    closeMenu();
    if (again) return;
    var el = document.createElement("div");
    el.className = "pasu-chat-menu";
    el.setAttribute("role", "menu");
    items.forEach(function (item) {
      var b = document.createElement("button");
      b.type = "button";
      b.setAttribute("role", "menuitem");
      if (item.danger) b.className = "is-danger";
      labeled(b, item.icon, item.text);
      b.addEventListener("click", function () { closeMenu(true); item.run(); });
      el.appendChild(b);
    });
    root.appendChild(el);
    var box = anchor.getBoundingClientRect();
    var below = box.bottom + el.offsetHeight + 8 < window.innerHeight;
    el.style.top = Math.max(8, below ? box.bottom + 4 : box.top - el.offsetHeight - 4) + "px";
    el.style.left = Math.max(8, Math.min(box.left, window.innerWidth - el.offsetWidth - 8)) + "px";
    menu = {el: el, anchor: anchor};
    anchor.setAttribute("aria-expanded", "true");
    el.querySelector("button").focus();
    el.addEventListener("keydown", function (e) {
      var all = Array.prototype.slice.call(el.querySelectorAll("button"));
      var at = all.indexOf(document.activeElement);
      if (e.key === "Escape") { e.preventDefault(); closeMenu(true); }
      else if (e.key === "Tab") closeMenu();
      else if (e.key === "ArrowDown") { e.preventDefault(); all[(at + 1) % all.length].focus(); }
      else if (e.key === "ArrowUp") { e.preventDefault(); all[(at - 1 + all.length) % all.length].focus(); }
      else if (e.key === "Home") { e.preventDefault(); all[0].focus(); }
      else if (e.key === "End") { e.preventDefault(); all[all.length - 1].focus(); }
    });
  }

  document.addEventListener("click", function (e) {
    if (menu && !menu.el.contains(e.target) && !menu.anchor.contains(e.target)) closeMenu();
  });

  function openDialog(name) {
    var d = root.querySelector('[data-chat-dialog="' + name + '"]');
    if (!d) return;
    d.querySelector("[data-chat-dialog-note]").textContent = "";
    d.showModal();
  }

  function closeDialogs() {
    Array.prototype.forEach.call(root.querySelectorAll("dialog"), function (d) { if (d.open) d.close(); });
  }

  Array.prototype.forEach.call(root.querySelectorAll("[data-chat-dialog-close]"), function (b) {
    b.addEventListener("click", closeDialogs);
  });
  Array.prototype.forEach.call(root.querySelectorAll("dialog"), function (d) {
    // A press on the dimmed page around the dialog lands on the dialog itself.
    d.addEventListener("click", function (e) { if (e.target === d) d.close(); });
  });

  if (menuBtn) {
    menuBtn.addEventListener("click", function () {
      if (!current || !isOwner) return;
      openMenu(menuBtn, [
        pinItem(current),
        {text: "Move to a folder", icon: "file", run: function () { openMove(current); }},
        {text: "Rename", icon: "new", run: function () { openRename(current.id, current.title); }},
        {text: "Share with colleagues", icon: "share", run: function () { openDialog("share"); }},
        {text: "File the transcript", icon: "file", run: function () { openDialog("filing"); }},
        {text: "Link a board task", icon: "task", run: function () { openDialog("tasklink"); }},
        {text: "Delete", icon: "trash", danger: true, run: function () { trashChat(current.id); }}
      ]);
    });
  }

  // tidy changes a chat's name or where it is kept, open or not.
  async function tidy(id, fields) {
    if (current && current.id === id) await flushDraft();
    var path = "/conversations/" + encodeURIComponent(id);
    saving++;
    try {
      var now = await api("GET", path);
      var updated = await api("PATCH", path, Object.assign({version: now.version}, fields));
      if (current && current.id === id) {
        if (draftVersion === now.version) draftVersion = updated.version;
        current = upToDate(updated);
        renderThread();
      }
    } finally {
      saving--;
    }
  }

  async function tidyAndList(id, fields) {
    try {
      await tidy(id, fields);
      loadList(true, false);
    } catch (e) {
      notice(e.message);
    }
  }

  function pinItem(c) {
    return {text: c.pinned ? "Unpin" : "Pin", icon: "pin", run: function () { tidyAndList(c.id, {pinned: !c.pinned}); }};
  }

  var foldering = null; // {chat} that is moved, or {folder} that is renamed

  function openFolderDialog(what, title, label) {
    foldering = what;
    root.querySelector("[data-chat-folder-title]").textContent = title;
    root.querySelector("[data-chat-folder-label]").textContent = label;
    var list = root.querySelector("[data-chat-folder-list]");
    var name = root.querySelector("[data-chat-folder-name]");
    name.value = what.folder || "";
    list.replaceChildren();
    if (what.chat) {
      folders.concat(what.chat.folder ? [""] : []).forEach(function (n) {
        if (n === what.chat.folder) return;
        var li = document.createElement("li");
        var b = document.createElement("button");
        b.type = "button";
        b.className = "pasu-chat-row";
        labeled(b, n ? "file" : "close", n || "Take it out of " + what.chat.folder);
        b.addEventListener("click", function () { closeDialogs(); tidyAndList(what.chat.id, {folder: n}); });
        li.appendChild(b);
        list.appendChild(li);
      });
    }
    openDialog("folder");
    if (what.folder || !list.children.length) name.focus();
  }

  function openMove(c) { openFolderDialog({chat: c}, "Move to a folder", "New folder"); }

  function renameFolder(name) { openFolderDialog({folder: name}, "Rename the folder", "Name"); }

  // moveFolder gives every chat in a folder another folder, or none.
  async function moveFolder(from, to) {
    try {
      var out = await api("GET", "/conversations?limit=200&folder=" + encodeURIComponent(from));
      for (var i = 0; i < (out.conversations || []).length; i++) await tidy(out.conversations[i].id, {folder: to});
      if (to && openFolders[from]) openFolders[to] = true;
    } catch (e) {
      notice(e.message);
    }
    delete openFolders[from];
    loadList(true, false);
  }

  if (folderForm) {
    folderForm.addEventListener("submit", function (e) {
      e.preventDefault();
      var name = root.querySelector("[data-chat-folder-name]").value.trim().replace(/\s+/g, " ");
      if (!name) return;
      closeDialogs();
      if (foldering.chat) {
        openFolders[name] = true;
        tidyAndList(foldering.chat.id, {folder: name});
      } else if (name !== foldering.folder) moveFolder(foldering.folder, name);
    });
    try { JSON.parse(kept("localStorage", "togavsu-chat-folders") || "[]").forEach(function (n) { openFolders[n] = true; }); } catch (e) { /* none are open then */ }
  }

  // ---------------------------------------------------------------- files and saved prompts

  // insert puts a saved prompt in the box, after what is written there.
  function insert(text) {
    setText(textEl.value.trim() ? textEl.value.replace(/\s+$/, "") + "\n\n" + text : text);
    markDraftDirty();
    updateSendState();
    textEl.focus();
  }

  // Every file counts as a client's. Once one is added, a model that may not read those holds
  // the message back until another is chosen or the file is left out.
  var filesHeld = false; // the page holds the message back for this
  var hadFiles = false;

  async function filesChanged() {
    updateSendState();
    var has = files.count() > 0;
    if (has === hadFiles) return;
    hadFiles = has;
    var sel = selection();
    if (!has) {
      if (!filesHeld) return;
      filesHeld = false;
      if (sel && sel.blocked) picker.setSavedSelection(Object.assign({}, sel, {blocked: false}), null); // the list was read for a file
      showBlocked("");
      return;
    }
    if (!sel || blocked) return;
    try {
      var out = await loadModels();
      if (!files.count() || !selection() || !window.PasuPicker.sameOption(selection(), sel)) return;
      if (out.options.some(function (o) { return window.PasuPicker.sameOption(o, sel); })) return;
      filesHeld = true;
      showBlocked((sel.model_name || sel.model) + " may not read client files, and every file counts as one. Choose another model at the top, or leave the file out.");
    } catch (e) { /* the server checks the choice when the message is sent */ }
  }

  function chatMatter() { return current ? current.matter_id || "" : newMatterEl.value; }

  if (window.PasuChatFiles && root.querySelector("[data-chat-files]")) {
    files = window.PasuChatFiles.create({
      root: root.querySelector("[data-chat-files]"), api: api, csrf: csrf, matter: chatMatter, changed: filesChanged, say: notice
    });
    // Files dropped anywhere on the chat, or pasted into the box, are attached.
    var takesFiles = function (e) { return !composerEl.hidden && e.dataTransfer && Array.prototype.indexOf.call(e.dataTransfer.types, "Files") !== -1; };
    root.addEventListener("dragover", function (e) {
      if (!takesFiles(e)) return;
      e.preventDefault();
      root.setAttribute("data-chat-drop", "");
    });
    root.addEventListener("dragleave", function (e) { if (!root.contains(e.relatedTarget)) root.removeAttribute("data-chat-drop"); });
    root.addEventListener("drop", function (e) {
      root.removeAttribute("data-chat-drop");
      if (!takesFiles(e)) return;
      e.preventDefault();
      files.add(e.dataTransfer.files);
      textEl.focus();
    });
    textEl.addEventListener("paste", function (e) {
      if (!e.clipboardData || !e.clipboardData.files.length || e.clipboardData.getData("text/plain")) return;
      e.preventDefault();
      files.add(e.clipboardData.files);
    });
  }

  // hear puts what was said in the box, where the cursor is, to be read and fixed before it goes.
  function hear(text) {
    var from = textEl.selectionStart, to = textEl.selectionEnd;
    if (from === to && document.activeElement !== textEl && !from) from = to = textEl.value.length;
    var before = textEl.value.slice(0, from), after = textEl.value.slice(to);
    if (before && !/\s$/.test(before)) text = " " + text;
    if (after && !/^\s/.test(after)) text += " ";
    setText(before + text + after);
    markDraftDirty();
    updateSendState();
    // On a phone the keyboard would cover the words.
    if (!window.matchMedia("(pointer: coarse)").matches) {
      textEl.focus();
      textEl.setSelectionRange(before.length + text.length, before.length + text.length);
    }
    textEl.scrollTop = textEl.scrollHeight;
    if (textEl.value.length > textEl.maxLength) notice("That is longer than one message can be. Take some out, or send it in two parts.");
  }

  if (window.PasuChatVoice && root.querySelector("[data-chat-voice]")) {
    voice = window.PasuChatVoice.create({
      root: root.querySelector("[data-chat-voice]"), button: root.querySelector("[data-chat-mic]"), csrf: csrf,
      chat: function () { return current ? current.id : "new " + newChats; }, place: placeQuery, api: api, hear: hear, changed: updateSendState, say: notice
    });
  }

  if (window.PasuChatPrompts && root.querySelector('[data-chat-dialog="prompts"]')) {
    prompts = window.PasuChatPrompts.create({
      root: root.querySelector('[data-chat-dialog="prompts"]'), api: api,
      written: function () { return textEl.value.trim(); }, use: insert, open: function () { openDialog("prompts"); }
    });
  }

  var fileSearchEl = root.querySelector("[data-chat-file-search]");
  var fileListEl = root.querySelector("[data-chat-file-list]");
  var fileSearch = 0;

  async function findFiles() {
    var mine = ++fileSearch;
    try {
      var out = await api("GET", "/files?limit=50&matter_id=" + encodeURIComponent(chatMatter()) + "&q=" + encodeURIComponent(fileSearchEl.value.trim()), undefined, "/api/v1");
      if (mine !== fileSearch) return;
      fileListEl.replaceChildren();
      (out.data || []).forEach(function (f) {
        if (!f.current_version_id) return;
        var li = document.createElement("li");
        var b = document.createElement("button");
        b.type = "button";
        b.className = "pasu-chat-row";
        labeled(b, "clip", f.name);
        b.addEventListener("click", function () {
          closeDialogs();
          files.addKnown({file_id: f.id, version_id: f.current_version_id, name: f.name});
          textEl.focus();
        });
        li.appendChild(b);
        fileListEl.appendChild(li);
      });
      if (!fileListEl.children.length) fileListEl.textContent = "No file matches.";
    } catch (e) {
      if (mine === fileSearch) notice(e.message);
    }
  }
  if (fileSearchEl) {
    var fileTimer = null;
    fileSearchEl.addEventListener("input", function () {
      if (fileTimer) clearTimeout(fileTimer);
      fileTimer = setTimeout(findFiles, 200);
    });
  }

  if (addBtn) {
    addBtn.addEventListener("click", function () {
      var items = [];
      if (files) items.push({text: "Attach files", icon: "clip", run: function () { files.choose(); }});
      if (files && chatMatter()) {
        items.push({text: "Choose from the matter's files", icon: "file", run: function () {
          fileSearchEl.value = "";
          openDialog("matterfile");
          findFiles();
        }});
      }
      if (prompts) items.push({text: "Saved prompts", icon: "prompt", run: function () { prompts.open(); }});
      if (bot && !botAway) {
        items.push({text: "Start a staff meeting", icon: "mic", run: async function () {
          try {
            var m = await api("POST", "/meetings", {bot_id: bot, title: ""}, "/api/v1/pasu");
            window.location.href = "/pasu/meetings/" + encodeURIComponent(m.id) + "?listen=1";
          } catch (e) { notice(e.message); }
        }});
      }
      if (root.hasAttribute("data-chat-move-in")) items.push({text: "Bring in your old records", icon: "file", run: function () { window.location.href = "/pasu/move-in"; }});
      openMenu(addBtn, items);
    });
  }

  function openRename(id, title) {
    renaming = id;
    renameTextEl.value = title || "";
    openDialog("rename");
    renameTextEl.select();
  }

  if (renameForm) {
    renameForm.addEventListener("submit", async function (e) {
      e.preventDefault();
      var id = renaming;
      var title = renameTextEl.value.trim();
      if (!title) return;
      try {
        await tidy(id, {title: title});
        closeDialogs();
        loadList(true, false);
      } catch (err) {
        notice(err.message);
      }
    });
  }

  async function trashChat(id) {
    try {
      await api("DELETE", "/conversations/" + encodeURIComponent(id));
      if (current && current.id === id) {
        draftDirty = false;
        if (draftTimer) { clearTimeout(draftTimer); draftTimer = null; }
        leaveThread();
        await startNew();
      }
      loadList(true, false);
      notice("The chat is in the trash.", "Undo", function () { restoreChat(id, true); });
    } catch (e) {
      notice(e.message);
    }
  }

  async function restoreChat(id, open) {
    try {
      await api("POST", "/conversations/" + encodeURIComponent(id) + "/restore");
      if (!open) notice("The chat is back in your list.", "Open it", function () { showTrash(false); openConversation(id); });
      await loadList(true, false);
      if (open) await openConversation(id);
    } catch (e) {
      notice(e.message);
    }
  }

  function showTrash(on) {
    trashView = on;
    if (trashTitleEl) trashTitleEl.hidden = !on;
    var label = root.querySelector("[data-chat-trash-label]");
    if (label) label.textContent = on ? "Back to chats" : "Trash";
    listEl.setAttribute("aria-label", on ? "Deleted chats" : "Your chats");
    listEl.replaceChildren();
    if (loadMoreBtn) loadMoreBtn.hidden = true;
    return loadList(true, false);
  }
  if (trashBtn) trashBtn.addEventListener("click", function () { showTrash(!trashView); });

  var listSearchTimer = null;
  if (searchEl) {
    searchEl.addEventListener("input", function () {
      if (listSearchTimer) clearTimeout(listSearchTimer);
      listSearchTimer = setTimeout(function () { loadList(true, false); }, 250);
    });
  }

  // ---------------------------------------------------------------- the page itself

  // The list stands beside the chat on a wide screen and slides over it on a narrow one,
  // where it closes again once something in it was chosen.
  function showSide(show, chosen) {
    if (chosen && !matches(narrow)) return;
    if (matches(narrow)) {
      if (show) root.setAttribute("data-chat-list-open", "");
      else root.removeAttribute("data-chat-list-open");
    } else {
      if (show) root.removeAttribute("data-chat-list-shut");
      else root.setAttribute("data-chat-list-shut", "");
      if (bot) keep("localStorage", "togavsu-chat-bot-list", show ? "open" : "");
      else keep("localStorage", "togavsu-chat-list", show ? "" : "shut");
    }
  }
  // Beside the bots, the chats with this one are shut until they are asked for.
  if (bot) root.toggleAttribute("data-chat-list-shut", kept("localStorage", "togavsu-chat-bot-list") !== "open");
  else if (kept("localStorage", "togavsu-chat-list") === "shut") root.setAttribute("data-chat-list-shut", "");
  [["[data-chat-side-open]", true], ["[data-chat-side-close]", false], ["[data-chat-shade]", false]].forEach(function (pair) {
    var b = root.querySelector(pair[0]);
    if (b) b.addEventListener("click", function () { showSide(pair[1]); });
  });
  document.addEventListener("keydown", function (e) {
    if (e.key === "Escape" && root.getAttribute("data-chat-list-open") !== null) showSide(false);
    if ((e.ctrlKey || e.metaKey) && e.shiftKey && (e.key === "O" || e.key === "o")) { e.preventDefault(); startNew(); }
  });

  if (scrollEl) scrollEl.addEventListener("scroll", function () { showDown(); closeMenu(); });
  if (downBtn) downBtn.addEventListener("click", toEnd);
  // A press on Send must not first close the phone's keyboard, which would move the button.
  [sendBtn, stopBtn].forEach(function (b) {
    if (b) b.addEventListener("mousedown", function (e) { e.preventDefault(); });
  });

  messagesEl.addEventListener("click", async function (e) {
    var b = e.target && e.target.closest ? e.target.closest('[data-copy="code"]') : null;
    if (!b) return;
    var ok = await copyText(b.parentNode.nextSibling.textContent);
    b.textContent = ok ? "Copied" : "Select and copy by hand";
    setTimeout(function () { b.textContent = "Copy"; }, 1500);
  });

  // A phone's keyboard covers the page instead of shrinking it, so the page is fitted to
  // what is left in view.
  var view = window.visualViewport;
  if (view) {
    var fit = function () {
      var covered = matches("(pointer: coarse)") && window.innerHeight - view.height > 120;
      if (covered) document.documentElement.style.setProperty("--chat-view", view.height + "px");
      else document.documentElement.style.removeProperty("--chat-view");
      root.toggleAttribute("data-chat-keyboard", covered);
      if (covered) window.scrollTo(0, 0);
    };
    view.addEventListener("resize", fit);
  }

  // Back on the page, what colleagues shared or another tab did shows without a refresh.
  document.addEventListener("visibilitychange", function () {
    if (!document.hidden && Date.now() - listedAt > 15000) loadList(true, false);
    markSeen();
  });

  if (controls && !matches("(max-width: 75rem)") && kept("localStorage", "togavsu-chat-controls") === "open") showControls(true);

  (async function init() {
    var wanted = new URLSearchParams(window.location.search).get("conversation");
    var nav = navSequence;
    if (wanted) {
      composerEl.hidden = true;
      setState("loading");
    } else {
      startNew();
      nav = navSequence;
    }
    try {
      var res = await fetch("/api/v1/me", {credentials: "same-origin", headers: {Accept: "application/json"}});
      me = await res.json();
    } catch (e) {
      me = null;
    }
    if (greetingEl && !bot && me && me.name) greetingEl.textContent = "Hello, " + me.name.trim().split(/\s+/)[0];
    if (!wanted && nav === navSequence) {
      if (textEl.value) markDraftDirty();
      else setText(kept("sessionStorage", newTextKey()));
      updateSendState();
    }
    await loadList(false, false);
    if (!wanted || nav !== navSequence) return;
    await openConversation(wanted);
    if (current || nav + 1 !== navSequence) return;
    var why = noticeEl.textContent;
    await startNew();
    notice(why || "That chat could not be opened.");
  })();
})();
