(function () {
  var zone = document.getElementById("court-drop");
  var input = document.getElementById("court-file");
  if (!zone || !input) return;
  zone.addEventListener("dragover", function (e) { e.preventDefault(); });
  zone.addEventListener("drop", function (e) {
    e.preventDefault();
    if (!e.dataTransfer || !e.dataTransfer.files.length) return;
    input.files = e.dataTransfer.files;
    var note = zone.querySelector("p");
    if (note) note.textContent = e.dataTransfer.files[0].name;
  });
})();
