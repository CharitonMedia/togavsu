// PasuPicker: the compact Model·Effort picker shared by Pasu surfaces
// (PASU-06 chat today; PASU-07/#364 bot headers reuse this component).
//
//   var picker = window.PasuPicker.create({
//     mount: element,              // container the control renders into
//     label: "Model",              // accessible name for the trigger
//     load: function () {...},     // async () => options, or what pages() returns; called on every open
//     value: null,                 // initial selection object or null
//     lead: "", rest: "",         // headings that keep the first: true options apart from all others
//     onChange: function (sel) {}, // fired on explicit model or effort change
//     onRefresh: function (sel) {}, // fired after open-time catalog refresh reconciles state
//     onClose: function () {}      // the list closed, with or without a choice
//   });
//   picker.getValue()              // current model option object or null
//   picker.getSelection()          // {connection_id, connection_revision, model, effort, provider, availability, blocked, blocked_reason} or null
//   picker.setValue(o)             // programmatic model selection (no onChange)
//   picker.setSavedSelection(s, catalog) // hydrate saved {connection_id, connection_revision, model, effort} without silent fallback
//   picker.blockedReason()         // "" when selectable/sendable, or human-readable block explanation
//   picker.reset()                 // clear the selection
//
// Spec rules baked in (PASU-06 / PASU-07):
// - The list is fetched when the picker opens ("refresh on open"); the
//   component never polls and never calls a provider.
// - Refresh reconciles the active selection's availability and advertised
//   efforts without ever changing which exact (connection_id,
//   connection_revision, model) is selected.
// - Every connected provider has its own heading in the list, in plain view.
//   A long list stays folded until its heading is chosen or a search finds
//   something in it; browsing never changes the current selection.
// - An option with first: true is made for the job and leads the list. Models in use come next: the current one, the ones that do a job for the
//   firm, and the ones last chosen in this browser.
// - A connected provider with nothing to offer says so, and an administrator
//   gets a link to where that is changed.
// - Effort is an independent control showing only provider-advertised efforts
//   ("Auto" only if advertised) plus any unavailable saved effort so it is
//   never silently substituted.
// - Escape closes the list and restores focus to the trigger; Enter selects;
//   ArrowUp/ArrowDown/Home/End move the active option.
// - Loading, empty and unavailable states are labeled for assistive tech.
window.PasuPicker = (function () {
  "use strict";
  var seq = 0;
  var foldOver = 12; // a longer list of models starts folded by provider
  var keepRecent = 4;
  var keepInUse = 5; // few enough that every provider's heading stays in sight below them
  var lookAgain = 3000; // a provider was still sending its list
  var looksMost = 5;
  var recentKey = "togavsu-recent-models";

  function recent() {
    try {
      var saved = JSON.parse(window.localStorage.getItem(recentKey) || "[]");
      return Array.isArray(saved) ? saved : [];
    } catch (e) { return []; }
  }

  function routeKey(option) { return option.connection_id + " " + option.model; }

  function remember(option) {
    var key = routeKey(option);
    var next = [key].concat(recent().filter(function (k) { return k !== key; })).slice(0, keepRecent);
    try { window.localStorage.setItem(recentKey, JSON.stringify(next)); } catch (e) { /* private window */ }
  }

  var why = {
    no_models: "hasn't listed any models yet.",
    not_for_this: "isn't open for this kind of work.",
    no_client_files: "isn't allowed to read client files, so it's left out here."
  };

  // pages reads a whole model list. get(cursor) answers one page of it.
  async function pages(get) {
    var out = null;
    var cursor = "";
    do {
      var page = await get(cursor);
      if (!out) out = {options: [], missing: page.missing || [], refreshing: !!page.refreshing, manage: page.manage || ""};
      out.options = out.options.concat(page.models || []);
      var next = (page.page && page.page.next_cursor) || "";
      if (next && next === cursor) throw new Error("The model list did not advance.");
      cursor = next;
    } while (cursor);
    return out;
  }

  function effortLabel(effort) {
    return effort === "auto" ? "Auto" : effort;
  }

  // The connection's own name says more than its kind; a saved choice from
  // before the list is loaded may carry only the kind.
  function groupLabel(option) {
    if (option.connection_name) return option.connection_name;
    return option.provider === "harness" ? option.connection_id : (option.provider || "");
  }

  function baseLabel(option) {
    var parts = [];
    var group = groupLabel(option);
    if (group) parts.push(group);
    parts.push(option.model_name || option.model);
    return parts.join(" · ");
  }

  // Another choice that would render the same provider · model base is a
  // different exact route whenever its connection or revision differs.
  function hasTwin(option, siblings) {
    return !!siblings && siblings.some(function (o) {
      return o !== option && baseLabel(o) === baseLabel(option);
    });
  }

  function optionLabel(option, siblings) {
    var parts = [baseLabel(option)];
    // Exact routes must stay distinguishable (P06-03): when another choice
    // shares the provider · model base, name the connection identity and the
    // revision the choice was approved at.
    if (hasTwin(option, siblings)) {
      parts.push("conn " + (option.connection_id || "?") + " rev " +
        (option.connection_revision == null ? "?" : option.connection_revision));
    }
    // The wire carries the lowercase availability value ("available",
    // "unavailable", "unknown"); only "unavailable" earns the label.
    if (option.availability === "unavailable") parts.push("unavailable");
    return parts.join(" · ");
  }

  // The same exact route — connection identity, approved revision and model —
  // is the same choice, even when the option object came from a saved draft
  // rather than the loaded list. A choice at another revision of the same
  // connection, or on another connection, is a different selection.
  function sameOption(a, b) {
    return !!a && !!b && a.connection_id === b.connection_id &&
      a.connection_revision === b.connection_revision && a.model === b.model;
  }

  function create(opts) {
    var id = "pasu-picker-" + (++seq);
    var wrap = document.createElement("span");
    wrap.className = "pasu-picker";

    var trigger = document.createElement("button");
    trigger.type = "button";
    trigger.className = "pasu-picker-trigger";
    trigger.id = id + "-trigger";
    trigger.setAttribute("aria-haspopup", "listbox");
    trigger.setAttribute("aria-expanded", "false");
    var triggerText = document.createElement("span");
    triggerText.className = "pasu-picker-trigger-text";
    triggerText.textContent = opts.empty || "Choose a model";
    trigger.appendChild(triggerText);
    var caret = document.createElement("span");
    caret.className = "pasu-picker-caret";
    caret.setAttribute("aria-hidden", "true");
    trigger.appendChild(caret);

    var effortWrap = document.createElement("label");
    effortWrap.className = "pasu-picker-effort";
    effortWrap.hidden = true;
    effortWrap.appendChild(document.createTextNode("Effort "));
    var effortSelect = document.createElement("select");
    effortSelect.className = "pasu-picker-effort-select";
    effortSelect.id = id + "-effort";
    effortSelect.name = "effort";
    effortSelect.disabled = true;
    effortWrap.appendChild(effortSelect);

    var popup = document.createElement("span");
    popup.className = "pasu-picker-popup";
    popup.hidden = true;

    var filter = document.createElement("input");
    filter.type = "search";
    filter.className = "pasu-picker-filter";
    filter.id = id + "-filter";
    filter.placeholder = "Search models or providers";
    filter.setAttribute("aria-label", "Search models or providers");
    filter.setAttribute("aria-controls", id + "-list");
    filter.autocomplete = "off";
    popup.appendChild(filter);

    var status = document.createElement("p");
    status.className = "pasu-picker-status";
    status.setAttribute("role", "status");
    popup.appendChild(status);

    var list = document.createElement("ul");
    list.className = "pasu-picker-list";
    list.id = id + "-list";
    list.setAttribute("role", "listbox");
    list.setAttribute("aria-label", opts.label || "Models");
    popup.appendChild(list);

    var retry = document.createElement("button");
    retry.type = "button";
    retry.className = "pasu-picker-retry";
    retry.textContent = "Try again";
    retry.hidden = true;
    retry.addEventListener("click", function () { render(); });
    popup.appendChild(retry);

    var foot = document.createElement("div");
    foot.className = "pasu-picker-foot";
    foot.hidden = true;
    popup.appendChild(foot);

    wrap.appendChild(trigger);
    wrap.appendChild(effortWrap);
    wrap.appendChild(popup);
    opts.mount.appendChild(wrap);

    var value = opts.value || null;
    var effort = "";
    var missingModel = false;
    var missingEffort = "";
    var options = [];
    var open = false;
    var active = -1;
    var loaded = false;
    var notes = {missing: [], manage: ""};
    var unfolded = {};
    var rows = []; // what the list shows: headings and models, in order
    var later = 0;
    var looks = 0;

    function blockedReason() {
      if (!value) return "";
      if (missingModel) {
        return "The saved model choice is no longer approved or available at the revision it was saved with. Choose a current option to continue.";
      }
      if (value.availability === "unavailable") {
        return "The selected model is currently reported unavailable. Choose another model to continue.";
      }
      if (missingEffort) {
        return "The saved effort choice is no longer advertised for this model. Choose a supported effort or model to continue.";
      }
      return "";
    }

    function getSelection() {
      if (!value) return null;
      var reason = blockedReason();
      return {
        connection_id: value.connection_id,
        connection_revision: value.connection_revision,
        model: value.model,
        effort: effort,
        provider: value.provider || "",
        connection_name: value.connection_name || "",
        model_name: value.model_name || "",
        availability: missingModel ? "unavailable" : (value.availability || "unknown"),
        blocked: !!reason,
        blocked_reason: reason
      };
    }

    function rebuildEfforts() {
      effortSelect.replaceChildren();
      var efforts = (!missingModel && value && value.efforts) || [];
      if (missingEffort) {
        var badOpt = new Option(effortLabel(missingEffort) + " (unavailable)", missingEffort);
        badOpt.dataset.unavailable = "true";
        effortSelect.add(badOpt);
      } else if (!effort && efforts.length) {
        var placeholder = new Option("Effort…", "");
        placeholder.disabled = true;
        placeholder.hidden = true;
        effortSelect.add(placeholder);
      }
      efforts.forEach(function (e) {
        effortSelect.add(new Option(effortLabel(e), e));
      });
      if (!efforts.length && !missingEffort) {
        effortWrap.hidden = true;
        effortSelect.disabled = true;
        effort = "";
        effortSelect.value = "";
        return;
      }
      effortWrap.hidden = false;
      effortSelect.disabled = !efforts.length;
      if (missingEffort) {
        effort = missingEffort;
        effortSelect.value = missingEffort;
      } else if (effort && efforts.indexOf(effort) !== -1) {
        effortSelect.value = effort;
      } else {
        effortSelect.value = "";
      }
    }

    function rebuildFoot() {
      foot.replaceChildren();
      notes.missing.forEach(function (m) {
        var line = document.createElement("p");
        line.textContent = m.connection_name + " " + (why[m.reason] || why.no_models);
        foot.appendChild(line);
      });
      if (notes.manage) {
        var link = document.createElement("a");
        link.href = notes.manage;
        link.textContent = options.length ? "Manage AI connections" : "Connect a provider";
        foot.appendChild(link);
      }
      foot.hidden = !foot.childNodes.length;
    }

    function label() {
      if (!value) {
        triggerText.textContent = opts.empty || "Choose a model";
        return;
      }
      var text = optionLabel(value, options);
      if (missingModel && text.indexOf("unavailable") === -1) {
        text += " · unavailable";
      }
      triggerText.textContent = text;
      trigger.title = text;
    }

    function emitChange(option) {
      value = option;
      remember(option);
      missingModel = false;
      missingEffort = "";
      var efforts = (option && option.efforts) || [];
      if (!efforts.length) {
        effort = "";
      } else if (!effort || efforts.indexOf(effort) === -1) {
        effort = efforts[0];
      }
      rebuildEfforts();
      label();
      close(true);
      if (opts.onChange) opts.onChange(getSelection());
    }

    function reconcileLoaded(next) {
      notes = Array.isArray(next) || !next ? {missing: [], manage: ""} : next;
      options = (Array.isArray(next) ? next : next && next.options) || [];
      loaded = true;
      if (value) {
        var fresh = options.find(function (o) { return sameOption(o, value); }) || null;
        if (fresh) {
          value = fresh;
          missingModel = false;
          var efforts = fresh.efforts || [];
          if (effort) {
            missingEffort = efforts.indexOf(effort) === -1 ? effort : "";
          } else {
            // Preserve an unset effort across refreshes: browsing or
            // catalog discovery must never silently select efforts[0].
            missingEffort = "";
          }
        } else {
          missingModel = true;
          if (effort) missingEffort = effort;
        }
      }
      rebuildEfforts();
      rebuildFoot();
      label();
      if (opts.onRefresh) opts.onRefresh(getSelection());
    }

    function setActive(next) {
      var items = list.querySelectorAll('[role="option"]');
      if (!items.length) return;
      if (active >= 0 && items[active]) items[active].classList.remove("is-active");
      active = (next + items.length) % items.length;
      var el = items[active];
      el.classList.add("is-active");
      filter.setAttribute("aria-activedescendant", el.id);
      el.scrollIntoView({block: "nearest"});
    }

    // matches reports whether a model has every word of the search, in its own name or its
    // provider's.
    function matches(o, words) {
      var text = [optionLabel(o, options), o.model, o.connection_id, o.provider].join(" ").toLowerCase();
      return words.every(function (w) { return text.indexOf(w) !== -1; });
    }

    // layout says what the list shows: the models in use first, then each provider under its
    // own heading. Long providers come last, so none pushes another out of sight.
    function layout() {
      var words = filter.value.trim().toLowerCase().split(/\s+/).filter(Boolean);
      var shown = words.length ? options.filter(function (o) { return matches(o, words); }) : options;
      var out = [];
      if (opts.lead) {
        var made = shown.filter(function (o) { return o.first; });
        shown = shown.filter(function (o) { return !o.first; });
        if (made.length) out.push({name: opts.lead});
        made.forEach(function (o) { out.push({option: o, text: optionLabel(o, options)}); });
        if (shown.length && opts.rest) out.push({name: opts.rest});
      }
      if (!words.length && options.length > foldOver) {
        var used = recent();
        var rank = function (o) {
          if (!missingModel && sameOption(o, value)) return 0;
          if (o.default) return 1;
          var at = used.indexOf(routeKey(o));
          return at !== -1 ? 2 + at : o.assigned ? 2 + keepRecent : Infinity;
        };
        var top = options.filter(function (o) { return rank(o) < Infinity; })
          .sort(function (a, b) { return rank(a) - rank(b); }).slice(0, keepInUse);
        [["Made for this job", opts.lead ? [] : options.filter(function (o) { return o.first; })], ["In use", top.filter(function (o) { return !o.first; })]].forEach(function (part) {
          if (!part[1].length) return;
          if (!opts.rest) out.push({name: part[0]});
          part[1].forEach(function (o) { out.push({option: o, text: optionLabel(o, options)}); });
        });
      }
      var groups = {};
      shown.forEach(function (o) {
        var name = groupLabel(o) || "Other";
        (groups[name] = groups[name] || []).push(o);
      });
      var names = Object.keys(groups).sort(function (a, b) {
        if (words.length) {
          // A provider that is itself what was typed goes before one that only resells it.
          var named = function (n) { return words.some(function (w) { return n.toLowerCase().indexOf(w) !== -1; }) ? 0 : 1; };
          if (named(a) !== named(b)) return named(a) - named(b);
        }
        return a.localeCompare(b, undefined, {numeric: true});
      });
      names.forEach(function (name) {
        var fold = !words.length && options.length > foldOver && names.length > 1;
        var show = !fold || !!unfolded[name];
        out.push({name: name, count: groups[name].length, folds: fold, open: show});
        if (!show) return;
        groups[name].slice().sort(function (a, b) {
          return (a.model_name || a.model).localeCompare(b.model_name || b.model, undefined, {numeric: true});
        }).forEach(function (o) {
          var full = hasTwin(o, options) || o.availability === "unavailable";
          out.push({option: o, text: full ? optionLabel(o, options) : (o.model_name || o.model)});
        });
      });
      return out;
    }

    function fold(row) {
      unfolded[row.name] = !row.open;
      renderList();
      setActive(rows.findIndex(function (r) { return r.folds && r.name === row.name; }));
    }

    function renderList() {
      list.replaceChildren();
      rows = [];
      layout().forEach(function (row) {
        var el = document.createElement("li");
        if (row.option || row.folds) {
          el.id = id + "-opt-" + rows.length;
          el.setAttribute("role", "option");
          // Keep the search input focused until a pointer click selects the option.
          el.addEventListener("mousedown", function (e) { e.preventDefault(); });
          rows.push(row);
        } else {
          el.setAttribute("role", "presentation");
        }
        if (row.option) {
          el.textContent = row.text;
          el.setAttribute("aria-selected", String(!missingModel && sameOption(row.option, value)));
          el.addEventListener("click", function () { emitChange(row.option); });
        } else {
          el.className = "pasu-picker-group";
          el.textContent = row.name;
          if (row.count) {
            var n = document.createElement("span");
            n.className = "pasu-picker-count";
            n.textContent = String(row.count);
            el.appendChild(n);
          }
          if (row.folds) {
            el.dataset.open = String(row.open);
            el.setAttribute("aria-selected", "false");
            el.setAttribute("aria-label", (row.open ? "Hide " : "Show ") + row.name + ", " + row.count + (row.count === 1 ? " model" : " models"));
            el.addEventListener("click", function () { fold(row); });
          }
        }
        list.appendChild(el);
      });
      active = -1;
      filter.removeAttribute("aria-activedescendant");
      // An empty catalog keeps render()'s announcement until the list is loaded again.
      if (options.length) status.textContent = rows.length ? "" : "No model matches that search.";
    }

    function render() {
      status.textContent = opts.loading || "Loading models…";
      retry.hidden = true;
      foot.hidden = true;
      list.replaceChildren();
      looks = looksMost;
      look(false);
    }

    // look reads the list. Providers that were still answering are looked at again, without
    // disturbing what the person has typed, opened or scrolled to.
    function look(again) {
      Promise.resolve()
        .then(function () { return opts.load(); })
        .then(function (next) {
          if (!open) return;
          var before = JSON.stringify(options);
          reconcileLoaded(next);
          if (!options.length) status.textContent = opts.none || "No model is ready to use yet.";
          if (!again || JSON.stringify(options) !== before) {
            var at = list.scrollTop;
            renderList();
            list.scrollTop = at;
          }
          if (!again && options.length) filter.focus();
          if (next && next.refreshing && looks-- > 0) later = setTimeout(function () { look(true); }, lookAgain);
        })
        .catch(function (e) {
          if (again) return;
          loaded = false;
          status.textContent = "The model list is unavailable. " + ((e && e.message) || "");
          retry.hidden = false;
        });
    }

    function openList() {
      if (open) return;
      open = true;
      popup.hidden = false;
      // A picker low on the screen opens upward, so its list is never cut off.
      var at = trigger.getBoundingClientRect();
      var below = window.innerHeight - at.bottom;
      popup.classList.toggle("is-above", below < 480 && at.top > below);
      trigger.setAttribute("aria-expanded", "true");
      filter.value = "";
      unfolded = {};
      render();
    }

    function close(refocus) {
      if (!open) return;
      open = false;
      clearTimeout(later);
      popup.hidden = true;
      trigger.setAttribute("aria-expanded", "false");
      if (refocus) trigger.focus();
      if (opts.onClose) opts.onClose();
    }

    function setValue(o) {
      value = o || null;
      missingModel = false;
      missingEffort = "";
      var efforts = (value && value.efforts) || [];
      effort = efforts.length ? efforts[0] : "";
      rebuildEfforts();
      label();
    }

    function setSavedSelection(saved, catalogOptions) {
      if (Array.isArray(catalogOptions)) {
        options = catalogOptions;
        loaded = true;
      }
      if (!saved || !saved.connection_id || !saved.model) {
        reset();
        return;
      }
      // When hydrating from stored server state before the picker has been
      // opened, preserve the saved choice and server-computed blocked status
      // without triggering provider discovery. Opening the picker later
      // refreshes the catalog and reconciles live availability/efforts.
      if (!Array.isArray(catalogOptions)) {
        value = {
          connection_id: saved.connection_id,
          connection_revision: saved.connection_revision,
          model: saved.model,
          provider: saved.provider || "",
          connection_name: saved.connection_name || "",
          model_name: saved.model_name || "",
          availability: saved.blocked ? "unavailable" : "unknown",
          efforts: saved.effort && !saved.blocked ? [saved.effort] : []
        };
        missingModel = !!saved.blocked;
        effort = saved.effort || "";
        missingEffort = saved.blocked && effort ? effort : "";
        rebuildEfforts();
        label();
        return;
      }
      var matched = options.find(function (m) { return sameOption(m, saved); }) || null;
      if (matched) {
        value = matched;
        missingModel = false;
        var efforts = matched.efforts || [];
        effort = saved.effort || "";
        if (effort && efforts.indexOf(effort) === -1) {
          missingEffort = effort;
        } else {
          missingEffort = "";
        }
      } else {
        value = {
          connection_id: saved.connection_id,
          connection_revision: saved.connection_revision,
          model: saved.model,
          provider: saved.provider || "",
          connection_name: saved.connection_name || "",
          model_name: saved.model_name || "",
          availability: "unavailable",
          efforts: []
        };
        missingModel = true;
        effort = saved.effort || "";
        missingEffort = effort;
      }
      rebuildEfforts();
      label();
    }

    function reset() {
      value = null;
      effort = "";
      missingModel = false;
      missingEffort = "";
      options = [];
      loaded = false;
      rebuildEfforts();
      label();
    }

    effortSelect.addEventListener("change", function () {
      var chosen = effortSelect.value;
      effort = chosen;
      var efforts = (!missingModel && value && value.efforts) || [];
      if (efforts.indexOf(chosen) !== -1) {
        missingEffort = "";
        var badOpt = effortSelect.querySelector('option[data-unavailable="true"]');
        if (badOpt) badOpt.remove();
      }
      label();
      if (opts.onChange) opts.onChange(getSelection());
    });

    trigger.addEventListener("click", function () { open ? close(true) : openList(); });
    trigger.addEventListener("keydown", function (e) {
      if (e.key === "ArrowDown" || e.key === "ArrowUp") {
        e.preventDefault();
        openList();
      }
    });
    filter.addEventListener("input", renderList);
    filter.addEventListener("keydown", function (e) {
      switch (e.key) {
      case "ArrowDown": e.preventDefault(); setActive(active + 1); break;
      case "ArrowUp": e.preventDefault(); setActive(active - 1); break;
      case "Home": e.preventDefault(); setActive(0); break;
      case "End": e.preventDefault(); setActive(-1); break;
      case "Enter": {
        e.preventDefault();
        // After a search, Enter takes the only match.
        var row = rows[active >= 0 ? active : rows.length === 1 ? 0 : -1];
        if (row && row.option) emitChange(row.option);
        else if (row) fold(row);
        break;
      }
      case "Escape": e.preventDefault(); close(true); break;
      }
    });
    // Tab moves through the popup's own controls (search, retry, the link).
    // The popup closes when focus leaves it entirely — the keyboard
    // equivalent of the click-outside handler below.
    wrap.addEventListener("focusout", function (e) {
      if (open && !wrap.contains(e.relatedTarget)) close(false);
    });
    document.addEventListener("keydown", function (e) {
      if (open && e.key === "Escape") { e.preventDefault(); close(true); }
    });
    document.addEventListener("click", function (e) {
      // The path, not the target: a heading that was pressed is redrawn, and gone by now.
      if (open && e.composedPath().indexOf(wrap) === -1) close(false);
    });

    rebuildEfforts();
    label();
    return {
      getValue: function () { return value; },
      getSelection: getSelection,
      getEffort: function () { return effort; },
      setValue: setValue,
      setSavedSelection: setSavedSelection,
      blockedReason: blockedReason,
      reset: reset,
      close: function () { close(false); },
      isLoaded: function () { return loaded; }
    };
  }

  return {create: create, pages: pages, optionLabel: optionLabel, sameOption: sameOption};
})();
