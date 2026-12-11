package forms

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Whole-form autosave uses one wire shape for the HTMX renderer, OfflineQueueJS
// replay, and AutosaveHandler (CORE-33):
//
//	Content-Type: application/x-www-form-urlencoded  (live HTMX + offline replay)
//	  body:    every control in the form (hx-include=this) including csrf
//	  headers: X-CSRF-Token: <token>
//	           HX-Trigger / HX-Request as HTMX sends
//
//	Content-Type: application/json  (optional offline / API clients)
//	  body:    {"offline":true,"answers":{"<field>":{"value":...}}}
//	  headers: X-CSRF-Token: <token>
//	           X-Togavsu-Forms-Offline: 1
//
// The form element carries one hx-post (debounced change/input). Masked rule: an
// untouched masked control is stripped from the post (sends nothing for that
// field) and never overwrites stored ciphertext at any nesting depth; post
// ClearMaskedValue to erase. File inputs are stripped from urlencoded autosave;
// file answers are set only by the upload endpoint.
//
// OfflineQueueJS is a small script modules embed beside the HTMX form. It queues
// autosave bodies in localStorage while offline and flushes them when the
// browser is online again. TOGAVSU_FORMS_QUEUE_KEY can scope the queue per response.
const OfflineQueueJS = `(function(){
  var KEY = window.TOGAVSU_FORMS_QUEUE_KEY || "togavsu-forms-offline-queue";
  var LOCK_PREFIX = "togavsu-forms:" + KEY + ":";
  // Opaque-origin CSP sandboxes (no allow-same-origin) throw on localStorage; keep a
  // same-tab memory fallback so enqueue/flush still work on /p/ and /m/ pages.
  var mem = [];
  var shared = true;
  try { localStorage.getItem(KEY); }
  catch (e) { shared = false; }
  var sequence = 0;
  var flushing = null;
  var flushAgain = false;
  var lockDB;
  function queueId(){
    return Date.now().toString(36) + "-" + Math.random().toString(36).slice(2) + "-" + sequence++;
  }
  function load(){
    if (!shared) return mem.slice();
    try { return JSON.parse(localStorage.getItem(KEY)||"[]"); }
    catch (e) { return mem.slice(); }
  }
  function save(q){
    mem = q;
    if (!shared) return;
    try { localStorage.setItem(KEY, JSON.stringify(q)); }
    catch (e) { /* SecurityError on opaque origin leaves the memory queue intact. */ }
  }
  function openLockDB(){
    return new Promise(function(resolve, reject){
      var req = window.indexedDB.open(LOCK_PREFIX + "locks", 1);
      req.onupgradeneeded = function(){
        req.result.createObjectStore("queue");
        req.result.createObjectStore("replay");
      };
      req.onsuccess = function(){ resolve(req.result); };
      req.onerror = function(){ reject(req.error); };
    });
  }
  async function withLock(name, work){
    if (!shared) return work();
    if (navigator.locks) return navigator.locks.request(LOCK_PREFIX + name, work);
    // Web Locks require a secure context. On other pages, overlapping IndexedDB
    // read-write transactions on the same store run one at a time.
    var db = await (lockDB || (lockDB = openLockDB()));
    return new Promise(function(resolve, reject){
      var tx = db.transaction(name, "readwrite");
      var store = tx.objectStore(name);
      var pending;
      var done = false;
      tx.onabort = function(){ reject(tx.error); };
      tx.oncomplete = function(){ resolve(pending); };
      function keepAlive(){
        store.get(0).onsuccess = function(){
          if (!pending) {
            pending = Promise.resolve().then(work);
            pending.then(function(){ done = true; }, function(){ done = true; });
          }
          // The replay store stays locked across fetch. Queue updates use a separate store.
          if (!done) keepAlive();
        };
      }
      keepAlive();
    });
  }
  function csrfToken(){
    var el = document.querySelector("input[name=csrf]");
    return el && el.value ? el.value : (window.TOGAVSU_PUBLIC_CSRF || "");
  }
  function contentType(headers){
    headers = headers || {};
    return String(headers["Content-Type"] || headers["content-type"] || "application/x-www-form-urlencoded").toLowerCase();
  }
  function formIdentity(elt){
    if (!elt || !elt.getAttribute) return "";
    var id = elt.getAttribute("data-autosave-id");
    if (id) return id;
    var response = elt.getAttribute("data-response-id") || "";
    var form = elt.getAttribute("data-form-id") || elt.getAttribute("id") || "";
    return response || form ? [response, form] : "";
  }
  function wholeFormKey(item){
    if (!item.formId ||
        contentType(item.headers).split(";")[0].trim() !== "application/x-www-form-urlencoded" ||
        typeof item.body !== "string") return "";
    return JSON.stringify([item.url, item.formId]);
  }
  function replacementKey(item){
    var form = wholeFormKey(item);
    if (!form) return "";
    var params = new URLSearchParams(item.body);
    // Presence markers name controls that may have no posted value. Keep actual
    // parameter names too, since later posts can omit edits to masked controls.
    var present = params.getAll("__present").filter(Boolean);
    params.delete("__present");
    params.delete("csrf");
    var names = Array.from(new Set(params.keys())).filter(Boolean).sort();
    return JSON.stringify([form, names, Array.from(new Set(present)).sort()]);
  }
  function enqueue(url, body, headers, formId){
    var entry = {id:queueId(), url:url, body:body, headers:headers||{}, at:Date.now()};
    if (formId) entry.formId = formId;
    return withLock("queue", function(){
      var key = replacementKey(entry);
      var q = load();
      if (key) q = q.filter(function(item){ return replacementKey(item) !== key; });
      q.push(entry);
      save(q);
    });
  }
  function replayEntries(){
    var q = load();
    // Give old entries IDs before awaiting fetch and keep the last copy of each
    // identified whole-form save with the same field set.
    var migrated = false;
    var seen = new Set();
    var newest = [];
    for (var j=q.length-1;j>=0;j--){
      var entry = q[j];
      var key = replacementKey(entry);
      if (key) {
        if (seen.has(key)) { migrated = true; continue; }
        seen.add(key);
      }
      if (!entry.id) { entry.id = queueId(); migrated = true; }
      newest.push(entry);
    }
    q = newest.reverse();
    if (migrated) save(q);
    return q;
  }
  async function post(item){
    try {
      var hdrs = Object.assign({}, item.headers||{});
      if (!hdrs["Content-Type"] && !hdrs["content-type"]) {
        hdrs["Content-Type"] = "application/x-www-form-urlencoded";
      }
      var csrf = csrfToken();
      if (csrf && !hdrs["X-CSRF-Token"] && !hdrs["x-csrf-token"]) {
        hdrs["X-CSRF-Token"] = csrf;
      }
      var res = await fetch(item.url, {
        method: "POST",
        headers: hdrs,
        body: item.body,
        credentials: "include"
      });
      return res.ok;
    } catch (e) { return false; }
  }
  async function replay(){
    if (!navigator.onLine) return;
    var q = await withLock("queue", replayEntries);
    for (var i=0;i<q.length;i++){
      var item = q[i];
      var attempt = await withLock("queue", function(){
        // Another tab may have replaced this copy while a request was pending.
        // Release the queue lock as soon as the request starts.
        if (load().some(function(x){ return x.id === item.id; })) return { success: post(item) };
      });
      if (!attempt || !(await attempt.success)) continue;
      var sent = new Set([item.id]);
      var form = wholeFormKey(item);
      if (form) {
        for (var j=0;j<i;j++){
          if (wholeFormKey(q[j]) === form) sent.add(q[j].id);
        }
      }
      await withLock("queue", function(){
        // Remove older saves of the same form and keep edits queued during fetch.
        save(load().filter(function(x){ return !sent.has(x.id); }));
      });
    }
  }
  function flush(){
    if (flushing) { flushAgain = true; return flushing; }
    flushing = (async function(){
      try {
        do {
          flushAgain = false;
          await (navigator.onLine ? withLock("replay", replay) : undefined);
        } while (flushAgain);
      } finally { flushing = null; }
    })();
    return flushing;
  }
  document.addEventListener("htmx:configRequest", function(e){
    var request = e.detail;
    if (!request) return;
    var elt = request.elt;
    if (!elt || elt.tagName !== "FORM" ||
        (elt.getAttribute("data-autosave") !== "1" && !elt.getAttribute("data-autosave-id"))) return;
    var url = elt.getAttribute("hx-post");
    var params = request.parameters;
    var headers = request.headers;
    if (!url || !params) return;
    // Whole-form post: strip empty masked controls so they never overwrite sealed data;
    // strip file inputs entirely (answers come from the upload endpoint only).
    var root = elt;
    if (root && root.querySelectorAll) {
      var masked = root.querySelectorAll("[data-autosave-masked='1']");
      for (var mi=0; mi<masked.length; mi++){
        var inp = masked[mi];
        if (!inp || !inp.name) continue;
        if (inp.value == null || String(inp.value) === "") {
          delete params[inp.name];
        }
      }
      var files = root.querySelectorAll("input[type=file], input[type='file']");
      for (var fi=0; fi<files.length; fi++){
        var fin = files[fi];
        if (!fin) continue;
        if (fin.name) delete params[fin.name];
        var fkey = fin.getAttribute && fin.getAttribute("data-field-file");
        if (fkey) delete params[fkey];
      }
    }
    try {
      var csrf = csrfToken();
      if (csrf) {
        if (headers && typeof headers === "object") headers["X-CSRF-Token"] = csrf;
        if (!params.csrf) params.csrf = csrf;
      }
      var parts = [];
      Object.keys(params).forEach(function(k){
        var v = params[k];
        if (Array.isArray(v)) {
          v.forEach(function(one){ parts.push(encodeURIComponent(k)+"="+encodeURIComponent(one==null?"":one)); });
        } else {
          parts.push(encodeURIComponent(k)+"="+encodeURIComponent(v==null?"":v));
        }
      });
      // HTMX exposes this configuration again on sendError.
      request._togavsuBody = parts.join("&");
      request._togavsuCSRF = csrf;
      request._togavsuURL = url;
      request._togavsuFormId = formIdentity(elt);
    } catch (err) {}
  });
  document.addEventListener("htmx:sendError", function(e){
    var request = e.detail && e.detail.requestConfig;
    if (!request || !request._togavsuBody) return;
    var hdrs = {"Content-Type":"application/x-www-form-urlencoded","X-Togavsu-Forms-Offline":"1"};
    var csrf = request._togavsuCSRF || csrfToken();
    if (csrf) hdrs["X-CSRF-Token"] = csrf;
    return enqueue(request._togavsuURL, request._togavsuBody, hdrs, request._togavsuFormId);
  });
  window.addEventListener("online", flush);
  document.addEventListener("DOMContentLoaded", flush);
  window.TogavsuFormsOffline = {enqueue:enqueue, flush:flush, key:KEY, csrfToken:csrfToken};
})();`

