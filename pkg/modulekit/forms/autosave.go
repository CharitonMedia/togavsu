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
// OfflineQueueJS sends live HTMX autosaves and queued retries in order per storage
// key. It keeps failed, offline, and waiting saves in localStorage when available.
// Non-retryable replay rejections are available through heldDrafts().
const OfflineQueueJS = `(function(){
  var KEY = window.TOGAVSU_FORMS_QUEUE_KEY || "togavsu-forms-offline-queue";
  if (window.TogavsuFormsOffline) return;
  var LOCK_PREFIX = "togavsu-forms:" + KEY + ":";
  var ENTRY_PREFIX = "togavsu-forms:entry:" + JSON.stringify(KEY) + ":";
  var POSITION_KEY = LOCK_PREFIX + "position";
  var LIVE_KEY = LOCK_PREFIX + "live";
  var LEGACY = Symbol();
  var LEGACY_ORDER = Symbol();
  // Sandboxed pages without storage keep drafts in this tab.
  var mem = new Map();
  var shared = true;
  try { localStorage.getItem(KEY); }
  catch (e) { shared = false; }
  var sequence = 0;
  var lastAt = 0;
  var liveAt = 0;
  var finished;
  var databases = {};
  var writing = Promise.resolve();
  var sending = Promise.resolve();
  var flushing;
  var flushAgain = false;
  function queueId(){
    return Date.now().toString(36) + "-" + Math.random().toString(36).slice(2) + "-" + sequence++;
  }
  function legacyEntries(){
    if (!shared) return [];
    var raw = localStorage.getItem(KEY);
    try {
      var entries = JSON.parse(raw || "[]");
      if (!Array.isArray(entries)) return [];
      return entries.filter(function(item){ return item && typeof item === "object"; }).map(function(item, index){
        var original = Object.assign({}, item);
        delete original.id;
        item[LEGACY] = JSON.stringify(original);
        item[LEGACY_ORDER] = index - entries.length;
        return item;
      });
    } catch (e) { return []; }
  }
  function load(){
    var q = legacyEntries().concat(Array.from(mem.values()));
    if (shared) {
      for (var i=0;i<localStorage.length;i++){
        var key = localStorage.key(i);
        if (!key || !key.startsWith(ENTRY_PREFIX)) continue;
        var raw = localStorage.getItem(key);
        try {
          var item = JSON.parse(raw);
          if (item && item.id) q.push(item);
        } catch (e) { /* Continue past an invalid entry. */ }
      }
    }
    return q.sort(function(a,b){
      return (a.at || 0) - (b.at || 0) || (a[LEGACY_ORDER] || 0) - (b[LEGACY_ORDER] || 0) ||
        (a.order || 0) - (b.order || 0) || String(a.id || "").localeCompare(String(b.id || ""));
    });
  }
  function storeEntry(entry){
    if (shared) {
      try { localStorage.setItem(ENTRY_PREFIX + entry.id, JSON.stringify(entry)); return; }
      catch (e) { /* Keep this save in the tab if the write fails. */ }
    }
    mem.set(entry.id, entry);
  }
  function finishEntry(){
    if (!finished) return;
    var item = finished.item;
    var status = finished.status;
    var form = finished.form;
    var held = status && Object.assign({}, item, {heldStatus:status});
    if (mem.has(item.id)) {
      if (status) mem.set(item.id, held);
      else mem.delete(item.id);
    } else if (item[LEGACY]) {
      var entries = legacyEntries();
      var i = entries.findIndex(function(old){
        return !old.heldStatus && (item.id ? old.id === item.id : old[LEGACY] === item[LEGACY]);
      });
      if (i >= 0) {
        if (status) entries[i] = held;
        else entries.splice(i, 1);
        localStorage.setItem(KEY, JSON.stringify(entries));
      }
    } else {
      var key = ENTRY_PREFIX + item.id;
      if (status) {
        var current = localStorage.getItem(key);
        if (current && current !== "null") localStorage.setItem(key, JSON.stringify(held));
      }
      else {
        try { localStorage.removeItem(key); }
        catch (e) { localStorage.setItem(key, "null"); }
      }
    }
    finished = null;
    if (status) Promise.resolve().then(function(){ notifyFailure(form, status); });
  }
  function readQueue(migrate){
    try {
      // A failed cleanup must be retried before sending anything newer.
      finishEntry();
      if (migrate && shared) {
        var legacy = legacyEntries();
        var unstamped = legacy.filter(function(item){ return !item.id && !item.heldStatus; });
        if (unstamped.length) {
          unstamped.forEach(function(item){
            item.id = queueId();
            item.heldStatus = null;
          });
          try { localStorage.setItem(KEY, JSON.stringify(legacy)); }
          catch (e) { /* At quota, match old entries by their original contents. */ }
        }
      }
      return load().filter(function(item){ return !item.heldStatus; });
    } catch (e) { return null; }
  }
  function position(entry, q){
    // Reserve a position even for a live body, in case it fails after another tab queues a save.
    var tail = q && q.length ? q[q.length-1].at || 0 : 0;
    try {
      if (shared) tail = Math.max(tail, Number(localStorage.getItem(POSITION_KEY)) || 0);
    } catch (e) {}
    entry.at = lastAt = Math.max(entry.at, Math.floor(Math.max(lastAt, tail)) + 1);
    try { if (shared) localStorage.setItem(POSITION_KEY, String(lastAt)); }
    catch (e) {}
  }
  function openLockDB(name){
    if (!shared || !window.indexedDB) return Promise.resolve(null);
    if (!databases[name]) {
      databases[name] = new Promise(function(resolve, reject){
        var req = window.indexedDB.open(LOCK_PREFIX + name, 1);
        var blocked = false;
        req.onupgradeneeded = function(){
          req.result.createObjectStore("queue");
          req.result.createObjectStore("replay");
        };
        req.onsuccess = function(){
          var db = req.result;
          if (blocked) { db.close(); return; }
          db.onversionchange = function(){ db.close(); delete databases[name]; };
          resolve(db);
        };
        req.onerror = function(){ reject(req.error); };
        req.onblocked = function(){ blocked = true; reject(req.error); };
      }).catch(function(){
        delete databases[name];
        return null;
      });
    }
    return databases[name];
  }
  function withDBLock(db, name, work){
    var pending;
    return new Promise(function(resolve, reject){
      var tx = db.transaction(name, "readwrite");
      var store = tx.objectStore(name);
      var done = false;
      tx.onabort = function(){ reject(tx.error); };
      tx.oncomplete = function(){ resolve(pending); };
      function keepAlive(){
        store.get(0).onsuccess = function(){
          if (!pending) {
            pending = Promise.resolve().then(work);
            pending.then(function(){ done = true; }, function(){ done = true; });
          }
          if (!done) keepAlive();
        };
      }
      keepAlive();
    }).catch(function(e){
      // A lock error before starting permits fallback. Never repeat started work.
      if (pending) return pending;
      throw e;
    });
  }
  async function withWebLock(name, work){
    var pending;
    try {
      if (shared && navigator.locks) {
        return await navigator.locks.request(LOCK_PREFIX + name, function(){
          pending = Promise.resolve().then(work);
          return pending;
        });
      }
    } catch (e) {
      if (pending) return pending;
    }
    return work();
  }
  function withFallback(db, name, work){
    if (!db) return work();
    var started = false;
    return withDBLock(db, name, function(){
      started = true;
      return work();
    }).catch(function(e){
      if (started) throw e;
      return work();
    });
  }
  function withQueue(work){
    return withWebLock("queue", async function(){
      var db = await openLockDB("locks");
      return withFallback(db, "queue", function(){
        var next = writing.then(work);
        writing = next.catch(function(){});
        return next;
      });
    });
  }
  function scheduleReplay(db, work){
    // Request turns in the same order in which the short queue lock admits them.
    // The fallback uses a separate database so its long transaction cannot hold up captures.
    var lock = function(){ return withWebLock("replay", work); };
    if (db) return withFallback(db, "replay", lock);
    if (shared && navigator.locks) return withWebLock("replay", inTab);
    return inTab();
    function inTab(){
      var next = sending.then(work);
      sending = next.catch(function(){});
      return next;
    }
  }
  function csrfToken(form){
    var el = (form && form.querySelector ? form : document).querySelector("input[name=csrf]");
    return el && el.value ? el.value : (window.TOGAVSU_PUBLIC_CSRF || "");
  }
  function contentType(headers){
    headers = headers || {};
    var key = Object.keys(headers).find(function(name){ return name.toLowerCase() === "content-type"; });
    return key ? String(headers[key]).toLowerCase() : "application/x-www-form-urlencoded";
  }
  function isAutosave(elt){
    return elt && elt.tagName === "FORM" && elt.getAttribute("hx-post") &&
      (elt.getAttribute("data-autosave") === "1" || elt.getAttribute("data-autosave-id") ||
       (elt.getAttribute("hx-include") || "").trim() === "this");
  }
  function formIdentity(elt, posted){
    var id = elt.getAttribute("data-autosave-id");
    if (id) return id;
    if (Array.isArray(posted)) {
      if (new Set(posted).size !== 1) return "";
      posted = posted[0];
    }
    var response = elt.getAttribute("data-response-id");
    if (posted && response && posted !== response) return "";
    response = response || posted;
    var form = elt.getAttribute("data-form-id") || elt.getAttribute("id") || "";
    return typeof response === "string" && response ? [response, form] : "";
  }
  function saveURL(url){
    try {
      var resolved = new URL(url, document.baseURI);
      resolved.hash = "";
      return resolved.href;
    } catch (e) { return url; }
  }
  function isWholeForm(item){
    return typeof item.body === "string" &&
      contentType(item.headers).split(";")[0].trim() === "application/x-www-form-urlencoded";
  }
  function findForm(item, params){
    if (!document.querySelectorAll) return null;
    var matches = Array.from(document.querySelectorAll("form[hx-post]")).filter(function(form){
      return isAutosave(form) && saveURL(form.getAttribute("hx-post")) === saveURL(item.url);
    });
    var id = item.formId;
    var posted = params ? params.getAll("response_id") : [];
    if (posted.length && new Set(posted).size !== 1) return null;
    matches = matches.filter(function(form){
      var input = form.querySelector("input[name=response_id]");
      var response = form.getAttribute("data-response-id") || (input && input.value);
      if (posted[0] && response && posted[0] !== response) return false;
      if (typeof id === "string" && id || Array.isArray(id) && id[0]) {
        return JSON.stringify(id) === JSON.stringify(formIdentity(form, input && input.value));
      }
      return true;
    });
    return matches.length === 1 ? matches[0] : null;
  }
  function makeEntry(url, body, headers, formId){
    // Reserve room for a rejection status even if storage reaches quota.
    var entry = {id:queueId(), url:saveURL(url), body:body, headers:headers||{}, at:Date.now(), heldStatus:null};
    if (formId) entry.formId = formId;
    return entry;
  }
  function enqueue(url, body, headers, formId){
    var entry = makeEntry(url, body, headers, formId);
    return withQueue(function(){
      position(entry, readQueue());
      storeEntry(entry);
    });
  }
  async function post(item, form, params){
    if (typeof item.url !== "string" || !item.url || typeof item.body !== "string") return 400;
    if (document.baseURI) {
      try {
        var url = new URL(item.url, document.baseURI);
        if (!/^https?:$/.test(url.protocol) || url.username || url.password) return 400;
      } catch (e) { return 400; }
    }
    try {
      var hdrs = Object.assign({}, item.headers||{});
      if (!Object.keys(hdrs).some(function(name){ return name.toLowerCase() === "content-type"; })) {
        hdrs["Content-Type"] = "application/x-www-form-urlencoded";
      }
      if (!Object.keys(hdrs).some(function(name){ return name.toLowerCase() === "x-togavsu-forms-offline"; })) {
        hdrs["X-Togavsu-Forms-Offline"] = "1";
      }
      var csrf = form ? csrfToken(form) : (window.TOGAVSU_PUBLIC_CSRF || "");
      var body = item.body;
      if (csrf) {
        Object.keys(hdrs).forEach(function(name){
          if (name.toLowerCase() === "x-csrf-token") delete hdrs[name];
        });
        hdrs["X-CSRF-Token"] = csrf;
        if (params && params.getAll("csrf").some(function(value){ return value !== csrf; })) {
          params.set("csrf", csrf);
          body = params.toString();
        }
      }
      var res = await fetch(item.url, {
        method: "POST",
        headers: hdrs,
        body: body,
        credentials: "include"
      });
      if (res.body) await res.arrayBuffer();
      if (res.ok) return 204;
      return res.status || 0;
    } catch (e) { return 0; }
  }
  function rejected(status){
    return status >= 400 && status < 500 && status !== 408 && status !== 425 && status !== 429;
  }
  function notifyFailure(form, status){
    var target = form || document.body;
    if (!target) return;
    var detail = {elt:target, xhr:{status:status}, failed:true};
    if (window.htmx && window.htmx.trigger) window.htmx.trigger(target, "htmx:responseError", detail);
    else target.dispatchEvent(new CustomEvent("htmx:responseError", {bubbles:true, detail:detail}));
  }
  function readLive(){
    return shared ? Number(localStorage.getItem(LIVE_KEY)) || 0 : liveAt;
  }
  function setLive(at){
    if (shared) {
      if (at) localStorage.setItem(LIVE_KEY, String(at));
      else localStorage.removeItem(LIVE_KEY);
    } else liveAt = at;
  }
  async function replay(through){
    // A reservation older than this turn has either completed or lost its tab.
    await withQueue(function(){
      try { if (readLive() && readLive() <= through) setLive(0); }
      catch (e) {}
    });
    while (navigator.onLine) {
      var head = await withQueue(function(){
        var q = readQueue(true);
        return q && q[0];
      });
      if (!head || (head.at || 0) > through) return;
      var params = isWholeForm(head) ? new URLSearchParams(head.body) : null;
      var form = findForm(head, params);
      var status = await post(head, form, params);
      if (status !== 204 && !rejected(status)) return;
      var updated = await withQueue(function(){
        finished = {item:head, status:status === 204 ? 0 : status, form:form};
        try { finishEntry(); return true; }
        catch (e) { return false; }
      });
      if (!updated) return;
    }
  }
  function flush(){
    if (!navigator.onLine) return Promise.resolve();
    if (flushing) {
      flushAgain = true;
      return flushing;
    }
    flushing = (async function(){
      try {
        do {
          flushAgain = false;
          var turn;
          await withQueue(async function(){
            var q = readQueue();
            if (!q || !q.length) return;
            var db = await openLockDB("replay");
            var through = q[q.length-1].at || 0;
            turn = scheduleReplay(db, function(){ return replay(through); });
          });
          await turn;
        } while (flushAgain && navigator.onLine);
      } finally { flushing = null; }
    })();
    return flushing;
  }
  async function deliver(entry, transmit){
    var turn;
    var queued = false;
    await withQueue(async function(){
      var q = readQueue();
      position(entry, q);
      try {
        if (navigator.onLine && q && !q.length && !readLive()) {
          var db = await openLockDB("replay");
          setLive(entry.at);
          turn = scheduleReplay(db, async function(){
            var saved = navigator.onLine && await transmit();
            await withQueue(function(){
              if (!saved) storeEntry(entry);
              try { setLive(0); } catch (e) {}
            });
          });
          return;
        }
      } catch (e) {}
      storeEntry(entry);
      queued = !!q;
    });
    if (queued && navigator.onLine) flush();
    await turn;
  }
  function heldDrafts(){
    return withQueue(function(){
      return load().filter(function(item){ return !!item.heldStatus; });
    });
  }
  document.addEventListener("htmx:configRequest", function(e){
    var request = e.detail;
    if (!request) return;
    var elt = request.elt;
    if (!isAutosave(elt)) return;
    var encoding = elt.closest ? elt.closest("[hx-encoding], [data-hx-encoding]") : elt;
    var enctype = encoding && (encoding.getAttribute("hx-encoding") || encoding.getAttribute("data-hx-encoding"));
    if ((enctype || "").toLowerCase() === "multipart/form-data" ||
        (elt.getAttribute("enctype") || "").toLowerCase() === "multipart/form-data" ||
        contentType(request.headers).split(";")[0].trim() === "multipart/form-data") return;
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
      var csrf = typeof params.csrf === "string" && params.csrf || csrfToken(elt);
      if (csrf) {
        if (headers && typeof headers === "object") headers["X-CSRF-Token"] = csrf;
        if (!params.csrf) params.csrf = csrf;
      }
      request._togavsuCSRF = csrf;
      request._togavsuURL = url;
      request._togavsuFormId = formIdentity(elt, params.response_id);
    } catch (err) {}
  });
  document.addEventListener("htmx:beforeSend", function(e){
    var detail = e.detail;
    var request = detail && detail.requestConfig;
    if (!request || !request._togavsuURL) return;
    var xhr = detail.xhr;
    var send = xhr.send.bind(xhr);
    xhr.send = function(body){
      var hdrs = {"Content-Type":contentType(request.headers),"X-Togavsu-Forms-Offline":"1"};
      var url = request.path || request._togavsuURL;
      var entry = makeEntry(url, body, hdrs, request._togavsuFormId);
      if (typeof body !== "string" || !isWholeForm(entry)) return send(body);
      if (request._togavsuCSRF) hdrs["X-CSRF-Token"] = request._togavsuCSRF;
      var started = false;
      function transmit(){
        return new Promise(function(resolve){
          if (xhr.readyState !== 1) { resolve(false); return; }
          started = true;
          xhr.addEventListener("loadend", function(){
            resolve(xhr.status >= 200 && xhr.status < 300);
          }, {once:true});
          try { send(body); }
          catch (err) { started = false; resolve(false); }
        });
      }
      return deliver(entry, transmit).finally(function(){
        // Unsent XHRs do not emit abort. Let HTMX finish its request while the
        // body remains queued.
        if (!started) {
          xhr.abort();
          xhr.dispatchEvent(new Event("abort"));
        }
      });
    };
  });
  window.addEventListener("online", flush);
  document.addEventListener("DOMContentLoaded", flush);
  window.TogavsuFormsOffline = {enqueue:enqueue, flush:flush, heldDrafts:heldDrafts, key:KEY, csrfToken:csrfToken};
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
