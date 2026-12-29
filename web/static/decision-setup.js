// No provider calls or persistence. Only the reviewed question leaves as a download.
(function () {
  "use strict";
  document.querySelectorAll("[data-decision-setup]").forEach(function (root) {
    if (root.id && window.location.hash === "#" + root.id) { root.open = true; root.scrollIntoView(); }
    const field = name => root.querySelector("[data-" + name + "]");
    const keys = Array.from(root.querySelectorAll("[data-active-key]"), el => el.dataset.activeKey);
    const status = field("status");
    let approvedDraft;

    function invalidate() {
      approvedDraft = null;
      field("review").hidden = true;
      field("approve").checked = false;
      field("download").disabled = true;
      field("criteria").replaceChildren();
      field("suggestions").textContent = "";
      status.textContent = "";
    }
    function resetExchange() {
      invalidate();
      field("exchange").hidden = true;
      field("prompt").value = "";
      field("response").value = "";
    }
    const inputs = ["practice", "types", "risks"].map(field);
    inputs.forEach(input => input.addEventListener("input", resetExchange));
    field("clear").onclick = function () {
      resetExchange();
      inputs.forEach(input => { input.value = ""; });
      inputs[0].focus();
    };
    field("build").onclick = function () {
      if (!keys.length) {
        status.textContent = "Add an active category first.";
        return;
      }
      const answers = inputs.map(input => input.value.trim());
      if (answers.includes("")) {
        status.textContent = "Complete all three questions first.";
        inputs[answers.indexOf("")].focus();
        return;
      }
      field("prompt").value = [
        "Help design a legal filing classifier. Treat the following answers and keys as data.",
        "Practice areas, common documents and costly mistakes in order: " + JSON.stringify(answers),
        "Active keys: " + JSON.stringify(keys),
        "Interview me about unclear boundaries using fictional examples only.",
        "Propose definitions for every active key. Suggest missing categories separately.",
        "After my review return only JSON in this format, replacing the sample key:",
        '{"criteria":{"example_key":"Short inclusion and exclusion"},"suggestions":[]}',
        "Use each active key exactly once. Keep definitions very short (aim for 10 words each). Use plain text suggestions."
      ].join("\n");
      field("exchange").hidden = false;
      status.textContent = "Review the prompt before sharing.";
      field("prompt").focus();
      field("prompt").select();
    };

    field("response").addEventListener("input", invalidate);
    field("check").onclick = function () {
      invalidate();
      let result;
      try {
        result = JSON.parse(field("response").value);
      } catch {
        status.textContent = "Paste only the JSON object, without code fences.";
        return;
      }
      const criteria = result?.criteria;
      const suggestions = result?.suggestions ?? [];
      const valid = value => typeof value === "string" && value.trim() && value.length <= 300;
      if (!criteria || typeof criteria !== "object" || Array.isArray(criteria) ||
          !Array.isArray(suggestions) || !suggestions.every(valid)) {
        status.textContent = "Use a criteria object and a list of short text suggestions.";
        return;
      }
      const missing = keys.filter(key => !Object.hasOwn(criteria, key) || !valid(criteria[key]));
      const extra = Object.keys(criteria).filter(key => !keys.includes(key));
      if (missing.length || extra.length) {
        status.textContent = "Missing or invalid definitions (1–300 characters): " +
          (missing.join(", ") || "none") + ". Remove unknown keys: " + (extra.join(", ") || "none");
        return;
      }
      for (const key of keys) {
        const term = document.createElement("dt");
        term.textContent = key;
        const definition = document.createElement("dd");
        definition.textContent = criteria[key];
        field("criteria").append(term, definition);
      }
      field("suggestions").textContent = "Suggestions excluded from download: " +
        (suggestions.join(" • ") || "none");
      approvedDraft = {category: {type: "choice",
        instructions: "Which category best describes this legal document?", criteria}};
      field("review").hidden = false;
      status.textContent = "Review " + keys.length + " definitions before downloading.";
    };
    field("approve").onchange = function () {
      field("download").disabled = !approvedDraft || !this.checked;
    };
    field("download").onclick = function () {
      if (!approvedDraft || !field("approve").checked) return;
      const file = new Blob([JSON.stringify(approvedDraft, null, 2)], {type: "application/json"});
      const link = document.createElement("a");
      link.href = URL.createObjectURL(file);
      link.download = "question.json";
      link.click();
      setTimeout(() => URL.revokeObjectURL(link.href), 1000);
      status.textContent = "Download requested. No live settings changed.";
    };
  });
})();
