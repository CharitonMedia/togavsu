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
  var ENTRY_PREFIX = "togavsu-forms:entry:" + JSON.stringify(KEY) + ":";
  // Opaque-origin CSP sandboxes (no allow-same-origin) throw on localStorage; keep a
  // same-tab memory fallback so enqueue/flush still work on /p/ and /m/ pages.
  var mem = new Map();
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
  function legacyEntries(){
    if (!shared) return [];
    try {
      var entries = JSON.parse(localStorage.getItem(KEY)||"[]");
      return Array.isArray(entries) ? entries.filter(function(item){ return item && typeof item === "object"; }) : [];
    }
    catch (e) { return []; }
  }
  function saveLegacy(entries){
    try { localStorage.setItem(KEY, JSON.stringify(entries)); }
    catch (e) { /* Keep the original entries for retry. */ }
  }
  function load(){
    var q = legacyEntries().concat(Array.from(mem.values()));
    if (shared) {
      try {
        for (var i=0;i<localStorage.length;i++){
          var key = localStorage.key(i);
          if (!key || !key.startsWith(ENTRY_PREFIX)) continue;
          try {
            var item = JSON.parse(localStorage.getItem(key));
            if (item && item.id) q.push(item);
          } catch (e) { /* Continue past an unreadable entry. */ }
        }
      } catch (e) { /* Local storage can become unavailable after the page loads. */ }
    }
    return q.sort(function(a,b){ return (a.at || 0) - (b.at || 0); });
  }
  function storeEntry(entry){
    // Separate keys let two tabs append even without a lock.
    if (shared) {
      try { localStorage.setItem(ENTRY_PREFIX + entry.id, JSON.stringify(entry)); return true; }
      catch (e) { /* Keep this save in the tab if the write fails. */ }
    }
    mem.set(entry.id, entry);
    return !shared;
  }
  function hasEntry(id){
    if (mem.has(id)) return true;
    if (!shared) return false;
    try { if (localStorage.getItem(ENTRY_PREFIX + id)) return true; }
    catch (e) { return false; }
    return legacyEntries().some(function(item){ return item.id === id; });
  }
  function removeEntries(ids){
    if (!ids.size) return;
    ids.forEach(function(id){
      mem.delete(id);
      if (shared) {
        try { localStorage.removeItem(ENTRY_PREFIX + id); }
        catch (e) { /* The save can be retried. */ }
      }
    });
    var legacy = legacyEntries();
    var keep = legacy.filter(function(item){ return !ids.has(item.id); });
    if (keep.length !== legacy.length) saveLegacy(keep);
  }
  function openLockDB(){
    return new Promise(function(resolve, reject){
      var req = window.indexedDB.open(LOCK_PREFIX + "locks", 1);
      var blocked = false;
      req.onupgradeneeded = function(){
        req.result.createObjectStore("queue");
        req.result.createObjectStore("replay");
      };
      req.onsuccess = function(){
        var db = req.result;
        if (blocked) { db.close(); return; }
        db.onversionchange = function(){ db.close(); };
        resolve(db);
      };
      req.onerror = function(){ reject(req.error); };
      req.onblocked = function(){
        blocked = true;
        reject(new Error("Autosave lock database is blocked"));
      };
    });
  }
  function withDBLock(db, name, work){
    // Web Locks require a secure context. On other pages, overlapping IndexedDB
    // read-write transactions on the same store run one at a time.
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
            pending = work();
            pending.then(function(){ done = true; }, function(){ done = true; });
          }
          // The replay store stays locked across fetch. Queue updates use a separate store.
          if (!done) keepAlive();
        };
      }
      keepAlive();
    });
  }
  async function withLock(name, work){
    if (!shared) return work(true);
    var pending;
    function run(){
      pending = Promise.resolve().then(function(){ return work(true); });
      return pending;
    }
    try {
      if (navigator.locks) return await navigator.locks.request(LOCK_PREFIX + name, run);
    } catch (e) {
      if (pending) return pending;
    }
    var opening = lockDB;
    try {
      if (window.indexedDB) {
        opening = lockDB || (lockDB = openLockDB());
        return await withDBLock(await opening, name, run);
      }
    } catch (e) {
      if (lockDB === opening) lockDB = null;
      if (pending) return pending;
    }
    // Separate storage keys keep appends safe when neither lock backend is available.
    return work(false);
  }
  function csrfToken(){
    var el = document.querySelector("input[name=csrf]");
    return el && el.value ? el.value : (window.TOGAVSU_PUBLIC_CSRF || "");
  }
  function contentType(headers){
    headers = headers || {};
    var key = Object.keys(headers).find(function(name){ return name.toLowerCase() === "content-type"; });
    return key ? String(headers[key]).toLowerCase() : "application/x-www-form-urlencoded";
  }
  function formIdentity(elt, params){
    var id = elt.getAttribute("data-autosave-id");
    if (id) return id;
    var posted = params.response_id;
    if (Array.isArray(posted)) posted = posted.length === 1 ? posted[0] : "";
    var response = elt.getAttribute("data-response-id") || posted;
    var form = elt.getAttribute("data-form-id") || elt.getAttribute("id") || "";
    return typeof response === "string" && response ? [response, form] : "";
  }
  function formKey(item){
    var id = item.formId;
    // Older queues could store ["", form] when only a DOM id was available.
    if (!(typeof id === "string" ? id : Array.isArray(id) && id[0])) return "";
    return JSON.stringify([item.url, id]);
  }
  function isWholeForm(item){
    return typeof item.body === "string" &&
      contentType(item.headers).split(";")[0].trim() === "application/x-www-form-urlencoded";
  }
  function postedFields(item){
    var params = new URLSearchParams(item.body);
    var present = new Set(params.getAll("__present").filter(Boolean));
    params.delete("__present");
    params.delete("csrf");
    return {params:params, present:present, names:Array.from(new Set(params.keys())).filter(Boolean)};
  }
  function replacementKey(item){
    var form = formKey(item);
    if (!form || !isWholeForm(item)) return "";
    var fields = postedFields(item);
    return JSON.stringify([form, fields.names.sort(), Array.from(fields.present).sort()]);
  }
  function covers(newer, older){
    var next = postedFields(newer);
    var prev = postedFields(older);
    function last(params, name){
      var values = params.getAll(name);
      return values[values.length-1];
    }
    function matches(name, marker){
      for (var part of name.matchAll(/\[\d+\]\./g)) {
        var group = name.slice(0, part.index);
        var row = name.slice(0, part.index + part[0].length) + "__row";
        // An empty repeating group explicitly removes all its rows. Otherwise a
        // field at the same index covers the old one only on the same row.
        if (next.present.has(group) && !next.names.some(function(key){ return key.startsWith(group + "["); })) return true;
        var rowId = last(prev.params, row);
        if (!rowId || last(next.params, row) !== rowId) return false;
      }
      if (marker) return next.present.has(name) || next.params.has(name);
      // A marker alone, or a blank value, may leave a masked answer untouched.
      return next.params.has(name) && (!last(prev.params, name) || last(next.params, name));
    }
    return prev.names.every(function(name){ return matches(name, false); }) &&
      Array.from(prev.present).every(function(name){ return matches(name, true); });
  }
  function enqueue(url, body, headers, formId){
    var entry = {id:queueId(), url:url, body:body, headers:headers||{}, at:Date.now()};
    if (formId) entry.formId = formId;
    return withLock("queue", function(locked){
      var q = load();
      if (q.length) entry.at = Math.max(entry.at, (q[q.length-1].at || 0) + 1);
      if (!storeEntry(entry) || !locked) return;
      var key = replacementKey(entry);
      if (key) removeEntries(new Set(q.filter(function(item){
        return item.id && replacementKey(item) === key && covers(entry, item);
      }).map(function(item){ return item.id; })));
    });
  }
  function replayEntries(locked){
    // Give entries from the old queue array IDs before awaiting fetch.
    var legacy = legacyEntries();
    var migrated = false;
    legacy.forEach(function(item){
      if (!item.id) { item.id = queueId(); migrated = true; }
    });
    if (migrated) saveLegacy(legacy);
    var q = load().filter(function(item){ return item.id; });
    if (!locked) return q;
    var latest = new Map();
    var dropped = new Set();
    for (var j=q.length-1;j>=0;j--){
      var entry = q[j];
      var key = replacementKey(entry);
      if (key) {
        if (latest.has(key)) {
          if (covers(latest.get(key), entry)) dropped.add(entry.id);
        } else if (!shared || !mem.has(entry.id)) latest.set(key, entry);
      }
    }
    removeEntries(dropped);
    return q.filter(function(item){ return !dropped.has(item.id); });
  }
  async function post(item){
    try {
      var hdrs = Object.assign({}, item.headers||{});
      if (!Object.keys(hdrs).some(function(name){ return name.toLowerCase() === "content-type"; })) {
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
        if (hasEntry(item.id)) return { success: post(item) };
      });
      if (!attempt || !(await attempt.success)) continue;
      await withLock("queue", function(){
        var sent = new Set();
        var form = formKey(item);
        var wholeForm = isWholeForm(item);
        var retry = false;
        for (var j=0;form && j<i;j++){
          var earlier = q[j];
          if (formKey(earlier) !== form || !hasEntry(earlier.id)) continue;
          if (wholeForm && isWholeForm(earlier) && covers(item, earlier)) sent.add(earlier.id);
          else retry = true;
        }
        // Replay the newer values again after a failed earlier edit to the same
        // form so that retrying the earlier body cannot leave stale values behind.
        if (!retry) sent.add(item.id);
        removeEntries(sent);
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
      request._togavsuFormId = formIdentity(elt, params);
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
