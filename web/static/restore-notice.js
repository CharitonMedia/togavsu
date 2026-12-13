// Togavsu shell: restore notice. GET /api/v1/restore-notice tells every signed-in user
// about a restore: a countdown before it starts, a full-page box while it runs, one that
// was called off, or one that finished. Reading the notice does not keep a session alive.
// Server text (the admin's reason) goes in with textContent only. No inline script runs
// anywhere (CSP script-src 'self').
(function () {
  "use strict";
  var box = document.getElementById("restore-notice");
  if (!box) return; // sign-in page, pages without the shell
  // Forward to a consumed answer's history entry can restore the preceding
  // document with the answer URL but none of the answer's HTML. Ask the core
  // for that address; it will either authorize the answer or lead back.
  window.addEventListener("popstate", function () {
    if (new URL(window.location.href).searchParams.has("togavsu_answer")) window.location.reload();
  });

  var shellPolicy = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; media-src 'self'; frame-ancestors 'none'; form-action 'self'; base-uri 'none'";
  var URL_NOTICE = "/api/v1/restore-notice";
  var CLOSED_KEY = "togavsu.restoreNoticeClosed";
  var EVERY = 30000, SCHEDULED_EVERY = 10000, DOWN_EVERY = 5000, URGENT = 60, EARLY_GRACE = 5;

  var pollTimer = null;
  var tickTimer = null;
  var watching = false;     // the last answer was scheduled or running
  var key = "";             // what the banner shows now; redrawn only when it changes
  var clock = null;         // countdown span
  var base = 0, baseAt = 0; // seconds_left and when it arrived
  var overlay = null, overlayMode = "", blockedLine = null, blocking = false, lastFocus = null;
  var outage = false;       // the box is up because Togavsu stopped answering, with no restore known
  var replaced = false;     // a save's answer took this page's place; this shell stops
  var lost = false;         // a save went out and no answer came back, so it may have saved

  function pad(n) { return (n < 10 ? "0" : "") + n; }
  function countdown(s) {
    s = Math.max(0, Math.floor(s));
    var h = Math.floor(s / 3600), m = Math.floor(s % 3600 / 60), x = s % 60;
    return h > 0 ? h + ":" + pad(m) + ":" + pad(x) : m + ":" + pad(x);
  }
  var zone = "";             // the firm's time zone, from the notice; empty uses the browser's
  // Times show in the firm's zone, named after the time when it isn't this browser's.
  function fmt(iso, opts) {
    var d = new Date(iso);
    return d.toLocaleString([], zone ? Object.assign({ timeZone: zone }, opts) : opts);
  }
  function localZone() {
    try { return Intl.DateTimeFormat().resolvedOptions().timeZone || ""; } catch (e) { return ""; }
  }
  function timeOf(iso) {
    var opts = { hour: "numeric", minute: "2-digit" };
    if (zone && zone !== localZone()) opts.timeZoneName = "short";
    return fmt(iso, opts);
  }
  function dateOf(iso) { return fmt(iso, { month: "short", day: "numeric", year: "numeric" }); }
  function el(tag, text, cls) {
    var e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text !== undefined) e.textContent = text;
    return e;
  }
  function line(text) { return el("p", text); }
  function secondsLeft() { return base - Math.floor((Date.now() - baseAt) / 1000); }

  function clearBanner() {
    box.textContent = "";
    box.classList.remove("urgent");
    box.setAttribute("hidden", "");
    clock = null;
    key = "";
  }
  function stopTick() { if (tickTimer !== null) { clearInterval(tickTimer); tickTimer = null; } }

  // Scheduled: the first line counts down; the rest says what the restore means.
  function drawScheduled(n, urgent) {
    var k = ["scheduled", n.starts_at, n.reason || "", n.backup_made_at || "", urgent ? "u" : ""].join("|");
    if (k === key) return;
    clearBanner();
    key = k;
    clock = el("span", countdown(secondsLeft()));
    clock.setAttribute("aria-live", "off"); // the seconds change quietly; screen readers hear the line once
    var first = el("strong");
    if (urgent) {
      first.appendChild(document.createTextNode("Togavsu restore starts in "));
      first.appendChild(clock);
      first.appendChild(document.createTextNode(". Save now."));
      box.classList.add("urgent");
    } else {
      first.appendChild(document.createTextNode("Togavsu restore starts at " + timeOf(n.starts_at) + " (in "));
      first.appendChild(clock);
      first.appendChild(document.createTextNode(")."));
    }
    var p = el("p");
    p.appendChild(first);
    box.appendChild(p);
    box.appendChild(line("Save what you're working on now. Nobody can use Togavsu while the restore runs."));
    if (n.reason) box.appendChild(line("Reason: " + n.reason));
    if (n.backup_made_at) {
      box.appendChild(line("Togavsu goes back to the backup from " + dateOf(n.backup_made_at) + " at " + timeOf(n.backup_made_at) +
        ". Anything saved after that won't be in it. Togavsu backs up the current data first, so an admin can get it back."));
    }
    box.removeAttribute("hidden");
  }
  function tick(n) {
    var s = secondsLeft();
    if (s <= 0) {
      stopTick();
      if (clock) clock.textContent = countdown(0);
      showRunning();
      return;
    }
    drawScheduled(n, s <= URGENT);
    if (clock) clock.textContent = countdown(s);
  }

  function drawPlain(k, text, closable, restoreId) {
    if (k === key) return;
    clearBanner();
    key = k;
    box.appendChild(line(text));
    if (closable) {
      var close = el("button", "×", "restore-close");
      close.setAttribute("type", "button");
      close.setAttribute("aria-label", "Close the restore notice");
      close.addEventListener("click", function () {
        box.setAttribute("hidden", "");
        try { window.localStorage.setItem(CLOSED_KEY, restoreId); } catch (e) { /* closes for this page only */ }
      });
      box.appendChild(close);
    }
    box.removeAttribute("hidden");
  }
  // Module pages and staff banners run in sandboxed frames this script can't reach into. They hear the
  // notice through the module bridge and may ask before a save, so a module's form can
  // hold its save the way this page holds its own. The admin's reason stays here.
  function frames() {
    var nodes = document.querySelectorAll ? document.querySelectorAll("iframe.module-frame, iframe.staff-banner-frame") : [];
    var out = [];
    for (var i = 0; i < nodes.length; i++) if (nodes[i].contentWindow) out.push(nodes[i].contentWindow);
    return out;
  }
  function tellFrames(state, n) {
    var msg = { type: "togavsu:restore.notice", state: state, starts_at: (n && n.starts_at) || null,
      seconds_left: state === "scheduled" ? Math.max(0, secondsLeft()) : null };
    var ws = frames();
    for (var i = 0; i < ws.length; i++) { try { ws[i].postMessage(msg, "*"); } catch (e) { /* a closed frame */ } }
  }

  function closedFor(id) {
    try { return window.localStorage.getItem(CLOSED_KEY) === id; } catch (e) { return false; }
  }

  function render(n) {
    var state = n && n.state;
    if (n && typeof n.time_zone === "string") {
      var z = n.time_zone;
      try { if (z) new Intl.DateTimeFormat([], { timeZone: z }); } catch (e) { z = ""; } // an unknown zone uses the browser's
      if (z !== zone) {
        zone = z;
        key = ""; // the times change, so the banner draws again
      }
    }
    watching = state === "scheduled" || state === "running";
    if (state !== "scheduled") stopTick();
    if (state === "scheduled") {
      base = typeof n.seconds_left === "number" ? n.seconds_left : 0;
      baseAt = Date.now();
      stopTick();
      tick(n);
      if (secondsLeft() > 0) tickTimer = setInterval(function () { tick(n); }, 1000);
    } else if (state === "running") {
      clearBanner();
      showRunning();
    } else if (state === "called_off") {
      var at = timeOf(n.starts_at);
      drawPlain("called_off|" + n.outcome + "|" + n.starts_at, n.outcome === "did_not_start"
        ? "The Togavsu restore set for " + at + " didn't start. Keep working. An admin has the details."
        : "The Togavsu restore set for " + at + " was called off. Keep working.", false);
    } else if (state === "recovery_pending") {
      drawPlain("recovery_pending|" + n.restore_id,
        "You can keep working. The restore result is still pending. Ask an admin before repeating anything you saved.", false);
    } else if (state === "finished") {
      var id = n.restore_id || "";
      // A closed banner still tells module frames the restore finished.
      if (closedFor(id)) { clearBanner(); key = "closed|" + id; tellFrames("finished", n); return; }
      var text;
      if (n.outcome === "failed") {
        text = "A Togavsu restore at " + timeOf(n.at) + " didn't finish. An admin has the details.";
      } else if (n.backup_made_at) {
        text = "Togavsu was restored at " + timeOf(n.at) + " from the backup made " + dateOf(n.backup_made_at) + " at " +
          timeOf(n.backup_made_at) + ". Anything saved after that backup isn't here. Ask an admin if something is missing.";
      } else {
        text = "Togavsu was restored from a backup at " + timeOf(n.at) + ". Anything saved after that backup isn't here. Ask an admin if something is missing.";
      }
      drawPlain("finished|" + id + "|" + n.outcome + "|" + n.at, text, true, id);
    } else {
      clearBanner();
    }
    if (state !== "running") tellFrames(state || "none", n);
  }

  // The full-page box. The page under it stays as it was, so nothing typed is lost.
  function buildOverlay() {
    overlay = el("div");
    overlay.id = "restore-overlay";
    overlay.setAttribute("role", "alertdialog");
    overlay.setAttribute("aria-modal", "true");
    overlay.setAttribute("aria-labelledby", "restore-overlay-title");
    overlay.setAttribute("aria-describedby", "restore-overlay-body");
    var card = el("div", undefined, "restore-card");
    card.setAttribute("tabindex", "-1");
    overlay.card = card;
    overlay.appendChild(card);
    document.body.appendChild(overlay);
  }
  function fillOverlay(heading, body, blockedText) {
    var card = overlay.card;
    card.textContent = "";
    var h = el("h2", heading);
    h.id = "restore-overlay-title";
    var p = el("p", body);
    p.id = "restore-overlay-body";
    card.appendChild(h);
    card.appendChild(p);
    blockedLine = el("p", blockedText || "This can't save while the restore runs. Press it again when Togavsu is back.", "restore-blocked");
    blockedLine.setAttribute("role", "alert");
    blockedLine.setAttribute("hidden", "");
    card.appendChild(blockedLine);
    return card;
  }
  // While the box is up the page is held: data-restore-hold tells the shell's idle
  // sign-out (app.js) not to leave the page. The server still ends an idle session.
  function hold(on) {
    var root = document.documentElement;
    if (!root) return;
    if (on) root.setAttribute("data-restore-hold", "");
    else root.removeAttribute("data-restore-hold");
  }
  // A sandboxed frame can POST without preflight. A proxy 204 retains its
  // draft but emits no load event, so even an unannounced save is uncertain.
  function showRunning() {
    blocking = true;
    hold(true);
    tellFrames("running", null);
    if (overlay && overlayMode === "running" && !outage) return;
    if (!overlay) {
      lastFocus = document.activeElement || null;
      buildOverlay();
    }
    overlayMode = "running";
    outage = false;
    var card = fillOverlay("Togavsu is restoring a backup", "Keep this page open. Anything you typed stays on it. This box goes away when Togavsu is back.");
    card.focus();
    schedule(DOWN_EVERY);
  }
  // Togavsu stopped answering and no warning came first: an immediate restore, an
  // update, or a restart. The box keeps a save from replacing this page with an error.
  function showOutage() {
    blocking = true;
    hold(true);
    tellFrames("unavailable", null);
    if (overlay && overlayMode === "running") return;
    if (!overlay) {
      lastFocus = document.activeElement || null;
      buildOverlay();
    }
    overlayMode = "running";
    outage = true;
    var card = fillOverlay("Togavsu isn't answering right now", "Keep this page open. Anything you typed stays on it. This box goes away when Togavsu answers again.",
      "This can't save until Togavsu answers. Try again when this box goes away.");
    card.focus();
    schedule(DOWN_EVERY);
  }
  function showBack() {
    if (!overlay) return;
    overlayMode = "back";
    if (!lost && frames().length) {
      backButtons(fillOverlay("Togavsu is back", "If you submitted a module form, it may have saved. Copy your draft, then check the result before sending it again."));
      return;
    }
    if (lost) {
      lost = false;
      backButtons(fillOverlay("Togavsu is back", "Togavsu stopped answering before it said whether your last save went through. Copy anything you typed, then reload the page and check before you send it again."));
      return;
    }
    backButtons(fillOverlay("Togavsu is back", "Copy anything you typed that didn't save, then reload the page. You may need to sign in again."));
  }
  // A save went out and no answer came back. Togavsu may have saved it, so the box
  // says to check before sending it again rather than to try again.
  function lostAnswer() {
    lost = true;
    blocking = true;
    hold(true);
    if (!overlay) {
      lastFocus = document.activeElement || null;
      buildOverlay();
    }
    overlayMode = "running";
    outage = true;
    var card = fillOverlay("Togavsu may have saved this", "Togavsu stopped answering before it said whether this saved. Keep this page open. Anything you typed stays on it.",
      "Check whether this saved before you send it again.");
    card.focus();
    stopSave();
    schedule(DOWN_EVERY);
  }
  // Togavsu wants a new sign-in, as after a restore whose database no longer has this
  // session. The save didn't happen, and the page keeps what was typed.
  function showSignIn() {
    blocking = true;
    hold(true);
    if (!overlay) {
      lastFocus = document.activeElement || null;
      buildOverlay();
    }
    overlayMode = "back";
    outage = false;
    backButtons(fillOverlay("Sign in to save", "This didn't save because Togavsu signed you out. Copy anything you typed, then reload the page to sign in again.",
      "This can't save until you sign in again."));
  }
  function backButtons(card) {
    var actions = el("div", undefined, "restore-actions");
    var reload = el("button", "Reload page", "primary");
    reload.setAttribute("type", "button");
    reload.addEventListener("click", function () { window.location.reload(); });
    var close = el("button", "Close");
    close.setAttribute("type", "button");
    close.addEventListener("click", closeOverlay);
    actions.appendChild(reload);
    actions.appendChild(close);
    card.appendChild(actions);
    reload.focus();
  }
  function closeOverlay() {
    if (overlay && overlay.parentNode) overlay.parentNode.removeChild(overlay);
    overlay = null;
    overlayMode = "";
    outage = false;
    blockedLine = null;
    blocking = false;
    hold(false);
    if (lastFocus && lastFocus.focus) lastFocus.focus();
    lastFocus = null;
  }
  function blocked(e) {
    if (!blocking) return;
    e.preventDefault();
    if (e.stopImmediatePropagation) e.stopImmediatePropagation();
    if (blockedLine) blockedLine.removeAttribute("hidden");
  }
  // A plain form submit leaves this page, so a submit that lands on a stopped Togavsu
  // loses what was typed. Before one goes, the notice is read: the submit goes on only
  // if Togavsu answers and no restore runs; otherwise the box opens and the page stays.
  // A submit htmx sends stays on the page whatever the answer, so it skips the check,
  // as does a form that opens in another window.
  var released = null; // the form the check let through; its next submit goes on
  var checking = [];    // forms whose check is under way; another press waits for it
  function otherWindow(f, by) {
    var t = (by && by.getAttribute && by.getAttribute("formtarget")) || (f.getAttribute && f.getAttribute("target")) || "";
    return t !== "" && t !== "_self";
  }
  function hasVerb(el) {
    if (!el || !el.hasAttribute) return false;
    var verbs = ["get", "post", "put", "patch", "delete"];
    for (var i = 0; i < verbs.length; i++) {
      if (el.hasAttribute("hx-" + verbs[i]) || el.hasAttribute("data-hx-" + verbs[i])) return true;
    }
    return false;
  }
  // htmxSubmit tells whether htmx sends this submit: the pressed button has its own
  // verb, or the form has one and fires on submit (the default). A form whose verb
  // fires only on another event, such as change, still submits natively.
  function htmxSubmit(f, by) {
    if (hasVerb(by)) return true;
    if (!hasVerb(f)) return false;
    var trig = (f.getAttribute && (f.getAttribute("hx-trigger") || f.getAttribute("data-hx-trigger"))) || "";
    return trig === "" || /(^|[\s,])submit([\s,\[]|$)/.test(trig);
  }
  function stopSave() { if (blockedLine) blockedLine.removeAttribute("hidden"); }
  // preflight answers true when the submit can go.
  function preflight() {
    var req;
    try {
      req = fetch(URL_NOTICE, { credentials: "same-origin", headers: { Accept: "application/json" } });
    } catch (e) {
      showOutage();
      return Promise.resolve(false);
    }
    return req.then(function (r) {
      if (r.status === 502 || r.status === 503 || r.status === 504) {
        return failed(r).then(function () {
          if (!blocking) showOutage();
          return false;
        });
      }
      if (r.status === 401) {
        showSignIn();
        return false;
      }
      if (r.status !== 200) return true;
      return r.json().then(function (n) {
        render(n);
        if (n && (n.state === "running" || (n.state === "scheduled" && secondsLeft() <= 0))) {
          showRunning();
          return false;
        }
        return true;
      });
    }, function () {
      // No answer at all: the submit would fail the same way and lose the page.
      showOutage();
      return false;
    }).then(null, function () {
      // An answer that can't be read keeps the page too.
      showOutage();
      return false;
    });
  }
  // A checked POST still goes by fetch, not by leaving the page: when Togavsu stops
  // between the check and the save, the answer is the maintenance page, and a native
  // submit would put it in place of what was typed. By fetch the page stays until
  // Togavsu has the save.
  var sending = null;   // the checked form, until its submit reaches the window
  var sendingBy = null;
  function attr(by, f, byName, name) {
    if (by && by.hasAttribute && by.hasAttribute(byName)) return by.getAttribute(byName) || "";
    return (f.getAttribute && f.getAttribute(name)) || "";
  }
  function formBody(f, by) {
    var data;
    try { data = by ? new FormData(f, by) : new FormData(f); } catch (e) {
      data = new FormData(f);
      if (by && by.name) data.append(by.name, by.value || "");
    }
    if (attr(by, f, "formenctype", "enctype").toLowerCase() === "multipart/form-data") return data;
    var out = new URLSearchParams();
    data.forEach(function (v, k) { out.append(k, typeof v === "string" ? v : (v && v.name) || ""); });
    return out;
  }
  function saveFile(blob, disposition) {
    var m = /filename\*?=(?:UTF-8'')?"?([^";]+)"?/i.exec(disposition);
    var a = el("a");
    a.setAttribute("href", URL.createObjectURL(blob));
    a.setAttribute("download", m ? decodeURIComponent(m[1]) : "");
    document.body.appendChild(a);
    a.click();
    document.body.removeChild(a);
  }
  // A save that never reached Togavsu: the page stays, with the box up.
  function notSaved(r) {
    var after = r ? failed(r) : Promise.resolve();
    return after.then(function () {
      if (!blocking) showOutage();
      stopSave();
      schedule(nextDelay());
    });
  }
  // maintenance tells whether an answer is Caddy's or the held core's maintenance answer.
  function maintenance(r) {
    if (r.status !== 502 && r.status !== 503 && r.status !== 504) return false;
    return !!(r.headers && r.headers.get && r.headers.get("Togavsu-Unavailable"));
  }
  // toSignIn tells whether a save's redirect goes to this site's sign-in page.
  function toSignIn(u) {
    var m = /^https?:\/\/([^\/?#]+)(.*)$/i.exec(u);
    if (m) {
      var here = /^https?:\/\/([^\/?#]+)/i.exec(window.location.href || "");
      if (!here || here[1].toLowerCase() !== m[1].toLowerCase()) return false;
      u = m[2];
    }
    return /^\/login(?:[?#]|$)/.test(u);
  }
  // actionOf reads where a form posts from its markup: a control named "action"
  // takes the form's own action property, as on Doc Tender's decision form.
  function actionOf(f, by) {
    var raw = by && by.hasAttribute && by.hasAttribute("formaction") ? by.getAttribute("formaction") : (f.getAttribute && f.getAttribute("action"));
    var here = window.location.href;
    if (!raw) return here;
    try { return new URL(raw, document.baseURI || here).href; } catch (e) { return raw; }
  }
  // A kept page lives only in the core that made it. Fetch it before leaving the
  // current form. Never follow a redirect to a bare form, login, or maintenance
  // page: none is the answer to the POST. A response without the replay marker
  // is not the saved answer, even if it is a successful HTML GET.
  function showAnswerFrame(frame) {
    // Keep the original draft mounted even if the module or replay goes away.
    var panel = el("section");
    var back = el("button", "Return to original form");
    back.setAttribute("type", "button");
    back.addEventListener("click", function () {
      if (panel.parentNode) panel.parentNode.removeChild(panel);
      if (previous && previous.focus) previous.focus();
    });
    var previous = document.activeElement;
    panel.appendChild(back);
    frame.setAttribute("width", "100%");
    frame.setAttribute("height", "480");
    panel.appendChild(frame);
    document.body.appendChild(panel);
    back.focus();
    if (panel.scrollIntoView) panel.scrollIntoView({ block: "start" });
  }
  function isolatedAnswer(t) {
    var frame = el("iframe");
    frame.setAttribute("sandbox", "");
    frame.setAttribute("title", "Save response");
    frame.setAttribute("referrerpolicy", "no-referrer");
    frame.srcdoc = '<meta http-equiv="Content-Security-Policy" content="default-src &apos;none&apos;; base-uri &apos;none&apos;; form-action &apos;none&apos;">' + t;
    showAnswerFrame(frame);
  }
  function receiveKeptPage(moved, form, action, modulePage) {
    var u, here;
    try {
      here = new URL(window.location.href);
      u = new URL(moved, here.href);
    } catch (e) { return lostAnswer(); }
    if (u.origin !== here.origin || !u.searchParams.has("togavsu_answer")) return lostAnswer();
    if (modulePage) {
      // The browser applies all of the response CSPs on this one-time GET.
      // Retain the staff sandbox even if a restart redirects the frame.
      var frame = el("iframe");
      frame.setAttribute("sandbox", "allow-scripts allow-forms allow-downloads allow-popups allow-popups-to-escape-sandbox");
      frame.setAttribute("referrerpolicy", "no-referrer");
      frame.setAttribute("title", "Module save response");
      frame.src = u.href;
      showAnswerFrame(frame);
      return null;
    }
    return fetch(u.href, { credentials: "same-origin", redirect: "manual", cache: "no-store", headers: { Accept: "text/html" } }).then(function (r) {
      if (r.redirected || !r.headers || r.headers.get("Togavsu-Answer") !== "1") return lostAnswer();
      var policy = r.headers.get("Content-Security-Policy") || "";
      if (/(?:^|[;,])\s*sandbox(?:\s|[;,]|$)/i.test(policy) &&
          /html/i.test(r.headers.get("Content-Type") || "") && !maintenance(r)) {
        return r.text().then(isolatedAnswer, lostAnswer);
      }
      // A refused pleading carries the editor policy. Only copy the plain
      // validation message, leaving the populated form and its policy intact.
      if (r.status === 400 && /^\/matters\/[a-zA-Z0-9-]+\/pleadings$/.test(new URL(action, here.href).pathname)) {
        return r.text().then(function (html) {
          var answer = new DOMParser().parseFromString(html, "text/html");
          var reason = answer.querySelector('p.error[role="alert"]');
          var message = form.querySelector(".pleading-error");
          if (!message) {
            message = el("p", "", "error pleading-error");
            message.setAttribute("role", "alert");
            form.prepend(message);
          }
          message.textContent = reason ? reason.textContent : "The pleading was not created. Check the form and firm details.";
          message.scrollIntoView({ block: "nearest" });
        }, lostAnswer);
      }
      return receiveShell(r, u);
    }, lostAnswer);
  }
  // Read a same-origin redirect destination before replacing the current form.
  // A preflight followed by a second, native GET would reopen the outage race.
  // The POST answered with a redirect. A failure reading the next page
  // must not suggest repeating a write, or assume every redirect means success.
  function destinationFailed(confirmed) {
    if (!confirmed) return lostAnswer();
    if (!overlay) {
      lastFocus = document.activeElement || null;
      buildOverlay();
    }
    blocking = true;
    hold(true);
    overlayMode = "back";
    outage = false;
    backButtons(fillOverlay("The next page could not load",
      "Togavsu answered your submission with a redirect. Keep a copy of what you typed and check the result before submitting again."));
  }
  function receiveRedirect(moved, action, signOut, response, confirmed, submittedForm) {
    var u, here;
    try { here = new URL(window.location.href); u = new URL(moved, action); } catch (e) { return destinationFailed(confirmed); }
    if (u.protocol !== "http:" && u.protocol !== "https:") return destinationFailed(confirmed);
    if (u.origin !== here.origin || signOut) { window.location.assign(moved); return null; }
    if (toSignIn(u.href)) { showSignIn(); return null; }
    // A successful password change is already committed. Its portal destination
    // has a per-document CSP nonce and must be loaded as a real navigation.
    // The password form is not an unsaved draft after this confirmed response.
    var source = new URL(action, here.href);
    // The editor loads a separate policy and runtime after pleading creation.
    if (confirmed && source.origin === here.origin &&
        /^\/matters\/[a-zA-Z0-9-]+\/pleadings$/.test(source.pathname) &&
        /^\/files\/[a-zA-Z0-9-]+\/edit$/.test(u.pathname)) {
      window.location.assign(u.href);
      return null;
    }
    // A refused Details edit redirects back too. Keep the draft and
    // display its validation message without depending on a second request.
    if (confirmed && source.origin === here.origin &&
        /^\/practice\/matters\/[a-zA-Z0-9-]+$/.test(u.pathname) &&
        source.pathname === u.pathname + "/field" &&
        (u.searchParams.has("field_error") || !/^Saved .+\.$/.test(u.searchParams.get("notice") || ""))) {
      var error = el("p", u.searchParams.get("field_error") || "Check the field before submitting again.", "error");
      error.setAttribute("role", "alert");
      if (submittedForm) {
        var prior = submittedForm.querySelector && submittedForm.querySelector(".restore-field-error");
        if (prior) prior.parentNode.removeChild(prior);
        error.classList.add("restore-field-error");
        submittedForm.appendChild(error);
      }
      return null;
    }
    // A matter overview with module panels has its own frame policy.
    // Load the overview as a new document after a confirmed save.
    if (confirmed && source.origin === here.origin &&
        /^\/practice\/matters\/[a-zA-Z0-9-]+$/.test(u.pathname) &&
        (source.pathname === u.pathname || source.pathname.indexOf(u.pathname + "/") === 0 ||
         source.pathname === "/practice/matters")) {
      window.location.assign(u.href);
      return null;
    }
    if (confirmed && source.origin === here.origin && source.pathname === "/portal/security" &&
        (u.pathname === "/portal" || /^\/portal\/signatures\/[A-Za-z0-9-]+$/.test(u.pathname)) &&
        !u.search && !u.hash) {
      window.location.assign(u.href);
      return null;
    }
    if (response) return receiveShell(response, u);
    return fetch(u.href, { credentials: "same-origin", redirect: "follow", cache: "no-store", headers: { Accept: "text/html" } }).then(function (r) {
      var final;
      try { final = new URL(r.url || u.href); } catch (e) { return destinationFailed(confirmed); }
      if (final.origin !== here.origin) return destinationFailed(confirmed);
      if (toSignIn(final.href)) { if (confirmed) return destinationFailed(true); showSignIn(); return null; }
      if (r.status < 200 || r.status >= 400) return destinationFailed(confirmed);
      return receiveShell(r, final, confirmed);
    }, function () { return destinationFailed(confirmed); });
  }
  function receiveShell(r, u, confirmed) {
    var h = r.headers;
    if (maintenance(r) || r.status >= 500 || !h || !/^text\/html(?:;|$)/i.test(h.get("Content-Type") || "")) return destinationFailed(confirmed);
    // The shell's ordinary pages all have the same CSP. Do not turn a page
    // with a different policy into a document.write under the old policy.
    var policy = h.get("Content-Security-Policy");
    if (policy !== shellPolicy) {
      // A confirmed redirect may lead to a Files tab, editor, module or
      // another page that must install its own document policy.
      if (confirmed && policy && r.status === 200) {
        window.location.assign(u.href);
        return null;
      }
      return destinationFailed(confirmed);
    }
    return r.text().then(function (html) {
      // document.write inherits the old document's policy. Reapply the
      // ordinary shell policy before any replayed resources load.
      var head = /^(\s*<!doctype html>\s*<html(?:\s[^>]*)?>\s*<head>)/i;
      if (!head.test(html)) return destinationFailed(confirmed);
      html = html.replace(head, function (prefix) {
        return prefix + '<meta http-equiv="Content-Security-Policy" content="' +
          policy.replace("; frame-ancestors 'none'", "") + '">';
      });
      try { window.history.pushState(null, "", u.href); } catch (e) { return destinationFailed(confirmed); }
      stopPage();
      document.open();
      document.write(html);
      document.close();
      window.addEventListener("popstate", function () { window.location.reload(); }, { once: true });
    }, function () { return destinationFailed(confirmed); });
  }
  function send(f, by) {
    var action = actionOf(f, by);
    var req;
    // The form stays guarded until Togavsu's answer is handled, so a second press
    // during a slow save sends nothing more.
    checking.push(f);
    function done() {
      var i = checking.indexOf(f);
      if (i >= 0) checking.splice(i, 1);
    }
    try {
      req = fetch(action, { method: "POST", body: formBody(f, by), credentials: "same-origin", headers: { Accept: "text/html", "Togavsu-Save": "1" } });
    } catch (e) {
      done();
      notSaved();
      return;
    }
    req.then(function (r) {
      // Only Togavsu being down keeps the page. A handler's own 502, like a payment
      // whose outcome is unknown, is its answer and shows as a native submit would.
      // The core's own restore hold refused the save before handling it, so nothing
      // saved. Caddy's maintenance answer can also come when the core dropped the
      // connection after saving, so that one may have saved.
      if (maintenance(r)) return r.headers.get("Togavsu-Unavailable") === "held" ? notSaved(r) : lostAnswer();
      // An older Caddy configuration can return a bare gateway error. Only an
      // explicit core response identifies the handler's own error. Otherwise
      // the save outcome is unknown and the populated form must stay put.
      if ((r.status === 502 || r.status === 503 || r.status === 504) &&
          (!r.headers || r.headers.get("Togavsu-Save-Response") !== "1")) return lostAnswer();
      // A sign-in that ended answers 401 with an error, not a page. A form's own 401
      // page, like a portal password change with the wrong current password, is its
      // answer and shows as a native submit would.
      var answerType = (r.headers && r.headers.get && r.headers.get("Content-Type")) || "";
      if (r.status === 401 && !/html/i.test(answerType)) { showSignIn(); return null; }
      // Togavsu has the save. Show its answer as the native submit would have. A
      // redirect comes back as an address (core savenav.go), since a fetch can't
      // follow one to another site, like a payment provider's card page.
      var moved = (r.headers && r.headers.get && r.headers.get("Togavsu-Location")) || "";
      var signOut = /\/(?:logout|portal\/sign-out)(?:[?#]|$)/.test(action);
      if (moved) {
        function followSaveAnswer() {
          if (r.headers.get("Togavsu-Answer") === "1") return receiveKeptPage(moved, f, action, r.headers.get("Togavsu-Frame-Answer") === "1");
          return receiveRedirect(moved, action, signOut, null, r.status === 204, f);
        }
        // Consume the empty 204 response before loading the next page. Chromium
        // otherwise cancels the fetch when its unread response is discarded.
        // Never replay the POST if finishing its response fails.
        if (r.status === 204) return r.text().then(followSaveAnswer, function () { return destinationFailed(true); });
        return followSaveAnswer();
      }
      if (r.redirected) return receiveRedirect(r.url, action, signOut, r);
      // A connection that drops while the answer is read leaves the save's outcome
      // unknown, the same as one that drops before Togavsu answers.
      var unread = function () { return lostAnswer(); };
      var disposition = (r.headers && r.headers.get && r.headers.get("Content-Disposition")) || "";
      if (/^\s*attachment/i.test(disposition)) return r.blob().then(function (b) { saveFile(b, disposition); }, unread);
      var type = (r.headers && r.headers.get && r.headers.get("Content-Type")) || "";
      return r.text().then(function (t) {
        // A direct error page can belong to a replacement module. Its
        // markup must never run in the signed-in shell's origin.
        var policy = r.headers && r.headers.get("Content-Security-Policy");
        if (/html/i.test(type) && policy && policy !== shellPolicy) {
          isolatedAnswer(t);
          return;
        }
        stopPage();
        // Togavsu keeps a page answer for its own load (Togavsu-Location above), so
        // what reaches here is an error page or one too big to keep, shown in place.
        document.open();
        if (/html/i.test(type)) {
          document.write(t);
          document.close();
          return;
        }
        document.write("<!doctype html><title>Togavsu</title><pre id=\"restore-answer\"></pre>");
        document.close();
        var pre = document.getElementById("restore-answer");
        if (pre) pre.textContent = t;
      }, unread);
    }, function () { return lostAnswer(); }).then(done, done);
  }
  // The window's submit listener runs after every other one, so a handler that stops
  // the submit still can.
  function last(e) {
    var f = e.target;
    if (sending === null || sending !== f) return;
    var by = sendingBy;
    sending = null;
    sendingBy = null;
    if (e.defaultPrevented || attr(by, f, "formmethod", "method").toLowerCase() !== "post") return;
    e.preventDefault();
    send(f, by);
  }
  if (window.addEventListener) window.addEventListener("submit", last, false);
  function submitted(e) {
    if (blocking) { blocked(e); return; }
    var f = e.target;
    if (released !== null && released === f) {
      released = null;
      sending = f;
      sendingBy = e.submitter || null;
      return;
    }
    var by = e.submitter || null;
    if (!f || typeof f.requestSubmit !== "function" || !f.hasAttribute || htmxSubmit(f, by) || otherWindow(f, by)) return;
    e.preventDefault();
    if (e.stopImmediatePropagation) e.stopImmediatePropagation();
    // A second press while the first is checked sends nothing more: the first goes or
    // doesn't, once.
    if (checking.indexOf(f) >= 0) return;
    checking.push(f);
    preflight().then(function (ok) {
      checking.splice(checking.indexOf(f), 1);
      if (!ok) { stopSave(); schedule(nextDelay()); return; }
      released = f;
      if (by && by.form === f) f.requestSubmit(by); else f.requestSubmit();
    });
  }
  // Capture phase, so the block runs before any other submit handler.
  document.addEventListener("submit", submitted, true);
  // A failed navigation can fall entirely between two polls. For announced
  // saves, watch for the destination loading in the same frame.
  var pendingFrames = new WeakMap();
  document.addEventListener("load", function (ev) {
    var src = ev.target && ev.target.contentWindow;
    if (src) pendingFrames.delete(src);
  }, true);
  function watchFrame(src) {
    var attempt = {};
    pendingFrames.set(src, attempt);
    setTimeout(function () {
      if (pendingFrames.get(src) !== attempt || frames().indexOf(src) < 0) return;
      pendingFrames.delete(src);
      if (!overlay) lostAnswer();
    }, SCHEDULED_EVERY);
  }
  // A module frame asks before it saves; it gets ok false while a save would be lost.
  if (window.addEventListener) window.addEventListener("message", function (ev) {
    var d = ev && ev.data;
    if (!d || typeof d !== "object" || d.type !== "togavsu:restore.preflight") return;
    var src = ev.source, ws = frames(), known = false;
    for (var i = 0; i < ws.length; i++) if (ws[i] === src) known = true;
    if (!known) return;
    var id = typeof d.request_id === "string" ? d.request_id.slice(0, 100) : null;
    preflight().then(function (ok) {
      if (ok) watchFrame(src);
      try { src.postMessage({ type: "togavsu:restore.ready", request_id: id, ok: !!ok }, "*"); } catch (e) { /* the frame went away */ }
    });
  }, false);
  document.addEventListener("htmx:beforeRequest", blocked);
  // An htmx write can commit before its success event reaches the browser.
  // Watch the actual request, even if its originating element is detached.
  document.addEventListener("htmx:beforeSend", function (e) {
    var d = e.detail || {}, xhr = d.xhr;
    if (!xhr || !d.requestConfig || !/^(post|put|patch|delete)$/i.test(d.requestConfig.verb)) return;
    xhr.addEventListener("loadend", function () {
      if (xhr.status === 0) return lostAnswer();
      if (xhr.status !== 502 && xhr.status !== 503 && xhr.status !== 504) return;
      if (xhr.getResponseHeader("Togavsu-Unavailable") === "held") return notSaved();
      if (xhr.getResponseHeader("Togavsu-Save-Response") !== "1") lostAnswer();
    }, { once: true });
  });
  document.addEventListener("keydown", function (e) {
    if (!overlay) return;
    if (e.key === "Escape") {
      e.preventDefault();
      if (e.stopImmediatePropagation) e.stopImmediatePropagation();
      if (overlayMode === "back") closeOverlay();
      return;
    }
    if (e.key === "Tab") {
      // Focus stays in the box: the card while it runs, its two buttons once Togavsu is back.
      var stops = overlayMode === "back" ? overlay.card.getElementsByTagName("button") : [];
      e.preventDefault();
      if (!stops.length) { overlay.card.focus(); return; }
      var i = Array.prototype.indexOf.call(stops, document.activeElement);
      var next = i < 0 ? 0 : (i + (e.shiftKey ? stops.length - 1 : 1)) % stops.length;
      stops[next].focus();
    }
  }, true);

  // Polls: every 30 s, every 10 s while a restore waits, every 5 s while the box is up.
  // A save's answer that takes this page's place keeps none of its timers. The
  // shell that comes with the answer starts its own, and an old idle timer must not
  // sign the user out from under it. Window timers share one run of ids, so clearing
  // every id up to a fresh one clears them all.
  function stopPage() {
    replaced = true;
    var top = setTimeout(function () {}, 0);
    for (var i = top; i > 0; i--) { clearTimeout(i); clearInterval(i); }
    pollTimer = tickTimer = null;
  }
  function schedule(ms) {
    if (replaced) return;
    if (pollTimer !== null) clearTimeout(pollTimer);
    pollTimer = setTimeout(check, ms);
  }
  function nextDelay() {
    if (overlay && overlayMode === "running") return DOWN_EVERY;
    return watching ? SCHEDULED_EVERY : EVERY;
  }
  // A failed poll. code is the API's error code when Togavsu's server answered.
  function down(code) {
    if (code === "restore_in_progress" || watching) { showRunning(); return; }
    if (overlay && overlayMode === "running") return;
    // The server answered that the core is down: a save now would lose the page.
    // A poll that got no answer at all is this computer's connection, so it shows nothing.
    if (code !== undefined) showOutage();
  }
  function failed(r) {
    return r.json().then(function (b) { down((b && b.code) || ""); }, function () { down(""); });
  }
  function check() {
    pollTimer = null;
    var req;
    try {
      req = fetch(URL_NOTICE, { credentials: "same-origin", headers: { Accept: "application/json" } });
    } catch (e) {
      down();
      schedule(nextDelay());
      return;
    }
    req.then(function (r) {
      if (r.status === 401) {
        if (overlay && overlayMode === "running") showBack();
        watching = false;
        return null;
      }
      if (r.status === 502 || r.status === 503 || r.status === 504) return failed(r);
      if (r.status !== 200) return null;
      return r.json().then(function (n) {
        var live = n && (n.state === "scheduled" || n.state === "running");
        // Togavsu answers again after an outage with no restore: the page under the
        // box is as it was, so the box just goes.
        if (overlay && overlayMode === "running" && (lost || frames().length) && !(n && n.state === "running")) showBack();
        if (overlay && overlayMode === "running" && outage && (!n || n.state === "none" || n.state === "called_off")) closeOverlay();
        if (overlay && overlayMode === "running" && !live) showBack();
        // A failed poll during the countdown opened the box early. When the core
        // answers again with time left, take the box away so people can save.
        if (overlay && overlayMode === "running" && n && n.state === "scheduled" && n.seconds_left > EARLY_GRACE) closeOverlay();
        render(n);
      });
    }, function () { down(); }).then(function () { schedule(nextDelay()); }, function () { schedule(nextDelay()); });
  }
  check();
})();
