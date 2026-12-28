// Hides Send when the terms no longer match the preview that drew it. Showing the
// schedule again posts the terms form and draws a new Send action.
(function () {
  var terms = document.getElementById("plan-terms");
  var send = document.getElementById("plan-send-form");
  var shown = document.getElementById("plan-send-schedule");
  var stale = document.getElementById("plan-send-stale");
  var schedule = document.getElementById("plan-schedule");
  if (!terms || !send) return;
  var button = send.querySelector("button[type=submit]");
  function read(name) {
    var els = terms.querySelectorAll('[name="' + name + '"]');
    if (!els.length) return "";
    if (els[0].type === "checkbox") {
      var picked = [];
      for (var i = 0; i < els.length; i++) if (els[i].checked) picked.push(els[i].value);
      return picked.join(",");
    }
    return els[0].value;
  }
  function snap() {
    return ["payer_contact_id", "total", "down_payment", "installment_count", "interval", "first_on", "destination", "note", "invoice_ids"].map(read).join("\n");
  }
  var previewed = snap();
  function check() {
    var same = snap() === previewed;
    send.hidden = !same;
    if (button) button.disabled = !same;
    if (schedule) schedule.hidden = !same;
    if (shown) shown.hidden = !same;
    if (stale) stale.hidden = same;
  }
  terms.addEventListener("input", check);
  terms.addEventListener("change", check);
  send.addEventListener("submit", function (event) {
    if (snap() !== previewed) { event.preventDefault(); check(); }
  });
})();
