// New matter: shows the custom fields of the chosen practice area. A hidden field is
// disabled too, so the browser neither requires it nor sends it. Without this script the
// "Show fields for this area" button draws the page again.
(function () {
  "use strict";
  var area = document.getElementById("new-matter-area");
  if (!area) return;
  var fields = document.querySelectorAll("fieldset[data-areas]");
  var button = document.getElementById("new-matter-show-fields");
  function show() {
    for (var i = 0; i < fields.length; i++) {
      var on = fields[i].getAttribute("data-areas").split(" ").indexOf(area.value) >= 0;
      fields[i].hidden = !on;
      fields[i].disabled = !on;
    }
  }
  // Taken out, not hidden: a hidden first submit button would still answer the Enter key.
  if (button) button.remove();
  area.addEventListener("change", show);
  // Coming back to the page, the browser puts the chosen area back after this script has
  // run, with no change event.
  window.addEventListener("pageshow", show);
  show();
})();
