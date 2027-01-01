// The Connections page: what Pasu can use outside Togavsu, with which tools, and for whom.
(function () {
  "use strict";
  var root = document.querySelector("[data-connections]");
  if (!root) return;
  var endpoint = "/api/v1/pasu/connections";
  var csrf = (document.querySelector('meta[name="csrf-token"]') || {}).content || "";
  var stateEl = root.querySelector("[data-links-state]");
  var listEl = root.querySelector("[data-links-list]");
  var cardsEl = root.querySelector("[data-links-cards]");
  var dialog = root.querySelector("[data-links-dialog]");
  var titleEl = dialog.querySelector("h2");
  var bodyEl = root.querySelector("[data-links-dialog-body]");
  var setup = {cards: [], connections: []};
  var people = null;
  var opener = null;

  async function ask(method, path, body) {
    var options = {method: method, credentials: "same-origin", headers: {Accept: "application/json"}};
    if (method !== "GET") {
      options.headers["Content-Type"] = "application/json";
      options.headers["X-CSRF-Token"] = csrf;
      if (body) options.body = JSON.stringify(body);
    }
    var res;
    try { res = await fetch(path, options); } catch (e) { throw new Error("Togavsu did not answer. Check your connection, then try again."); }
    var out = await res.json().catch(function () { return {}; });
    if (!res.ok) throw new Error(out.message || (out.error && out.error.message) || "That did not work. Try again.");
    return out;
  }

  function api(method, path, body) { return ask(method, endpoint + path, body); }
  function at(c, more) { return "/" + encodeURIComponent(c.id) + (more || ""); }

  function el(tag, attrs, children) {
    var node = document.createElement(tag);
    Object.keys(attrs || {}).forEach(function (k) {
      if (k === "text") node.textContent = attrs[k];
      else if (attrs[k] === true) node.setAttribute(k, "");
      else if (attrs[k] !== false && attrs[k] != null) node.setAttribute(k, attrs[k]);
    });
    (children || []).forEach(function (c) { if (c) node.append(c); });
    return node;
  }

  function button(label, action, look) {
    var b = el("button", {type: "button", "class": look, text: label});
    if (action) b.addEventListener("click", action);
    return b;
  }

  // busy runs one action at a time for a button and shows what went wrong beside it.
  function busy(control, show, working, action) {
    return async function (event) {
      if (event) event.preventDefault();
      if (control.disabled) return;
      var label = control.textContent;
      control.disabled = true;
      if (working) control.textContent = working;
      show("");
      try { await action(); } catch (e) { show(e.message); } finally { control.disabled = false; control.textContent = label; }
    };
  }

  function errorLine() {
    var line = el("p", {"class": "ai-error", role: "alert", hidden: true});
    return {node: line, show: function (text) { line.textContent = text; line.hidden = !text; if (text) line.scrollIntoView({block: "nearest"}); }};
  }

  function open(title, children) {
    titleEl.textContent = title;
    bodyEl.replaceChildren.apply(bodyEl, children.filter(Boolean));
    if (!dialog.open) {
      opener = document.activeElement && document.activeElement.getAttribute("data-key");
      dialog.showModal();
    }
    dialog.scrollTop = 0;
    var first = bodyEl.querySelector("[data-first]") || bodyEl.querySelector("input:not([type=checkbox]):not([type=radio]), button");
    if (first) first.focus({preventScroll: true});
  }

  function close() { dialog.close(); }
  dialog.addEventListener("close", function () {
    bodyEl.replaceChildren();
    var back = opener && root.querySelector('[data-key="' + CSS.escape(opener) + '"]');
    if (back) back.focus();
  });

  function foot(buttons) { return el("div", {"class": "ai-actions links-foot"}, buttons); }
  function money(cents) { return "$" + (cents / 100).toFixed(2); }
  function day(text) {
    var d = new Date(text + "T12:00:00Z");
    return Number.isFinite(d.getTime()) ? d.toLocaleDateString([], {timeZone: "UTC", year: "numeric", month: "long", day: "numeric"}) : text;
  }
  function field(label, attrs, hint) {
    var input = el("input", Object.assign({type: "text", autocomplete: "off"}, attrs));
    return {input: input, node: el("label", {}, [label, input, hint ? el("span", {"class": "ai-sub", text: hint}) : null])};
  }
  function check(label, on, hint) {
    var box = el("input", {type: "checkbox", checked: on});
    return {box: box, node: el("label", {"class": "links-check"}, [box, el("span", {}, [el("span", {text: label}), hint ? el("span", {"class": "ai-sub", text: hint}) : null])])};
  }

  // ------------------------------------------------------------- privacy

  // privacyNote is what becomes of the words that go out. It reports what a policy says and
  // where it is silent, and judges nothing.
  function privacyNote(name, p) {
    var policy = p.link ? el("a", {href: p.link, target: "_blank", rel: "noopener noreferrer", text: name + "'s privacy policy"}) : null;
    if (!p.read_on) {
      return el("div", {"class": "links-privacy"}, [el("h3", {text: "What happens to what you send"}),
        policy ? el("p", {}, ["Read it in ", policy, ". Togavsu hasn't read it for you."]) : el("p", {text: "Nobody gave a privacy policy for " + name + ". Ask whoever runs it what it keeps and who can see it."})]);
    }
    return el("div", {"class": "links-privacy"}, [
      el("h3", {text: "What happens to what you send"}),
      el("dl", {}, [["What it keeps", p.keeps], ["Training AI", p.trains], ["Who it shares with", p.shares], ["What its policy doesn't say", p.silent]].map(function (row) {
        return el("div", {}, [el("dt", {text: row[0]}), el("dd", {text: row[1]})]);
      })),
      el("p", {"class": "ai-sub"}, ["From ", policy, ", read on " + day(p.read_on) + (p.updated ? ". It was last changed on " + day(p.updated) : ". It doesn't say when it last changed") + ". Policies change, so check it yourself. Whether you may use it for a client is your decision."])
    ]);
  }

  // -------------------------------------------------------------- the list

  async function load() {
    setup = await api("GET", "");
    stateEl.textContent = setup.connections.length ? "" : "Nothing is connected yet.";
    stateEl.hidden = setup.connections.length > 0;
    listEl.replaceChildren.apply(listEl, setup.connections.map(row));
    cardsEl.replaceChildren.apply(cardsEl, setup.cards.map(card).concat(ownCard()));
  }

  function cardOf(c) { return setup.cards.find(function (x) { return x.id === c.card; }); }

  function who(c) { return c.everyone ? "Everyone with AI Chat may use it" : c.users.length === 1 ? "1 person may use it" : c.users.length ? c.users.length + " people may use it" : "Nobody may use it yet"; }

  function row(c) {
    var line = errorLine();
    line.node.className = "ai-problem";
    line.show(c.problem);
    var on = c.tools.filter(function (t) { return t.on; }).length;
    var act = function (label, action, look) {
      var b = button(label, action, look);
      b.setAttribute("aria-label", label + ": " + c.name);
      b.setAttribute("data-key", c.id + " " + label);
      return b;
    };
    var actions = el("div", {"class": "ai-actions"}, [
      c.auth === "sign_in" && (!c.ready || c.problem) ? act("Sign in", function () { signIn(c, line.show); }, "primary") : null,
      c.ready ? act("Tools", function () { toolsDialog(c); }, on ? null : "primary") : null,
      c.ready ? act("Edit", function () { editDialog(c); }) : null,
      act("Remove", function () { removeDialog(c); }, "danger")
    ]);
    var look = act("Look again", null, "link");
    look.addEventListener("click", busy(look, line.show, "Looking…", async function () { try { await api("POST", at(c, "/look")); } finally { await load(); } }));
    return el("li", {"data-connection": c.id}, [
      el("div", {}, [
        el("div", {"class": "ai-name"}, [c.name, el("span", {"class": "links-dot" + (c.ready && !c.problem && on ? "" : " is-off"), text: !c.ready ? "Not signed in yet" : c.problem ? "Needs you" : on ? "Working" : "No tools on yet"})]),
        el("p", {"class": "ai-sub", text: [c.about || c.address, on + " of " + c.tools.length + " tools on", who(c)].join(" · ")}),
        c.card === "pacer" ? el("p", {"class": "ai-sub", text: "PACER billed " + money(c.spent_cents) + " through Togavsu this quarter. It charges nothing while your whole account stays at " + money(setup.waived_cents) + " or less."}) : null
      ]),
      actions, line.node,
      el("div", {"class": "links-more"}, [
        el("details", {}, [el("summary", {text: "Privacy"}), privacyNote(c.name, c.privacy)]),
        act("See what was sent, by whom and when", function () { usesDialog(c); }, "link"),
        c.ready ? look : null
      ])
    ]);
  }

  function card(c) {
    var go = button(setup.connections.some(function (x) { return x.card === c.id; }) ? "Connect another account" : "Connect", function () { readyDialog(c); }, "primary");
    go.setAttribute("aria-label", go.textContent + ": " + c.name);
    go.setAttribute("data-key", "card " + c.id);
    return el("li", {"data-card": c.id}, [el("div", {"class": "ai-name", text: c.name}), el("p", {"class": "ai-sub", text: c.about + " " + c.cost}), el("div", {"class": "ai-actions"}, [go])]);
  }

  function ownCard() {
    var go = button("Add", ownDialog, "primary");
    go.setAttribute("aria-label", "Add: Your own");
    go.setAttribute("data-key", "card own");
    return el("li", {"data-card": "own"}, [el("div", {"class": "ai-name", text: "Your own"}), el("p", {"class": "ai-sub", text: "Any MCP server, on the internet or on your own network, or a web service with an OpenAPI description."}), el("div", {"class": "ai-actions"}, [go])]);
  }

  // --------------------------------------------------------------- adding

  // added shows what answered, and goes on to the one thing left to choose.
  async function added(c, ready) {
    await load();
    toolsDialog(c, "It works. " + c.name + " answered and has " + (c.tools.length === 1 ? "1 tool" : c.tools.length + " tools") + ". " + (c.tools.some(function (t) { return t.on; }) ? "Save to finish." : "None is on yet."), ready);
  }

  function readyDialog(c) {
    var line = errorLine();
    var again = setup.connections.some(function (x) { return x.card === c.id; });
    var name = field("Name", {value: again ? "" : c.name, maxlength: "60", required: true});
    var go = el("button", {type: "submit", "class": "primary", text: c.auth === "sign_in" ? "Sign in at " + c.name : "Connect"});
    var fields = [], read;
    if (c.auth === "key") {
      var key = field("Key", {type: "password"}, "Kept locked. Nobody can read it here again, you included.");
      fields.push(el("p", {}, ["Your account there has the key: ", el("a", {href: c.key_page, target: "_blank", rel: "noopener noreferrer", text: "get it at " + c.name}), "."]), key.node);
      read = function () { return {key: key.input.value}; };
    } else if (c.auth === "pacer") {
      var login = pacerFields(c);
      fields = login.nodes;
      read = function () { return {login: login.read()}; };
    } else {
      fields.push(el("p", {text: "You sign in on " + c.name + "'s own site, with your account there, and come back here. Togavsu never sees the password."}));
      read = function () { return {}; };
    }
    var form = el("form", {novalidate: true}, [el("p", {text: c.about + " " + c.cost}), c.note ? el("p", {text: c.note}) : null, privacyNote(c.name, c.privacy)].concat(fields, again ? name.node : [], line.node, foot([go, button("Cancel", close)])));
    form.addEventListener("submit", busy(go, line.show, c.auth === "sign_in" ? "Opening…" : "Checking…", async function () {
      var out = await api("POST", "", Object.assign({card: c.id, name: name.input.value.trim()}, read()));
      if (c.auth === "sign_in") await leave(out); else await added(out, true);
    }));
    open("Connect " + c.name, [form]);
  }

  function pacerFields(c) {
    var name = field("PACER username", {autocapitalize: "none", spellcheck: "false"});
    var password = field("PACER password", {type: "password"}, "Kept locked. Nobody can read it here again, you included.");
    var code = field("Client code", {maxlength: "32"}, "Only if your firm sorts its PACER bills by one.");
    var files = check("This account can also file in court", false);
    var secret = field("Setup key of your authenticator app", {type: "password"}, "PACER asks accounts that can file for a code from an app. The setup key is the long word that PACER showed beside the QR code. Togavsu makes the codes from it.");
    var redaction = check("I follow the redaction rules", false, "PACER wants this statement from accounts that can file. It is yours to make, and Togavsu passes it on at each sign-in.");
    var more = el("div", {hidden: true}, [secret.node, redaction.node]);
    files.box.addEventListener("change", function () { more.hidden = !files.box.checked; });
    return {
      nodes: [c ? el("p", {}, [el("a", {href: c.key_page, target: "_blank", rel: "noopener noreferrer", text: "Get a PACER account"}), ", if you have none."]) : null, name.node, password.node, code.node, files.node, more],
      read: function () {
        return {name: name.input.value.trim(), password: password.input.value, client_code: code.input.value.trim(),
          secret: files.box.checked ? secret.input.value.trim() : "", redaction: files.box.checked && redaction.box.checked};
      }
    };
  }

  function ownDialog() {
    var line = errorLine();
    var name = field("Name", {maxlength: "60", placeholder: "What you call it"});
    var address = field("Address", {inputmode: "url", placeholder: "https://example.com/mcp", spellcheck: "false", autocapitalize: "none"}, "The address of its MCP server, or of its OpenAPI description. A server on your own network works too.");
    var key = field("Key", {type: "password"}, "Kept locked. Nobody can read it here again, you included.");
    var policy = field("Its privacy policy", {inputmode: "url", placeholder: "https://", spellcheck: "false"}, "Paste the address, so that the firm can look it up later. Without one, this page says that none was given.");
    var header = field("The header its key goes in", {placeholder: "Authorization", spellcheck: "false"}, "Only for a service that wants its key somewhere unusual.");
    var app = field("App ID", {spellcheck: "false"}, "Only for a service whose sign-in wants you to make an app on its site first.");
    var appSecret = field("App secret", {type: "password"});
    var ways = [["none", "It's open", ""], ["key", "With a key", ""], ["sign_in", "Sign in on its site", "You go there, sign in, and come back."]].map(function (w, i) {
      var radio = el("input", {type: "radio", name: "auth", value: w[0], checked: i === 1});
      radio.addEventListener("change", draw);
      return {radio: radio, node: el("label", {"class": "ai-radio"}, [radio, el("span", {}, [w[1], w[2] ? el("span", {"class": "ai-sub", text: w[2]}) : null])])};
    });
    var go = el("button", {type: "submit", "class": "primary", text: "Check it"});
    var more = el("details", {}, [el("summary", {text: "More"}), header.node, app.node, appSecret.node]);
    function way() { return ways.find(function (w) { return w.radio.checked; }).radio.value; }
    function draw() {
      key.node.hidden = header.node.hidden = way() !== "key";
      app.node.hidden = appSecret.node.hidden = way() !== "sign_in";
      more.hidden = way() === "none";
    }
    draw();
    var form = el("form", {novalidate: true}, [name.node, address.node,
      el("fieldset", {}, [el("legend", {text: "How does Togavsu get in?"})].concat(ways.map(function (w) { return w.node; }))), key.node, policy.node, more, line.node, foot([go, button("Cancel", close)])]);
    form.addEventListener("submit", busy(go, line.show, "Checking…", async function () {
      var body = {name: name.input.value.trim(), address: address.input.value.trim(), auth: way(), privacy_link: policy.input.value.trim()};
      if (way() === "key") { body.key = key.input.value; body.key_header = header.input.value.trim(); }
      if (way() === "sign_in") { body.app_id = app.input.value.trim(); body.app_secret = appSecret.input.value; }
      var out = await api("POST", "", body);
      if (way() === "sign_in") await leave(out); else await added(out, false);
    }));
    open("Add your own connection", [form]);
  }

  async function leave(c) {
    try { window.location.assign((await api("POST", at(c, "/sign-in"))).url); } catch (e) {
      // It has no sign-in that works, so nothing half-made stays behind.
      await api("DELETE", at(c)).catch(function () {});
      throw e;
    }
  }

  async function signIn(c, show) {
    show("");
    try { window.location.assign((await api("POST", at(c, "/sign-in"))).url); } catch (e) { show(e.message); }
  }

  // --------------------------------------------------------------- tools

  // toolsDialog chooses what Pasu may do there. offer ticks every look-up of a service that
  // comes ready, so that one press finishes it.
  function toolsDialog(c, said, offer) {
    var line = errorLine();
    var rows = c.tools.map(function (t) {
      var use = el("input", {type: "checkbox", checked: t.on || !!offer && t.reads});
      var looks = !t.labeled ? el("input", {type: "checkbox", checked: t.reads}) : null;
      return {tool: t, use: use, looks: looks, node: el("li", {}, [
        el("label", {}, [use, el("span", {}, [el("span", {text: t.title}), t.about ? el("span", {"class": "ai-sub", text: t.about}) : null])]),
        looks ? el("label", {"class": "links-looks"}, [looks, el("span", {text: "It only looks things up, so it needn't ask"})]) : null
      ])};
    });
    function group(title, note, list, all) {
      if (!list.length) return [];
      var every = all && list.length > 1 ? button("Check all " + list.length, function () {
        var to = !list.every(function (r) { return r.use.checked; });
        list.forEach(function (r) { r.use.checked = to; });
        count();
      }) : null;
      return [el("div", {"class": "links-group"}, [el("h3", {text: title}), every]), el("p", {"class": "ai-sub", text: note}), el("ul", {"class": "links-tools"}, list.map(function (r) { return r.node; }))];
    }
    var reads = rows.filter(function (r) { return r.tool.labeled; });
    var others = rows.filter(function (r) { return !r.tool.labeled; });
    var go = button("Save", null, "primary");
    function count() {
      var n = rows.filter(function (r) { return r.use.checked; }).length;
      go.textContent = n ? "Save, " + n + " on" : "Save with none on";
    }
    rows.forEach(function (r) { r.use.addEventListener("change", count); });
    count();
    go.addEventListener("click", busy(go, line.show, "Saving…", async function () {
      await api("PATCH", at(c), {on: names(rows, "use"), looks: names(others, "looks")});
      await load();
      close();
    }));
    var costs = c.tools.some(function (t) { return t.cents; });
    open("What may Pasu do in " + c.name + "?", [said ? el("p", {role: "status", text: said}) : null]
      .concat(group("Only looks things up", costs ? "It costs money, so Pasu asks before each one." : "Pasu does these by itself. In a client's chat it shows you the words first.", reads, true),
        group("Can change something", "Pasu always asks first. " + c.name + " doesn't say that these only look things up.", others, false), c.tools.length ? [] : el("p", {text: "It has no tools."}), line.node, foot([go, button("Cancel", close)])));
  }

  function names(rows, which) { return rows.filter(function (r) { return r[which] && r[which].checked; }).map(function (r) { return r.tool.name; }); }

  // ---------------------------------------------------------------- edit

  async function staff() {
    if (!people) {
      people = (await ask("GET", "/api/v1/users")).data.filter(function (u) { return u.active && (u.roles || []).some(function (r) { return ["admin", "attorney", "staff"].indexOf(r) !== -1; }); });
    }
    return people;
  }

  async function editDialog(c) {
    var line = errorLine();
    var list;
    try { list = await staff(); } catch (e) { list = []; line.show(e.message); }
    var name = field("Name", {value: c.name, maxlength: "60"});
    var all = el("input", {type: "radio", name: "who", checked: c.everyone});
    var some = el("input", {type: "radio", name: "who", checked: !c.everyone});
    var boxes = list.map(function (u) { var b = check(u.name, c.users.indexOf(u.id) !== -1); b.id = u.id; return b; });
    var chosen = el("div", {hidden: c.everyone}, boxes.map(function (b) { return b.node; }));
    [all, some].forEach(function (r) { r.addEventListener("change", function () { chosen.hidden = all.checked; }); });
    var client = check("Pasu may send words from a client's chat without showing them first", c.client_info, "Off, it shows the exact words each time and waits for a yes. What changes something or costs money always asks.");
    var policy = c.card === "own" ? field("Its privacy policy", {value: c.privacy.link || "", inputmode: "url", placeholder: "https://"}) : null;
    var key = c.auth === "key" ? field("New key", {type: "password"}, "Leave it empty to keep the one you have.") : null;
    var login = null, change = null;
    if (c.auth === "pacer") {
      login = pacerFields(null);
      change = el("details", {}, [el("summary", {text: "Change the PACER sign-in"})].concat(login.nodes.filter(Boolean)));
    }
    var go = el("button", {type: "submit", "class": "primary", text: "Save"});
    var form = el("form", {novalidate: true}, [name.node,
      el("fieldset", {}, [el("legend", {text: "Who may use it?"}), el("label", {"class": "ai-radio"}, [all, el("span", {text: "Everyone with AI Chat"})]), el("label", {"class": "ai-radio"}, [some, el("span", {text: "Only these people"})]), chosen]),
      client.node, policy && policy.node, key && key.node, change, line.node, foot([go, button("Cancel", close)])]);
    form.addEventListener("submit", busy(go, line.show, "Saving…", async function () {
      var body = {name: name.input.value.trim(), everyone: all.checked, client_info: client.box.checked, users: boxes.filter(function (b) { return b.box.checked; }).map(function (b) { return b.id; })};
      if (policy) body.privacy_link = policy.input.value.trim();
      if (key && key.input.value.trim()) body.key = key.input.value.trim();
      if (change && change.open && login.read().name) body.login = login.read();
      await api("PATCH", at(c), body);
      await load();
      close();
    }));
    open("Edit " + c.name, [form]);
  }

  function removeDialog(c) {
    var line = errorLine();
    var go = button("Remove", null, "danger");
    go.addEventListener("click", busy(go, line.show, "Removing…", async function () { await api("DELETE", at(c)); await load(); close(); }));
    var cancel = button("Cancel", close);
    cancel.setAttribute("data-first", "");
    open("Remove " + c.name + "?", [el("p", {text: "Togavsu deletes its key or sign-in, and the list of what was sent. What chats hold stays in them. Your account at " + c.name + " stays as it is."}), line.node, foot([go, cancel])]);
  }

  async function usesDialog(c) {
    open("What was sent to " + c.name, [el("p", {role: "status", text: "Loading…"})]);
    var done = foot([button("Close", close)]);
    try {
      var uses = (await api("GET", at(c, "/uses"))).uses;
      open("What was sent to " + c.name, [
        el("p", {"class": "ai-sub", text: uses.length ? "The newest 300, the newest first. What came back is in the chat that asked." : "Nothing yet."}),
        el("ul", {"class": "links-uses"}, uses.map(function (u) {
          return el("li", {}, [el("strong", {text: u.user + ", " + new Date(u.at).toLocaleString([], {timeZone: document.documentElement.getAttribute("data-time-zone") || undefined, dateStyle: "medium", timeStyle: "short"})}),
            el("div", {text: u.tool + (u.cents ? ", " + money(u.cents) : "") + (u.problem ? ". It didn't work: " + u.problem : "")}),
            el("dl", {}, Object.keys(u.sent).reduce(function (all, k) { return all.concat(el("dt", {"class": "ai-sub", text: k.replace(/_/g, " ")}), el("dd", {text: typeof u.sent[k] === "string" ? u.sent[k] : JSON.stringify(u.sent[k])})); }, []))]);
        })), done]);
    } catch (e) {
      open("What was sent to " + c.name, [el("p", {"class": "ai-error", role: "alert", text: e.message}), done]);
    }
  }

  // ---------------------------------------------------------------- start

  load().then(function () {
    var q = new URLSearchParams(window.location.search);
    var c = setup.connections.find(function (x) { return x.id === q.get("connection"); });
    var problem = q.get("signed_in") !== "no" ? "" : c && c.problem || "That sign-in took too long or was started somewhere else. Press Sign in again.";
    if (!c && !problem) return;
    window.history.replaceState(null, "", window.location.pathname + "?tab=" + encodeURIComponent(q.get("tab")));
    if (problem) open(c ? c.name : "The sign-in", [el("p", {"class": "ai-error", role: "alert", text: problem}), foot([c ? button("Sign in again", function () { close(); signIn(c, function (text) { if (text) open(c.name, [el("p", {"class": "ai-error", role: "alert", text: text}), foot([button("Close", close)])]); }); }, "primary") : null, button("Close", close)])]);
    else if (c.ready) added(c, c.card !== "own");
  }).catch(function (e) { stateEl.textContent = e.message; });
})();
