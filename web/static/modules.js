// The Modules screens: a button says it was pressed, and a running install redraws itself.
(function () {
  "use strict";
  document.querySelectorAll(".mods form[method=post]").forEach(function (form) {
    form.addEventListener("submit", function (event) {
      if (form.dataset.sent) { event.preventDefault(); return; }
      form.dataset.sent = "1";
      var button = event.submitter || form.querySelector("button[type=submit]");
      // aria-disabled, not disabled: focus stays where it was.
      if (button) {
        button.setAttribute("aria-disabled", "true");
        if (button.dataset.busyLabel) button.textContent = button.dataset.busyLabel;
      }
    });
  });
  // The one button counts what is ticked, and an unticked module fades.
  document.querySelectorAll("button[data-count]").forEach(function (button) {
    var picks = button.form.querySelectorAll(".mod-pick input");
    function count() {
      var n = 0;
      picks.forEach(function (box) {
        n += box.checked;
        box.closest(".mod-row").classList.toggle("mod-off", !box.checked);
      });
      button.textContent = n ? button.dataset.count + " " + n : "Pick at least one";
      button.disabled = !n;
    }
    button.form.addEventListener("change", count);
    count();
  });

  // Back to a page the browser kept: its buttons work again.
  window.addEventListener("pageshow", function (event) { if (event.persisted) location.reload(); });

  // Links to the parts of the old one-page tab still arrive somewhere useful.
  if (location.pathname === "/admin" && location.hash && !document.querySelector(location.hash.replace(/[^#\w-]/g, "\\$&"))) {
    var q = new URLSearchParams(location.search);
    if (q.get("tab") === "modules" && !q.get("view")) {
      q.set("view", "advanced");
      location.replace("/admin?" + q + location.hash);
      return;
    }
  }

  var root = document.querySelector("[data-modules-live]");
  if (!root) return;
  var part = root.querySelector("[data-modules-part]");
  var say = root.querySelector("[data-modules-say]");
  var said = "";
  function state() { return part.firstElementChild || { dataset: {} }; }
  function busy() { return state().dataset.busy === "true"; }
  function speak() {
    var text = state().dataset.say || "";
    if (text && text !== said) { said = text; say.textContent = text; }
  }
  var wait = 1500;
  async function look() {
    try {
      var res = await fetch(root.dataset.modulesLive, { credentials: "same-origin", headers: { Accept: "text/html" } });
      if (!res.ok) throw new Error(String(res.status));
      var next = await res.text();
      wait = 1500;
      if (next.trim() !== part.dataset.last) {
        var at = part.contains(document.activeElement) ? document.activeElement.getAttribute("href") : null;
        part.innerHTML = next;
        part.dataset.last = next.trim();
        if (at) { var again = part.querySelector('a[href="' + CSS.escape(at) + '"]'); if (again) again.focus(); }
        speak();
      }
      if (!busy()) {
        // Done: the rest of the page (settings, what is left to add) is new too.
        location.replace(location.pathname + (location.pathname === "/admin" ? "?tab=modules" : ""));
        return;
      }
    } catch (e) {
      wait = Math.min(wait * 2, 15000); // Togavsu may be restarting; keep looking
    }
    setTimeout(look, wait);
  }
  if (busy()) { speak(); setTimeout(look, wait); }
})();
