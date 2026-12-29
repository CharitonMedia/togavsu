// The bots at the left of every Pasu page. The server draws the list, here as well as when it
// is asked for again. This script keeps it current, folds it, and opens the box that makes or
// edits a bot.
//
//   window.PasuRail.refresh()             // something happened that the list shows
//   window.PasuRail.face(face, look)      // a face as an element: {shape, color, picture}
(function () {
  "use strict";
  var SVG = "http://www.w3.org/2000/svg";
  var faces = "/ui/static/pasu-faces.svg#";

  function face(of, look) {
    if (of.picture) {
      var img = document.createElement("img");
      img.className = "bot-face";
      img.alt = "";
      img.src = of.picture;
      img.addEventListener("error", function () { img.replaceWith(face({shape: of.shape, color: of.color}, look)); });
      return img;
    }
    var svg = document.createElementNS(SVG, "svg");
    svg.setAttribute("class", "bot-face");
    svg.setAttribute("viewBox", "0 0 100 100");
    svg.setAttribute("aria-hidden", "true");
    svg.setAttribute("data-shape", of.shape);
    svg.setAttribute("data-color", of.color);
    svg.setAttribute("data-look", look || "idle");
    ["face-" + of.shape, "look-" + (look || "idle")].forEach(function (name, i) {
      var use = document.createElementNS(SVG, "use");
      if (i) use.setAttribute("class", "bot-look");
      use.setAttribute("href", faces + name);
      svg.appendChild(use);
    });
    return svg;
  }

  var rail = document.querySelector("[data-pasu-rail]");
  if (!rail) return;
  var list = rail.querySelector("[data-rail-bots]");
  var csrf = (document.querySelector('meta[name="csrf-token"]') || {}).content || "";

  // ---------------------------------------------------------------- the list

  var timer = null;
  var shown = "";
  var asked = 0;

  function later(ms) {
    if (timer) clearTimeout(timer);
    timer = setTimeout(refresh, ms);
  }

  async function refresh() {
    if (!rail.isConnected) return; // the page was drawn anew, with a list of its own
    if (document.hidden) return; // asked for again when the page shows
    var mine = ++asked;
    try {
      var res = await fetch("/pasu/rail?" + rail.getAttribute("data-rail-query"), {credentials: "same-origin"});
      if (res.status === 401 || res.status === 403 || res.redirected) return; // signed out, or bots are off
      if (!res.ok) throw new Error();
      var html = await res.text();
      if (mine !== asked) return;
      if (html !== shown) {
        shown = html;
        var held = list.contains(document.activeElement) ? document.activeElement.getAttribute("data-bot-id") : "";
        list.innerHTML = html;
        var again = held && list.querySelector('[data-bot-id="' + held + '"]');
        if (again) again.focus();
      }
    } catch (e) { /* the list stays as it was until the next try */ }
    if (mine === asked) later(list.querySelector(".is-working") ? 4000 : 20000);
  }

  later(20000);
  document.addEventListener("visibilitychange", function () { if (!document.hidden) refresh(); });

  rail.querySelector("[data-rail-fold]").addEventListener("click", function () {
    var width = rail.getBoundingClientRect().width > 200 ? "slim" : "wide";
    rail.setAttribute("data-rail-width", width);
    document.cookie = "pasu_rail=" + width + "; path=/pasu; max-age=31536000; samesite=lax";
  });

  window.PasuRail = {refresh: refresh, face: face};

  // ---------------------------------------------------------------- the box

  var dialog = document.querySelector("[data-bot-dialog]");
  var form = dialog.querySelector("[data-bot-form]");
  var f = form.elements;
  var at = function (name) { return dialog.querySelector("[data-bot-" + name + "]"); };
  var note = at("note");
  var look = at("look");
  var bot = null; // the one that is edited, or null for a new one
  var picture = ""; // what shows as its picture: an address, or a new one as data
  var changedPicture = false;

  async function api(method, path, body) {
    var options = {method: method, credentials: "same-origin", headers: {Accept: "application/json"}};
    if (body) {
      options.headers["X-CSRF-Token"] = csrf;
      options.headers["Content-Type"] = "application/json";
      options.body = JSON.stringify(body);
    }
    var res = await fetch("/api/v1/pasu/bots" + path, options);
    var out = await res.json().catch(function () { return null; });
    if (!res.ok) throw new Error((out && (out.message || (out.error && out.error.message))) || "That could not be done.");
    return out;
  }

  function pick(name, value) {
    Array.prototype.forEach.call(form.querySelectorAll('[name="' + name + '"]'), function (r) { r.checked = r.value === value; });
  }

  function any(name) {
    var all = form.querySelectorAll('[name="' + name + '"]');
    return all[Math.floor(Math.random() * all.length)].value;
  }

  function draw() {
    dialog.setAttribute("data-color", f.color.value);
    look.replaceChildren(face({shape: f.shape.value, color: f.color.value, picture: picture}));
    at("picture-off").hidden = !picture;
    at("asks").textContent = "What should " + (f.name.value.trim() || "it") + " do, and how?";
  }

  function open(of) {
    bot = of;
    form.reset();
    note.textContent = "";
    changedPicture = false;
    picture = of && of.face.picture || "";
    pick("shape", of ? of.face.shape : any("shape"));
    pick("color", of ? of.face.color : any("color"));
    at("dialog-title").textContent = of ? "Edit " + of.name : "New bot";
    f.name.value = of ? of.name : "";
    f.role.value = of && of.role || "";
    f.instructions.value = of && of.instructions || "";
    if (at("kind")) {
      at("kind").hidden = !!of;
      at("published").hidden = !of || of.kind !== "firm";
      f.published.checked = !!of && of.published;
    }
    at("ready").value = "";
    at("ready-made").hidden = !!of;
    at("pause").hidden = at("archive-it").hidden = !of || of.archived;
    at("pause").textContent = of && !of.enabled ? "Start again" : "Pause";
    draw();
    dialog.showModal();
    f.name.focus();
  }

  rail.querySelector("[data-bot-new]").addEventListener("click", function () { open(null); });
  document.addEventListener("click", async function (e) {
    var b = e.target.closest && e.target.closest("[data-bot-edit]");
    if (!b) return;
    b.disabled = true;
    try { open(await api("GET", "/" + b.getAttribute("data-bot-edit"))); } catch (err) { window.alert(err.message); }
    b.disabled = false;
  });

  // A ready-made bot fills the box, and all of it can be changed before it is saved.
  at("ready").addEventListener("change", function () {
    var from = this.selectedOptions[0].dataset;
    f.name.value = from.name || "";
    f.role.value = from.role || "";
    f.instructions.value = from.instructions || "";
    if (from.shape) { pick("shape", from.shape); pick("color", from.color); }
    noPicture();
  });

  form.addEventListener("input", draw);
  form.addEventListener("change", function (e) {
    // A drawing or a color that is chosen by hand is wanted instead of the picture.
    if (e.target.name === "shape" || e.target.name === "color") noPicture();
  });
  at("surprise").addEventListener("click", function () { pick("shape", any("shape")); pick("color", any("color")); noPicture(); });
  at("picture").addEventListener("click", function () { at("picture-file").click(); });
  at("picture-off").addEventListener("click", noPicture);

  function noPicture() {
    if (picture) { picture = ""; changedPicture = true; }
    draw();
  }

  // A picture is cut to a small square here, so that the list of bots stays quick.
  at("picture-file").addEventListener("change", async function () {
    var file = this.files[0];
    this.value = "";
    if (!file) return;
    try {
      var image = await createImageBitmap(file);
      var side = Math.min(image.width, image.height);
      var canvas = document.createElement("canvas");
      canvas.width = canvas.height = 256;
      var pen = canvas.getContext("2d");
      pen.fillStyle = "#fff";
      pen.fillRect(0, 0, 256, 256);
      pen.drawImage(image, (image.width - side) / 2, (image.height - side) / 2, side, side, 0, 0, 256, 256);
      picture = canvas.toDataURL("image/jpeg", 0.9);
      changedPicture = true;
      note.textContent = "";
      draw();
    } catch (e) {
      note.textContent = "That file isn't a picture that this browser can open.";
    }
  });

  at("cancel").addEventListener("click", function () { dialog.close(); });

  function change(fields) { return api("PATCH", "/" + bot.id, Object.assign({version: bot.version}, fields)); }

  async function act(run) {
    var buttons = form.querySelectorAll("button");
    buttons.forEach(function (b) { b.disabled = true; });
    note.textContent = "";
    try {
      await run();
    } catch (e) {
      note.textContent = e.message;
      buttons.forEach(function (b) { b.disabled = false; });
    }
  }

  form.addEventListener("submit", function (e) {
    e.preventDefault();
    act(async function () {
      var fields = {name: f.name.value.trim(), role: f.role.value.trim(), instructions: f.instructions.value, face: {shape: f.shape.value, color: f.color.value}};
      if (changedPicture) fields.picture = picture ? picture.split(",")[1] : "";
      if (bot) {
        if (f.published && bot.kind === "firm") fields.published = f.published.checked;
        await change(fields);
        window.location.reload();
        return;
      }
      if (!fields.picture) delete fields.picture;
      if (f.kind && f.kind.value === "firm") { fields.kind = "firm"; fields.published = true; }
      var made = (await api("POST", "", fields)).bot;
      var ready = at("ready").selectedOptions[0];
      // One that comes with a regular job goes to the page where that is set up.
      window.location.assign(ready.dataset.job ? "/pasu?view=bots&bot=" + encodeURIComponent(made.id) + "&ready=" + ready.value :
        "/pasu?view=chat&bot=" + encodeURIComponent(made.id));
    });
  });
  at("pause").addEventListener("click", function () {
    act(async function () { await change({enabled: !bot.enabled}); window.location.reload(); });
  });
  at("archive-it").addEventListener("click", function () {
    if (!window.confirm("Archive " + bot.name + "? It leaves the list. Its chats stay, and it can be brought back on the Bots page.")) return;
    act(async function () { await change({archived: true}); window.location.assign("/pasu?view=bots"); });
  });
})();
