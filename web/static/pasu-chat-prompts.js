// PasuChatPrompts: the dialog with messages worth keeping, a person's own and the firm's.
//
//   var prompts = window.PasuChatPrompts.create({
//     root: dialog, api: api,
//     written: function () {}, // what is in the box now, to begin a new prompt with
//     use: function (text) {}, // a prompt was chosen
//     open: function () {}     // shows the dialog
//   });
//   prompts.open();
window.PasuChatPrompts = (function () {
  "use strict";

  function make(tag, className, text) {
    var el = document.createElement(tag);
    if (className) el.className = className;
    if (text != null) el.textContent = text;
    return el;
  }

  function create(opts) {
    var root = opts.root;
    var at = function (name) { return root.querySelector("[data-prompts-" + name + "]"); };
    var noteEl = root.querySelector("[data-chat-dialog-note]");
    var searchEl = at("search");
    var listEl = at("list");
    var emptyEl = at("empty");
    var browseEl = at("browse");
    var form = at("form");
    var titleEl = at("title");
    var textEl = at("text");
    var firmEl = at("firm");
    var all = {prompts: [], firm: [], can_edit_firm: false};
    var editing = null; // {firm, index}, index -1 for a new one

    function say(text) { noteEl.textContent = text; }

    async function load() {
      all = await opts.api("GET", "/prompts");
      draw();
    }

    async function save(firm, list) {
      await opts.api("PUT", firm ? "/prompts/firm" : "/prompts", {prompts: list});
    }

    function show(edit) {
      browseEl.hidden = edit;
      form.hidden = !edit;
    }

    function edit(firm, index) {
      editing = {firm: firm, index: index};
      var was = index < 0 ? {title: "", text: opts.written()} : (firm ? all.firm : all.prompts)[index];
      titleEl.value = was.title;
      textEl.value = was.text;
      firmEl.checked = firm;
      firmEl.parentNode.hidden = !all.can_edit_firm;
      show(true);
      titleEl.focus();
    }

    function row(firm, prompt, index) {
      var li = make("li", "pasu-chat-item");
      var use = make("button", "pasu-chat-row");
      use.type = "button";
      use.appendChild(make("span", "pasu-chat-name", prompt.title));
      use.appendChild(make("small", "", prompt.text));
      use.addEventListener("click", function () { root.close(); opts.use(prompt.text); });
      li.appendChild(use);
      if (firm && !all.can_edit_firm) return li;
      var change = make("button", "", "Edit");
      change.type = "button";
      change.setAttribute("aria-label", "Edit " + prompt.title);
      change.addEventListener("click", function () { edit(firm, index); });
      li.appendChild(change);
      return li;
    }

    function draw() {
      var words = searchEl.value.trim().toLowerCase();
      listEl.replaceChildren();
      [[false, all.prompts, "Yours"], [true, all.firm, "The firm's"]].forEach(function (part) {
        var rows = part[1].map(function (p, i) { return [p, i]; }).filter(function (r) { return (r[0].title + "\n" + r[0].text).toLowerCase().indexOf(words) !== -1; });
        if (!rows.length) return;
        listEl.appendChild(make("li", "pasu-chat-day", part[2]));
        rows.forEach(function (r) { listEl.appendChild(row(part[0], r[0], r[1])); });
      });
      emptyEl.hidden = listEl.children.length > 0;
      emptyEl.textContent = words ? "No prompt matches." : "Save a message you write often, and it is here next time.";
      searchEl.hidden = all.prompts.length + all.firm.length < 6;
    }

    async function change(run) {
      try {
        await run();
        await load();
        say("");
        show(false);
      } catch (e) {
        say(e.message);
      }
    }

    form.addEventListener("submit", function (e) {
      e.preventDefault();
      var next = {title: titleEl.value.trim(), text: textEl.value.trim()};
      if (!next.title || !next.text) { say("Give it a name and write its words."); return; }
      change(async function () {
        var from = editing.firm ? all.firm : all.prompts;
        var to = firmEl.checked;
        if (editing.index >= 0 && to !== editing.firm) {
          await save(to, (to ? all.firm : all.prompts).concat([next]));
          await save(editing.firm, from.filter(function (p, i) { return i !== editing.index; }));
          return;
        }
        var list = (to ? all.firm : all.prompts).slice();
        if (editing.index < 0) list.push(next);
        else list[editing.index] = next;
        await save(to, list);
      });
    });
    at("delete").addEventListener("click", function () {
      change(function () {
        return save(editing.firm, (editing.firm ? all.firm : all.prompts).filter(function (p, i) { return i !== editing.index; }));
      });
    });
    at("new").addEventListener("click", function () { edit(false, -1); at("delete").hidden = true; });
    at("back").addEventListener("click", function () { say(""); show(false); });
    searchEl.addEventListener("input", draw);
    listEl.addEventListener("click", function () { at("delete").hidden = false; });

    return {
      open: function () {
        searchEl.value = "";
        show(false);
        opts.open();
        load().catch(function (e) { say(e.message); });
      }
    };
  }

  return {create: create};
})();
