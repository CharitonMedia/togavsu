// PasuPicker: the compact Model·Effort picker shared by Pasu surfaces
// (PASU-06 chat today; PASU-08/#364 reuses this component).
//
//   var picker = window.PasuPicker.create({
//     mount: element,             // container the control renders into
//     label: "Model",             // accessible name for the trigger
//     load: function () {...},    // async () => options; called on every open
//     value: null,                // initial selection object or null
//     onChange: function (option) {...}
//   });
//   picker.getValue()  // current selection object or null
//   picker.setValue(o) // programmatic selection (no onChange)
//   picker.reset()      // clear the selection
//
// Spec rules baked in (PASU-06):
// - The list is fetched when the picker opens ("refresh on open"); the
//   component never polls and never calls a provider.
// - Browsing or filtering the list never changes the current selection.
// - Escape closes the list and restores focus to the trigger; Enter or Space
//   selects; ArrowUp/ArrowDown/Home/End move the active option.
// - Loading, empty and unavailable states are labeled for assistive tech.
window.PasuPicker = (function () {
  "use strict";
  var seq = 0;

  function optionLabel(option) {
    var parts = [];
    if (option.provider) parts.push(option.provider);
    parts.push(option.model);
    if (option.availability === "ModelUnavailable") parts.push("unavailable");
    return parts.join(" · ");
  }

  // The same connection+model pair is the same choice, even when the option
  // object came from a saved draft rather than the loaded list.
  function sameOption(a, b) {
    return !!a && !!b && a.connection_id === b.connection_id && a.model === b.model;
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
    triggerText.textContent = "Choose model…";
    trigger.appendChild(triggerText);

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
    wrap.appendChild(popup);
    opts.mount.appendChild(wrap);

    var value = opts.value || null;
    var options = [];
    var open = false;
    var active = -1;
    var loaded = false;

    function label() {
      triggerText.textContent = value ? optionLabel(value) : "Choose model…";
    }

    function emitChange(option) {
      value = option;
      label();
      close(true);
      if (opts.onChange) opts.onChange(option);
    }

    function setActive(next) {
      var items = list.querySelectorAll('[role="option"]');
      if (!items.length) return;
      if (active >= 0 && items[active]) items[active].classList.remove("is-active");
      active = (next + items.length) % items.length;
      var el = items[active];
      el.classList.add("is-active");
      list.setAttribute("aria-activedescendant", el.id);
      el.scrollIntoView({block: "nearest"});
    }

    function visibleOptions() {
      var q = filter.value.trim().toLowerCase();
      if (!q) return options;
      return options.filter(function (o) {
        return optionLabel(o).toLowerCase().indexOf(q) !== -1 ||
          String(o.connection_id).toLowerCase().indexOf(q) !== -1;
      });
    }

    function renderList() {
      list.replaceChildren();
      var shown = visibleOptions();
      if (!shown.length) {
        status.textContent = options.length ? "No model matches that filter." : "";
        return;
      }
      shown.forEach(function (o, i) {
        var el = document.createElement("li");
        el.id = id + "-opt-" + i;
        el.setAttribute("role", "option");
        el.setAttribute("aria-selected", String(sameOption(o, value)));
        el.textContent = optionLabel(o);
        el.addEventListener("click", function () { emitChange(o); });
        list.appendChild(el);
      });
      active = -1;
      list.removeAttribute("aria-activedescendant");
    }

    function render() {
      status.textContent = "Loading approved models…";
      retry.hidden = true;
      list.replaceChildren();
      Promise.resolve()
        .then(function () { return opts.load(); })
        .then(function (next) {
          options = next || [];
          loaded = true;
          status.textContent = options.length ? "" : "No approved models are available for this workspace yet.";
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
      render();
    }

    function close(refocus) {
      if (!open) return;
      open = false;
      popup.hidden = true;
      trigger.setAttribute("aria-expanded", "false");
      if (refocus) trigger.focus();
    }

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
      case "Tab": close(false); break;
      }
    });
    document.addEventListener("keydown", function (e) {
      if (open && e.key === "Escape") { e.preventDefault(); close(true); }
    });
    document.addEventListener("click", function (e) {
      if (open && !wrap.contains(e.target)) close(false);
    });

    label();
    return {
      getValue: function () { return value; },
      setValue: function (o) { value = o; label(); },
      reset: function () { value = null; label(); },
      close: function () { close(false); },
      isLoaded: function () { return loaded; }
    };
  }

  return {create: create, optionLabel: optionLabel};
})();
