// Togavsu shell: Ctrl-K, search keyboard navigation, sidebar persistence, idle sign-out.
// No inline script runs anywhere (CSP script-src 'self').
(function () {
  "use strict";
  var csrf = (document.querySelector('meta[name="csrf-token"]') || {}).content || "";

  function api(method, path, body) {
    return fetch(path, {
      method: method, credentials: "same-origin",
      headers: { "Content-Type": "application/json", "X-CSRF-Token": csrf },
      body: body === undefined ? undefined : JSON.stringify(body)
    });
  }

  // htmx sends the session's CSRF token on every request it makes.
  document.addEventListener("htmx:configRequest", function (e) { e.detail.headers["X-CSRF-Token"] = csrf; });

  var q = document.getElementById("search-q");
  var results = document.getElementById("search-results");
  document.addEventListener("keydown", function (e) {
    if ((e.ctrlKey || e.metaKey) && (e.key === "k" || e.key === "K") && q) {
      e.preventDefault();
      q.focus();
      q.select();
    }
  });
  function hits() { return results ? Array.prototype.slice.call(results.querySelectorAll("a[role=option]")) : []; }
  function move(d) {
    var list = hits();
    if (!list.length) return;
    var i = list.indexOf(document.activeElement);
    var n = i < 0 ? (d > 0 ? 0 : list.length - 1) : Math.min(list.length - 1, Math.max(0, i + d));
    list.forEach(function (a) { a.classList.remove("selected"); });
    list[n].classList.add("selected");
    list[n].focus();
  }
  if (q && results) {
    q.addEventListener("keydown", function (e) {
      if (e.key === "ArrowDown") { e.preventDefault(); move(1); }
      if (e.key === "Escape") { results.innerHTML = ""; }
      if (e.key === "Enter") {
        var first = results.querySelector("a.selected") || results.querySelector("a[role=option]");
        if (first) { e.preventDefault(); window.location.href = first.getAttribute("href"); }
      }
    });
    results.addEventListener("keydown", function (e) {
      if (e.key === "ArrowDown") { e.preventDefault(); move(1); }
      if (e.key === "ArrowUp") { e.preventDefault(); if (hits().indexOf(document.activeElement) <= 0) { q.focus(); } else { move(-1); } }
      if (e.key === "Escape") { results.innerHTML = ""; q.focus(); }
    });
    document.addEventListener("click", function (e) {
      if (!e.target.closest || !e.target.closest(".search")) { results.innerHTML = ""; }
    });
  }

  // Sidebar: the collapse button and each subgroup save with the user.
  function sidebarState() {
    var subs = [];
    document.querySelectorAll("details[data-subgroup]").forEach(function (d) {
      subs.push({ id: d.getAttribute("data-subgroup"), collapsed: !d.open });
    });
    return { collapsed: document.body.classList.contains("sidebar-collapsed"), subgroups: subs };
  }
  var toggle = document.getElementById("sidebar-toggle");
  // On a phone (app.css hides the sidebar at this width) the same button opens the sidebar
  // over the page as a menu. That isn't saved: the saved choice is the computer's.
  var phone = window.matchMedia("(max-width:700px)");
  var sidebar = document.getElementById("sidebar"), navScrim = document.getElementById("nav-scrim");
  function menuOpen() { return document.body.classList.contains("nav-open"); }
  function setMenu(open) {
    if (!toggle || !sidebar || open === menuOpen()) return;
    document.body.classList.toggle("nav-open", open);
    toggle.setAttribute("aria-expanded", String(open));
    if (navScrim) navScrim.hidden = !open;
    document.querySelectorAll("main, .tabbar").forEach(function (el) { el.inert = open; });
    if (open) {
      document.querySelectorAll("details.menu[open]").forEach(function (d) { d.open = false; });
      var first = sidebar.querySelector(".nav a.active") || sidebar.querySelector(".nav a");
      if (first) first.focus();
    }
  }
  function toggleFits() {
    setMenu(false);
    if (!toggle) return;
    toggle.setAttribute("aria-label", phone.matches ? "Menu" : "Collapse or expand the sidebar");
    if (phone.matches) {
      toggle.removeAttribute("aria-pressed");
      toggle.setAttribute("aria-expanded", "false");
    } else {
      toggle.removeAttribute("aria-expanded");
      toggle.setAttribute("aria-pressed", document.body.classList.contains("sidebar-collapsed"));
    }
  }
  toggleFits();
  phone.addEventListener("change", toggleFits);
  if (navScrim) navScrim.addEventListener("click", function () { setMenu(false); });
  if (sidebar) sidebar.addEventListener("click", function (e) { if (e.target.closest("a")) setMenu(false); });
  document.addEventListener("keydown", function (e) {
    if (e.key === "Escape" && menuOpen()) { setMenu(false); toggle.focus(); }
  });
  // Back must not bring the page back with its menu still open.
  window.addEventListener("pagehide", function () { setMenu(false); });
  if (toggle) {
    toggle.addEventListener("click", function (e) {
      e.preventDefault();
      if (phone.matches) { setMenu(!menuOpen()); return; }
      document.body.classList.toggle("sidebar-collapsed");
      toggle.setAttribute("aria-pressed", document.body.classList.contains("sidebar-collapsed"));
      api("PUT", "/api/v1/me/sidebar", sidebarState());
    });
  }
  document.querySelectorAll("details[data-subgroup]").forEach(function (d) {
    d.addEventListener("toggle", function () { api("PUT", "/api/v1/me/sidebar", sidebarState()); });
  });

  // Close an open header menu when another opens or on Escape.
  document.querySelectorAll(".topbar details.menu").forEach(function (d) {
    d.addEventListener("toggle", function () {
      if (!d.open) return;
      document.querySelectorAll(".topbar details.menu").forEach(function (o) { if (o !== d) o.open = false; });
    });
  });
  document.addEventListener("keydown", function (e) {
    if (e.key === "Escape") document.querySelectorAll("details.menu[open]").forEach(function (d) { d.open = false; });
  });

  // Appearance tab: preview the client portal header color.
  var preview = document.getElementById("client-preview");
  var clientColor = document.getElementById("client_header");
  if (preview) {
    preview.style.background = preview.getAttribute("data-color");
    if (clientColor) clientColor.addEventListener("input", function () { preview.style.background = clientColor.value; });
  }

  // Issue a token (Agents and API, My profile): Select all, Clear all and the count, and
  // only the scopes the user picked under Acts as can have. A scope that user can't have
  // is hidden and not sent; its tick comes back if the admin picks the first user again.
  document.querySelectorAll("[data-token-scopes]").forEach(function (list) {
    var owner = list.form.querySelector("[data-token-owner]");
    var labels = Array.prototype.slice.call(list.querySelectorAll("label[data-roles]"));
    var count = list.querySelector("[data-tick-count]");
    function box(label) { return label.querySelector("input"); }
    function offered() { return labels.filter(function (l) { return !l.hidden; }); }
    function tally() {
      var now = offered();
      var text = now.filter(function (l) { return box(l).checked; }).length + " of " + now.length + " selected";
      if (count.textContent !== text) count.textContent = text;
    }
    function pick() {
      var chosen = owner && owner.options[owner.selectedIndex];
      if (chosen) {
        var roles = chosen.getAttribute("data-roles").split(" ");
        labels.forEach(function (l) {
          l.hidden = !l.getAttribute("data-roles").split(" ").some(function (r) { return roles.indexOf(r) >= 0; });
          box(l).disabled = l.hidden;
        });
      }
      tally();
    }
    function tick(on) {
      return function () {
        offered().forEach(function (l) { box(l).checked = on; });
        tally();
      };
    }
    [["[data-tick-all]", true], ["[data-tick-none]", false]].forEach(function (b) {
      var button = list.querySelector(b[0]);
      button.addEventListener("click", tick(b[1]));
      button.hidden = false;
      if (button.hasAttribute("autofocus")) button.focus(); // it was hidden when the page drew
    });
    if (owner) owner.addEventListener("change", pick);
    list.addEventListener("change", tally);
    window.addEventListener("pageshow", pick); // Back restores the choices without a change event
    pick();
  });

  // Automatic sign-out after the user's idle time (My settings). The server's session
  // idle limit (security.idle_timeout) applies regardless.
  var idle = parseInt(document.body.getAttribute("data-idle-seconds") || "0", 10);
  if (idle > 0) {
    var timer;
    var reset = function () {
      clearTimeout(timer);
      timer = setTimeout(function () {
        // The restore box holds this page so nothing typed is lost; signing out would
        // leave it. The server's idle limit still ends the session.
        if (document.documentElement.hasAttribute("data-restore-hold")) { reset(); return; }
        var f = document.createElement("form");
        f.method = "post"; f.action = "/logout";
        var i = document.createElement("input");
        i.type = "hidden"; i.name = "csrf"; i.value = csrf;
        f.appendChild(i); document.body.appendChild(f); f.submit();
      }, idle * 1000);
    };
    ["mousemove", "keydown", "click", "scroll", "touchstart"].forEach(function (ev) {
      document.addEventListener(ev, reset, { passive: true });
    });
    reset();
  }

  // Alpha notice: shown until this browser closes it.
  var alpha = document.getElementById("alpha-notice");
  if (alpha) {
    var alphaKey = "togavsu.alphaNoticeClosed";
    var alphaClosed = false;
    try { alphaClosed = window.localStorage.getItem(alphaKey) === "1"; } catch (e) { alphaClosed = false; }
    if (!alphaClosed) alpha.removeAttribute("hidden");
    var alphaClose = alpha.querySelector(".alpha-close");
    if (alphaClose) alphaClose.addEventListener("click", function () {
      alpha.setAttribute("hidden", "");
      try { window.localStorage.setItem(alphaKey, "1"); } catch (e) { /* closes for this page only */ }
    });
  }
  // Popouts (Timers, Log time): a link with data-popout opens that fragment in the
  // slide-in panel; its href is the full page for a browser without scripts.
  var pop = document.getElementById("popout");
  var popScrim = document.getElementById("popout-scrim");
  var popBody = document.getElementById("popout-body");
  var popFrom = null;
  function popoutOpen() { return pop && !pop.hidden; }
  function openPopout(url, from) {
    if (!pop || !popBody || !window.htmx) return false;
    popFrom = from || null;
    document.querySelectorAll("details.menu[open]").forEach(function (d) { d.open = false; });
    pop.hidden = false;
    if (popScrim) popScrim.hidden = false;
    document.body.classList.add("popout-open");
    window.htmx.ajax("GET", url, { target: "#popout-body", swap: "innerHTML" }).then(function () {
      var first = popBody.querySelector("select:not([disabled]), input:not([type=hidden]), textarea, button");
      if (first) first.focus();
    });
    return true;
  }
  function closePopout() {
    if (!pop) return;
    pop.hidden = true;
    if (popScrim) popScrim.hidden = true;
    document.body.classList.remove("popout-open");
    if (popBody) popBody.innerHTML = "";
    if (popFrom && popFrom.focus) popFrom.focus();
  }
  document.addEventListener("click", function (e) {
    if (!e.target.closest) return;
    var opener = e.target.closest("[data-popout]");
    if (opener && !e.ctrlKey && !e.metaKey && !e.shiftKey && openPopout(opener.getAttribute("data-popout"), opener)) {
      e.preventDefault();
      return;
    }
    if (e.target.closest("[data-popout-close]") && popoutOpen()) { e.preventDefault(); closePopout(); }
  });
  if (popScrim) popScrim.addEventListener("click", closePopout);
  // A Copy button names the box whose text it copies. With no clipboard the text is left
  // selected, ready for Ctrl-C.
  document.addEventListener("click", function (e) {
    var btn = e.target.closest ? e.target.closest("[data-copy-from]") : null;
    var box = btn && document.getElementById(btn.getAttribute("data-copy-from"));
    if (!box) return;
    var name = btn.textContent;
    box.focus();
    box.select();
    if (!navigator.clipboard) return;
    navigator.clipboard.writeText(box.value).then(function () {
      btn.textContent = "Copied";
      setTimeout(function () { btn.textContent = name; }, 1500);
    }, function () {});
  });
  document.addEventListener("keydown", function (e) { if (e.key === "Escape" && popoutOpen()) closePopout(); });
  function said(e) {
    var v = e.detail && (e.detail.value || e.detail);
    var main = document.querySelector("main .titlebar");
    if (typeof v !== "string" || !main) return;
    var p = document.createElement("p");
    p.className = "notice"; p.setAttribute("role", "status"); p.textContent = v;
    main.insertAdjacentElement("afterend", p);
  }
  // A saved entry changes the Time entries table, so that page reloads.
  document.addEventListener("time-logged", function (e) {
    closePopout();
    if (window.location.pathname === "/billing/time") { window.location.reload(); return; }
    said(e);
  });
  document.addEventListener("time-saved", function (e) {
    if (window.location.pathname === "/billing/time") { window.location.reload(); return; }
    said(e);
  });

  // Running timer clocks count up between server reads.
  function clockText(s) {
    var h = Math.floor(s / 3600), m = Math.floor(s % 3600 / 60), x = s % 60;
    return h + ":" + (m < 10 ? "0" : "") + m + ":" + (x < 10 ? "0" : "") + x;
  }
  setInterval(function () {
    document.querySelectorAll("[data-clock][data-running]").forEach(function (c) {
      if (!c.clockStart) { c.clockStart = Date.now(); c.clockBase = parseInt(c.getAttribute("data-seconds") || "0", 10); }
      c.textContent = clockText(c.clockBase + Math.floor((Date.now() - c.clockStart) / 1000));
    });
  }, 1000);

  // A plain form with data-confirm asks first (htmx forms use hx-confirm). A form where only
  // one choice needs the question carries it on that option, in data-confirm-choice.
  document.addEventListener("submit", function (e) {
    var f = e.target;
    if (!f || !f.getAttribute || f.hasAttribute("hx-post")) return;
    var picked = f.querySelector("option[data-confirm-choice]:checked");
    var ask = picked ? picked.getAttribute("data-confirm-choice") : f.getAttribute("data-confirm");
    if (ask && !window.confirm(ask)) e.preventDefault();
  });
})();