// RepeatingJS wires Add/Remove for TypeRepeating groups rendered by RenderScreen.
// Row identity lives in hidden inputs named "*.__row" (RowIDKey). reindex only
// renumbers this group's [N] (data-name prefix); it never changes __row values
// or outer/inner indexes in nested repeating groups. Add mints a fresh id so
// merge can tell new rows from kept ones after remove/reorder.
const RepeatingJS = `(function(){
  function newRowId(){
    if (window.crypto && crypto.randomUUID) return crypto.randomUUID().replace(/-/g, "");
    var s = "";
    for (var i=0;i<32;i++) s += Math.floor(Math.random()*16).toString(16);
    return s;
  }
  function escapeRegExp(s){
    return String(s).replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  }
  function groupPrefix(container){
    return container.getAttribute("data-name") || container.getAttribute("data-field") || "";
  }
  function reindex(container){
    var prefix = groupPrefix(container);
    if (!prefix) return;
    var nameRe = new RegExp("^" + escapeRegExp(prefix) + "\\[\\d+\\]");
    var idStem = "f-" + prefix.replace(/\./g, "-").replace(/\[/g, "-").replace(/\]/g, "");
    var idRe = new RegExp("^" + escapeRegExp(idStem) + "-\\d+");
    function rebase(root, next, nextId){
      var nodes = root.querySelectorAll("[name], [id], [for], [data-field-file], .tv-repeating, .tv-repeat-add, .tv-repeat-remove");
      for (var j=0;j<nodes.length;j++){
        var el = nodes[j];
        var n = el.getAttribute("name");
        if (n === "__present") {
          var v = el.value || "";
          if (nameRe.test(v)) el.value = v.replace(nameRe, next);
        } else if (n && nameRe.test(n)) {
          // Keep the __row value; rewrite only this group's [N] in the name.
          el.setAttribute("name", n.replace(nameRe, next));
        }
        if (el.id && idRe.test(el.id)) el.id = el.id.replace(idRe, nextId);
        // Labels point at controls by id; keep them attached to the renamed control.
        var forId = el.getAttribute("for");
        if (forId && idRe.test(forId)) el.setAttribute("for", forId.replace(idRe, nextId));
        ["data-name", "data-field", "data-field-file"].forEach(function(attr){
          var path = el.getAttribute(attr);
          if (path && nameRe.test(path)) el.setAttribute(attr, path.replace(nameRe, next));
        });
      }
      // Template descendants live in separate fragments, including deeper templates.
      var templates = root.querySelectorAll("template.tv-repeat-template");
      for (var k=0;k<templates.length;k++) rebase(templates[k].content, next, nextId);
    }
    var rows = container.querySelectorAll(":scope > fieldset.tv-repeat-row");
    for (var i=0;i<rows.length;i++){
      rows[i].setAttribute("data-index", String(i));
      var next = prefix + "[" + i + "]";
      var nextId = idStem + "-" + i;
      rebase(rows[i], next, nextId);
    }
  }
  function assignRowId(root){
    var nodes = root.querySelectorAll ? root.querySelectorAll("[data-tv-row-id]") : [];
    for (var i=0;i<nodes.length;i++){
      if (!nodes[i].value) nodes[i].value = newRowId();
    }
  }
  document.addEventListener("click", function(ev){
    var t = ev.target;
    if (!t || !t.classList) return;
    if (t.classList.contains("tv-repeat-add")) {
      var field = t.getAttribute("data-field");
      var wrap = t.closest(".tv-repeating") || document.querySelector('.tv-repeating[data-field="'+field+'"]');
      if (!wrap) return;
      var tpl = wrap.querySelector(":scope > template.tv-repeat-template");
      if (!tpl) return;
      var node = tpl.content.cloneNode(true);
      assignRowId(node);
      wrap.insertBefore(node, t);
      reindex(wrap);
      return;
    }
    if (t.classList.contains("tv-repeat-remove")) {
      var row = t.closest("fieldset.tv-repeat-row");
      var wrap = t.closest(".tv-repeating");
      if (!row || !wrap) return;
      row.parentNode.removeChild(row);
      reindex(wrap);
    }
  });
})();`

