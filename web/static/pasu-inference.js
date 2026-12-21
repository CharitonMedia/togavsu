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
    return el;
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

  var standardEndpoints = {openai: "https://api.openai.com/v1", anthropic: "https://api.anthropic.com/v1"};
  function providerForm() {
    var provider = edit.elements.provider.value;
    var url = edit.elements.base_url;
    var fixed = Object.prototype.hasOwnProperty.call(standardEndpoints, provider) ? standardEndpoints[provider] : "";
    if (fixed) url.value = fixed;
    else if (Object.values(standardEndpoints).includes(url.value)) url.value = "";
    var urlLabel = edit.querySelector("[data-provider-url]");
    urlLabel.hidden = !!fixed;
    urlLabel.style.display = fixed ? "none" : "";
    url.required = !fixed;
    edit.elements.key.required = provider !== "local" && edit.elements.enabled.checked;
    edit.querySelector("[data-provider-hint]").textContent = provider === "local"
      ? "3. Enter the existing HTTPS address reachable from the Pasu server. Add a key only if required."
      : fixed ? "3. Enter the API key for this provider." : "3. Enter the HTTPS endpoint and its API key.";
  }
  function clearPendingKey() { edit.elements.key.value = ""; }
  edit.elements.provider.addEventListener("change", function () {
    clearPendingKey();
    providerForm();
  });
  ["base_url", "account_id", "endpoint_id", "id"].forEach(function (name) {
    edit.elements[name].addEventListener("input", clearPendingKey);
  });
  edit.elements.enabled.addEventListener("change", providerForm);

  function resetConnectionForm() {
    edit.reset();
    edit.elements.id.readOnly = false;
    providerForm();
  }

  function choose(connection) {
    edit.elements.id.value = connection.id;
    edit.elements.id.readOnly = true;
    edit.elements.provider.value = connection.provider;
    edit.elements.account_id.value = connection.account_id;
    edit.elements.endpoint_id.value = connection.endpoint_id;
    edit.elements.base_url.value = connection.base_url;
    edit.elements.key.value = "";
    edit.elements.enabled.checked = connection.enabled;
    selectRoute(connection.id);
    providerForm();
    (edit.querySelector("[data-provider-url]").hidden ? edit.elements.key : edit.elements.base_url).focus();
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

  function localTime(value) {
    var time = new Date(value);
    if (!Number.isFinite(time.getTime())) return "";
    return new Date(time.getTime() - time.getTimezoneOffset() * 60000).toISOString().slice(0, 19);
  }

  function sameRoute(a, b) {
    return a.connection_id === b.connection_id && a.connection_revision === b.connection_revision &&
      a.model === b.model && a.operation === b.operation;
  }

  function editApproval(approval) {
    var k = approval.route;
    var c = config.connections.find(function (v) {
      return v.enabled && v.id === k.connection_id && v.revision === k.connection_revision;
    });
    if (!c) throw new Error("This connection has changed. Reload model connections.");
    selectRoute(k.connection_id, true);
    routes.elements.model.value = k.model;
    routes.elements.operation.value = k.operation;
    routes.elements.allow_general.checked = approval.allow_general;
    routes.elements.allow_protected.checked = approval.allow_protected;
    var record = approval.evidence;
    if (record) {
      var terms = record.conditions;
      routes.elements.reference_id.value = record.reference_id;
      routes.elements.expires_at.value = localTime(record.expires_at);
      routes.elements.private_processing.checked = terms.private_processing;
      routes.elements.training.value = terms.training;
      routes.elements.retention.value = terms.retention;
      routes.elements.retention_days.value = terms.retention_days || "";
      routes.elements.exclusion.checked = terms.exclusion;
    }
    routes.closest("details").open = true;
    routes.elements.allow_general.focus();
  }

  function recordSummary(record) {
    if (!record) return "No contract record";
    var t = record.conditions;
    var retention = {zero: "none", limited: t.retention_days + " days", applies: "applies", unknown: "unknown"}[t.retention];
    var training = {allowed: "allowed", not_allowed: "not allowed", unknown: "unknown"}[t.training];
    return "Training: " + training + " · Retention: " + retention +
      (t.private_processing ? " · Private processing recorded" : "") +
      (t.exclusion ? " · Operation exception recorded" : "") +
      " · Record " + record.reference_id + " · Effective " + new Date(record.effective_at).toLocaleString() +
      " · Expires " + new Date(record.expires_at).toLocaleString();
  }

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
      var last = (config.availability_checks || []).find(function (check) {
        return check.connection_id === c.id && check.revision === c.revision;
      });
      var status = appendCell(row, !c.enabled ? "Disconnected" : !last ? "Saved · Check models" :
        (last.ready ? "Ready · " : "Check failed · ") + new Date(last.checked_at).toLocaleString());
      var controls = appendCell(row, "");
      button(controls, "Edit", function () { choose(c); });
      if (!c.enabled) return;
      button(controls, "Check models", async function () {
        var result = await api("POST", "/check", {connection_id: c.id, revision: c.revision});
        status.textContent = (result.ok ? "Ready · " : "Check failed · ") + new Date(result.checked_at).toLocaleString();
        selectRoute(c.id);
        catalog.replaceChildren();
        result.models.forEach(function (m) {
          var option = document.createElement("option");
          option.value = m;
          catalog.appendChild(option);
        });
        show(result.ok ? "Discovered " + result.models.length + " models for " + c.id + "." : "The connection check failed. Check the HTTPS address and certificate in the Pasu HTTPS setup guide. Approvals were unchanged.");
      });
      button(controls, "Disconnect", async function () {
        if (!window.confirm("Disconnect " + c.id + "? This revokes its route approvals and removes its saved key. Contract records stay in history.")) return;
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
        return sameRoute(m, k);
      });
      var current = config.connections.find(function (c) {return c.id === k.connection_id && c.enabled && c.revision === k.connection_revision;});
      appendCell(row, k.connection_id + " / " + k.model + " / " + k.operation + (current ? "" : " · Revision " + k.connection_revision));
      appendCell(row, current ? (found ? (known[found.marker] || known.unknown) : "Blocked / unverified") : "Historical record (not usable)");
      var scope = [a.allow_general ? "General" : "", a.allow_protected ? "Protected matter data" : ""].filter(Boolean);
      appendCell(row, a.approved ? (scope.join(" / ") || "None") : "Revoked");
      appendCell(row, recordSummary(a.evidence));
      var cell = appendCell(row, "");
      if (a.approved) {
        button(cell, "Edit approval", function () { editApproval(a); }).dataset.editApproval = "";
        button(cell, "Revoke", async function () {
          var revoked = Object.assign({}, a, {revision: a.revision + 1, approved: false});
          var all = config.approvals.map(function (x) {return x === a ? revoked : x;});
          paint(await saveChange(config.connections, all));
          show("Revoked approval for " + k.model + ".");
        }).dataset.revokeApproval = "";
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
      if (old && !window.confirm("Change " + id + "? This revokes its old approvals and replaces the saved key. Contract records stay in history.")) return;
      var provider = d.get("provider");
      var enabled = d.has("enabled");
      var c = {
        id: id, revision: old ? old.revision + 1 : 1,
        provider: provider, endpoint_id: d.get("endpoint_id").trim() || id,
        base_url: d.get("base_url").trim(), account_id: d.get("account_id").trim() || id,
        mode: provider === "local" ? "local" : "api_key", enabled: enabled,
        has_credential: enabled && !!key
      };
      var keys = Object.create(null);
      if (key && enabled) keys[id] = key;
      var remaining = config.approvals.filter(function (a) {return a.route.connection_id !== c.id;});
      paint(await saveChange(newer(config.connections, c), remaining, keys));
      resetConnectionForm();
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
      var old = config.approvals.find(function (a) {return sameRoute(a.route, k);});
      var a = {route: k, revision: old ? old.revision + 1 : 1, approved: true,
        allow_general: d.has("allow_general"), allow_protected: d.has("allow_protected")};
      var reference = d.get("reference_id").trim();
      var hasTerms = d.get("expires_at") || d.has("private_processing") || d.has("exclusion") ||
        d.get("training") !== "unknown" || d.get("retention") !== "unknown" || d.get("retention_days");
      if (!reference && hasTerms) throw new Error("Enter the contract record reference to save those terms.");
      if (!reference && old && old.evidence && !window.confirm("Remove the contract record for " + k.model + "?")) return;
      if (reference) {
        var expires = new Date(d.get("expires_at"));
        if (!Number.isFinite(expires.getTime())) throw new Error("Enter the expiration date and time of the evidence.");
        var prior = old && old.evidence;
        var retention = d.get("retention");
        var days = Number(d.get("retention_days"));
        if (!Number.isSafeInteger(days) || days < 0 || (retention === "limited") !== (days > 0)) {
          throw new Error("Enter a positive whole number of days for time-limited retention only.");
        }
        var terms = {private_processing: d.has("private_processing"), training: d.get("training"),
          retention: retention, retention_days: days, exclusion: d.has("exclusion")};
        var unchanged = prior && prior.reference_id === reference &&
          localTime(prior.expires_at) === localTime(expires) &&
          Object.keys(terms).every(function (field) { return terms[field] === prior.conditions[field]; });
        a.evidence = unchanged ? prior : {route: k, endpoint_id: c.endpoint_id, account_id: c.account_id,
          revision: prior ? prior.revision + 1 : 1, reference_id: reference,
          effective_at: prior ? prior.effective_at : new Date().toISOString(),
          expires_at: expires.toISOString(), conditions: terms};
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
      resetConnectionForm();
      selectRoute(routes.elements.connection_id.value.trim(), true);
      show("Named inference connections loaded.");
    });
  }

  reload.addEventListener("click", load);
  load();
})();
