// Matter pickers: a search box beside every matter picker (practice.MatterList.Field)
// that asks GET /api/v1/matters/lookup as the user types, so any matter the user may pick
// can be found, past the list's cap too. The chosen matter's id still posts in the
// picker's own field, so no form changes. Without this script the picker is the plain
// server-drawn list. No inline script runs anywhere (CSP script-src 'self').
(function () {
  "use strict";
  var WAIT_MS = 250;
  var PLACEHOLDER = "Search by matter number, name or client";
  var SEARCHING = "Searching matters.";

  function option(value, text, selected) {
    var o = document.createElement("option");
    o.value = value;
    o.textContent = text;
    if (selected) { o.selected = true; }
    return o;
  }

  // asSelect returns the picker's select, with restore set when the select stands in for
  // a matter id box. A full list is drawn as a matter id box with the list as suggestions;
  // with search on hand it becomes a select with the same id, name, form, required,
  // aria-invalid, aria-describedby and autofocus, holding the list and any id already
  // typed. restore(value) puts the id box, its list
  // and its note back with value in the box, for when search stops working: the list
  // stops at the cap, and only the id box takes a matter past it.
  // ownList finds the id box's list inside its picker, or else inside its form. Two
  // pickers inserted from fragments can share a list id, so a lookup by id across
  // the whole page could take the other picker's list.
  function ownList(wrap, input) {
    var id = input.getAttribute("list");
    var roots = [wrap, input.form || null];
    for (var r = 0; r < roots.length; r++) {
      if (!roots[r]) { continue; }
      var lists = roots[r].querySelectorAll("datalist");
      for (var i = 0; i < lists.length; i++) {
        if (lists[i].id === id) { return lists[i]; }
      }
    }
    return null;
  }

  // uniqueID returns base with a number added that no element on the page has as its id.
  var idSeq = 0;
  function uniqueID(base) {
    var id;
    do {
      idSeq++;
      id = (base || "matter-choices") + "-" + idSeq;
    } while (document.getElementById(id));
    return id;
  }

  function asSelect(wrap) {
    var sel = wrap.querySelector("select");
    if (sel) { return { sel: sel, restore: null }; }
    var input = wrap.querySelector("input[list]");
    if (!input) { return null; }
    var list = ownList(wrap, input);
    // A browser finds an id box's list by its id across the whole page, so the list gets
    // an id no other element has, and the id box points at it. If restore puts the box
    // back, its suggestions then come from its list only, never another picker's.
    if (list) {
      var listID = uniqueID(list.id);
      list.setAttribute("id", listID);
      input.setAttribute("list", listID);
    }
    sel = document.createElement("select");
    ["id", "name", "form", "aria-invalid", "aria-describedby"].forEach(function (a) {
      if (input.hasAttribute(a)) { sel.setAttribute(a, input.getAttribute(a)); }
    });
    if (input.hasAttribute("autofocus")) { sel.setAttribute("autofocus", ""); }
    sel.required = input.required;
    var typed = input.value;
    sel.appendChild(option("", input.getAttribute("placeholder") || "", typed === ""));
    var listed = false;
    var rows = list ? Array.prototype.slice.call(list.querySelectorAll("option")) : [];
    rows.forEach(function (o) { if (o.value === typed) { listed = true; } });
    if (typed && !listed) { sel.appendChild(option(typed, "Matter " + typed, true)); }
    rows.forEach(function (o) { sel.appendChild(option(o.value, o.textContent, o.value === typed)); });
    // A popout may have put focus in the id box before this runs; the select takes its
    // place in the form, so it takes the focus too, rather than leaving it on the page.
    var focused = document.activeElement === input;
    input.parentNode.replaceChild(sel, input);
    if (focused) { sel.focus(); }
    // Each removed node keeps where it was, so restore can put it back in order.
    var removed = [];
    function take(n) {
      removed.push({ node: n, parent: n.parentNode, next: n.nextSibling });
      n.parentNode.removeChild(n);
    }
    if (list) { take(list); }
    // The note about typing an id is for the plain field only.
    wrap.querySelectorAll(".muted").forEach(take);
    // focus is true when the select or its search box had focus, so the id box takes it.
    function restore(value, focus) {
      if (!sel.parentNode) { return; }
      sel.parentNode.replaceChild(input, sel);
      input.value = value;
      for (var i = removed.length - 1; i >= 0; i--) {
        removed[i].parent.insertBefore(removed[i].node, removed[i].next);
      }
      if (focus) { input.focus(); }
    }
    return { sel: sel, restore: restore };
  }

  function enhance(wrap) {
    if (wrap.hasAttribute("data-ready")) { return; }
    var lookup = wrap.getAttribute("data-matter-lookup");
    var picked = lookup ? asSelect(wrap) : null;
    if (!picked) { return; }
    var sel = picked.sel;
    wrap.setAttribute("data-ready", "");
    var start = Array.prototype.slice.call(sel.options).map(function (o) { return { value: o.value, text: o.textContent }; });
    var blank = start.length && start[0].value === "" ? start.shift() : null;

    var box = document.createElement("input");
    box.type = "search";
    box.className = "matter-pick-q";
    box.autocomplete = "off";
    box.placeholder = PLACEHOLDER;
    box.setAttribute("aria-label", "Search matters");
    if (sel.id) { box.setAttribute("aria-controls", sel.id); }
    var status = document.createElement("span");
    status.className = "matter-pick-status muted";
    status.setAttribute("role", "status");
    // busy shows a small spinner and "Searching matters." in the status line while a
    // lookup is on its way, and marks the list busy for screen readers.
    function busy(on) {
      status.className = "matter-pick-status muted" + (on ? " is-busy" : "");
      if (on) {
        status.textContent = SEARCHING;
        sel.setAttribute("aria-busy", "true");
      } else {
        if (status.textContent === SEARCHING) { status.textContent = ""; }
        sel.removeAttribute("aria-busy");
      }
    }
    sel.parentNode.insertBefore(box, sel.nextSibling);
    box.parentNode.insertBefore(status, box.nextSibling);

    // fill draws rows as the select's choices, keeping the blank choice and the matter
    // already chosen, so a search never drops a choice the user made.
    function fill(rows) {
      var keep = sel.value;
      var keepText = sel.selectedIndex >= 0 ? sel.options[sel.selectedIndex].textContent : "";
      while (sel.options.length) { sel.remove(0); }
      if (blank) { sel.add(option("", blank.text, keep === "")); }
      var listed = rows.some(function (r) { return r.value === keep; });
      if (keep && !listed) { sel.add(option(keep, keepText, true)); }
      rows.forEach(function (r) { sel.add(option(r.value, r.text, r.value === keep)); });
    }
    // scripted is true while pickFirst sends its change event, so the picker can tell its
    // pick from one the user makes by hand.
    var scripted = false;
    function pickFirst() {
      for (var i = 0; i < sel.options.length; i++) {
        if (sel.options[i].value !== "" && sel.options[i].getAttribute("data-hit") !== null) {
          sel.selectedIndex = i;
          scripted = true;
          try {
            sel.dispatchEvent(new Event("change", { bubbles: true }));
          } finally {
            scripted = false;
          }
          sel.focus();
          return;
        }
      }
    }

    // waiting is the number of the lookup still on its way, 0 when none is; Enter waits
    // for it so the first match comes from what is in the box now.
    var timer = null, asked = 0, waiting = 0, pickWhenDone = false, stopped = false;
    var composing = false;
    function run() {
      timer = null;
      if (stopped || composing) { return; }
      var text = box.value.trim();
      asked++;
      if (!text) {
        waiting = 0;
        pickWhenDone = false;
        fill(start);
        busy(false);
        status.textContent = "";
        return;
      }
      var mine = asked;
      waiting = mine;
      busy(true);
      var url = lookup + (lookup.indexOf("?") < 0 ? "?" : "&") + "q=" + encodeURIComponent(text);
      fetch(url, { credentials: "same-origin", headers: { Accept: "application/json" } })
        .then(function (r) {
          if (!r.ok) { throw new Error("lookup " + r.status); }
          return r.json();
        })
        .then(function (body) {
          // A reply for text the user has since changed is dropped; the newer search
          // keeps the spinner until its reply comes.
          if (mine !== asked) { return; }
          waiting = 0;
          busy(false);
          var rows = (body.data || []).map(function (m) {
            return { value: String(m.matter_id), text: m.label + (m.client ? " · " + m.client : "") };
          });
          fill(rows);
          for (var i = 0; i < sel.options.length; i++) {
            if (rows.some(function (r) { return r.value === sel.options[i].value; })) { sel.options[i].setAttribute("data-hit", ""); }
          }
          if (!rows.length) {
            status.textContent = "No matters match.";
          } else {
            status.textContent = (rows.length === 1 ? "1 matter found." : rows.length + " matters found.") +
              (body.more ? " Type more to narrow it down." : "");
          }
          if (pickWhenDone) { pickWhenDone = false; pickFirst(); }
        })
        .catch(function () {
          if (mine !== asked) { return; }
          waiting = 0;
          pickWhenDone = false;
          busy(false);
          if (picked.restore) {
            // The list stops at the cap, so the matter id box comes back, with the matter
            // already chosen, and the search box goes.
            clearTimeout(timer);
            timer = null;
            stopped = true;
            var focused = document.activeElement === sel || document.activeElement === box;
            box.parentNode.removeChild(box);
            picked.restore(sel.value, focused);
            status.textContent = "Search isn't working right now. Type the matter id.";
            return;
          }
          // The starting list comes back, so Enter can't pick a match of an earlier search.
          fill(start);
          status.textContent = "Search isn't working right now. Pick from the list.";
        });
    }

    // A matter the user picks from the list by hand is their latest choice, so an Enter
    // still waiting for a lookup no longer picks when the answer comes. The answer still
    // draws its matches, keeping the matter picked.
    function pickedByHand() {
      if (!scripted) { pickWhenDone = false; }
    }
    sel.addEventListener("input", pickedByHand);
    sel.addEventListener("change", pickedByHand);

    // The search box is not a form field: its change event must not reach forms that send
    // on change (timer cards), or they would send and redraw before a match is picked.
    box.addEventListener("change", function (e) { e.stopPropagation(); });
    function searchChanged() {
      clearTimeout(timer);
      // The text changed, so the lookup on its way, an Enter waiting for it and the matches
      // on show are all for the text before: none of them may pick a matter now. The old
      // matches leave the list at once, keeping the blank choice and the matter chosen,
      // so no one can pick a match of the text before (on a running timer that pick
      // would move the time at once). Clearing the box brings the starting list back.
      asked++;
      waiting = 0;
      pickWhenDone = false;
      if (box.value.trim()) {
        fill([]);
        busy(true);
      } else {
        fill(start);
        busy(false);
        status.textContent = "";
      }
      timer = composing ? null : setTimeout(run, WAIT_MS);
    }
    box.addEventListener("input", searchChanged);
    box.addEventListener("compositionstart", function () {
      composing = true;
      searchChanged();
    });
    box.addEventListener("compositionend", function () {
      composing = false;
      searchChanged();
    });
    box.addEventListener("keydown", function (e) {
      // IME candidate selection is not a matter selection. Some browsers use
      // keyCode 229 for the final composition key even when isComposing is false.
      if (composing || e.isComposing || e.keyCode === 229) { return; }
      if (e.key === "Enter") {
        // Enter picks the first match; it never sends the form from the search box.
        e.preventDefault();
        if (timer !== null) {
          clearTimeout(timer);
          pickWhenDone = true;
          run();
        } else if (waiting) {
          pickWhenDone = true;
        } else {
          pickFirst();
        }
      } else if (e.key === "ArrowDown") {
        e.preventDefault();
        sel.focus();
      } else if (e.key === "Escape" && box.value) {
        e.preventDefault();
        e.stopPropagation();
        clearTimeout(timer);
        box.value = "";
        run();
      }
    });
  }

  function scan(root) {
    (root || document).querySelectorAll(".matter-pick[data-matter-lookup]").forEach(enhance);
  }

  scan(document);
  // Pickers in htmx content (popouts, inline edits, timer cards) arrive after the page loads.
  document.addEventListener("htmx:afterSettle", function (e) {
    scan(e.target && e.target.querySelectorAll ? e.target : document);
  });
  window.TogavsuMatterPick = { scan: scan };
})();
