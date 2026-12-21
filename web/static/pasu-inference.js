(function () {
  "use strict";
  var root = document.querySelector("[data-pasu-inference]");
  if (!root) return;
  var endpoint = "/api/v1/ai/connections";
  var csrf = (document.querySelector('meta[name="csrf-token"]') || {}).content || "";
  var title = root.querySelector("[data-state]");
  var reload = root.querySelector("[data-reload]");
  var rows = root.querySelector("[data-connections]");
  var markers = root.querySelector("[data-markers]");
  var edit = root.querySelector("[data-connection]");
  var routes = root.querySelector("[data-route]");
  var config;
  var routeTarget;
  var catalog = root.querySelector('datalist');
  var busy = false;
  var known = {
    unknown: "Unknown / unverified",
    local_private: "Local / private infrastructure",
    zdr_verified: "ZDR verified",
    no_training_retention_applies: "No training; retention applies",
    other_approved_terms: "Other approved terms"
  };

  async function api(method, path, json) {
    var options = { method: method, credentials: "same-origin", headers: {Accept: "application/json"} };
    if (json) {
      options.headers["Content-Type"] = "application/json";
      options.headers["X-CSRF-Token"] = csrf;
      options.body = JSON.stringify(json);
    }
    var res = await fetch(endpoint + path, options);
    var out = await res.json();
    if (!res.ok) throw new Error((out.message || (out.error && out.error.message)) || "The request could not be completed.");
    return out;
  }

  function show(message) { title.textContent = message; }

  function setBusy(next) {
    busy = next;
    root.setAttribute("aria-busy", String(next));
    root.querySelectorAll("button").forEach(function (control) { control.disabled = next; });
  }

  async function run(fn) {
    if (busy) return;
    setBusy(true);
    try { await fn(); } catch (e) { show(e.message || "Inference settings could not be loaded."); }
    finally { setBusy(false); }
  }

  function appendCell(row, text) {
    var cell = document.createElement("td");
    cell.textContent = text;
    row.appendChild(cell);
    return cell;
  }

  function button(cell, label, handler) {
    var el = document.createElement("button");
    el.type = "button";
    el.disabled = busy;
    el.textContent = label;
    el.addEventListener("click", function () { run(handler); });
    cell.appendChild(el);
  }

  function saveChange(connections, approvals, credentials) {
    return api("PUT", "", {
      expected_revision: config.revision,
      revision: config.revision + 1,
      connections: connections,
      approvals: approvals,
      credentials: credentials || {}
    });
  }

  function choose(connection) {
    edit.elements.id.value = connection.id;
    edit.elements.provider.value = connection.provider;
    edit.elements.account_id.value = connection.account_id;
    edit.elements.endpoint_id.value = connection.endpoint_id;
    edit.elements.base_url.value = connection.base_url;
    edit.elements.key.value = "";
    edit.elements.enabled.checked = connection.enabled;
    selectRoute(connection.id);
    edit.elements.base_url.focus();
  }

  function selectRoute(id, force) {
    var c = config && config.connections.find(function (row) { return row.id === id && row.enabled; });
    var current = c && [c.id, c.revision, c.endpoint_id, c.account_id].join("/");
    if (force || !current || current !== routeTarget) {
      routes.reset();
      catalog.replaceChildren();
    }
    routeTarget = current || null;
    routes.elements.connection_id.value = id;
  }

  routes.elements.connection_id.addEventListener("change", function () {
    selectRoute(this.value.trim());
  });

  function resetRouteApproval() {
    var model = routes.elements.model.value;
    var operation = routes.elements.operation.value;
    var connection = routes.elements.connection_id.value;
    routes.reset();
    routes.elements.model.value = model;
    routes.elements.operation.value = operation;
    routes.elements.connection_id.value = connection;
  }

  routes.elements.model.addEventListener("input", resetRouteApproval);
  routes.elements.operation.addEventListener("change", resetRouteApproval);

  function newer(other, connection) {
    return other.filter(function (c) {return c.id !== connection.id;}).concat([connection]);
  }

  function paint(next) {
    config = next;
    selectRoute(routes.elements.connection_id.value.trim());
    rows.replaceChildren();
    markers.replaceChildren();
    config.connections.forEach(function (c) {
      var row = rows.insertRow();
      appendCell(row, c.id);
      appendCell(row, c.provider + " · " + c.account_id);
      appendCell(row, c.enabled ? "Enabled" : "Disconnected");
      var controls = appendCell(row, "");
      button(controls, "Edit", function () { choose(c); });
      if (!c.enabled) return;
      button(controls, "Check models", async function () {
        var result = await api("POST", "/check", {connection_id: c.id, revision: c.revision});
        selectRoute(c.id);
        catalog.replaceChildren();
        result.models.forEach(function (m) {
          var option = document.createElement("option");
          option.value = m;
          catalog.appendChild(option);
        });
        show(result.ok ? "Discovered " + result.models.length + " models for " + c.id + "." : "The connection check failed. Approvals were unchanged.");
      });
      button(controls, "Disconnect", async function () {
        if (!window.confirm("Disconnect " + c.id + "? This revokes its route approvals and removes its saved key.")) return;
        var disconnected = Object.assign({}, c, {enabled: false, revision: c.revision + 1, has_credential: false});
        var remaining = config.approvals.filter(function (a) {return a.route.connection_id !== c.id;});
        paint(await saveChange(newer(config.connections, disconnected), remaining));
        show("Disconnected " + c.id + ".");
      });
    });
    config.approvals.forEach(function (a) {
      var row = markers.insertRow();
      var k = a.route;
      var found = config.markers.find(function (m) {
        return m.connection_id === k.connection_id && m.model === k.model && m.operation === k.operation;
      });
      appendCell(row, k.connection_id + " / " + k.model + " / " + k.operation);
      appendCell(row, found ? (known[found.marker] || known.unknown) : "Blocked / unverified");
      appendCell(row, found && found.evidence_ref ? found.evidence_ref + " · expires " + found.evidence_expires_at : "");
      var cell = appendCell(row, "");
      if (a.approved) {
        button(cell, "Revoke", async function () {
          var revoked = Object.assign({}, a, {revision: a.revision + 1, approved: false});
          var all = config.approvals.map(function (x) {return x === a ? revoked : x;});
          paint(await saveChange(config.connections, all));
          show("Revoked approval for " + k.model + ".");
        });
      }
    });
  }

  edit.addEventListener("submit", function (e) {
    e.preventDefault();
    var d = new FormData(edit);
    var key = d.get("key");
    edit.elements.key.value = "";
    run(async function () {
      if (!config) return;
      var id = d.get("id").trim();
      var old = config.connections.find(function (c) {return c.id === id;});
      if (old && !window.confirm("Change " + id + "? Confirm replacing its route approvals and stored key.")) return;
      var provider = d.get("provider");
      var enabled = d.has("enabled");
      var c = {
        id: id, revision: old ? old.revision + 1 : 1,
        provider: provider, endpoint_id: d.get("endpoint_id").trim(),
        base_url: d.get("base_url").trim(), account_id: d.get("account_id").trim(),
        mode: provider === "local" ? "local" : "api_key", enabled: enabled,
        has_credential: enabled && !!key
      };
      var keys = Object.create(null);
      if (key && enabled) keys[id] = key;
      var remaining = config.approvals.filter(function (a) {return a.route.connection_id !== c.id;});
      paint(await saveChange(newer(config.connections, c), remaining, keys));
      edit.reset();
      show("Saved " + id + ". Only current route approvals will be used.");
    });
  });

  routes.addEventListener("submit", function (e) {
    e.preventDefault();
    var d = new FormData(routes);
    run(async function () {
      if (!config) return;
      var c = config.connections.find(function (c) {return c.id === d.get("connection_id").trim() && c.enabled;});
      if (!c) throw new Error("Choose an enabled connection.");
      if (routeTarget !== [c.id, c.revision, c.endpoint_id, c.account_id].join("/")) {
        selectRoute(c.id, true);
        throw new Error("The connection changed. Re-enter the model and any route evidence for the current connection.");
      }
      var k = {connection_id: c.id, connection_revision: c.revision, model: d.get("model").trim(), operation: d.get("operation")};
      var old = config.approvals.find(function (a) {return a.route.connection_id === c.id && a.route.model === k.model && a.route.operation === k.operation;});
      var a = {route: k, revision: old ? old.revision + 1 : 1, approved: true,
        allow_general: d.has("allow_general"), allow_protected: d.has("allow_protected")};
      var reference = d.get("reference_id").trim();
      if (reference) {
        var expires = new Date(d.get("expires_at"));
        if (!Number.isFinite(expires.getTime())) throw new Error("Enter the expiration date and time of the evidence.");
        a.evidence = {route: k, endpoint_id: c.endpoint_id, account_id: c.account_id, revision: old && old.evidence ? old.evidence.revision + 1 : 1,
          reference_id: reference, effective_at: new Date().toISOString(), expires_at: expires.toISOString(),
          conditions: {private_processing: d.has("private_processing"), training: d.get("training"),
            retention: d.get("retention"), retention_days: Number(d.get("retention_days")) || 0, exclusion: d.has("exclusion")}};
      }
      if ((a.evidence || a.allow_protected) &&
          !window.confirm("Approve " + k.model + " for " + k.operation + " on account " + c.account_id + ", endpoint " + c.endpoint_id + " (connection revision " + c.revision + ")?")) return;
      paint(await saveChange(config.connections, config.approvals.filter(function (x) {return x !== old;}).concat([a])));
      show("Saved route approval. Check the effective marker below.");
    });
  });

  function load() {
    return run(async function () {
      var next = await api("GET", "");
      paint(next);
      edit.reset();
      selectRoute(routes.elements.connection_id.value.trim(), true);
      show("Named inference connections loaded.");
    });
  }

  reload.addEventListener("click", load);
  load();
})();
