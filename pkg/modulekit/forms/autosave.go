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
// OfflineQueueJS sends live HTMX autosaves and queued retries in order per form.
// It keeps failed and offline saves in localStorage when available and retries
// them on reconnect.
// TOGAVSU_FORMS_QUEUE_KEY can scope the queue per response.
const OfflineQueueJS = `(function(){
  var KEY = window.TOGAVSU_FORMS_QUEUE_KEY || "togavsu-forms-offline-queue";
  if (window.TogavsuFormsOffline) return;
  var LOCK_PREFIX = "togavsu-forms:" + KEY + ":";
  var ENTRY_PREFIX = "togavsu-forms:entry:" + JSON.stringify(KEY) + ":";
  var POSITION_KEY = LOCK_PREFIX + "position";
  var LEGACY = Symbol();
  var LEGACY_ORDER = Symbol();
  // Opaque-origin CSP sandboxes (no allow-same-origin) throw on localStorage; keep a
  // same-tab memory fallback so enqueue/flush still work on /p/ and /m/ pages.
  var mem = new Map();
  var retired = new Set();
  var sending = new Map();
  var flushing = new Map();
  var shared = true;
  try { localStorage.getItem(KEY); }
  catch (e) { shared = false; }
  var sequence = 0;
  var lastAt = 0;
  var lockDB;
  function queueId(){
    return Date.now().toString(36) + "-" + Math.random().toString(36).slice(2) + "-" + sequence++;
  }
  function legacyEntries(){
    if (!shared) return [];
    var raw = localStorage.getItem(KEY);
    try {
      var entries = JSON.parse(raw||"[]");
      if (!Array.isArray(entries)) return [];
      return entries.filter(function(item){ return item && typeof item === "object"; }).map(function(item){
        var original = Object.assign({}, item);
        delete original.id;
        item[LEGACY] = JSON.stringify(original);
        return item;
      });
    }
    catch (e) { return []; }
  }
  function saveLegacy(entries){
    localStorage.setItem(KEY, JSON.stringify(entries));
  }
  function load(){
    var q = legacyEntries();
    q.forEach(function(item, index){
      item[LEGACY_ORDER] = index - q.length;
    });
    q = q.concat(Array.from(mem.values()));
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
    var hidden = Array.from(retired);
    return q.filter(function(item){ return !takeMatch(hidden, item); }).sort(compare);
  }
  function compare(a,b){
    return (a.at || 0) - (b.at || 0) || (a[LEGACY_ORDER] || 0) - (b[LEGACY_ORDER] || 0) ||
      (a.order || 0) - (b.order || 0) || (a.id || "").localeCompare(b.id || "");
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
  function sameEntry(a,b){
    if (a.id && b.id) return a.id === b.id;
    return !!a[LEGACY] && a[LEGACY] === b[LEGACY];
  }
  function takeMatch(items, entry){
    var index = items.findIndex(function(item){ return sameEntry(item, entry); });
    return index < 0 ? null : items.splice(index, 1)[0];
  }
  function cleanRetired(){
    if (!retired.size || !shared) return;
    try {
      var items = Array.from(retired);
      items.forEach(function(item){
        if (!item.id) return;
        var key = ENTRY_PREFIX + item.id;
        try { localStorage.removeItem(key); }
        catch (e) { if (localStorage.getItem(key) !== null) localStorage.setItem(key, "null"); }
      });
      var legacy = legacyEntries();
      var keep = legacy.filter(function(item){ return !takeMatch(items, item); });
      if (keep.length !== legacy.length) saveLegacy(keep);
      retired.clear();
    } catch (e) { /* Keep completed saves retired in this tab and try cleanup again. */ }
  }
  function removeEntries(items){
    items.forEach(function(item){
      if (!mem.delete(item.id) && shared) {
        rememberPosition(item.at || 0);
        retired.add(item);
      }
    });
    cleanRetired();
  }
  function storedPosition(){
    return shared ? Number(localStorage.getItem(POSITION_KEY)) || 0 : 0;
  }
  function rememberPosition(at){
    lastAt = Math.max(lastAt, at);
    try {
      // Preserve queue order even after the last stored body has been removed.
      if (shared && at > storedPosition()) localStorage.setItem(POSITION_KEY, String(at));
    } catch (e) { /* Keep the position in this tab if storage rejects it. */ }
  }
  function openLockDB(name, scoped){
    return new Promise(function(resolve, reject){
      var req = window.indexedDB.open(name, 1);
      var blocked = false;
      req.onupgradeneeded = function(){
        if (!scoped) req.result.createObjectStore("queue");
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
          // Only a form's separate database can stay locked across a request.
          if (!done) keepAlive();
        };
      }
      keepAlive();
    });
  }
  async function withDBFallback(name, work, locked){
    var pending;
    function run(){
      pending = Promise.resolve().then(function(){ return work(true); });
      return pending;
    }
    var opening = lockDB;
    var db;
    var scoped = name !== "queue";
    var dbName = LOCK_PREFIX + (scoped ? "send:" + fingerprint(name) : "locks");
    try {
      if (window.indexedDB) {
        db = await (scoped ? openLockDB(dbName, true) : (opening = lockDB || (lockDB = openLockDB(dbName, false))));
        return await withDBLock(db, scoped ? "replay" : "queue", run);
      }
    } catch (e) {
      if (!scoped && lockDB === opening) lockDB = null;
      if (pending) return pending;
    } finally {
      if (scoped && db) {
        db.close();
        // Open and delete requests for this database are ordered by IndexedDB.
        // Other forms use different databases and can keep sending.
        try { window.indexedDB.deleteDatabase(dbName); } catch (e) {}
      }
    }
    return work(locked);
  }
  async function withLock(name, work){
    if (!shared) return work(true);
    var pending;
    try {
      if (navigator.locks) {
        return await navigator.locks.request(LOCK_PREFIX + name, function(){
          // Share the IndexedDB lock with tabs that cannot use Web Locks.
          pending = withDBFallback(name, work, true);
          return pending;
        });
      }
    } catch (e) {
      if (pending) return pending;
    }
    // Separate storage keys keep appends safe when neither backend can lock.
    return withDBFallback(name, work, false);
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
  function formIdentity(elt, params){
    var id = elt.getAttribute("data-autosave-id");
    if (id) return id;
    var posted = params.response_id;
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
  function formKey(item){
    var id = item.formId;
    // Older queues could store ["", form] when only a DOM id was available.
    if (!(typeof id === "string" ? id : Array.isArray(id) && id[0])) return "";
    return JSON.stringify([saveURL(item.url), id]);
  }
  function fingerprint(value){
    // FNV-1a keeps answer values and URL parameters out of database names.
    var hash = 14695981039346656037n;
    for (var i=0;i<value.length;i++) {
      hash = BigInt.asUintN(64, (hash ^ BigInt(value.charCodeAt(i))) * 1099511628211n);
    }
    return hash.toString(36);
  }
  function scopeKey(item){
    var form = formKey(item);
    if (form) return "form:" + form;
    // A shared URL alone cannot identify a response. Use the original contents
    // to recognize the same legacy draft even when storage cannot add an ID.
    return "entry:" + (item[LEGACY] ? "legacy:" + fingerprint(item[LEGACY]) : item.id);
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
    function unknown(fields, name){
      var value = last(fields.params, name + ".__unknown");
      return value && value !== "0" && value !== "false";
    }
    function rowKeys(fields, group){
      return fields.names.filter(function(key){
        if (!key.startsWith(group + "[")) return false;
        return /^\[\d+\]\.__row$/.test(key.slice(group.length));
      });
    }
    function replacesRows(oldGroup, group, rows){
      var oldIDs = rowKeys(prev, oldGroup).map(function(row){ return last(prev.params, row); });
      var ids = rows.map(function(row){ return last(next.params, row); });
      if (ids.some(function(id){ return !id || !oldIDs.includes(id); }) || new Set(ids).size !== ids.length) return false;
      return next.names.every(function(key){
        return !key.startsWith(group + "[") || rows.some(function(row){
          return key.startsWith(row.slice(0, -"__row".length));
        });
      });
    }
    function matches(name, marker){
      var mapped = "";
      var end = 0;
      for (var part of name.matchAll(/\[\d+\]\./g)) {
        var group = mapped + name.slice(end, part.index);
        var oldGroup = name.slice(0, part.index);
        end = part.index + part[0].length;
        if (unknown(next, group)) return true;
        var rows = rowKeys(next, group);
        var hasChildren = next.names.some(function(key){ return key.startsWith(group + "["); });
        if (next.present.has(group) && !hasChildren) return true;
        if (!hasChildren || !replacesRows(oldGroup, group, rows)) return false;
        var rowId = last(prev.params, name.slice(0, end) + "__row");
        var row = rowId && rows.find(function(key){ return last(next.params, key) === rowId; });
        if (!rowId) return false;
        if (!row) return true;
        mapped = row.slice(0, -"__row".length);
      }
      var key = mapped + name.slice(end);
      if (name.endsWith(".__unknown")) {
        var field = key.slice(0, -".__unknown".length);
        // Unchecking "I don't know" alone keeps a masked value. Checking it
        // clears that value, just like posting a nonempty replacement does.
        if (unknown(prev, name.slice(0, -".__unknown".length))) {
          return unknown(next, field) || !!last(next.params, field);
        }
        return next.params.has(key) || next.present.has(field) || next.params.has(field);
      }
      if (unknown(next, key)) return true;
      if (marker) {
        // Adding rows can reintroduce a row that the older save intended to
        // remove. A newer copy cannot replace that removal in this case.
        if (next.names.some(function(child){ return child.startsWith(key + "["); })) {
          return replacesRows(name, key, rowKeys(next, key));
        }
        return next.present.has(key) || next.params.has(key);
      }
      // A marker alone, or a blank value, may leave a masked answer untouched.
      return next.params.has(key) && (!last(prev.params, name) || last(next.params, key));
    }
    return prev.names.every(function(name){ return matches(name, false); }) &&
      Array.from(prev.present).every(function(name){ return matches(name, true); });
  }
  function canReplace(newer, older){
    var form = formKey(newer);
    return form && form === formKey(older) && isWholeForm(newer) && isWholeForm(older) && covers(newer, older);
  }
  function makeEntry(url, body, headers, formId){
    var entry = {id:queueId(), url:saveURL(url), body:body, headers:headers||{}, at:Date.now()};
    if (formId) entry.formId = formId;
    return entry;
  }
  function enqueue(url, body, headers, formId){
    return enqueueEntry(makeEntry(url, body, headers, formId));
  }
  function enqueueEntry(entry, ordered){
    return withLock("queue", function(locked){
      if (!ordered) {
        entry.at = Math.max(entry.at, Math.floor(lastAt) + 1);
      }
      lastAt = Math.max(lastAt, entry.at);
      var q;
      try {
        q = load();
        if (!ordered) entry.at = Math.max(entry.at, Math.floor(storedPosition()) + 1);
      }
      catch (e) { mem.set(entry.id, entry); return; }
      if (!ordered && q.length) entry.at = Math.max(entry.at, Math.floor(q[q.length-1].at || 0) + 1);
      lastAt = Math.max(lastAt, entry.at);
      if (ordered) {
        var scope = scopeKey(entry);
        // Two live requests captured in the same tick can reserve the same
        // position. An earlier one that has since failed goes first.
        q.forEach(function(item){
          if (item.at === entry.at && scopeKey(item) === scope) entry.order = (item.order || 0) + 1;
        });
      }
      if (!storeEntry(entry)) return;
      if (locked) rememberPosition(entry.at);
      if (!locked) return;
      var key = replacementKey(entry);
      if (key) removeEntries(q.filter(function(item){
        return compare(item, entry) < 0 && replacementKey(item) === key && covers(entry, item);
      }));
    });
  }
  function replayEntries(locked){
    cleanRetired();
    var q;
    try {
      // At quota, an old entry can still be replayed and removed by its
      // original contents even when adding IDs would make the array too large.
      if (locked && !retired.size) {
        var legacy = legacyEntries();
        var unstamped = legacy.filter(function(item){ return !item.id; });
        if (unstamped.length) {
          unstamped.forEach(function(item){ item.id = queueId(); });
          try { saveLegacy(legacy); } catch (e) { /* Load the original array. */ }
        }
      }
      q = load();
    } catch (e) { return []; }
    if (!locked) return q;
    var latest = new Map();
    var dropped = new Set();
    for (var j=q.length-1;j>=0;j--){
      var entry = q[j];
      var key = replacementKey(entry);
      if (key) {
        if (latest.has(key)) {
          if (covers(latest.get(key), entry)) dropped.add(entry);
        } else if (!shared || !mem.has(entry.id)) latest.set(key, entry);
      }
    }
    removeEntries(dropped);
    return q.filter(function(item){ return !dropped.has(item); });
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
  function hasEntry(item){
    if (item.id && mem.has(item.id)) return true;
    if (!shared) return false;
    if (item.id && Array.from(retired).some(function(done){ return sameEntry(done, item); })) return false;
    if (item.id) {
      var stored = localStorage.getItem(ENTRY_PREFIX + item.id);
      if (stored && stored !== "null") return true;
    }
    var hidden = Array.from(retired);
    return legacyEntries().some(function(entry){ return !takeMatch(hidden, entry) && sameEntry(item, entry); });
  }
  async function replay(scope, batch, live, transmit){
    var waiting = [];
    var q = await withLock("queue", function(){
      cleanRetired();
      try {
        var entries = load().filter(function(item){ return scopeKey(item) === scope; });
        if (live) return entries.filter(function(item){ return (item.at || 0) <= live.at; });
        // Legacy array indexes can shift while another scope removes entries.
        var last = batch[batch.length-1];
        var boundary = entries.filter(function(item){ return sameEntry(item, last); }).pop();
        return entries.filter(function(item){
          return boundary ? compare(item, boundary) <= 0 :
            compare(item, last) <= 0 || batch.some(function(old){ return sameEntry(item, old); });
        });
      } catch (e) { return null; }
    });
    if (q && live) {
      var key = replacementKey(live);
      if (key && q.every(function(item){ return replacementKey(item) === key && covers(live, item); })) {
        // Send the newer copy first, but keep the older bodies available
        // until this request succeeds or its failed body is queued.
        waiting = q;
        q = [];
      }
      q.push(live);
    }
    for (var i=0; q && i<q.length && navigator.onLine; i++){
      var item = q[i];
      var attempt = await withLock("queue", function(){
        try {
          // Enqueue can replace a queued copy while a request is pending.
          if (item !== live && !hasEntry(item)) return;
          waiting = waiting.filter(hasEntry);
        } catch (e) { return {unreadable:true}; }
        // A stale copy still visible in storage could be retried by another tab.
        var blocked = formKey(item) && (Array.from(retired).some(function(old){
          return scopeKey(old) === scope && (item === live ? (old.at || 0) <= live.at : compare(old, item) < 0);
        }) || waiting.some(function(old){ return !canReplace(item, old); }));
        return {blocked:blocked};
      });
      if (!attempt) continue;
      if (attempt.unreadable) break;
      if (!attempt.blocked && navigator.onLine && await (item === live ? transmit() : post(item))) {
        if (item === live) {
          if (waiting.length) await withLock("queue", function(){ removeEntries(waiting); });
          return;
        }
        await withLock("queue", function(){ removeEntries(waiting.concat(item)); });
        waiting = [];
      } else if (formKey(item)) {
        waiting.push(item);
      }
    }
    if (live) await enqueueEntry(live, true);
  }
  function sendInOrder(scope, work){
    var next = (sending.get(scope) || Promise.resolve()).then(function(){
      return withLock("send:" + scope, work);
    });
    sending.set(scope, next);
    function done(){
      if (sending.get(scope) === next) sending.delete(scope);
    }
    next.then(done, done);
    return next;
  }
  function flushScope(scope, batch){
    var pass = flushing.get(scope);
    if (pass) {
      pass.batch = batch;
      return pass.done;
    }
    pass = {batch:batch};
    flushing.set(scope, pass);
    pass.done = (async function(){
      try {
        while (pass.batch && navigator.onLine) {
          var entries = pass.batch;
          pass.batch = null;
          await sendInOrder(scope, function(){ return replay(scope, entries); });
        }
      } finally { flushing.delete(scope); }
    })();
    return pass.done;
  }
  async function flush(){
    if (!navigator.onLine) return;
    var q = await withLock("queue", replayEntries);
    var scopes = new Map();
    q.forEach(function(item){
      var scope = scopeKey(item);
      if (!scopes.has(scope)) scopes.set(scope, []);
      scopes.get(scope).push(item);
    });
    return Promise.all(Array.from(scopes, function(pair){ return flushScope(pair[0], pair[1]); }));
  }
  function prepareLive(entry){
    // Reserve a position relative to the stored drafts before waiting for this
    // form's turn. Keep the reservation and the body in this tab.
    return withLock("queue", function(){
      try {
        var q = load();
        var tail = q.length ? q[q.length-1].at || 0 : 0;
        entry.at = Math.max(entry.at - 0.5, Math.floor(Math.max(tail, lastAt, storedPosition())) + 0.5);
        return true;
      } catch (e) { return false; }
    });
  }
  document.addEventListener("htmx:configRequest", function(e){
    var request = e.detail;
    if (!request) return;
    var elt = request.elt;
    if (!elt || elt.tagName !== "FORM") return;
    if (elt.getAttribute("data-autosave") !== "1" && !elt.getAttribute("data-autosave-id") &&
        (elt.getAttribute("hx-include") || "").trim() !== "this") return;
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
      request._togavsuFormId = formIdentity(elt, params);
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
      var delivery;
      if (!navigator.onLine) {
        delivery = enqueueEntry(entry);
      } else if (!formKey(entry)) {
        delivery = transmit().then(function(saved){
          if (!saved) return enqueueEntry(entry);
        });
      } else {
        var scope = scopeKey(entry);
        var position = prepareLive(entry);
        delivery = sendInOrder(scope, async function(){
          if (await position) await replay(scope, null, entry, transmit);
          else await enqueueEntry(entry);
        });
      }
      return delivery.finally(function(){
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
