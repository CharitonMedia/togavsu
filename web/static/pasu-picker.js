// PasuPicker: the compact Model·Effort picker shared by Pasu surfaces
// (PASU-06 chat today; PASU-07/#364 bot headers reuse this component).
//
//   var picker = window.PasuPicker.create({
//     mount: element,              // container the control renders into
//     label: "Model",              // accessible name for the trigger
//     load: function () {...},     // async () => options; called on every open
//     value: null,                 // initial selection object or null
//     onChange: function (sel) {}, // fired on explicit model or effort change
//     onRefresh: function (sel) {} // fired after open-time catalog refresh reconciles state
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
// - The provider rail offers one toggle chip per provider in the loaded
//   options; provider browsing combines with the search and never changes
//   the current selection.
// - Effort is an independent control showing only provider-advertised efforts
//   ("Auto" only if advertised) plus any unavailable saved effort so it is
//   never silently substituted.
// - Escape closes the list and restores focus to the trigger; Enter selects;
//   ArrowUp/ArrowDown/Home/End move the active option.
// - Loading, empty and unavailable states are labeled for assistive tech.
window.PasuPicker = (function () {
  "use strict";
  var seq = 0;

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
    triggerText.textContent = opts.empty || "Choose model…";
    trigger.appendChild(triggerText);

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

    var filterLabel = document.createElement("label");
    filterLabel.className = "pasu-picker-filter-label";
    filterLabel.textContent = "Filter models";
    var filter = document.createElement("input");
    filter.type = "search";
    filter.className = "pasu-picker-filter";
    filter.id = id + "-filter";
    filter.setAttribute("aria-controls", id + "-list");
    filterLabel.appendChild(filter);
    popup.appendChild(filterLabel);

    // The provider rail (P06-03): one toggle chip per provider offered by the
    // loaded options. Toggled providers combine with the search text.
    var rail = document.createElement("div");
    rail.className = "pasu-picker-rail";
    rail.setAttribute("role", "group");
    rail.setAttribute("aria-label", "Filter by provider");
    rail.hidden = true;
    popup.appendChild(rail);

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
    var providerChoices = [];
    var activeProviders = [];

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

    function rebuildRail() {
      rail.replaceChildren();
      var seen = {};
      providerChoices = [];
      options.forEach(function (o) {
        var p = groupLabel(o);
        if (p && !seen[p]) {
          seen[p] = true;
          providerChoices.push(p);
        }
      });
      providerChoices.sort();
      // Toggles for providers the reload no longer offers drop out.
      activeProviders = activeProviders.filter(function (p) { return seen[p]; });
      rail.hidden = providerChoices.length === 0;
      providerChoices.forEach(function (p) {
        var chip = document.createElement("button");
        chip.type = "button";
        chip.className = "pasu-picker-chip";
        chip.textContent = p;
        chip.setAttribute("aria-pressed", String(activeProviders.indexOf(p) !== -1));
        chip.addEventListener("click", function () {
          var i = activeProviders.indexOf(p);
          if (i === -1) activeProviders.push(p);
          else activeProviders.splice(i, 1);
          chip.setAttribute("aria-pressed", String(activeProviders.indexOf(p) !== -1));
          renderList();
        });
        rail.appendChild(chip);
      });
    }

    function label() {
      if (!value) {
        triggerText.textContent = opts.empty || "Choose model…";
        return;
      }
      var text = optionLabel(value, options);
      if (missingModel && text.indexOf("unavailable") === -1) {
        text += " · unavailable";
      }
      if (effort) {
        text += " · " + effortLabel(effort) + (missingEffort ? " (unavailable)" : "");
      }
      triggerText.textContent = text;
    }

    function emitChange(option) {
      value = option;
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
      options = next || [];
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
      rebuildRail();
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

    function visibleOptions() {
      var q = filter.value.trim().toLowerCase();
      // The rail and the search combine: an option shows only when it passes
      // both. No toggled provider means no rail filter.
      return options.filter(function (o) {
        if (activeProviders.length && activeProviders.indexOf(groupLabel(o)) === -1) return false;
        if (!q) return true;
        return optionLabel(o, options).toLowerCase().indexOf(q) !== -1 ||
          String(o.model).toLowerCase().indexOf(q) !== -1 ||
          String(o.connection_id).toLowerCase().indexOf(q) !== -1;
      });
    }

    function renderList() {
      list.replaceChildren();
      var shown = visibleOptions();
      if (!shown.length) {
        // Only a filter can empty a non-empty catalog. An empty catalog
        // keeps render()'s announcement: the empty state must survive
        // until the list is loaded again.
        if (options.length) status.textContent = "No model matches that filter.";
        return;
      }
      shown.forEach(function (o, i) {
        var el = document.createElement("li");
        el.id = id + "-opt-" + i;
        el.setAttribute("role", "option");
        el.setAttribute("aria-selected", String(!missingModel && sameOption(o, value)));
        el.textContent = optionLabel(o, options);
        // Keep the search input focused until a pointer click selects the option.
        el.addEventListener("mousedown", function (e) { e.preventDefault(); });
        el.addEventListener("click", function () { emitChange(o); });
        list.appendChild(el);
      });
      active = -1;
      filter.removeAttribute("aria-activedescendant");
    }

    function render() {
      status.textContent = opts.loading || "Loading approved models…";
      retry.hidden = true;
      list.replaceChildren();
      Promise.resolve()
        .then(function () { return opts.load(); })
        .then(function (next) {
          reconcileLoaded(next);
          status.textContent = options.length ? "" : (opts.none || "No approved models are available for this workspace yet.");
          renderList();
          if (options.length) filter.focus();
        })
        .catch(function (e) {
          loaded = false;
          status.textContent = "The model list is unavailable. " + ((e && e.message) || "");
          retry.hidden = false;
        });
    }

    function openList() {
      if (open) return;
      open = true;
      popup.hidden = false;
      trigger.setAttribute("aria-expanded", "true");
      filter.value = "";
      activeProviders = [];
      render();
    }

    function close(refocus) {
      if (!open) return;
      open = false;
      popup.hidden = true;
      trigger.setAttribute("aria-expanded", "false");
      if (refocus) trigger.focus();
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
        var shown = visibleOptions();
        if (active >= 0 && shown[active]) emitChange(shown[active]);
        break;
      }
      case "Escape": e.preventDefault(); close(true); break;
      }
    });
    // Tab moves through the popup's own controls (filter, provider chips,
    // retry); closing on Tab in the filter would strand keyboard users before
    // the provider buttons. The popup closes when focus leaves it entirely —
    // the keyboard equivalent of the click-outside handler below.
    wrap.addEventListener("focusout", function (e) {
      if (open && !wrap.contains(e.relatedTarget)) close(false);
    });
    document.addEventListener("keydown", function (e) {
      if (open && e.key === "Escape") { e.preventDefault(); close(true); }
    });
    document.addEventListener("click", function (e) {
      if (open && !wrap.contains(e.target)) close(false);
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

  return {create: create, optionLabel: optionLabel, sameOption: sameOption};
})();