// AutosavePatch is the decoded whole-form (or JSON) autosave body.
type AutosavePatch struct {
	// Answers is the partial answers map to merge (preferred path for HTMX and offline).
	Answers Answers `json:"answers,omitempty"`
	// Field is a single field id for explicit JSON clients (not set from HX-Trigger-Name).
	Field string `json:"field,omitempty"`
	// Value is the single-field value (used with Field only when set).
	Value any `json:"value,omitempty"`
	// Unknown marks an "I don't know" toggle for Field.
	Unknown *bool `json:"unknown,omitempty"`
	// Offline is set by OfflineQueueJS when replaying a queued save.
	Offline bool `json:"offline,omitempty"`
	// Raw is retained for older offline queue payloads; preferred path uses Answers.
	Raw any `json:"raw,omitempty"`

	// form, when set by AutosaveHandlerForm, drives ParseFormAnswers and masked preserve.
	form Form
}

// Apply merges the patch into dst using the one autosave shape:
// Answers merge first (with masked preserve when form is set); Field overwrites only
// when Value or Unknown is explicitly set.
func (p AutosavePatch) Apply(dst *Answers) {
	if len(p.Answers) > 0 {
		if len(maskedFieldIDs(p.form)) > 0 || len(p.form.Tracks) > 0 {
			*dst = MergeFormSubmit(*dst, p.Answers, p.form)
		} else {
			dst.Merge(p.Answers)
		}
	}
	if p.Field == "" {
		return
	}
	// No explicit value/unknown: ignore Field (covers HX-Trigger-Name leftovers and
	// offline replays that only carry answers).
	if p.Unknown == nil && p.Value == nil {
		return
	}
	if p.Unknown != nil && *p.Unknown {
		dst.Set(p.Field, Answer{Unknown: true})
		return
	}
	if p.Unknown != nil && !*p.Unknown && p.Value == nil {
		cur := dst.Get(p.Field)
		cur.Unknown = false
		dst.Set(p.Field, cur)
		return
	}
	if maskedFieldIDs(p.form)[p.Field] {
		s, _ := p.Value.(string)
		if s == "" {
			cur := dst.Get(p.Field)
			if p.Unknown != nil && !*p.Unknown {
				cur.Unknown = false
			}
			dst.Set(p.Field, cur)
			return
		}
		if s == ClearMaskedValue {
			dst.Set(p.Field, Answer{Value: ""})
			return
		}
	}
	dst.Set(p.Field, Answer{Value: p.Value})
}

