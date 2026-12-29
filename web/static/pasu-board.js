// Pasu's task boards: drag a card to another column, open a card in place, find tasks, and
// switch columns on a phone. Every change is one of the page's own forms, so the server's
// checks are the same as without this script. A saved form redraws the page and runs this
// again, so nothing here may assume that it is the first time.
(function () {
  "use strict";
  var board = document.querySelector("[data-pasu-board]");
  if (!board) return;
  var tab = board.dataset.pasuBoard;
  var columns = board.querySelector(".pasu-columns");
  var cards = Array.prototype.slice.call(board.querySelectorAll(".pasu-card"));
  function all(css) { return Array.prototype.slice.call(board.querySelectorAll(css)); }
  function one(css) { return board.querySelector(css); }
  function columnOf(node) { return node.closest(".pasu-column"); }
  function named(state) { return one('.pasu-column[data-state="' + state + '"]'); }

  // What this browser tab remembers between two drawings of the page.
  function kept(key) { try { return JSON.parse(sessionStorage.getItem("pasu-board." + tab + "." + key)); } catch (e) { return null; } }
  function keep(key, value) {
    try {
      if (value === null) sessionStorage.removeItem("pasu-board." + tab + "." + key);
      else sessionStorage.setItem("pasu-board." + tab + "." + key, JSON.stringify(value));
    } catch (e) { /* private browsing: the board just starts fresh */ }
  }

  all("[data-board-script]").forEach(function (node) { node.hidden = false; });

  // ---------------------------------------------------------------- dragging
  var dragged = null;
  function columnFrom(e) {
    var column = dragged && e.target.closest ? e.target.closest(".pasu-column[data-state]") : null;
    return column && column.parentNode === columns && !column.contains(dragged) ? column : null;
  }
  function mark(column) {
    all(".pasu-column.is-over").forEach(function (c) { if (c !== column) c.classList.remove("is-over"); });
    if (column) column.classList.add("is-over");
  }
  board.addEventListener("dragstart", function (e) {
    // Selected text inside a card keeps its own drag.
    if (!e.target.matches || !e.target.matches(".pasu-card[draggable]")) return;
    dragged = e.target;
    e.dataTransfer.effectAllowed = "move";
    e.dataTransfer.setData("text/plain", dragged.querySelector("h4").textContent);
    dragged.classList.add("is-dragging");
  });
  function over(e) {
    var column = columnFrom(e);
    mark(column);
    if (column) { e.preventDefault(); e.dataTransfer.dropEffect = "move"; }
  }
  // Both events have to accept the card, or a quick drop just inside a column is refused.
  board.addEventListener("dragenter", over);
  board.addEventListener("dragover", over);
  board.addEventListener("drop", function (e) {
    var column = columnFrom(e);
    if (!column) return;
    e.preventDefault();
    move(dragged, column.dataset.state);
  });
  board.addEventListener("dragend", function () {
    if (dragged) dragged.classList.remove("is-dragging");
    dragged = null;
    mark(null);
  });
  function move(card, state) {
    // The same button as in the Move menu.
    var button = card.querySelector('.pasu-move-to [data-state="' + state + '"]');
    if (button) button.form.requestSubmit(button);
  }

  // ---------------------------------------------------------------- before and after a save
  board.addEventListener("submit", function (e) {
    var form = e.target, action = form.getAttribute("action") || "";
    if ((form.getAttribute("method") || "").toLowerCase() !== "post") return;
    keep("place", { x: window.scrollX, y: window.scrollY });
    keep("adding", form.classList.contains("pasu-quick") || null);
    var card = form.closest(".pasu-card");
    keep("moved", card && /\/move$/.test(action) ? { id: card.dataset.taskId, from: columnOf(card).dataset.state } : null);
  });
  var place = kept("place"), moved = kept("moved"), adding = kept("adding");
  keep("place", null); keep("moved", null); keep("adding", null);

  var toast = one("[data-board-toast]"), undo = one("[data-toast-undo]");
  function say(words, back) {
    if (!toast || !toast.showPopover) return;
    one("[data-toast-text]").textContent = words;
    undo.hidden = !back;
    undo.onclick = back || null;
    toast.showPopover();
    window.setTimeout(function () { if (toast.matches(":popover-open")) toast.hidePopover(); }, 8000);
  }
  // The page's own message would push the board down after each move.
  var notice = document.querySelector(".area-pasu > .notice");
  if (notice && place) {
    var card = moved && document.getElementById("task-" + moved.id);
    var now = card && columnOf(card);
    var went = now && now.dataset.state !== moved.from;
    notice.hidden = true;
    var takeBack = one("[data-board-undo]");
    if (takeBack) takeBack.hidden = true;
    say(went ? "Moved to " + now.querySelector(".pasu-column-name").textContent + "." : notice.textContent,
      went ? function () { toast.hidePopover(); move(card, moved.from); } : takeBack && function () { toast.hidePopover(); takeBack.requestSubmit(); });
  }

  // ---------------------------------------------------------------- finding tasks
  var find = one("[data-board-find]"), none = one("[data-board-none]"), clear = one("[data-board-clear]");
  var look = kept("look") || { text: "", who: null, due: null };
  function show() {
    var words = look.text.toLowerCase().split(/\s+/).filter(Boolean), any = words.length > 0 || look.who !== null || !!look.due;
    var left = 0;
    cards.forEach(function (card) {
      var text = card.querySelector(".pasu-card-text").textContent.toLowerCase();
      var fits = words.every(function (w) { return text.indexOf(w) >= 0; }) &&
        (look.who === null || card.dataset.who === look.who) &&
        (!look.due || (look.due === "late" ? card.dataset.due === "late" : card.hasAttribute("data-week")));
      card.hidden = !fits;
      if (fits) left++;
    });
    all(".pasu-column").forEach(function (column) {
      var count = column.querySelector(".pasu-count"), whole = count.dataset.whole || (count.dataset.whole = count.textContent);
      var shown = any ? String(column.querySelectorAll(".pasu-card:not([hidden])").length) : whole;
      count.textContent = shown;
      var button = one('.pasu-column-tabs [data-state="' + column.dataset.state + '"] b');
      if (button) button.textContent = shown;
    });
    all("[data-board-who]").forEach(function (b) { b.setAttribute("aria-pressed", String(look.who === b.dataset.boardWho)); });
    all("[data-board-due]").forEach(function (b) { b.setAttribute("aria-pressed", String(look.due === b.dataset.boardDue)); });
    // Clear all takes the whole column, so it waits until the whole column is on screen.
    all(".pasu-clear-all").forEach(function (form) { form.hidden = any; });
    if (none) none.hidden = !any || left > 0;
    if (clear) clear.hidden = !any;
    keep("look", any ? look : null);
  }
  if (find) {
    // Somebody or something that is no longer on the board can't stay picked.
    if (look.who !== null && !all("[data-board-who]").some(function (b) { return b.dataset.boardWho === look.who; })) look.who = null;
    if (look.due && !one('[data-board-due="' + look.due + '"]')) look.due = null;
    find.value = look.text;
    find.addEventListener("input", function () { look.text = find.value; show(); });
    all("[data-board-who]").forEach(function (b) { b.addEventListener("click", function () { look.who = look.who === b.dataset.boardWho ? null : b.dataset.boardWho; show(); }); });
    all("[data-board-due]").forEach(function (b) { b.addEventListener("click", function () { look.due = look.due === b.dataset.boardDue ? null : b.dataset.boardDue; show(); }); });
    clear.addEventListener("click", function () { look = { text: "", who: null, due: null }; find.value = ""; show(); find.focus(); });
    show();
  }
  var filter = one(".pasu-more");
  if (filter) document.addEventListener("click", function (e) { if (filter.open && !filter.contains(e.target)) filter.open = false; });

  // ---------------------------------------------------------------- columns
  function fold(column, shut) {
    column.classList.toggle("is-folded", shut);
    column.querySelector("[data-board-fold]").setAttribute("aria-expanded", String(!shut));
  }
  all("[data-board-fold]").forEach(function (button) {
    var column = columnOf(button), key = "pasu-board.open." + column.dataset.state, open = false;
    try { open = localStorage.getItem(key) === "1"; } catch (e) { /* stays folded */ }
    // A filter for waived tasks, or a linked one, would otherwise look like an empty board.
    var asked = column.querySelector('[aria-current="true"]') || !cards.some(function (c) { return columnOf(c) !== column; }) && column.querySelector(".pasu-card");
    fold(column, !open && !asked);
    button.addEventListener("click", function () {
      var shut = !column.classList.contains("is-folded");
      fold(column, shut);
      try { localStorage.setItem(key, shut ? "0" : "1"); } catch (e) { /* only for now */ }
    });
  });
  var tabs = one("[data-board-tabs]");
  function pick(state) {
    if (!named(state)) state = columns.firstElementChild.dataset.state;
    all(".pasu-column").forEach(function (c) { c.classList.toggle("is-shown", c.dataset.state === state); });
    all("[data-board-tabs] button").forEach(function (b) { b.setAttribute("aria-pressed", String(b.dataset.state === state)); });
    keep("column", state);
  }
  var linked = one('.pasu-card[aria-current="true"]');
  tabs.hidden = false;
  columns.setAttribute("data-one", "");
  pick(linked ? columnOf(linked).dataset.state : kept("column") || "open");
  tabs.addEventListener("click", function (e) { var b = e.target.closest("button"); if (b) pick(b.dataset.state); });

  // ---------------------------------------------------------------- the Move menu
  all(".pasu-move-to").forEach(function (menu) {
    menu.addEventListener("toggle", function (e) {
      if (e.newState !== "open") return;
      var button = menu.parentNode.querySelector(".pasu-move").getBoundingClientRect(), box = menu.getBoundingClientRect();
      menu.setAttribute("data-at", "");
      if (!window.matchMedia("(min-width: 700.01px)").matches) return;
      menu.style.insetInlineStart = Math.max(8, Math.min(button.right - box.width, window.innerWidth - box.width - 8)) + "px";
      menu.style.insetBlockStart = Math.max(8, Math.min(button.bottom + 6, window.innerHeight - box.height - 8)) + "px";
    });
  });

  // ---------------------------------------------------------------- the box for one task
  function typed(form) { return new URLSearchParams(new FormData(form)).toString(); }
  function day(raw, plus) {
    var d = new Date(raw + "T00:00:00Z");
    d.setUTCDate(d.getUTCDate() + (plus === "monday" ? (8 - d.getUTCDay()) % 7 || 7 : Number(plus)));
    return d.toISOString().slice(0, 10);
  }
  function showBox(box, back) {
    var form = box.querySelector(".pasu-box-form"), before = typed(form), sending = false;
    box.removeAttribute("open");
    box.showModal();
    function shut() { if (typed(form) === before || window.confirm("Close without saving what you changed?")) box.close(); }
    box.oncancel = function (e) { if (e.target !== box) return; e.preventDefault(); shut(); };
    box.onclick = function (e) {
      var close = e.target.closest("[data-box-close]");
      if (close) { e.preventDefault(); shut(); return; }
      if (e.target === box && e.clientX < box.getBoundingClientRect().left) shut();
      var to = e.target.closest("[data-day]");
      if (to) form.elements.due_on.value = to.dataset.day === "" ? "" : day(box.dataset.today, to.dataset.day);
    };
    form.addEventListener("submit", function () { sending = true; });
    box.onclose = function () { if (!sending && back) back(); };
  }
  function openTask(box, link) {
    all("[data-board-script]").forEach(function (node) { node.hidden = false; });
    showBox(box, function () {
      box.remove();
      // The page is the plain board again, for a reload and for the next move.
      all('.pasu-card input[name="card"]').forEach(function (field) { field.remove(); });
      all('.pasu-card[aria-current="true"]').forEach(function (c) { c.removeAttribute("aria-current"); });
      var url = new URL(window.location.href);
      if (url.searchParams.has("card")) { url.searchParams.delete("card"); window.history.replaceState(window.history.state, "", url); }
      if (link) link.focus();
    });
  }
  var opening = false;
  async function open(link) {
    if (opening) return;
    opening = true;
    try {
      var query = new URLSearchParams(board.dataset.taskQuery);
      query.set("card", link.dataset.boardOpen);
      var res = await fetch("/pasu/task?" + query, { credentials: "same-origin" });
      var page = res.ok && !res.redirected ? new DOMParser().parseFromString(await res.text(), "text/html") : null;
      var box = page && page.querySelector("[data-board-task]");
      if (!box) throw new Error("no task");
      columns.after(document.adoptNode(box));
      openTask(box, link);
    } catch (e) {
      window.location.assign(link.href); // the whole page says what is wrong
    } finally {
      opening = false;
    }
  }
  board.addEventListener("click", function (e) {
    if (e.defaultPrevented || e.button || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    var link = e.target.closest("[data-board-open]");
    if (!link) {
      // Anywhere on a card opens it, apart from its own links and buttons.
      var on = e.target.closest(".pasu-card");
      if (!on || e.target.closest("a, button, input, form, [popover]") || String(window.getSelection())) return;
      link = on.querySelector("[data-board-open]");
    }
    e.preventDefault();
    open(link);
  });
  var drawn = one("[data-board-task]");
  if (drawn) openTask(drawn, null);

  var fresh = one("[data-board-new-box]"), start = one("[data-board-new]");
  if (fresh && start) start.addEventListener("click", function () { showBox(fresh, function () { start.focus(); }); });

  // Back where you were, ready for the next one.
  if (place) window.scrollTo({ left: place.x, top: place.y, behavior: "instant" });
  if (adding && one(".pasu-quick")) one('.pasu-quick input[name="title"]').focus({ preventScroll: true });
})();
