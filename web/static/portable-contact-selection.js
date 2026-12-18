(function () {
  "use strict";

  var form = document.getElementById("approve-selected-contacts");
  if (!form) return;

  form.addEventListener("formdata", function (event) {
    var picks = event.formData.getAll("pick");
    if (!picks.length) return;

    var count = form.querySelectorAll('input[name="pick"]').length;
    var mask = new Uint8Array(Math.ceil(count / 8));
    for (var pick of picks) {
      var index = Number(pick);
      mask[index >> 3] |= 1 << (index & 7);
    }

    var bytes = "";
    for (var octet of mask) bytes += String.fromCharCode(octet);
    var encoded = btoa(bytes).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
    event.formData.delete("pick");
    event.formData.set("mask", encoded);
  });
}());
