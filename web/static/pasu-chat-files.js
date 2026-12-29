// PasuChatFiles: the files that go with the next message. They are uploaded as soon as they are
// added, and belong to nobody's chat or matter until the message is sent.
//
//   var tray = window.PasuChatFiles.create({
//     root: element,          // [data-chat-files]
//     api: api,               // api(method, path, body, base) of pasu-chat.js
//     csrf: "…",
//     matter: function () {}, // the matter's name when this chat has one
//     changed: function () {},
//     say: function (text) {}
//   });
//   tray.add(files); tray.addKnown({file_id, version_id, name});
//   tray.take()          // everything in it, and empties it
//   tray.put(items)      // puts them back, after a message was refused
//   tray.bind(items, id) // async: the references to send, once the chat with this id has them
window.PasuChatFiles = (function () {
  "use strict";
  var most = 8;
  var biggest = 32 * 1024 * 1024;
  var accept = ".pdf,.docx,.doc,.odt,.rtf,.txt,.md,.html,.htm,.csv,.xlsx,.xls,.png,.jpg,.jpeg,.gif,.webp";

  function icon(name) {
    var svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
    svg.setAttribute("class", "chat-i");
    svg.setAttribute("aria-hidden", "true");
    var use = document.createElementNS("http://www.w3.org/2000/svg", "use");
    use.setAttribute("href", "#chat-i-" + name);
    svg.appendChild(use);
    return svg;
  }

  function create(opts) {
    var root = opts.root;
    var listEl = root.querySelector("[data-files-list]");
    var noteEl = root.querySelector("[data-files-note]");
    var input = root.querySelector("[data-files-input]");
    var items = [];
    input.accept = accept;

    function draw() {
      root.hidden = !items.length;
      noteEl.textContent = opts.matter() ? "New files are saved with the matter's files when you send." : "Every file counts as a client file, so only models cleared for those can read it. Only people who can read this chat can open it.";
      listEl.replaceChildren();
      items.forEach(function (item) {
        var li = document.createElement("li");
        li.appendChild(icon("clip"));
        var name = document.createElement("span");
        name.textContent = item.name;
        name.title = item.name;
        li.appendChild(name);
        if (item.state !== "ready") {
          var state = document.createElement("small");
          state.textContent = item.state === "failed" ? "Not uploaded" : item.done + "%";
          li.appendChild(state);
          item.stateEl = state;
        }
        var drop = document.createElement("button");
        drop.type = "button";
        drop.className = "pasu-chat-tool";
        drop.setAttribute("aria-label", "Leave out " + item.name);
        drop.title = "Leave it out";
        drop.appendChild(icon("close"));
        drop.addEventListener("click", function () {
          items = items.filter(function (i) { return i !== item; });
          item.dropped = true;
          draw();
        });
        li.appendChild(drop);
        listEl.appendChild(li);
      });
      opts.changed();
    }

    async function putChunk(at, up, end, file) {
      var res = await fetch("/api/v1/file-uploads/" + encodeURIComponent(up.id), {
        method: "PUT", credentials: "same-origin", body: file.slice(at, end),
        headers: {"X-CSRF-Token": opts.csrf, "Content-Type": "application/octet-stream", "Content-Range": "bytes " + at + "-" + (end - 1) + "/" + file.size}
      });
      var out = await res.json().catch(function () { return null; });
      if (!res.ok) throw new Error((out && out.message) || "The upload stopped.");
      return out.next_offset;
    }

    async function upload(item, file) {
      var up = await opts.api("POST", "/file-uploads", {file_name: file.name, size_bytes: file.size, media_type: file.type || "application/octet-stream"}, "/api/v1");
      var tries = 0;
      for (var at = up.next_offset || 0; at < file.size && !item.dropped;) {
        try {
          at = await putChunk(at, up, Math.min(at + up.chunk_size_bytes, file.size), file);
          tries = 0;
        } catch (e) {
          if (++tries > 3) throw e;
          await new Promise(function (ok) { setTimeout(ok, 1000 * tries); });
          at = (await opts.api("GET", "/file-uploads/" + encodeURIComponent(up.id), undefined, "/api/v1")).next_offset;
        }
        item.done = Math.floor(100 * at / file.size);
        if (item.stateEl) item.stateEl.textContent = item.done + "%";
      }
      if (item.dropped) return;
      await opts.api("POST", "/file-uploads/" + encodeURIComponent(up.id) + "/complete", {}, "/api/v1");
      item.upload = up.id;
    }

    function add(files) {
      Array.prototype.forEach.call(files, function (file) {
        var ending = "." + file.name.split(".").pop().toLowerCase();
        if (items.length >= most) { opts.say("A message takes " + most + " files at most."); return; }
        if (!file.size) { opts.say(file.name + " is empty."); return; }
        if (file.size > biggest) { opts.say(file.name + " is too big. Attach a file of 32 MB or less."); return; }
        if (accept.split(",").indexOf(ending) === -1 && file.type.indexOf("image/") !== 0) {
          opts.say(file.name + " can't be read in chat. Attach a picture, a PDF, a Word file, a spreadsheet or text.");
          return;
        }
        var item = {name: file.name, state: "loading", done: 0, file: file};
        items.push(item);
        upload(item, file).then(function () { item.state = "ready"; }, function (e) {
          item.state = "failed";
          if (!item.dropped) opts.say(file.name + " was not uploaded: " + e.message);
        }).then(function () { if (items.indexOf(item) !== -1) draw(); });
      });
      draw();
    }

    input.addEventListener("change", function () { add(input.files); input.value = ""; });

    return {
      choose: function () { input.click(); },
      add: add,
      addKnown: function (ref) {
        if (items.length >= most) { opts.say("A message takes " + most + " files at most."); return; }
        if (items.some(function (i) { return i.ref && i.ref.file_id === ref.file_id; })) return;
        items.push({name: ref.name, state: "ready", ref: {file_id: ref.file_id, version_id: ref.version_id}});
        draw();
      },
      count: function () { return items.length; },
      busy: function () { return items.some(function (i) { return i.state === "loading"; }); },
      failed: function () { return items.some(function (i) { return i.state === "failed"; }); },
      take: function () { var all = items; items = []; draw(); return all; },
      put: function (all) { items = all.concat(items).slice(0, most); draw(); },
      bind: async function (all, id) {
        var refs = [];
        for (var i = 0; i < all.length; i++) {
          // An upload can be kept only once, so a second try of the same message reuses it. A try
          // that goes to another chat, as when the matter was changed since, needs one of its own.
          if (all[i].home && all[i].home !== id) {
            await upload(all[i], all[i].file);
            all[i].ref = null;
          }
          if (!all[i].ref) {
            var kept = await opts.api("POST", "/conversations/" + encodeURIComponent(id) + "/files", {upload_id: all[i].upload});
            all[i].ref = {file_id: kept.file_id, version_id: kept.version_id};
            all[i].home = id;
          }
          refs.push(all[i].ref);
        }
        return refs;
      },
      draw: draw
    };
  }

  return {create: create};
})();
