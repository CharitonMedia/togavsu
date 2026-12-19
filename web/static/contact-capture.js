// Fills the new contact form from a paste or drop. Nothing is saved here.
(function () {
  var form = document.getElementById("contact-capture-form");
  var main = document.querySelector("form.contact-form");
  if (!form) return;
  var drop = document.getElementById("contact-capture-drop");
  var text = document.getElementById("contact-capture-text");
  var fileInput = document.getElementById("contact-capture-file");
  var status = document.getElementById("contact-capture-status");
  var result = document.getElementById("contact-capture-result");
  var section = document.getElementById("contact-capture");

  function say(message) {
    if (status) status.textContent = message || "";
  }

  function field(root, name) {
    return root.querySelector('[name="' + name + '"]');
  }

  function csrf() {
    var el = field(form, "csrf");
    return el ? el.value : "";
  }

  function idem() {
    var el = field(form, "idempotency_key");
    return el ? el.value : "";
  }

  function add(target, name, value) {
    var input = document.createElement("input");
    input.type = "hidden";
    input.name = name;
    input.value = value == null ? "" : String(value);
    target.appendChild(input);
  }

  function fill(fields) {
    fields = fields || {};
    if (!main) return;
    var more = document.getElementById("contact-capture-more");
    if (more) more.textContent = "";
    main.querySelectorAll("input, select, textarea").forEach(function (el) {
      if (!el.name || el.name === "csrf" || el.name === "idempotency_key" || el.name === "update_idempotency_key") return;
      if (el.type === "password" || el.name === "ssn_ein") {
        el.value = "";
        return;
      }
      if (el.type === "file" || el.type === "button" || el.type === "submit" || el.type === "radio" || el.type === "checkbox") return;
      if (!/^[a-z0-9_-]+$/i.test(el.name)) return;
      el.value = fields[el.name] || "";
      var box = el.closest("details");
      if (box && el.value) box.open = true;
    });
    if (!more) return;
    Object.keys(fields).forEach(function (name) {
      if (!fields[name] || field(main, name) || !/^[a-z0-9_]+$/i.test(name)) return;
      var label = document.createElement("label");
      label.appendChild(document.createTextNode(name.replace(/_/g, " ")));
      var input = document.createElement("input");
      input.name = name;
      input.value = fields[name];
      label.appendChild(input);
      more.appendChild(label);
    });
  }

  function reviewID(data) {
    if (data && data.capture_id) return data.capture_id;
    try {
      return new URL(window.location.href).searchParams.get("capture") || "";
    } catch (e) {
      return "";
    }
  }

  function postSelect(data, index) {
    var f = document.createElement("form");
    f.method = "post";
    f.action = form.action;
    add(f, "csrf", csrf());
    add(f, "idempotency_key", idem());
    var cap = reviewID(data);
    if (cap) add(f, "capture", cap);
    add(f, "capture_select", "1");
    add(f, "selected", String(index));
    add(f, "candidates_json", JSON.stringify(data.candidates || []));
    document.body.appendChild(f);
    f.submit();
  }

  function updateContact(dup, cand) {
    var fields = (cand && cand.fields) || {};
    var kind = (cand && cand.kind) || "";
    if (!main) {
      var posted = document.createElement("form");
      posted.method = "post";
      posted.action = dup.update_path;
      add(posted, "csrf", csrf());
      add(posted, "kind", kind);
      var cap = reviewID(null);
      if (cap) add(posted, "capture", cap);
      add(posted, "idempotency_key", idem());
      add(posted, "update_idempotency_key", dup.key || "");
      Object.keys(fields).forEach(function (name) {
        if (name === "kind" || !fields[name]) return;
        add(posted, name, fields[name]);
      });
      document.body.appendChild(posted);
      posted.submit();
      return;
    }
    var kindEl = field(main, "kind");
    if (kindEl && kind) kindEl.value = kind;
    var ssn = field(main, "ssn_ein");
    var matter = field(main, "matter");
    if ((ssn && ssn.value.trim()) || (matter && matter.value.trim())) {
      say("Updating a contact from this review does not save an SSN, an EIN, or a matter attachment. Clear those fields, or create a new contact.");
      return;
    }
    var key = field(main, "update_idempotency_key");
    if (!key) {
      key = document.createElement("input");
      key.type = "hidden";
      key.name = "update_idempotency_key";
      main.appendChild(key);
    }
    key.value = dup.key || "";
    main.action = dup.update_path;
    main.submit();
  }

  function render(data) {
    if (!result) return;
    result.textContent = "";
    var note = document.createElement("p");
    note.textContent = "Nothing is saved until you create or update a contact.";
    result.appendChild(note);
    (data.candidates || []).forEach(function (cand, index) {
      var article = document.createElement("article");
      var title = document.createElement("h3");
      title.textContent = cand.label || "Contact";
      article.appendChild(title);
      if (cand.snippet) {
        var snip = document.createElement("p");
        snip.textContent = cand.snippet;
        article.appendChild(snip);
      }
      if (cand.uncertain) {
        var check = document.createElement("p");
        check.textContent = "Check these fields. Anything that wasn't in the material was left blank.";
        article.appendChild(check);
      }
      (cand.unmapped || []).forEach(function (line) {
        var p = document.createElement("p");
        p.textContent = line;
        article.appendChild(p);
      });
      if (index === 0) {
        var review = document.createElement("dl");
        review.id = "contact-capture-review";
        Object.keys(cand.fields || {}).forEach(function (name) {
          if (!cand.fields[name]) return;
          var row = document.createElement("div");
          var term = document.createElement("dt");
          term.textContent = name;
          var value = document.createElement("dd");
          value.textContent = cand.fields[name];
          row.appendChild(term);
          row.appendChild(value);
          review.appendChild(row);
        });
        article.appendChild(review);
        if (main) {
          var here = document.createElement("p");
          here.textContent = "These values are in the form.";
          article.appendChild(here);
        } else {
          var create = document.createElement("form");
          create.method = "post";
          create.action = "/practice/contacts";
          create.id = "contact-capture-apply";
          add(create, "csrf", csrf());
          add(create, "kind", cand.kind || (field(form, "kind") ? field(form, "kind").value : "person"));
          var cap = reviewID(data);
          if (cap) add(create, "capture", cap);
          add(create, "idempotency_key", idem());
          Object.keys(cand.fields || {}).forEach(function (name) {
            if (cand.fields[name]) add(create, name, cand.fields[name]);
          });
          var submit = document.createElement("button");
          submit.type = "submit";
          submit.className = "primary";
          submit.textContent = cand.kind === "organization" ? "Create organization" : "Create person";
          create.appendChild(submit);
          article.appendChild(create);
        }
      } else {
        var button = document.createElement("button");
        button.type = "button";
        button.textContent = "Use " + (cand.label || "this contact");
        button.addEventListener("click", function () {
          postSelect(data, index);
        });
        article.appendChild(button);
      }
      result.appendChild(article);
    });
    (data.duplicates || []).forEach(function (dup) {
      var article = document.createElement("article");
      var p = document.createElement("p");
      p.appendChild(document.createTextNode("This may be "));
      var link = document.createElement("a");
      link.href = dup.href || "#";
      link.textContent = dup.name || "a contact";
      p.appendChild(link);
      p.appendChild(document.createTextNode(" (" + (dup.why || "a possible match") + "). That contact was not changed."));
      article.appendChild(p);
      if (dup.same_kind) {
        var limit = document.createElement("p");
        limit.textContent = "This update saves the contact fields below. It does not attach a matter or save an SSN or EIN.";
        article.appendChild(limit);
        var button = document.createElement("button");
        button.type = "button";
        button.textContent = "Update " + (dup.name || "this contact");
        button.addEventListener("click", function () { updateContact(dup, data.candidates[0] || {}); });
        article.appendChild(button);
      } else {
        var kindNote = document.createElement("p");
        kindNote.textContent = "This contact is a different kind, so updating it would change that record. It was left unchanged.";
        article.appendChild(kindNote);
      }
      result.appendChild(article);
    });
    if ((data.duplicates || []).length) {
      var aside = document.createElement("p");
      aside.textContent = "Creating a contact below saves a new one. It does not change the contacts listed here.";
      result.appendChild(aside);
    }
  }

  function withCapture(href, id) {
    if (href == null) href = "";
    var url = new URL(href || window.location.href, window.location.href);
    url.searchParams.set("capture", id);
    return url.pathname + url.search;
  }

  function remember(id) {
    if (!id) return;
    document.querySelectorAll('input[name="capture"]').forEach(function (el) { el.value = id; });
    document.querySelectorAll('input[name="back"]').forEach(function (el) {
      el.value = withCapture(el.value, id);
    });
    ["edit-layout", "edit-done"].forEach(function (name) {
      var link = document.getElementById(name);
      if (link && link.href) link.href = withCapture(link.href, id);
    });
    var next = withCapture(window.location.pathname + window.location.search, id);
    if (window.history && history.replaceState) history.replaceState(null, "", next);
  }

  function resetUpdate() {
    if (!main) return;
    main.action = "/practice/contacts";
    var key = field(main, "update_idempotency_key");
    if (key) key.value = "";
    var button = main.querySelector("button.primary");
    var kind = field(main, "kind");
    if (button) {
      button.textContent = kind && kind.value === "organization" ? "Create organization" : "Create person";
    }
  }

  function apply(data) {
    if (!data || typeof data !== "object") {
      say("That couldn't be read. Enter the contact by hand.");
      return;
    }
    say(data.notice || data.error || "");
    var cands = data.candidates || [];
    if (!cands.length) return;
    var posted = field(form, "kind");
    var shown = main && field(main, "kind");
    var recognized = cands[0].kind;
    if (recognized && ((posted && recognized !== posted.value) || (shown && recognized !== shown.value))) {
      postSelect(data, 0);
      return;
    }
    fill(cands[0].fields);
    resetUpdate();
    render(data);
    remember(data.capture_id);
  }

  var captureSeq = 0;

  function captureFields() {
    var body = new FormData();
    var token = field(form, "csrf");
    if (token) body.set("csrf", token.value);
    var kindEl = field(form, "kind");
    if (kindEl) body.set("kind", kindEl.value);
    var key = field(form, "idempotency_key");
    if (key) body.set("idempotency_key", key.value);
    return body;
  }

  function send(body) {
    if (!window.fetch) {
      form.submit();
      return;
    }
    var seq = ++captureSeq;
    say("Reading…");
    if (section) section.setAttribute("aria-busy", "true");
    fetch(form.action, {
      method: "POST",
      body: body,
      headers: { Accept: "application/json" },
      credentials: "same-origin"
    }).then(function (res) {
      return res.json().then(function (data) { return data; }, function () { return null; });
    }).then(function (data) {
      if (seq !== captureSeq) return;
      if (section) section.removeAttribute("aria-busy");
      apply(data);
    }).catch(function () {
      if (seq !== captureSeq) return;
      if (section) section.removeAttribute("aria-busy");
      say("That couldn't be read. Enter the contact by hand.");
    });
  }

  form.addEventListener("submit", function (ev) {
    if (!window.fetch || !window.FormData) return;
    ev.preventDefault();
    send(new FormData(form));
  });

  function pastedFile(ev) {
    var items = ev.clipboardData && ev.clipboardData.items;
    if (!items) return null;
    for (var i = 0; i < items.length; i++) {
      if (items[i].kind === "file") {
        var file = items[i].getAsFile();
        if (file) return file;
      }
    }
    return null;
  }

  function pastedText(ev) {
    var data = ev.clipboardData;
    if (!data) return "";
    return data.getData("text/plain") || data.getData("text") || "";
  }

  function onPaste(ev) {
    var file = pastedFile(ev);
    if (file) {
      ev.preventDefault();
      sendFile(file);
      return;
    }
    var pasted = pastedText(ev);
    if (!pasted.trim()) return;
    ev.preventDefault();
    if (text) text.value = pasted;
    if (fileInput) fileInput.value = "";
    var filed = field(form, "file_id");
    if (filed) filed.value = "";
    var body = captureFields();
    body.set("text", pasted);
    send(body);
  }

  if (text) {
    text.addEventListener("paste", function (ev) {
      ev.stopPropagation();
      onPaste(ev);
    });
  }
  if (drop) drop.addEventListener("paste", onPaste);

  function sendFile(file) {
    if (!file) return;
    if (fileInput) fileInput.value = "";
    var filed = field(form, "file_id");
    if (filed) filed.value = "";
    if (text) text.value = "";
    var body = captureFields();
    body.set("file", file, file.name || "dropped");
    send(body);
  }

  if (drop) {
    drop.addEventListener("dragover", function (ev) { ev.preventDefault(); });
    drop.addEventListener("drop", function (ev) {
      ev.preventDefault();
      var files = ev.dataTransfer && ev.dataTransfer.files;
      if (files && files[0]) sendFile(files[0]);
    });
    drop.addEventListener("keydown", function (ev) {
      if (ev.target !== drop) return;
      if (ev.key === "Enter" || ev.key === " ") {
        ev.preventDefault();
        if (fileInput) fileInput.click();
      }
    });
  }
})();