// DecodeAutosave reads a JSON AutosavePatch from r. Body is limited to maxBytes
// (1 MiB when maxBytes <= 0).
func DecodeAutosave(r io.Reader, maxBytes int64) (AutosavePatch, error) {
	if maxBytes <= 0 {
		maxBytes = 1 << 20
	}
	dec := json.NewDecoder(io.LimitReader(r, maxBytes))
	dec.UseNumber()
	var p AutosavePatch
	if err := dec.Decode(&p); err != nil {
		return AutosavePatch{}, err
	}
	return p, nil
}

// AutosaveFunc loads current answers, applies a patch, and persists them.
// The module owns storage; this only shapes the HTTP dance.
type AutosaveFunc func(r *http.Request, patch AutosavePatch) (Answers, error)

// AutosaveHandler returns an http.Handler that decodes the whole-form autosave shape
// (JSON or application/x-www-form-urlencoded), calls save, and answers 204 (or 200 with
// the merged answers when ?echo=1). Origin: null gets CORS so HTMX from sandboxed /p/
// and /m/ pages can complete. Prefer AutosaveHandlerForm when the form definition is known
// (required for typed ParseFormAnswers and masked empty-preserve).
func AutosaveHandler(save AutosaveFunc) http.Handler {
	return AutosaveHandlerForm(Form{}, save)
}

