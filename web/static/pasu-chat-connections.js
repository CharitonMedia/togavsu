// The firm's connections in AI Chat: which ones this chat may use, what Pasu looked up, and the
// card that asks before something goes out.
(function () {
  "use strict";

  function el(tag, className, text) {
    var node = document.createElement(tag);
    if (className) node.className = className;
    if (text != null) node.textContent = text;
    return node;
  }

  function money(cents) { return "$" + (cents / 100).toFixed(2); }

  function plain(name) {
    var words = name.replace(/([a-z])([A-Z])/g, "$1 $2").replace(/[_.-]+/g, " ").trim().toLowerCase();
    return words.charAt(0).toUpperCase() + words.slice(1);
  }

  function shown(value) { return typeof value === "string" ? value : Array.isArray(value) && value.every(function (v) { return typeof v !== "object"; }) ? value.join(", ") : JSON.stringify(value); }

  // sentList is exactly what goes out, a line for each value.
  function sentList(sent) {
    var list = el("dl", "pasu-sent");
    Object.keys(sent || {}).forEach(function (name) {
      list.append(el("dt", "", plain(name)), el("dd", "", shown(sent[name])));
    });
    if (!list.firstChild) list.append(el("dd", "", "Nothing but the question itself."));
    return list;
  }

  function stepNode(s) {
    var box = el("details", "pasu-step" + (s.problem ? " is-problem" : ""));
    var top = el("summary");
    top.append(el("span", "pasu-step-mark", s.problem ? "!" : "✓"), el("span", "", s.connection + ": " + s.tool + (s.problem ? ", which didn't work" : "") + (s.cents ? ", " + money(s.cents) : "")), el("span", "pasu-step-more", "What was sent"));
    box.append(top, el("h4", "", "Sent to " + s.connection), sentList(s.sent));
    box.append(el("h4", "", s.problem ? "What went wrong" : "What came back"), el("div", "pasu-step-back", s.problem || s.back || "Nothing."));
    return box;
  }

  // start puts the chip in the composer. api is the chat's own way to ask the server.
  function start(root, api, notice) {
    var holder = root.querySelector("[data-chat-links]");
    var chip = root.querySelector("[data-chat-links-button]");
    var label = root.querySelector("[data-chat-links-label]");
    var panel = root.querySelector("[data-chat-links-panel]");
    var chat = null; // the chat on view; empty for a new one
    var mine = false;
    var known = {connections: [], manage: ""};
    var off = [];
    var asked = 0;

    function draw() {
      var on = known.connections.filter(function (c) { return off.indexOf(c.id) === -1; }).length;
      holder.hidden = !mine || !known.connections.length && !known.manage;
      label.textContent = on === 1 ? "1 connection" : on ? on + " connections" : known.connections.length ? "Connections off" : "Connections";
      panel.replaceChildren();
      panel.append(el("b", "", known.connections.length ? "Pasu can use these in this chat" : "Nothing is connected yet"));
      known.connections.forEach(function (c) {
        var row = el("label", "pasu-link-row");
        var box = el("input");
        box.type = "checkbox";
        box.setAttribute("role", "switch");
        box.checked = off.indexOf(c.id) === -1;
        box.addEventListener("change", function () { turn(c.id, box.checked); });
        var words = el("span");
        words.append(el("span", "", c.name), el("small", "", c.asks ? "Shows you the words first in this chat" : c.about));
        row.append(words, box);
        panel.append(row);
      });
      if (known.connections.length) panel.append(el("small", "pasu-link-note", "Administrators can see what was sent."));
      if (known.manage) {
        var link = el("a", "", known.connections.length ? "Set up connections" : "Add one");
        link.href = known.manage;
        panel.append(link);
      }
    }

    async function turn(id, on) {
      var was = off;
      off = off.filter(function (x) { return x !== id; }).concat(on ? [] : [id]);
      label.textContent = "Saving…";
      try {
        if (chat) await api("PUT", "/conversations/" + encodeURIComponent(chat) + "/connections", {off: off});
      } catch (e) {
        off = was;
        notice(e.message);
      }
      draw();
    }

    async function show(id, owner) {
      id = id || "";
      mine = owner;
      if (chat === id) { draw(); return; }
      chat = id;
      var turnNo = ++asked;
      try {
        var out = await api("GET", "/connections" + (id ? "?conversation_id=" + encodeURIComponent(id) : ""));
        if (turnNo !== asked) return;
        known = out;
        off = out.connections.filter(function (c) { return !c.on; }).map(function (c) { return c.id; });
      } catch (e) {
        if (turnNo !== asked) return;
        known = {connections: [], manage: ""}; // the chat works without them
      }
      draw();
    }

    function open(yes) {
      panel.hidden = !yes;
      chip.setAttribute("aria-expanded", String(yes));
      var first = yes && panel.querySelector("input, a");
      if (first) first.focus();
    }

    chip.addEventListener("click", function () { open(panel.hidden); });
    holder.addEventListener("keydown", function (e) {
      if (e.key !== "Escape" || panel.hidden) return;
      e.preventDefault();
      open(false);
      chip.focus();
    });
    document.addEventListener("click", function (e) { if (!panel.hidden && !holder.contains(e.target)) open(false); });

    return {
      show: show,
      // keep saves what was turned off before the chat was there.
      keep: async function (id) { if (!chat && off.length) await api("PUT", "/conversations/" + encodeURIComponent(id) + "/connections", {off: off}); }
    };
  }

  // offer fills the card that asks. It answers what the buttons are called, and how to read the
  // words when the person changed them.
  function offer(card, o) {
    var sent = o.with || {};
    var words = {
      client: ["This chat can hold a client's information, so check the words first.", "Look this up in " + o.connection_name + "?", "Yes, look it up"],
      changes: ["This changes something in " + o.connection_name + ".", o.title + "?", "Yes, do it"],
      costs: [o.connection_name + " charges for this: " + money(o.cents || 0) + " for each page of results, and it asks for one page.", o.title + "?", "Yes, for " + money(o.cents || 0)]
    }[o.why] || ["", o.title + "?", "Yes"];
    card.append(el("p", "muted", words[0]), el("b", "", words[1]));
    var list = sentList(sent);
    card.append(list);
    var fields = null;
    return {
      yes: words[2],
      change: function () {
        if (fields) return;
        fields = el("div", "pasu-sent-edit");
        Object.keys(sent).forEach(function (name) {
          var row = el("label", "", plain(name));
          var box = el("textarea");
          box.rows = 1;
          box.value = typeof sent[name] === "string" ? sent[name] : JSON.stringify(sent[name]);
          box.setAttribute("data-name", name);
          row.append(box);
          fields.append(row);
        });
        list.replaceWith(fields);
        var first = fields.querySelector("textarea");
        if (first) first.focus();
      },
      changed: function () {
        if (!fields) return null;
        var out = {};
        fields.querySelectorAll("textarea").forEach(function (box) {
          var name = box.getAttribute("data-name");
          var text = box.value.trim();
          if (!text) return; // an empty one is left out
          if (typeof sent[name] === "string") { out[name] = text; return; }
          try { out[name] = JSON.parse(text); } catch (e) { out[name] = Array.isArray(sent[name]) ? text.split(",").map(function (x) { return x.trim(); }) : text; }
        });
        return out;
      }
    };
  }

  window.PasuConnections = {start: start, step: stepNode, offer: offer};
})();
