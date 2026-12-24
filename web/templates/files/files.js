// Files tab: resumable chunked uploads through the files API, and small POST actions.
(function () {
  "use strict";
  var csrf = (document.querySelector('meta[name="csrf-token"]') || {}).content || "";

  function api(method, url, body, headers) {
    var h = Object.assign({"X-CSRF-Token": csrf}, headers || {});
    if (body !== undefined && !(body instanceof Blob)) {
      h["Content-Type"] = "application/json";
      body = JSON.stringify(body);
    }
    return fetch(url, {method: method, headers: h, body: body, credentials: "same-origin"}).then(function (r) {
      return r.text().then(function (t) {
        var data = t ? JSON.parse(t) : {};
        if (!r.ok) { var e = new Error(data.message || r.statusText); e.status = r.status; throw e; }
        return data;
      });
    });
  }

  function wait(ms) { return new Promise(function (ok) { setTimeout(ok, ms); }); }

  // sendFrom sends chunks from offset. A failed chunk asks the server where to resume.
  function sendFrom(file, up, offset, tries, report) {
    if (offset >= file.size) { return Promise.resolve(); }
    var end = Math.min(offset + up.chunk_size_bytes, file.size);
    var range = "bytes " + offset + "-" + (end - 1) + "/" + file.size;
    report(offset, file.size);
    return api("PUT", "/api/v1/file-uploads/" + up.id, file.slice(offset, end), {"Content-Range": range, "Content-Type": "application/octet-stream"})
      .then(function (u) { return sendFrom(file, up, u.next_offset, 0, report); })
      .catch(function (err) {
        if (tries >= 8) { throw err; }
        return wait(Math.min(30000, 1000 * Math.pow(2, tries)))
          .then(function () { return api("GET", "/api/v1/file-uploads/" + up.id); })
          .then(function (u) { return sendFrom(file, up, u.next_offset, tries + 1, report); },
                function () { return sendFrom(file, up, offset, tries + 1, report); });
      });
  }

  function upload(file, box, list) {
    var li = document.createElement("li");
    li.textContent = file.name + ": starting";
    list.appendChild(li);
    var report = function (done, total) { li.textContent = file.name + ": " + Math.floor(100 * done / Math.max(total, 1)) + "%"; };
    var body = {file_name: file.name, size_bytes: file.size, media_type: file.type || "application/octet-stream"};
    if (box.dataset.matter) { body.matter_id = box.dataset.matter; }
    return api("POST", "/api/v1/file-uploads", body).then(function (up) {
      return sendFrom(file, up, up.next_offset, 0, report).then(function () {
        return api("POST", "/api/v1/file-uploads/" + up.id + "/complete");
      }).then(function () {
        var pub = {upload_id: up.id};
        if (box.dataset.folder) { pub.folder_id = box.dataset.folder; }
        var keep = document.getElementById("keep-record");
        if (keep && keep.checked) { pub.record = true; }
        return api("POST", "/api/v1/files", pub);
      }).then(function (f) {
        li.textContent = f.name + ": uploaded" + (f.warnings && f.warnings.length ? " (a file with the same contents is already on this matter)" : "");
      });
    }).catch(function (err) {
      li.className = "failed";
      li.textContent = file.name + ": " + err.message;
    });
  }

  var box = document.getElementById("upload");
  if (box) {
    var pick = document.getElementById("pick"), list = document.getElementById("progress"), drop = box.querySelector(".drop");
    var run = function (files) {
      var chain = Promise.resolve();
      Array.prototype.forEach.call(files, function (f) { chain = chain.then(function () { return upload(f, box, list); }); });
      chain.then(function () { window.location.reload(); });
    };
    pick.addEventListener("change", function () { run(pick.files); });
    ["dragenter", "dragover"].forEach(function (n) { drop.addEventListener(n, function (e) { e.preventDefault(); drop.classList.add("over"); }); });
    ["dragleave", "drop"].forEach(function (n) { drop.addEventListener(n, function (e) { e.preventDefault(); drop.classList.remove("over"); }); });
    drop.addEventListener("drop", function (e) { run(e.dataTransfer.files); });
  }

  document.addEventListener("click", function (e) {
    var el = e.target.closest("[data-confirm]");
    if (el && !window.confirm(el.dataset.confirm)) { e.preventDefault(); return; }
    var post = e.target.closest("[data-post]");
    if (!post) { return; }
    e.preventDefault();
    api("POST", post.dataset.post, {}).then(function () { window.location.reload(); }, function (err) { window.alert(err.message); });
  });

  // The Share with Client switch. A refused change puts the switch back.
  document.addEventListener("change", function (e) {
    var sw = e.target.closest("[data-share]");
    if (!sw) { return; }
    var shared = sw.checked;
    sw.disabled = true;
    api("PATCH", sw.dataset.share, {shared_with_client: shared}).then(function (f) {
      sw.checked = f.shared_with_client;
    }, function (err) {
      sw.checked = !shared;
      window.alert(err.message);
    }).then(function () { sw.disabled = false; });
  });

  // The file and folder forms (form[data-api="METHOD /address"]). The form's named fields
  // go to the files API as JSON. A refusal shows the server's message beside the button.
  function say(form, text) {
    var out = form.querySelector(".act-error");
    if (!out) { return; }
    out.textContent = text;
    out.hidden = !text;
  }

  function busy(form, on) {
    Array.prototype.forEach.call(form.querySelectorAll("button"), function (b) { b.disabled = on; });
  }

  function fields(form) {
    var body = {}, any = false;
    Array.prototype.forEach.call(form.elements, function (el) {
      if (!el.name) { return; }
      any = true;
      body[el.name] = el.value === "" && el.hasAttribute("data-empty-null") ? null : el.value;
    });
    return any ? body : undefined;
  }

  // moveEach moves the ticked files one request at a time and returns the ones refused,
  // each with its name and the server's message.
  function moveEach(base, picked, folder) {
    var failed = [], chain = Promise.resolve();
    picked.forEach(function (box) {
      chain = chain.then(function () {
        return api("POST", base + box.getAttribute("data-pick-file") + "/move", {folder_id: folder}).then(null, function (err) {
          failed.push(box.getAttribute("data-name") + ": " + err.message);
        });
      });
    });
    return chain.then(function () { return failed; });
  }

  document.addEventListener("submit", function (e) {
    var form = e.target.closest ? e.target.closest("form[data-api], form[data-bulk-move]") : null;
    if (!form) { return; }
    e.preventDefault();
    say(form, "");
    if (form.hasAttribute("data-bulk-move")) {
      var picked = Array.prototype.filter.call(document.querySelectorAll("input[data-pick-file]"), function (b) { return b.checked; });
      if (!picked.length) { say(form, "Tick the files to move first."); return; }
      busy(form, true);
      var to = form.elements.folder_id.value || null;
      moveEach(form.getAttribute("data-bulk-move"), picked, to).then(function (failed) {
        if (!failed.length) { window.location.reload(); return; }
        busy(form, false);
        var moved = picked.length - failed.length;
        say(form, "Not moved: " + failed.join("; ") + "." + (moved ? " The other " + moved + " moved. Reload the page to see them." : ""));
      });
      return;
    }
    var ask = form.getAttribute("data-ask");
    if (ask && !window.confirm(ask)) { return; }
    var call = form.getAttribute("data-api").split(" ");
    busy(form, true);
    api(call[0], call[1], fields(form)).then(function () {
      var after = form.getAttribute("data-after");
      if (after) { window.location.assign(after); } else { window.location.reload(); }
    }, function (err) {
      busy(form, false);
      say(form, err.message);
    });
  });

  var move = document.getElementById("move-form");
  if (move) {
    move.addEventListener("submit", function (e) {
      e.preventDefault();
      var f = new FormData(move);
      api("POST", "/api/v1/storage-moves", {from_backend_id: f.get("from_backend_id"), to_backend_id: f.get("to_backend_id"), scope: "all"})
        .then(function () { window.location.reload(); }, function (err) { window.alert(err.message); });
    });
  }

  // The file page's document type. A refused change puts the old type back.
  var type = document.querySelector("select[data-document-type]");
  if (type) {
    var saved = type.value;
    type.addEventListener("change", function () {
      type.disabled = true;
      api("PATCH", type.dataset.documentType, {document_type_id: type.value}).then(function (f) {
        saved = f.document_type_id || "";
      }, function (err) {
        window.alert(err.message);
      }).then(function () { type.value = saved; type.disabled = false; });
    });
  }
})();
