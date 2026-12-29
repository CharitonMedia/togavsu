// PasuMarkdown: draws a model's reply as headings, lists, tables and code.
//
//   window.PasuMarkdown.render(text)  // a <div class="pasu-md"> with the reply in it
//
// The reply is never read as HTML. Every element is made here and every word goes in as
// text, so a reply can't add a script, a form or a style to the page. Links open http,
// https and mail addresses and Togavsu's own pages only, in a new tab. A picture in a reply becomes a link, so
// reading a reply never calls an outside address.
window.PasuMarkdown = (function () {
  "use strict";
  var deepest = 12; // quotes and lists inside one another, before the rest is plain text

  function make(tag, className, text) {
    var el = document.createElement(tag);
    if (className) el.className = className;
    if (text != null) el.textContent = text;
    return el;
  }

  function words(parent, text) {
    if (text) parent.appendChild(document.createTextNode(text));
  }

  // ---------------------------------------------------------------- in a line

  function safeLink(address) {
    if (/^(https?:\/\/|mailto:)[^\s]+$/i.test(address)) return address;
    // A page of this site, as in a help answer. Never an address that does something.
    return /^\/(?![\/\\])[^\s\\]*$/.test(address) && !/^\/(api|ui|logout|m)(\/|\?|#|$)/i.test(address) ? address : "";
  }

  function link(parent, address, label, depth) {
    var href = safeLink(address);
    if (!href) return false;
    var a = make("a");
    a.href = href;
    a.target = "_blank";
    a.rel = "noopener noreferrer";
    if (label == null) a.textContent = href;
    else inline(a, label, depth + 1);
    parent.appendChild(a);
    return true;
  }

  var isWord = /[\p{L}\p{N}]/u;
  // Tried in this order at each place where one of the marks stands.
  var marks = [
    {at: "\\", rx: /^\\([\\`*_{}\[\]()#+\-.!~|<>$])/, draw: function (p, m) { words(p, m[1]); }},
    {at: "`", rx: /^(`+)([\s\S]*?[^`])\1(?!`)/, draw: function (p, m) {
      p.appendChild(make("code", "", m[2].replace(/^ ([\s\S]*[^ ][\s\S]*) $/, "$1")));
    }},
    {at: "!", rx: /^!\[([^\]\n]*)\]\(\s*<?([^\s<>()]*(?:\([^\s()]*\)[^\s<>()]*)*)>?(?:\s+["'(][^\n]*?["')])?\s*\)/, draw: function (p, m, d) {
      return link(p, m[2], m[1] || "Picture", d);
    }},
    {at: "[", rx: /^\[((?:\\.|\[[^\[\]\n]*\]|[^\[\]\\])+)\]\(\s*<?([^\s<>()]*(?:\([^\s()]*\)[^\s<>()]*)*)>?(?:\s+["'(][^\n]*?["')])?\s*\)/, draw: function (p, m, d) {
      return link(p, m[2], m[1], d);
    }},
    {at: "<", rx: /^<((?:https?:\/\/|mailto:)[^\s<>]+)>/i, draw: function (p, m, d) { return link(p, m[1], null, d); }},
    {at: "<", rx: /^<br\s*\/?>/i, draw: function (p) { p.appendChild(make("br")); }},
    {at: "h", rx: /^https?:\/\/[^\s<>"'`]+/i, start: true, draw: function (p, m, d) {
      var address = m[0].replace(/[.,;:!?*_~]+$/, "");
      while (/\)$/.test(address) && address.split("(").length < address.split(")").length) address = address.slice(0, -1).replace(/[.,;:!?*_~]+$/, "");
      if (!link(p, address, null, d)) return false;
      return address.length;
    }},
    {at: "*", rx: /^\*\*\*(?=\S)([\s\S]*?\S)\*\*\*(?!\*)/, draw: function (p, m, d) { inline(wrap(wrap(p, "strong"), "em"), m[1], d + 1); }},
    {at: "*", rx: /^\*\*(?=\S)([\s\S]*?\S)\*\*(?!\*)/, draw: function (p, m, d) { inline(wrap(p, "strong"), m[1], d + 1); }},
    {at: "_", rx: /^__(?=\S)([\s\S]*?\S)__(?![_\p{L}\p{N}])/u, start: true, draw: function (p, m, d) { inline(wrap(p, "strong"), m[1], d + 1); }},
    {at: "*", rx: /^\*(?=[^\s*])((?:[^*\\]|\\.|\*\*[^*]+\*\*)*?[^\s*])\*(?!\*)/, start: true, draw: function (p, m, d) { inline(wrap(p, "em"), m[1], d + 1); }},
    {at: "_", rx: /^_(?=[^\s_])((?:[^_\\]|\\.|_(?=[\p{L}\p{N}]))*?[^\s_])_(?![_\p{L}\p{N}])/u, start: true, draw: function (p, m, d) { inline(wrap(p, "em"), m[1], d + 1); }},
    {at: "~", rx: /^~~(?=\S)([\s\S]*?\S)~~/, draw: function (p, m, d) { inline(wrap(p, "del"), m[1], d + 1); }}
  ];

  function wrap(parent, tag) {
    var el = make(tag);
    parent.appendChild(el);
    return el;
  }

  function inline(parent, text, depth) {
    if (depth > deepest) { words(parent, text); return; }
    var plain = "";
    var i = 0;
    next: while (i < text.length) {
      var c = text[i];
      if (c === "\n") {
        words(parent, plain.replace(/ +$/, ""));
        plain = "";
        parent.appendChild(make("br"));
        i++;
        continue;
      }
      for (var k = 0; k < marks.length; k++) {
        var mark = marks[k];
        if (mark.at !== c.toLowerCase()) continue;
        if (mark.start && i > 0 && isWord.test(text[i - 1])) continue;
        // A long reply without a closing mark isn't searched to its end from every place.
        var m = mark.rx.exec(text.slice(i, i + 4000));
        if (!m) continue;
        var into = make("span");
        var drawn = mark.draw(into, m, depth);
        if (drawn === false) continue;
        words(parent, plain);
        plain = "";
        while (into.firstChild) parent.appendChild(into.firstChild);
        i += typeof drawn === "number" ? drawn : m[0].length;
        continue next;
      }
      plain += c;
      i++;
    }
    words(parent, plain);
  }

  // ---------------------------------------------------------------- blocks

  var fence = /^( {0,3})(`{3,}|~{3,})\s*([^`]*)$/;
  var heading = /^ {0,3}(#{1,6})\s+(.*?)(?:\s+#+)?\s*$/;
  var rule = /^ {0,3}(?:(?:\*\s*){3,}|(?:-\s*){3,}|(?:_\s*){3,})$/;
  var quote = /^ {0,3}> ?/;
  var bullet = /^( *)([-*+•]|\d{1,9}[.)])( +|$)(.*)$/;
  var divider = /^ {0,3}\|?\s*:?-+:?\s*(?:\|\s*:?-+:?\s*)*\|?\s*$/;

  function cells(line) {
    var row = line.trim().replace(/^\|/, "");
    var out = [];
    var cell = "";
    var code = false;
    for (var i = 0; i < row.length; i++) {
      if (row[i] === "\\" && row[i + 1] === "|") { cell += "|"; i++; continue; }
      if (row[i] === "`") code = !code;
      if (row[i] === "|" && !code) { out.push(cell.trim()); cell = ""; continue; }
      cell += row[i];
    }
    if (cell.trim() || !/\|$/.test(row)) out.push(cell.trim());
    return out;
  }

  function isTable(lines, i) {
    return i + 1 < lines.length && lines[i].indexOf("|") !== -1 && lines[i + 1].indexOf("-") !== -1 &&
      divider.test(lines[i + 1]) && cells(lines[i]).length === cells(lines[i + 1]).length;
  }

  function table(parent, lines, i, depth) {
    var sides = cells(lines[i + 1]).map(function (c) { return /^:.*:$/.test(c) ? "center" : /:$/.test(c) ? "end" : ""; });
    var box = make("div", "pasu-md-table");
    box.tabIndex = 0;
    var el = wrap(box, "table");
    function row(into, line, tag) {
      var tr = wrap(into, "tr");
      var got = cells(line);
      sides.forEach(function (side, n) {
        var td = wrap(tr, tag);
        if (side) td.dataset.side = side;
        inline(td, got[n] || "", depth + 1);
      });
    }
    row(wrap(el, "thead"), lines[i], "th");
    var body = wrap(el, "tbody");
    i += 2;
    while (i < lines.length && lines[i].trim() && lines[i].indexOf("|") !== -1) row(body, lines[i++], "td");
    parent.appendChild(box);
    return i;
  }

  function code(parent, lines, i) {
    var m = fence.exec(lines[i]);
    var open = m[2];
    var out = [];
    i++;
    while (i < lines.length) {
      var end = /^ {0,3}(`{3,}|~{3,})\s*$/.exec(lines[i]);
      if (end && end[1][0] === open[0] && end[1].length >= open.length) { i++; break; }
      out.push(m[1] && lines[i].slice(0, m[1].length).trim() === "" ? lines[i].slice(m[1].length) : lines[i]);
      i++;
    }
    var text = out.join("\n");
    var box = make("div", "pasu-md-code");
    var bar = make("div", "pasu-md-code-bar");
    bar.appendChild(make("span", "", m[3].trim().split(/\s+/)[0] || "Text"));
    var copy = make("button", "", "Copy");
    copy.type = "button";
    copy.dataset.copy = "code";
    bar.appendChild(copy);
    box.appendChild(bar);
    var pre = wrap(box, "pre");
    pre.tabIndex = 0;
    pre.appendChild(make("code", "", text));
    parent.appendChild(box);
    return i;
  }

  function indentOf(line) { return /^ */.exec(line)[0].length; }

  function list(parent, lines, i, depth) {
    var first = bullet.exec(lines[i]);
    var numbered = /\d/.test(first[2]);
    var base = first[1].length;
    var el = make(numbered ? "ol" : "ul");
    if (numbered && parseInt(first[2], 10) !== 1) el.start = parseInt(first[2], 10);
    while (i < lines.length) {
      var m = bullet.exec(lines[i]);
      if (!m || m[1].length > base + 1 || m[1].length < base || /\d/.test(m[2]) !== numbered || rule.test(lines[i])) break;
      var inner = m[1].length + m[2].length + (m[4] ? Math.min(m[3].length, 4) : 1);
      var body = [m[4]];
      i++;
      while (i < lines.length) {
        if (!lines[i].trim()) {
          // A blank line stays in the item only when what follows still belongs to it.
          var after = i + 1;
          while (after < lines.length && !lines[after].trim()) after++;
          if (after >= lines.length || indentOf(lines[after]) <= base) break;
          body.push("");
          i++;
          continue;
        }
        var deep = indentOf(lines[i]);
        if (deep > base + 1 || deep > base && !bullet.test(lines[i])) { body.push(lines[i].slice(Math.min(deep, inner))); i++; continue; }
        if (bullet.test(lines[i]) || heading.test(lines[i]) || fence.test(lines[i]) || quote.test(lines[i]) || rule.test(lines[i]) || !body[body.length - 1]) break;
        body.push(lines[i].trim());
        i++;
      }
      var li = wrap(el, "li");
      var tick = /^\[([ xX])\]\s+/.exec(body[0]);
      if (tick) {
        body[0] = body[0].slice(tick[0].length);
        var box = make("input");
        box.type = "checkbox";
        box.disabled = true;
        box.checked = tick[1] !== " ";
        li.className = "pasu-md-tick";
        li.appendChild(box);
      }
      blocks(li, body, depth + 1, true);
      var blank = i;
      while (blank < lines.length && !lines[blank].trim()) blank++;
      var again = blank < lines.length && blank > i ? bullet.exec(lines[blank]) : null;
      if (again && again[1].length === base && /\d/.test(again[2]) === numbered && !rule.test(lines[blank])) i = blank;
    }
    parent.appendChild(el);
    return i;
  }

  // tight keeps the first words of a list item out of a paragraph of their own.
  function blocks(parent, lines, depth, tight) {
    if (depth > deepest) { words(parent, lines.join("\n")); return; }
    var i = 0;
    while (i < lines.length && !lines[i].trim()) i++;
    var top = i;
    while (i < lines.length) {
      var line = lines[i];
      if (!line.trim()) { i++; continue; }
      var first = i === top;
      if (fence.test(line)) { i = code(parent, lines, i); continue; }
      var m = heading.exec(line);
      if (m) {
        // The page has its own first and second headings.
        inline(wrap(parent, "h" + Math.min(6, m[1].length + 2)), m[2], depth + 1);
        i++;
        continue;
      }
      if (rule.test(line)) { parent.appendChild(make("hr")); i++; continue; }
      if (quote.test(line)) {
        var said = [];
        while (i < lines.length && lines[i].trim() && (quote.test(lines[i]) || said.length && !bullet.test(lines[i]) && !fence.test(lines[i]) && !heading.test(lines[i]))) said.push(lines[i++].replace(quote, ""));
        blocks(wrap(parent, "blockquote"), said, depth + 1);
        continue;
      }
      if (bullet.test(line)) { i = list(parent, lines, i, depth); continue; }
      if (isTable(lines, i)) { i = table(parent, lines, i, depth); continue; }
      var para = [line.trim()];
      i++;
      while (i < lines.length && lines[i].trim() && !fence.test(lines[i]) && !heading.test(lines[i]) && !rule.test(lines[i]) && !quote.test(lines[i]) && !bullet.test(lines[i]) && !isTable(lines, i)) para.push(lines[i++].trim());
      inline(tight && first ? parent : wrap(parent, "p"), para.join("\n"), depth + 1);
    }
  }

  function render(text) {
    var out = make("div", "pasu-md");
    blocks(out, String(text || "").replace(/\r\n?/g, "\n").replace(/\t/g, "    ").split("\n"), 0);
    return out;
  }

  return {render: render};
})();
