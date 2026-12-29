// Drag a Pasu card to another column. Dropping it submits the card's own Move form, so
// the server's checks are the same as for the Move task button, which stays the way to
// move a card by keyboard or on a phone.
(function () {
  "use strict";
  var card = null;

  function columnFrom(e) {
    var column = card && e.target.closest ? e.target.closest(".pasu-column[data-state]") : null;
    return column && column.parentNode === card.closest(".pasu-columns") && !column.contains(card) ? column : null;
  }
  function mark(column) {
    document.querySelectorAll(".pasu-column.is-over").forEach(function (c) { if (c !== column) c.classList.remove("is-over"); });
    if (column) column.classList.add("is-over");
  }

  document.addEventListener("dragstart", function (e) {
    // A link or selected text inside a card keeps its own drag.
    if (!e.target.matches || !e.target.matches(".pasu-card[draggable]")) return;
    card = e.target;
    e.dataTransfer.effectAllowed = "move";
    e.dataTransfer.setData("text/plain", card.querySelector("h4").textContent);
    card.classList.add("is-dragging");
  });
  function over(e) {
    var column = columnFrom(e);
    mark(column);
    if (column) { e.preventDefault(); e.dataTransfer.dropEffect = "move"; }
  }
  // Both events have to accept the card, or a quick drop just inside a column is refused.
  document.addEventListener("dragenter", over);
  document.addEventListener("dragover", over);
  document.addEventListener("drop", function (e) {
    var column = columnFrom(e);
    if (!column) return;
    e.preventDefault();
    var form = card.querySelector('form[action$="/move"]');
    form.elements.new_state.value = column.dataset.state;
    form.requestSubmit();
  });
  document.addEventListener("dragend", function () {
    if (card) card.classList.remove("is-dragging");
    card = null;
    mark(null);
  });
})();
