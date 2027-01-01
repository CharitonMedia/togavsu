// The first-time setup page: installs the checked modules while the rest of the page is
// filled in, and saves without leaving it. The server draws the page; this keeps it current.
(function () {
  "use strict";
  var form = document.getElementById("setup");
  if (!form) return;
  try { sessionStorage.removeItem("togavsu-setup-code"); } catch (e) { /* nothing was kept */ }

  var picks = document.getElementById("modules");
  var token = form.elements.csrf.value;
  var words = { next: "Next", now: "Installing", ready: "Ready", failed: "Didn't install" };
  var mini = document.querySelector("[data-mini]");
  var go = picks.querySelector("[data-install]");
  var hint = picks.querySelector("[data-hint]");
  var all = picks.querySelector("[data-check-all]");
  var access = picks.querySelector("[data-access]");
  var following = false, wait = 1500;

  function cards() { return Array.prototype.slice.call(picks.querySelectorAll("[data-module]")); }
  function box(card) { return card.querySelector("input"); }
  function free(card) { return !box(card).disabled; }
  function checked() { return cards().filter(function (c) { return free(c) && box(c).checked; }); }
  function byId(id) { return picks.querySelector('[data-module="' + CSS.escape(id) + '"]'); }
  function text(q, s) { var e = document.querySelector(q); if (e) e.textContent = s; }

  async function send(url, body) {
    var res = await fetch(url, { method: "POST", body: body, credentials: "same-origin", headers: { Accept: "application/json", "X-CSRF-Token": token } });
    var answer = await res.json().catch(function () { return {}; });
    if (res.status === 401) { location.href = "/login"; }
    if (!res.ok) throw new Error((answer.error && answer.error.message) || answer.message || "That didn't go through. Try again in a minute.");
    return answer;
  }

  // ---- modules
  function count() {
    if (!go) return;
    var n = checked().length, running = document.body.classList.contains("installing");
    cards().forEach(function (c) { c.classList.toggle("on", free(c) && box(c).checked); });
    go.disabled = !n;
    go.hidden = running && !n;
    go.textContent = n ? "Install " + n + (running ? " more" : n === 1 ? " module" : " modules") : "Install";
    hint.textContent = n ? "They install in the background while you fill in the rest." : "Check at least one, or skip this for now.";
    hint.hidden = running && !n;
    hint.classList.remove("start-bad");
    if (all) {
      var left = cards().filter(function (c) { return free(c) && c.closest(".start-cols"); }).length;
      all.hidden = left < 2;
      all.textContent = "Check all " + left;
    }
    if (access && access.open) look();
  }

  picks.addEventListener("change", function (event) {
    var card = event.target.closest("[data-module]");
    // A phone or texting service shows its work in another module, which comes with it.
    if (card && event.target.checked && card.dataset.through) {
      var through = card.dataset.through.split(" ").map(byId).filter(Boolean);
      if (through.length && !through.some(function (c) { return box(c).checked || !free(c); })) box(through[0]).checked = true;
    }
    count();
  });
  if (all) all.addEventListener("click", function () {
    cards().forEach(function (c) { if (free(c) && c.closest(".start-cols")) box(c).checked = true; });
    count();
  });

  function draw(p) {
    p.modules.forEach(function (m) {
      var card = byId(m.id);
      if (!card) return;
      card.classList.remove("next", "now", "ready", "failed");
      if (m.state) card.classList.add(m.state);
      box(card).disabled = m.state !== "" && m.state !== "failed";
      if (box(card).disabled) box(card).checked = false;
      card.querySelector(".start-word").textContent = words[m.state] || "";
    });
    var failed = p.modules.filter(function (m) { return m.state === "failed"; }).length;
    document.body.classList.toggle("installing", p.total > 0);
    document.body.classList.toggle("done", p.total > 0 && !p.busy);
    if (p.total > 0) {
      var ready = Math.max(0, p.done - failed);
      var line = p.busy ? "Installing " + (p.now || "modules") : failed ? failed + " didn't install. Check " + (failed === 1 ? "it" : "them") + " to try again" : p.total === 1 ? "It's ready to use" : "All " + p.total + " are ready to use";
      var sum = p.busy ? ready + " of " + p.total + " ready" : "";
      text("[data-now]", line);
      text("[data-count]", sum);
      mini.textContent = line + "." + (sum ? " " + sum + "." : "");
      document.querySelectorAll(".start-meter i").forEach(function (i) { i.style.width = (p.busy ? (p.done + 0.35) / p.total * 100 : 100) + "%"; });
    }
    count();
  }
  async function follow() {
    try {
      var res = await fetch("/ui/setup/modules", { credentials: "same-origin", headers: { Accept: "application/json" } });
      if (!res.ok) throw new Error(String(res.status));
      var p = await res.json();
      wait = 1500;
      draw(p);
      if (!p.busy) { following = false; return; }
    } catch (e) {
      wait = Math.min(wait * 2, 15000); // Togavsu may be restarting; keep looking
    }
    setTimeout(follow, wait);
  }
  function start(p) {
    draw(p);
    if (p.busy && !following) { following = true; setTimeout(follow, wait); }
  }
  picks.addEventListener("submit", async function (event) {
    event.preventDefault();
    if (go.disabled) return;
    var body = new FormData(picks);
    go.disabled = true;
    go.textContent = "Starting…";
    try {
      start(await send(picks.action, new URLSearchParams(body)));
    } catch (e) {
      count();
      hint.hidden = false;
      hint.textContent = e.message;
      hint.classList.add("start-bad");
    }
  });

  // What the checked modules could see and change, fetched only when someone looks.
  var looked = "";
  async function look() {
    var list = picks.querySelector("[data-access-list]");
    var q = checked().map(function (c) { return "module=" + encodeURIComponent(c.dataset.module); }).join("&");
    if (!q || q === looked) return;
    looked = q;
    list.textContent = "Looking…";
    try {
      var res = await fetch("/ui/setup/access?" + q, { credentials: "same-origin" });
      if (!res.ok) throw new Error(String(res.status));
      var html = await res.text();
      if (looked === q) list.innerHTML = html;
    } catch (e) {
      looked = "";
      list.textContent = "Togavsu couldn't get this right now. Close it and open it again.";
    }
  }
  if (access) access.addEventListener("toggle", function () { if (access.open) look(); });

  // ---- the firm
  var dirty = false;
  form.addEventListener("input", function (event) {
    dirty = true;
    fine(event.target);
  });
  form.addEventListener("change", function () { dirty = true; });
  window.addEventListener("beforeunload", function (event) { if (dirty) event.preventDefault(); });

  var add = form.querySelector("[data-add-area]");
  add.hidden = false;
  add.addEventListener("click", function () {
    var own = document.createElement("input");
    own.className = "start-own";
    own.name = "area";
    own.maxLength = 80;
    own.setAttribute("aria-label", "Another kind of case");
    own.placeholder = "Another kind of case";
    add.before(own);
    own.focus();
    own.addEventListener("keydown", function (event) {
      if (event.key === "Enter") { event.preventDefault(); add.click(); }
    });
  });

  // Starting the move leaves the page, so what was typed is saved on the way.
  var next = "", move = document.querySelector("[data-move-start]");
  if (move) move.addEventListener("submit", function (event) {
    if (!dirty) return;
    event.preventDefault();
    next = move.getAttribute("action") + "?" + new URLSearchParams(new FormData(move));
    form.requestSubmit();
  });

  var logo = form.elements.logo;
  logo.addEventListener("change", function () {
    if (logo.files.length) form.querySelector("[data-logo]").textContent = logo.files[0].name;
  });

  function fine(field) {
    field.removeAttribute("aria-invalid");
    var old = document.getElementById("bad-" + field.name);
    if (old) old.remove();
  }
  function bad(name, why) {
    var field = form.elements[name];
    if (!field || !field.setAttribute) return null;
    fine(field);
    var note = document.createElement("span");
    note.className = "start-bad";
    note.id = "bad-" + name;
    note.textContent = why;
    field.setAttribute("aria-invalid", "true");
    field.setAttribute("aria-describedby", note.id);
    field.closest("label").append(note);
    return field;
  }

  form.addEventListener("submit", async function (event) {
    event.preventDefault();
    if (form.dataset.sent) return;
    form.dataset.sent = "1";
    var button = event.submitter, leave = button && button.value === "admin";
    var label = button ? button.textContent : "";
    if (button) button.textContent = "Saving…";
    var body = new FormData(form), picture = logo.files[0];
    dirty = false; // typing while it saves marks the page changed again
    try {
      var answer = await send(form.action, body);
      var first = null;
      Object.keys(answer.refused).forEach(function (name) { first = bad(name, answer.refused[name]) || first; });
      saved(answer.refused, body, picture);
      if (first) {
        said("Saved, except what's marked.");
        first.focus();
      } else if (leave || next) {
        location.href = next || "/admin";
        return;
      } else {
        said("Saved at " + new Date().toLocaleTimeString([], { hour: "numeric", minute: "2-digit" }) + ".");
      }
    } catch (e) {
      dirty = true;
      said(e.message);
    }
    if (button) button.textContent = label;
    next = "";
    delete form.dataset.sent;
  });
  function said(s) {
    text("[data-saved]", s);
    if (!document.body.classList.contains("installing")) mini.textContent = "";
  }
  // What is stored now: a password box empties, a picked picture is the logo, and a kind of
  // case the firm has stays checked. What changed while it was saving isn't stored yet, so it
  // is left alone for the next save.
  function saved(refused, body, picture) {
    var pass = form.elements.mail_password, areas = body.getAll("area").map(function (a) { return a.trim(); });
    if (pass.value && pass.value === body.get("mail_password") && !refused.mail_password) { pass.value = ""; pass.placeholder = "Saved. Type to replace it."; }
    if (picture && logo.files[0] === picture && !refused.logo) logo.value = "";
    form.querySelectorAll('.start-chip input[name="area"]:checked').forEach(function (i) { if (areas.includes(i.value)) i.disabled = true; });
    form.querySelectorAll(".start-own").forEach(function (own) {
      var name = own.value.trim();
      if (!name && own !== document.activeElement) own.remove();
      if (!name || !areas.includes(name)) return;
      var chip = document.createElement("label"), i = document.createElement("input");
      chip.className = "start-chip";
      i.type = "checkbox"; i.name = "area"; i.value = name; i.checked = true; i.disabled = true;
      chip.append(i, name);
      own.replaceWith(chip);
    });
  }

  count();
  follow();
})();