// File summaries: every link to a file shows its Doc Tender summary in a small dark
// panel. Hover on a computer, keyboard focus, or press and hold on a phone (the hold
// shows the summary without opening the file). A link carries the summary in
// data-summary, or names its file in data-file-id (or links to /files/<id> or
// /api/v1/files/<id>/...) and the summary is read in one batch from
// GET /api/v1/doc-tender/summaries, which applies roles, client scope and attorney-only as the
// viewer. A file with no summary yet gets no panel.
(function () {
  "use strict";
  var ID = /^\/(?:api\/v1\/)?files\/([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})(?:[\/?#]|$)/i;
  var HOLD_MS = 500, MOVE_PX = 10, BATCH = 50;
  var known = {};   // file id -> summary ("" for none)
  var asked = {};   // file id -> true once requested
  var tip = null, owner = null, hideTimer = null;
  var hold = null;  // {link, timer, x, y, fired}

  function fileId(a) {
    if (a.hasAttribute("data-file-id")) return a.getAttribute("data-file-id");
    var m = ID.exec(a.getAttribute("href") || "");
    return m ? m[1].toLowerCase() : "";
  }
  function summaryOf(a) {
    if (a.hasAttribute("data-summary")) return a.getAttribute("data-summary");
    var id = fileId(a);
    return id ? (known[id] || "") : "";
  }
  function linkFrom(el) {
    var a = el && el.closest ? el.closest("a[href]") : null;
    if (!a || (tip && tip.contains(a))) return null;
    return summaryOf(a) ? a : null;
  }

  function mark(a) {
    if (summaryOf(a)) a.classList.add("has-summary");
  }
  function scan(root) {
    var want = [];
    (root || document).querySelectorAll("a[href]").forEach(function (a) {
      if (a.hasAttribute("data-summary")) { mark(a); return; }
      var id = fileId(a);
      if (!id) return;
      if (id in known) { mark(a); return; }
      if (!asked[id]) { asked[id] = true; want.push(id); }
    });
    for (var i = 0; i < want.length; i += BATCH) fetchBatch(want.slice(i, i + BATCH));
  }
  function fetchBatch(ids) {
    fetch("/api/v1/doc-tender/summaries?file_id=" + ids.map(encodeURIComponent).join(","), { credentials: "same-origin" })
      .then(function (r) { return r.ok ? r.json() : { data: [] }; })
      .then(function (body) {
        ids.forEach(function (id) { known[id] = ""; });
        (body.data || []).forEach(function (row) { known[String(row.file_id).toLowerCase()] = row.summary || ""; });
        document.querySelectorAll("a[href]").forEach(function (a) { if (ids.indexOf(fileId(a)) >= 0) mark(a); });
      })
      .catch(function () { ids.forEach(function (id) { known[id] = ""; }); });
  }

  function ensureTip() {
    if (tip) return tip;
    tip = document.createElement("div");
    tip.id = "file-summary-tip";
    tip.className = "summary-tip";
    tip.setAttribute("role", "tooltip");
    tip.hidden = true;
    tip.addEventListener("mouseenter", function () { clearTimeout(hideTimer); });
    tip.addEventListener("mouseleave", function () { hideSoon(); });
    document.body.appendChild(tip);
    return tip;
  }
  function describe(a, on) {
    var ids = (a.getAttribute("aria-describedby") || "").split(/\s+/).filter(function (t) { return t && t !== "file-summary-tip"; });
    if (on) ids.push("file-summary-tip");
    if (ids.length) a.setAttribute("aria-describedby", ids.join(" ")); else a.removeAttribute("aria-describedby");
  }
  function place(a) {
    var r = a.getBoundingClientRect(), vw = document.documentElement.clientWidth, vh = document.documentElement.clientHeight;
    var w = tip.offsetWidth, h = tip.offsetHeight, gap = 4;
    var left = Math.max(8, Math.min(r.left, vw - w - 8));
    var top = r.bottom + gap;
    if (top + h > vh - 8 && r.top - gap - h >= 8) top = r.top - gap - h;
    tip.style.left = left + "px";
    tip.style.top = top + "px";
  }
  function show(a) {
    var text = summaryOf(a);
    if (!text) return;
    clearTimeout(hideTimer);
    ensureTip();
    if (owner && owner !== a) describe(owner, false);
    owner = a;
    tip.textContent = text;
    tip.hidden = false;
    describe(a, true);
    place(a);
  }
  function hide() {
    clearTimeout(hideTimer);
    if (!tip || tip.hidden) return;
    tip.hidden = true;
    if (owner) describe(owner, false);
    owner = null;
  }
  function hideSoon() {
    clearTimeout(hideTimer);
    hideTimer = setTimeout(hide, 150);
  }

  // Computer: hover and keyboard focus.
  document.addEventListener("mouseover", function (e) {
    if (hold) return;
    var a = linkFrom(e.target);
    if (a) show(a);
  });
  document.addEventListener("mouseout", function (e) {
    var a = linkFrom(e.target);
    if (a && a === owner && !a.contains(e.relatedTarget) && !(tip && tip.contains(e.relatedTarget))) hideSoon();
  });
  document.addEventListener("focusin", function (e) {
    var a = linkFrom(e.target);
    if (a) show(a); else if (owner && !(tip && tip.contains(e.target))) hide();
  });
  document.addEventListener("focusout", function (e) {
    if (owner && e.target === owner) hideSoon();
  });
  document.addEventListener("keydown", function (e) { if (e.key === "Escape") hide(); });
  window.addEventListener("scroll", function () { if (owner && !hold) hide(); }, true);

  // Phone: press and hold shows the summary; the link does not open. A short tap opens
  // the file as usual; a tap anywhere else closes the panel.
  document.addEventListener("touchstart", function (e) {
    if (e.touches.length !== 1) return;
    var a = linkFrom(e.target);
    if (!a) { if (owner && !(tip && tip.contains(e.target))) hide(); return; }
    var t = e.touches[0];
    hold = { link: a, x: t.clientX, y: t.clientY, fired: false, timer: setTimeout(function () {
      if (!hold) return;
      hold.fired = true;
      show(a);
    }, HOLD_MS) };
  }, { passive: true });
  document.addEventListener("touchmove", function (e) {
    if (!hold || hold.fired) return;
    var t = e.touches[0];
    if (Math.abs(t.clientX - hold.x) > MOVE_PX || Math.abs(t.clientY - hold.y) > MOVE_PX) { clearTimeout(hold.timer); hold = null; }
  }, { passive: true });
  document.addEventListener("touchend", function (e) {
    if (!hold) return;
    clearTimeout(hold.timer);
    if (hold.fired) {
      e.preventDefault(); // the hold read the summary; it does not open the file
      var link = hold.link;
      link.setAttribute("data-held", "1");
      setTimeout(function () { link.removeAttribute("data-held"); }, 600);
    }
    hold = null;
  });
  document.addEventListener("touchcancel", function () { if (hold) { clearTimeout(hold.timer); hold = null; } });
  document.addEventListener("click", function (e) {
    var a = e.target.closest ? e.target.closest("a[data-held]") : null;
    if (a) { e.preventDefault(); e.stopPropagation(); }
  }, true);
  document.addEventListener("contextmenu", function (e) {
    if (hold && hold.fired) e.preventDefault();
  });

  scan(document);
  // Search results and other htmx content arrive after the page loads.
  document.addEventListener("htmx:afterSettle", function (e) { scan(e.target && e.target.querySelectorAll ? e.target : document); });
  window.TogavsuSummaries = { scan: scan, show: show, hide: hide };
})();

