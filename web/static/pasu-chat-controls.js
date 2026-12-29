// PasuChatControls: the panel beside a chat that says what the model is told and how it is
// asked. It draws and collects; pasu-chat.js saves.
//
//   var panel = window.PasuChatControls.create({
//     root: element,               // [data-chat-controls]
//     bot: {name, prompt},         // the bot that this page is about, or null
//     defaults: function () {},    // async () => GET /defaults
//     models: function () {},      // async () => the model options of this chat
//     selection: function () {},   // the model picked now, or null
//     change: function (part) {},  // {system_prompt} or {settings} of this chat was edited
//     saveMine: function (all) {}, // async, {system_prompt, settings} for every chat of the caller
//     saveFirm: function (text) {} // async, the firm's words, administrators only
//   });
//   panel.show({system_prompt, settings}); // another chat, or a new one
//   panel.model();                         // the picked model changed
//   panel.open(true)
//
// Only the settings that the picked model takes can be set. The others are named, with the
// connections that do take them, because a setting that did nothing would mislead.
window.PasuChatControls = (function () {
  "use strict";
  var kinds = [
    {id: "temperature", name: "Temperature", help: "Lower is steadier. Higher is more varied.", from: 0, to: 2, step: 0.1, start: 0.7},
    {id: "top_p", name: "Top P", help: "Keeps to the likeliest words. Lower is narrower.", from: 0, to: 1, step: 0.05, start: 0.9},
    {id: "top_k", name: "Top K", help: "Chooses each word from this many.", from: 1, to: 1000, step: 1, start: 40, whole: true, box: true},
    {id: "max_tokens", name: "Longest answer", help: "In tokens. 1,000 tokens are about 750 words.", from: 1, to: 1000000, step: 1, start: 2000, whole: true, box: true},
    {id: "stop", name: "Stop words", help: "The answer ends where one of these would come. Put a comma between them, four at most.", words: true},
    {id: "seed", name: "Seed", help: "The same number makes answers repeat more closely.", step: 1, start: 1, whole: true, box: true},
    {id: "frequency_penalty", name: "Frequency penalty", help: "Higher repeats the same words less.", from: -2, to: 2, step: 0.1, start: 0.3},
    {id: "presence_penalty", name: "Presence penalty", help: "Higher moves on to new subjects sooner.", from: -2, to: 2, step: 0.1, start: 0.3}
  ];

  function make(tag, className, text) {
    var el = document.createElement(tag);
    if (className) el.className = className;
    if (text != null) el.textContent = text;
    return el;
  }

  function list(names) {
    return names.length < 2 ? names.join("") : names.slice(0, -1).join(", ") + " and " + names[names.length - 1];
  }

  function shown(kind, value) { return kind.words ? value.join(", ") : String(value); }

  function create(opts) {
    var root = opts.root;
    var at = function (name) { return root.querySelector("[data-controls-" + name + "]"); };
    var promptEl = at("prompt");
    var saysEl = at("says");
    var finishedEl = at("finished");
    var rowsEl = at("settings");
    var missingEl = at("missing");
    var mineEl = at("mine");
    var mineSaysEl = at("mine-says");
    var firmBox = at("firm");
    var firmEl = at("firm-text");
    var statusEl = at("status");
    var chat = {system_prompt: "", settings: {}};
    var base = null; // the firm's words and the caller's defaults
    var models = null;
    var loading = 0;

    function changed(part) {
      opts.change(part);
      drawMine();
    }

    function say(text) { statusEl.textContent = text; }

    // ------------------------------------------------------------- what the model is told

    function drawPrompt() {
      var firm = base ? base.firm_system_prompt : "";
      var bot = opts.bot;
      var mine = base && !bot ? base.system_prompt : ""; // a bot has words of its own instead
      var own = chat.system_prompt.trim();
      promptEl.placeholder = mine ? "Your default applies: " + mine : "How should " + (bot ? bot.name : "the model") + " answer in this chat?";
      var says = bot ? bot.name + "'s own instructions apply" + (own ? ", with this chat's words after them" : "") : own ? "This chat's own words apply" : mine ? "Your default applies" : firm ? "The firm's words apply" : "Nobody has written one, so Togavsu's own short one applies";
      if (firm && (own || mine || bot)) says += bot ? ". The firm's words come first" : ", after the firm's";
      saysEl.textContent = says + ".";
      finishedEl.textContent = [firm, bot && bot.prompt, own || mine].filter(Boolean).join("\n\n") || (base ? base.built_in_system_prompt : "");
    }

    // ------------------------------------------------------------- how it is asked

    // taken names the settings that the picked model takes, or null while that isn't known.
    function taken() {
      var sel = opts.selection();
      if (!sel || !models) return null;
      var found = models.find(function (m) { return window.PasuPicker.sameOption(m, sel); });
      return found ? found.controls || [] : null;
    }

    function row(kind) {
      var li = make("li", "pasu-controls-row");
      var head = make("div", "pasu-controls-row-head");
      var id = "chat-control-" + kind.id;
      var name = make("label", "", kind.name);
      name.htmlFor = id;
      var toggle = make("button");
      toggle.type = "button";
      head.appendChild(name);
      head.appendChild(toggle);
      li.appendChild(head);
      var value = chat.settings[kind.id];
      var mine = base && base.settings[kind.id];
      var set = value !== undefined;
      toggle.textContent = set ? "Custom" : mine !== undefined ? "My default: " + shown(kind, mine) : "Default";
      toggle.setAttribute("aria-pressed", String(set));
      toggle.setAttribute("aria-label", kind.name + ": " + toggle.textContent + ". Press to " + (set ? "go back to the default" : "set it for this chat"));
      toggle.addEventListener("click", function () {
        if (set) delete chat.settings[kind.id];
        else chat.settings[kind.id] = mine !== undefined ? mine : kind.words ? [] : kind.start;
        if (!kind.words || set) changed({settings: sendable()});
        drawSettings();
        var next = rowsEl.querySelector("#" + id) || rowsEl.querySelector('[data-kind="' + kind.id + '"] button');
        if (next) next.focus();
      });
      li.dataset.kind = kind.id;
      if (!set) { name.removeAttribute("for"); return li; }

      var line = make("div", "pasu-controls-value");
      var box = make("input");
      box.id = id;
      box.setAttribute("aria-describedby", id + "-help");
      var slide = null;
      if (kind.words) {
        box.type = "text";
        box.value = shown(kind, value);
        box.maxLength = 420;
      } else {
        box.type = "number";
        box.inputMode = kind.whole && !(kind.from < 0) ? "numeric" : "decimal";
        box.step = kind.step;
        if (kind.from !== undefined) { box.min = kind.from; box.max = kind.to; }
        box.value = value;
        if (!kind.box) {
          slide = make("input");
          slide.type = "range";
          slide.min = kind.from;
          slide.max = kind.to;
          slide.step = kind.step;
          slide.value = value;
          slide.setAttribute("aria-label", kind.name);
          line.appendChild(slide);
        }
      }
      line.appendChild(box);
      li.appendChild(line);
      var help = make("p", "muted", kind.help);
      help.id = id + "-help";
      li.appendChild(help);

      function take(raw) {
        if (kind.words) {
          var words = raw.split(",").map(function (w) { return w.trim(); }).filter(Boolean);
          var fits = words.length <= 4 && words.every(function (w) { return w.length <= 100; });
          help.textContent = fits ? kind.help : "Four stop words at most, each up to 100 letters.";
          box.setAttribute("aria-invalid", String(!fits));
          if (!fits) return;
          chat.settings[kind.id] = words;
        } else {
          var n = raw === "" ? NaN : Number(raw);
          var ok = Number.isFinite(n) && (kind.from === undefined || n >= kind.from && n <= kind.to) && (!kind.whole || Number.isSafeInteger(n));
          help.textContent = ok ? kind.help : "Use a " + (kind.whole ? "whole " : "") + "number" + (kind.from === undefined ? "." : " from " + kind.from + " to " + kind.to.toLocaleString() + ".");
          box.setAttribute("aria-invalid", String(!ok));
          if (!ok) return;
          chat.settings[kind.id] = n;
          if (slide && String(slide.value) !== String(n)) slide.value = n;
          if (String(box.value) !== raw) box.value = raw;
        }
        changed({settings: sendable()});
      }
      box.addEventListener("input", function () { take(box.value); });
      if (slide) slide.addEventListener("input", function () { take(slide.value); });
      return li;
    }

    // sendable leaves out a stop list that is still empty.
    function sendable() {
      var out = {};
      Object.keys(chat.settings).forEach(function (k) {
        var v = chat.settings[k];
        if (!Array.isArray(v) || v.length) out[k] = v;
      });
      return out;
    }

    function drawSettings() {
      var takes = taken();
      var sel = opts.selection();
      var model = sel ? sel.model_name || sel.model : "";
      rowsEl.replaceChildren();
      missingEl.replaceChildren();
      if (!sel) { missingEl.appendChild(make("p", "", "Choose a model to see its settings.")); return; }
      if (!takes) { missingEl.appendChild(make("p", "", loading ? "Looking up what " + model + " takes…" : "What " + model + " takes isn't known right now.")); return; }
      kinds.forEach(function (kind) { if (takes.indexOf(kind.id) !== -1) rowsEl.appendChild(row(kind)); });
      var without = kinds.filter(function (kind) { return takes.indexOf(kind.id) === -1; });
      if (!without.length) return;
      var names = without.map(function (kind) { return kind.name === "Top P" || kind.name === "Top K" ? kind.name : kind.name.toLowerCase(); });
      missingEl.appendChild(make("p", "", takes.length ?
        model + " doesn't take " + list(names) + " here." :
        model + " sets everything itself through " + (sel.connection_name || "this connection") + ". It takes your system prompt" + (sel.effort ? " and an effort" : "") + ", and no temperature or other settings."));
      if (takes.indexOf("temperature") !== -1) return;
      var others = [];
      models.forEach(function (m) {
        if ((m.controls || []).indexOf("temperature") === -1) return;
        var name = m.connection_name || m.provider;
        if (name && others.indexOf(name) === -1) others.push(name);
      });
      missingEl.appendChild(make("p", "", others.length ?
        "For those, choose a model from " + list(others.slice(0, 6)) + "." :
        "None of your connected models takes a temperature. Models on OpenRouter and local ones usually do."));
      var idle = without.filter(function (kind) { return sendable()[kind.id] !== undefined; }).length;
      if (idle) missingEl.appendChild(make("p", "", "What this chat has set for them is kept for a model that takes them."));
    }

    // ------------------------------------------------------------- defaults

    function same(a, b) { return JSON.stringify(a, Object.keys(a).sort()) === JSON.stringify(b, Object.keys(b).sort()); }

    function drawMine() {
      if (!base) return;
      var own = {system_prompt: chat.system_prompt.trim(), settings: sendable()};
      var has = base.system_prompt || Object.keys(base.settings).length;
      var mine = own.system_prompt || Object.keys(own.settings).length;
      mineEl.disabled = !mine || own.system_prompt === base.system_prompt && same(own.settings, base.settings);
      at("mine-clear").hidden = !has;
      mineSaysEl.textContent = has ? "You have a default. It applies to every chat of yours that has nothing of its own." : "Saves this chat's prompt and settings for every new chat of yours.";
    }

    function drawFirm() {
      firmBox.hidden = !base || !base.can_edit_firm && !base.firm_system_prompt;
      if (!base) return;
      if (document.activeElement !== firmEl) firmEl.value = base.firm_system_prompt;
      firmEl.readOnly = !base.can_edit_firm;
      at("firm-save").hidden = !base.can_edit_firm;
    }

    function draw() {
      if (document.activeElement !== promptEl) promptEl.value = chat.system_prompt;
      drawPrompt();
      drawSettings();
      drawMine();
      drawFirm();
    }

    async function load() {
      loading++;
      draw();
      var got = await Promise.allSettled([opts.defaults(), opts.models()]);
      loading--;
      if (got[0].status === "fulfilled") base = got[0].value;
      if (got[1].status === "fulfilled") models = got[1].value;
      var bad = got.find(function (g) { return g.status === "rejected"; });
      say(bad ? bad.reason.message : "");
      draw();
    }

    async function save(button, run, done) {
      button.disabled = true;
      say("Saving…");
      try {
        await run();
        base = await opts.defaults();
        say(done);
      } catch (e) {
        say(e.message);
      }
      button.disabled = false;
      draw();
    }

    promptEl.addEventListener("input", function () {
      chat.system_prompt = promptEl.value;
      drawPrompt();
      changed({system_prompt: promptEl.value});
    });
    mineEl.addEventListener("click", function () {
      save(mineEl, function () { return opts.saveMine({system_prompt: chat.system_prompt.trim(), settings: sendable()}); }, "Saved as your default.");
    });
    at("mine-clear").addEventListener("click", function () {
      save(at("mine-clear"), function () { return opts.saveMine({system_prompt: "", settings: {}}); }, "Your default is cleared.");
    });
    at("firm-save").addEventListener("click", function () {
      save(at("firm-save"), function () { return opts.saveFirm(firmEl.value); }, "Saved for everyone in the firm, from their next message on.");
    });

    return {
      show: function (next) {
        chat = {system_prompt: (next && next.system_prompt) || "", settings: Object.assign({}, next && next.settings)};
        promptEl.value = chat.system_prompt;
        say("");
        if (!root.hidden) load();
      },
      model: function () { if (!root.hidden) { if (taken()) drawSettings(); else load(); } },
      open: function (show) {
        root.hidden = !show;
        if (show) load();
      },
      isOpen: function () { return !root.hidden; },
      say: say
    };
  }

  return {create: create};
})();
