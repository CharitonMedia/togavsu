// The edit page's side of LawCraft's host bridge (?host=parent). The page sends the
// current version in (wordcraft:open), stores each save (wordcraft:save) as a new
// version, shows unsaved changes (wordcraft:dirty), keeps the edit lock renewed, and
// says so when the browser cannot run the editor (wordcraft:failed). Togavsu's wrapper
// adds togavsu:run (commands the page asks for on open: the firm's details, court
// profiles, the matter's court, and the matter's caption New Pleading opens with) and
// togavsu:profile (a court profile saved in the editor, written back to Togavsu
// unverified).
(function () {
  "use strict";
  var root = document.getElementById("editor");
  if (!root || root.dataset.mode !== "edit") return;
  var fileId = root.dataset.fileId;
  var base = "/files/" + encodeURIComponent(fileId);
  var api = "/api/v1/files/" + encodeURIComponent(fileId);
  var frame = document.getElementById("frame");
  var state = document.getElementById("state");
  var message = document.getElementById("message");
  var csrf = (document.querySelector('meta[name="csrf-token"]') || {}).content || "";
  var dirty = false, lost = false, closing = false, runId = 0;
  var saving = false, queued = [], saveIssue = "", overflow = false, generation = 0;
  var RENEW_MS = 60 * 1000;

  var version = "", stale = false;
  var saveNotice = "", lockNotice = "", uncertain = false;
  var choice = document.getElementById("queue-choice");
  if (choice) {
    document.getElementById("resume-queue").addEventListener("click", function () {
      if (saving || !queued.length) return;
      if (uncertain && !confirm("The earlier save may have succeeded. Check version history first. Send the waiting versions?")) return;
      saveNext();
    });
    document.getElementById("discard-queue").addEventListener("click", function () {
      if (saving || !queued.length || !confirm("Discard waiting saves? Your current draft will stay open.")) return;
      queued.length = 0;
      overflow = true;
      updateQueue();
      show("Waiting saves discarded. Your latest changes remain open.");
    });
  }
  function updateQueue() {
    // Stop further input at the source while a second snapshot waits.
    // Messages already posted by the editor still run in order.
    frame.inert = queued.length > 0;
    if (choice) choice.hidden = saving || !queued.length;
    show("");
  }
  function show(text) {
    message.textContent = [saveNotice,
      !stale && uncertain && saveIssue !== "Save unconfirmed" ? "An earlier save is unconfirmed. Please check version history before saving again." : "",
      frame.inert && !saving ? "Choose whether to send or discard the waiting saves." : frame.inert ? "Saving versions in order. Editing resumes when the waiting save starts." : "",
      lockNotice, text].filter(Boolean).join(" ");
    message.hidden = !message.textContent;
  }
  function reportSave(text) { saveNotice = text; show(""); }
  function setState(text, cls) { state.textContent = text; state.className = "tag" + (cls ? " " + cls : ""); }
  function headers(extra) {
    var h = { "X-CSRF-Token": csrf };
    for (var k in extra || {}) h[k] = extra[k];
    return h;
  }
  function post(msg, transfer) { frame.contentWindow.postMessage(msg, location.origin, transfer || []); }
  function problem(res) {
    return res.json().then(function (b) { return b.message || res.statusText; }, function () { return res.statusText; });
  }
  function download(name, bytes) {
    var url = URL.createObjectURL(new Blob([bytes]));
    var a = document.createElement("a");
    a.href = url; a.download = name; document.body.appendChild(a); a.click(); a.remove();
    setTimeout(function () { URL.revokeObjectURL(url); }, 10000);
  }

  function open() {
    fetch(base + "/edit/document", { credentials: "same-origin" }).then(function (res) {
      if (!res.ok) return problem(res).then(function (m) { throw new Error(m); });
      version = res.headers.get("X-Editor-Base");
      var name = decodeURIComponent(res.headers.get("X-File-Name") || root.dataset.fileName);
      return res.arrayBuffer().then(function (buf) {
        post({ type: "wordcraft:open", name: name, bytes: buf }, [buf]);
        return fetch(base + "/edit/context", { credentials: "same-origin" });
      });
    }).then(function (res) {
      if (!res.ok) return;
      return res.json().then(function (c) {
        // One job per command: the editor stops a job at its first failing command, so a
        // court profile it refuses must not drop the matter's court or the caption.
        (c.commands || []).forEach(function (cmd) { post({ type: "togavsu:run", id: ++runId, commands: [cmd] }); });
      });
    }).catch(function (e) { show("The document could not be opened: " + e.message); });
  }

  var DOCS = /\.(docx|docm|doc|odt|rtf|html?|md|markdown|txt)$/i;
  function save(m) {
    var name = String(m.name || root.dataset.fileName);
    if (!DOCS.test(name)) {
      // PDF and picture exports are copies, not versions: they download.
      download(name, m.bytes);
      return;
    }
    if (stale) {
      show("This draft cannot replace the newer version.");
      return;
    }
    if ((saving || queued.length) && saveIssue) {
      overflow = true;
      show("The first request is still pending. This save was not sent. Keep your draft open.");
      return;
    }
    if (uncertain &&
        !confirm("The previous save may have created a version. Check version history first. Save another version?")) {
      overflow = true;
      show("This save was cancelled. Your latest changes are still open.");
      return;
    }
    dirty = false;
    overflow = false;
    queued.push({name: name, bytes: new Blob([m.bytes], {type: "application/octet-stream"})});
    if (saving) updateQueue();
    if (!saving) saveNext();
  }

  var stopWaiting = document.getElementById("stop-waiting"), active;
  if (stopWaiting) stopWaiting.addEventListener("click", function () {
    if (active && saving && saveIssue &&
        confirm("Stop waiting for the reply? The server may still save this version. Keep this draft open and check version history before trying again.")) {
      active.abort();
    }
  });

  function saveNext() {
    var m = queued.shift();
    saving = true;
    updateQueue();
    saveIssue = "";
    reportSave(overflow ? "Your latest changes were not queued. Save them again when this save finishes." : "");
    setState("Saving…");
    // Measure inactivity, not total upload time. A large document may take
    // several minutes even while bytes are moving continuously.
    var deadline, attempt = ++generation;
    function unconfirmed(pending) {
      if (generation !== attempt) return;
      if (!pending) uncertain = true;
      saveIssue = "Save unconfirmed";
      setState(saveIssue, "dirty");
      if (stopWaiting) stopWaiting.hidden = !pending;
      reportSave((pending ? "The save is still pending. Further saves must wait. " : "") +
        "Togavsu may have saved a new version. Keep the editor open and check version history before saving again.");
      // Only the terminal XHR event releases the write slot.
    }
    new Promise(function (resolve, reject) {
      var xhr = active = new XMLHttpRequest();
      function progress() {
        if (generation !== attempt || saveIssue) return;
        clearTimeout(deadline);
        // Core may still be converting or storing a large document. Keep
        // listening for its answer without cancelling the server operation.
        deadline = setTimeout(function () { unconfirmed(true); }, 60 * 1000);
      }
      xhr.open("POST", base + "/edit/save");
      xhr.setRequestHeader("X-CSRF-Token", csrf);
      xhr.setRequestHeader("X-Editor-Base", version);
      xhr.setRequestHeader("Content-Type", "application/octet-stream");
      xhr.setRequestHeader("X-File-Name", encodeURIComponent(m.name));
      xhr.upload.onprogress = xhr.upload.onload = xhr.onprogress = progress;
      xhr.onerror = xhr.onabort = xhr.ontimeout = reject;
      xhr.onload = function () { resolve(xhr); };
      progress();
      xhr.send(m.bytes);
    }).then(function (res) {
      if (generation !== attempt) return;
      if (res.responseURL !== location.origin + base + "/edit/save") throw new Error();
      var body;
      try { body = JSON.parse(res.responseText); } catch (e) { body = null; }
      if ((res.status >= 400 && res.status < 500) ||
          (res.status === 503 && (res.getResponseHeader("Togavsu-Unavailable") === "held" ||
           (body && body.code === "restore_in_progress")))) {
        if (res.status === 409 && body && body.field === "base_version") {
          stale = true;
          overflow = true;
          saveIssue = "Newer version available";
          setState(saveIssue, "dirty");
          reportSave("Keep this draft open and copy your changes. Open the current version in a new tab, then compare and merge your changes there. This draft cannot be saved over it." +
            (queued.length ? " Waiting saves are based on the older version and were stopped." : ""));
          queued.length = 0;
          updateQueue();
          return;
        }
        saveIssue = "Not saved";
        setState(saveIssue, "dirty");
        reportSave("Togavsu refused this save. " + (body && body.message ? body.message + " " : "") +
          "Your changes are still in the editor.");
        return;
      }
      if (res.status !== 201 || !body || !Number.isSafeInteger(body.number) || body.number < 1 ||
          typeof body.id !== "string" || !/^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i.test(body.id)) throw new Error();
      version = body.id;
      uncertain = false;
      saveIssue = "";
      reportSave(overflow ? "Your latest changes were not saved. Save them again." : "");
      setState((dirty || overflow) ? "Unsaved changes" : "Saved as version " + body.number, (dirty || overflow) ? "dirty" : "");
    }).catch(function () { unconfirmed(false); }).finally(function () {
      if (generation !== attempt) return;
      clearTimeout(deadline);
      active = null;
      if (stopWaiting) stopWaiting.hidden = true;
      saving = false;
      if (!queued.length) return;
      if (!saveIssue) return saveNext();
      updateQueue();
    });
  }

  function saveProfile(profile) {
    // A profile saved in the editor is written back; it stays unverified until a person approves it.
    fetch("/api/v1/court-profiles", { credentials: "same-origin" }).then(function (res) { return res.json(); }).then(function (list) {
      var found = (list.data || []).filter(function (c) { return c.body && c.body.id === profile.id; })[0];
      var req = found
        ? fetch("/api/v1/court-profiles/" + encodeURIComponent(found.id), { method: "PATCH", credentials: "same-origin", headers: headers({ "Content-Type": "application/json" }), body: JSON.stringify({ body: profile }) })
        : fetch("/api/v1/court-profiles", { method: "POST", credentials: "same-origin", headers: headers({ "Content-Type": "application/json" }), body: JSON.stringify({ name: profile.name || profile.id, body: profile }) });
      return req.then(function (res) {
        if (!res.ok) return problem(res).then(function (msg) { show("The court profile was not saved to Togavsu: " + msg); });
        show("Court profile " + (profile.name || profile.id) + " saved to Togavsu, unverified until a person approves it.");
      });
    });
  }

  var versions = document.getElementById("versions");
  if (versions) {
    var historyBox = document.getElementById("history"), reading;
    function stopReading() { if (reading) reading.abort(); }
    document.getElementById("hide-history").addEventListener("click", function () { historyBox.close(); });
    historyBox.addEventListener("close", stopReading);
    versions.addEventListener("click", function () {
      stopReading();
      var request = reading = new AbortController();
      var status = document.getElementById("history-status"), list = document.getElementById("history-list");
      list.textContent = "";
      status.textContent = "Looking up saved versions…";
      historyBox.showModal();
      var timer = setTimeout(function () { request.abort(); }, 30000);
      fetch(base + "/edit/history", { credentials: "same-origin", cache: "no-store", signal: request.signal })
        .then(function (res) {
          if (!res.ok || res.redirected) throw new Error();
          return res.json();
        }).then(function (body) {
          if (request !== reading || !historyBox.open) return;
          body.data.slice().reverse().forEach(function (v) {
            var item = document.createElement("li");
            item.textContent = "Version " + v.number + " — " + v.saved_at +
              " (" + v.size_bytes + " bytes, " + v.how + ")";
            var link = document.createElement("a");
            link.href = api + "/versions/" + encodeURIComponent(v.id) + "/download";
            link.target = "_blank";
            link.rel = "noopener";
            link.textContent = "Download version " + v.number;
            item.appendChild(document.createTextNode(" "));
            if (v.quarantined) {
              item.appendChild(document.createTextNode("Quarantined by the scanner. "));
              var button = document.createElement("button");
              button.type = "button";
              button.textContent = link.textContent;
              button.addEventListener("click", function () {
                if (confirm("A scanner quarantined this version. Download it anyway?")) {
                  window.open(link.href + "?confirm=true", "_blank", "noopener");
                }
              });
              item.appendChild(button);
            } else {
              item.appendChild(link);
            }
            list.appendChild(item);
          });
          status.textContent = body.data.length ? "Newest first. A pending save may appear later." : "No versions found.";
        }).catch(function () {
          if (request === reading) status.textContent = "Could not load version history. Keep the draft open and try again later.";
        }).finally(function () { clearTimeout(timer); });
    });
  }

  var renewal = 0;
  function renew() {
    if (lost || closing) return;
    var attempt = ++renewal;
    fetch(api + "/lock/renew", { method: "POST", credentials: "same-origin", headers: headers() }).then(function (res) {
      if (attempt !== renewal || lost || closing) return;
      if (res.ok) {
        if (!lockNotice) return;
        lockNotice = "";
      } else if (res.status >= 400 && res.status < 500) {
        lost = true;
        lockNotice = "The edit lock was refused. Keep this draft open and copy your changes before reopening the file.";
      } else {
        lockNotice = "The edit lock could not be renewed. Keep this draft open and copy your changes.";
      }
      show("");
    }).catch(function () {
      if (attempt !== renewal || lost || closing) return;
      lockNotice = "The edit lock could not be renewed. Keep this draft open and copy your changes.";
      show("");
    });
  }

  function release() {
    if (closing) return;
    closing = true;
    fetch(api + "/lock", { method: "DELETE", credentials: "same-origin", keepalive: true, headers: headers() });
  }

  window.addEventListener("message", function (e) {
    if (e.origin !== location.origin || e.source !== frame.contentWindow) return;
    var m = e.data || {};
    switch (m.type) {
      case "wordcraft:ready": open(); break;
      case "wordcraft:save": save(m); break;
      case "wordcraft:dirty":
        dirty = overflow || !!m.dirty;
        if (saving || saveIssue) break;
        setState(dirty ? "Unsaved changes" : "", dirty ? "dirty" : "");
        break;
      case "wordcraft:failed":
        frame.hidden = true;
        show("This browser cannot run the editor: it needs WebGPU or WebGL2. Download the file to edit it on this computer.");
        release();
        break;
      case "togavsu:profile": if (m.profile && m.profile.id) saveProfile(m.profile); break;
      case "togavsu:result":
        if (m.error) show("The editor could not load part of the firm's details: " + m.error);
        break;
    }
  });
  window.addEventListener("beforeunload", function (e) {
    if (!closing && (dirty || overflow || saving || saveIssue)) { e.preventDefault(); e.returnValue = ""; return ""; }
  });
  // Closing the tab does not release the lock: it stops renewing and lapses after the
  // Document editor tab's timeout (5 minutes). Close editor releases it at once.
  var close = document.getElementById("close");
  if (close) close.addEventListener("click", function () {
    if ((dirty || overflow || saving || saveIssue) && !confirm("Leave the editor? Changes may be lost. Check version history before saving again.")) return;
    dirty = false;
    release();
    location.href = document.referrer && new URL(document.referrer).origin === location.origin ? document.referrer : "/practice/matters";
  });
  setInterval(renew, RENEW_MS);
})();