// AutosaveHandlerForm is AutosaveHandler with a form definition so POSTs are parsed
// by field type and empty masked posts keep stored ciphertext (MergeFormSubmit).
func AutosaveHandlerForm(form Form, save AutosaveFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		applyFormsOpaqueCORS(w, r)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method != http.MethodPost && r.Method != http.MethodPut && r.Method != http.MethodPatch {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		patch, err := decodeAutosaveRequest(r, form)
		if err != nil {
			http.Error(w, "invalid autosave body", http.StatusBadRequest)
			return
		}
		patch.form = form
		answers, err := save(r, patch)
		if err != nil {
			http.Error(w, "save failed", http.StatusBadRequest)
			return
		}
		if strings.Contains(r.URL.RawQuery, "echo=1") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(answers)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

func applyFormsOpaqueCORS(w http.ResponseWriter, r *http.Request) {
	if !strings.EqualFold(strings.TrimSpace(r.Header.Get("Origin")), "null") {
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", "null")
	w.Header().Set("Access-Control-Allow-Credentials", "true")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-CSRF-Token, HX-Request, HX-Current-URL, HX-Trigger, HX-Trigger-Name, HX-Target, HX-Prompt, X-Togavsu-Forms-Offline")
	w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, POST, PUT, PATCH, OPTIONS")
	w.Header().Add("Vary", "Origin")
}

func decodeAutosaveRequest(r *http.Request, form Form) (AutosavePatch, error) {
	ct := r.Header.Get("Content-Type")
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return AutosavePatch{}, err
	}
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return AutosavePatch{}, io.ErrUnexpectedEOF
	}
	if strings.Contains(ct, "application/json") || (!strings.Contains(ct, "application/x-www-form-urlencoded") && !strings.Contains(ct, "multipart/form-data") && trimmed[0] == '{') {
		p, err := DecodeAutosave(strings.NewReader(trimmed), 0)
		if err != nil {
			return AutosavePatch{}, err
		}
		if r.Header.Get("X-Togavsu-Forms-Offline") == "1" {
			p.Offline = true
		}
		return p, nil
	}
	vals, err := url.ParseQuery(trimmed)
	if err != nil {
		return AutosavePatch{}, err
	}
	return patchFromForm(r, form, vals), nil
}

// patchFromForm builds the one autosave shape from an HTMX whole-form POST.
func patchFromForm(r *http.Request, form Form, values url.Values) AutosavePatch {
	return AutosavePatch{
		Answers: ParseFormAnswers(form, values),
		Offline: r.Header.Get("X-Togavsu-Forms-Offline") == "1",
	}
}
