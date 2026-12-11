package forms

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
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
// key. Drafts with masked answers stay in memory. Other drafts can use localStorage.
// Non-retryable replay rejections are available through heldDrafts().
const OfflineQueueJS = `(function(){
  var KEY = window.TOGAVSU_FORMS_QUEUE_KEY || "togavsu-forms-offline-queue";
  if (window.TogavsuFormsOffline) return;
  var LOCK_PREFIX = "togavsu-forms:" + KEY + ":";
  var ENTRY_PREFIX = "togavsu-forms:entry:" + JSON.stringify(KEY) + ":";
  var DONE_PREFIX = "togavsu-forms:done:" + JSON.stringify(KEY) + ":";
  var SAVE_WAIT = 60000;
  var DRAFT_HEADER = "X-Togavsu-Autosave-Draft";
  var FORM_HEADER = "X-Togavsu-Autosave-Form";
  var CHECK_HEADER = "X-Togavsu-Autosave-Check";
  var PREPARE_HEADER = "X-Togavsu-Autosave-Prepare";
  var REVISION_HEADER = "X-Togavsu-Autosave-Revision";
  var EMPTY_REVISION = "0000000000000000000";
  var POST_PENDING = 2;
  var UNCONFIRMED = 504;
  // Sandboxed pages without storage keep drafts in this tab.
  var mem = new Map();
  var sharedHolds = new Set();
  var markers = new Set();
  var storageFailures = new Map();
  var pendingPositions = [];
  var originals = new Map();
  // CSRF material is scoped to this tab, never serialized into a draft.
  var csrfMemory = new Map();
  var navigationContexts = new Map();
  var admissions = 0;
  var navigation;
  var unconfirmedIDs = new Set();
  // Later edits from this tab can only be published after this set's head.
  var unpublished = new Set();
  var liveOnly;
  var watchedOwners = new Set();
  var requestSlots = new WeakMap();
  var xhrHeaders = new WeakMap();
  var activeRequests = new WeakMap();
  var owner;
  var waitingFor;
  var warnedLegacy;
  var shared = true;
  try { localStorage.getItem(KEY); }
  catch (e) { if (e.name === "SecurityError" || e.message === "SecurityError") shared = false; }
  var lastAt = 0;
  var finished;
  var retry;
  var wakeTimer;
  var wakeAt;
  var resumeOnline;
  var databases = {};
  var writing = Promise.resolve();
  var sending = Promise.resolve();
  var flushing;
  var flushAgain = false;
  var htmxAPI;
  function registerHTMX(){
    if (!htmxAPI && window.htmx && window.htmx.defineExtension) {
      window.htmx.defineExtension("togavsu-forms-autosave", {
        init:function(api){ htmxAPI = api; }
      });
    }
  }
  registerHTMX();
  function queueId(){
    var bytes = crypto.getRandomValues(new Uint8Array(16));
    return btoa(String.fromCharCode.apply(null, bytes)).replace(/\+/g, "-").replace(/\//g, "_").slice(0, 22);
  }
  function discardLegacy(){
    var raw;
    try { raw = localStorage.getItem(KEY); }
    catch (e) { return; }
    if (raw === null) return;
    try { localStorage.removeItem(KEY); }
    catch (e) { /* Try again when storage is available. */ }
    if (warnedLegacy) return;
    try {
      var entries = JSON.parse(raw);
      if (Array.isArray(entries) && entries.length) {
        warnedLegacy = true;
        console.warn("Dropped " + entries.length + " old-format autosave drafts.");
      }
    } catch (e) { /* The old queue is unreadable. */ }
  }
  function entryKeys(){
    var keys = [];
    if (shared) {
      for (var i=0;i<localStorage.length;i++) {
        var key = localStorage.key(i);
        if (key) keys.push(key);
      }
    }
    return keys;
  }
  function draftId(id){
    // A storage placeholder may add an owner prefix to the same draft.
    return id.slice(id.lastIndexOf(":") + 1);
  }
  function order(id){
    // Earlier per-entry drafts have no numeric prefix and sort first.
    return Number(draftId(id).split(".")[0]) || 0;
  }
  function load(){
    removeRecoveredHolds();
    var entries = new Map(mem);
    var keys = entryKeys();
    var present = new Set(keys);
    for (var key of keys) {
      if (key.startsWith(DONE_PREFIX)) {
        var id = key.slice(DONE_PREFIX.length);
        var entryKey = ENTRY_PREFIX + id;
        var status = Number(localStorage.getItem(key));
        var held = status >= 300 && present.has(entryKey) ? readEntry(entryKey) : null;
        // Apply the terminal result even if the storage cleanup cannot write.
        if (held?.id === id) {
          held.heldStatus = status;
          delete held.waiting;
          if (!entries.has(id)) entries.set(id, held);
        }
        try {
          if (held?.id === id) localStorage.setItem(entryKey, JSON.stringify(held));
          else if (present.has(entryKey)) removeShared(entryKey);
          localStorage.removeItem(key);
        } catch (e) { /* Leave the completion visible until cleanup works. */ }
      }
    }
    for (var key of keys) {
      if (!key.startsWith(ENTRY_PREFIX)) continue;
      var id = key.slice(ENTRY_PREFIX.length);
      if (entries.has(id) || present.has(DONE_PREFIX + id)) continue;
      var item = readEntry(key);
      if (item && item.id === id && Number.isFinite(item.at)) {
        var removed = Object.keys(item.headers || {}).filter(function(name){ return isCredentialHeader(name); });
        if (removed.length) {
          for (var name of removed) delete item.headers[name];
          try { localStorage.setItem(key, JSON.stringify(item)); }
          catch (e) { /* Use the filtered headers even when cleanup cannot write. */ }
        }
        entries.set(id, item);
      }
    }
    if (originals.size || navigationContexts.size) {
      var ids = new Set(Array.from(entries.keys(), draftId));
      for (var id of originals.keys()) {
        if (!ids.has(id)) originals.delete(id);
      }
      for (var id of navigationContexts.keys()) {
        if (!ids.has(id)) navigationContexts.delete(id);
      }
    }
    return Array.from(entries.values()).sort(function(a,b){
      var difference = order(a.id) - order(b.id) || a.at - b.at;
      if (difference) return difference;
      var first = draftId(a.id);
      var second = draftId(b.id);
      return first === second ? 0 : first < second ? -1 : 1;
    });
  }
  function readEntry(key){
    var raw = localStorage.getItem(key);
    try {
      var item = JSON.parse(raw);
      if (item && scrubCSRF(item)) {
        // Older per-entry drafts can contain a token. Scrub it before using
        // the draft; never recover that token as a replay credential.
        try { localStorage.setItem(key, JSON.stringify(item)); } catch (e) {}
      }
      return item;
    } catch (e) { return null; }
  }
  function isMarker(item){
    return item && /^(web|db)-[^:]+:[^:]+$/.test(item.id) &&
      (Object.keys(item).length === 2 || (item.waiting && !markers.has(item.id)));
  }
  function forgetMarker(id){
    if (markers.delete(id) && !markers.size) {
      owner.close();
      owner = null;
    }
  }
  function removeShared(key){
    try { localStorage.removeItem(key); }
    catch (e) { localStorage.setItem(key, "null"); }
  }
  function removeRecoveredHolds(){
    for (var id of sharedHolds) {
      var stored = localStorage.getItem(ENTRY_PREFIX + id);
      if (stored === null || stored === "null") {
        mem.delete(id);
        sharedHolds.delete(id);
      }
    }
  }
  function finishEntry(){
    if (!finished) return;
    var item = finished.item;
    var status = finished.status;
    var form = finished.form;
    var held = status && Object.assign({}, item, {heldStatus:status});
    var key = ENTRY_PREFIX + item.id;
    var stored = false;
    if (status && shared && !item.memoryOnly) {
      try {
        localStorage.setItem(key, JSON.stringify(held));
        stored = true;
      } catch (e) { /* Keep the rejected body in this tab. */ }
    }
    if (!stored && (!mem.has(item.id) || markers.has(item.id))) {
      try {
        var prior = status && readEntry(key);
        if (prior && (typeof prior.body === "string" || holdsForm(held))) {
          // Keep the stored body recoverable even if it cannot be overwritten.
          localStorage.setItem(DONE_PREFIX + item.id, String(status));
          if (holdsForm(held)) sharedHolds.add(item.id);
        } else removeShared(key);
      }
      catch (e) {
        if (status) { wakeAfter(1000); return; }
        try { localStorage.setItem(DONE_PREFIX + item.id, "1"); }
        catch (e) { wakeAfter(1000); return; }
      }
    }
    forgetMarker(item.id);
    csrfMemory.delete(csrfKey(item));
    unpublished.delete(item);
    if (status && !stored) mem.set(item.id, held);
    else mem.delete(item.id);
    clearStorageFailure(item);
    var context = navigationContexts.get(draftId(item.id));
    navigationContexts.delete(draftId(item.id));
    if (finished.navigation && context?.() && !navigation?.current()) {
      navigation = {headers:finished.navigation, current:context};
    }
    var notify = finished.notify;
    var release = finished.release;
    finished = null;
    release();
    if (held && holdsForm(held)) {
      unconfirmedIDs.add(held.id);
      showUnconfirmedSave();
    }
    if (status && notify) Promise.resolve().then(function(){ notifyFailure(form, status); });
  }
  async function placePending(){
    if (shared) discardLegacy();
    finishEntry();
    if (shared && navigation) {
      removeRecoveredHolds();
      for (var held of mem.values()) {
        if (!held.heldStatus || held.memoryOnly) continue;
        var key = ENTRY_PREFIX + held.id;
        var doneKey = DONE_PREFIX + held.id;
        try {
          localStorage.setItem(key, JSON.stringify(held));
          localStorage.removeItem(doneKey);
          mem.delete(held.id);
          sharedHolds.delete(held.id);
        } catch (e) { /* Keep the held draft in this tab. */ }
      }
    }
    for (var entry of unpublished) {
      if (entry === liveOnly) break;
      await storeEntry(entry, storageFailures.get(entry));
      if (unpublished.has(entry)) break;
    }
    while (pendingPositions.length) {
      var pending = pendingPositions[0];
      try { position(pending.entry, pending.context); }
      catch (e) {
        showStorageFailure(pending.entry, pending.form);
        return;
      }
      if (pending.original) originals.set(draftId(pending.entry.id), pending.original);
      await storeEntry(pending.entry, pending.form);
      pendingPositions.shift();
    }
  }
  async function readQueue(){
    try {
      await placePending();
      if (!pendingPositions.length) {
        var items = load();
        updateUnconfirmedSaves(items);
        return items.filter(function(item){ return !item.heldStatus || holdsForm(item); });
      }
    } catch (e) { /* A read failure must not let a later draft pass. */ }
    if (navigator.onLine) wakeAfter(1000);
    return null;
  }
  function position(entry, context){
    var tail = lastAt;
    for (var key of entryKeys()) {
      if (key.startsWith(ENTRY_PREFIX)) tail = Math.max(tail, order(key.slice(ENTRY_PREFIX.length)));
    }
    entry.at = lastAt = Math.max(entry.at, tail + 1);
    entry.id = lastAt + "." + entry.id;
    navigationContexts.set(draftId(entry.id), context);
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
    var next = writing.then(function(){
      return withWebLock("queue", async function(){
        var db = await openLockDB("locks");
        return withFallback(db, "queue", async function(){
          var result = await work();
          if (navigation && !admissions && !pendingPositions.length && !mem.size) {
            var next = navigation;
            navigation = null;
            if (next.current()) applyNavigation(next.headers);
          }
          return result;
        });
      });
    });
    writing = next.catch(function(){});
    return next;
  }
  function admit(work){
    admissions++;
    return withQueue(async function(){
      try { return await work(); }
      finally { admissions--; }
    });
  }
  function scheduleReplay(work){
    var next = sending.then(async function(){
      var db = await openLockDB("replay");
      return withFallback(db, "replay", function(){ return withWebLock("replay", work); });
    });
    sending = next.catch(function(){});
    return next;
  }
  // A reservation with a body in memory lives as long as its owner. A waiting
  // tab watches for ownership to end without holding either queue lock.
  function ownerName(id){ return LOCK_PREFIX + "owner:" + id; }
  async function startOwner(){
    var id = queueId();
    if (navigator.locks) {
      var webOwner = await new Promise(function(resolve){
        var name = "web-" + id;
        var request = navigator.locks.request(ownerName(name), function(){
          return new Promise(function(release){ resolve({id:name, close:release}); });
        });
        request.catch(function(){ resolve(null); });
      }).catch(function(){ return null; });
      if (webOwner) return webOwner;
    }
    if (window.indexedDB && window.indexedDB.deleteDatabase) {
      // A waiting delete completes when this connection closes, including
      // when the tab disappears. The database holds no draft data.
      var dbOwner = await new Promise(function(resolve){
        var name = "db-" + id;
        var dbName = ownerName(name);
        var request = window.indexedDB.open(dbName, 1);
        var blocked = false;
        request.onsuccess = function(){
          if (blocked) { request.result.close(); return; }
          resolve({id:name, close:function(){
            request.result.close();
            try { window.indexedDB.deleteDatabase(dbName); }
            catch (e) {}
          }});
        };
        request.onblocked = function(){ blocked = true; resolve(null); };
        request.onerror = function(){ resolve(null); };
      }).catch(function(){ return null; });
      if (dbOwner) return dbOwner;
    }
    return null;
  }
  async function reserve(entry){
    mem.set(entry.id, entry);
    if (shared && !markers.has(entry.id)) {
      if (!owner) owner = await startOwner();
      // Without an ownership signal, a crashed tab would strand this position.
      if (!owner) return;
      var id = owner.id + ":" + entry.id;
      try {
        localStorage.setItem(ENTRY_PREFIX + id, JSON.stringify({id:id, at:entry.at}));
        mem.delete(entry.id);
        entry.id = id;
        mem.set(id, entry);
        markers.add(id);
      } catch (e) {
        if (!markers.size) {
          owner.close();
          owner = null;
        }
      }
    }
  }
  async function storeEntry(entry, form){
    var first = unpublished.values().next().value;
    if (shared && (!first || first === entry)) {
      if (!entry.memoryOnly) {
        var original = originals.get(draftId(entry.id))?.transmit;
        if (original && !markers.has(entry.id)) await reserve(entry);
        var waiting = original && markers.has(entry.id);
        try {
          localStorage.setItem(ENTRY_PREFIX + entry.id, JSON.stringify(waiting ? Object.assign({}, entry, {waiting:true}) : entry));
          mem.delete(entry.id);
          if (!waiting) forgetMarker(entry.id);
          unpublished.delete(entry);
          clearStorageFailure(entry);
          return;
        } catch (e) { /* Share just the position if there is room. */ }
      }
      await reserve(entry);
    }
    if (markers.has(entry.id)) {
      unpublished.delete(entry);
      clearStorageFailure(entry);
    } else {
      mem.set(entry.id, entry);
      if (shared) unpublished.add(entry);
      // Sandboxed frames intentionally cannot use localStorage. An online
      // memory-only save is not a failed save merely because of that policy.
      if (shared || !navigator.onLine) showStorageFailure(entry, form);
    }
  }
  function watchOwner(item){
    var id = item.id.split(":")[0];
    if (watchedOwners.has(id)) return;
    var name = ownerName(id);
    var released;
    if (id.startsWith("web-") && navigator.locks) {
      released = Promise.resolve().then(function(){ return navigator.locks.request(name, function(){}); });
    } else if (id.startsWith("db-") && window.indexedDB && window.indexedDB.deleteDatabase) {
      released = new Promise(function(resolve, reject){
        var request = window.indexedDB.deleteDatabase(name);
        request.onsuccess = resolve;
        request.onerror = reject;
      });
    }
    if (!released) return;
    watchedOwners.add(id);
    released.then(function(){
      return withQueue(function(){
        for (var entry of load()) {
          if (!isMarker(entry) || !entry.id.startsWith(id + ":")) continue;
          var key = ENTRY_PREFIX + entry.id;
          if (entry.waiting) {
            delete entry.waiting;
            localStorage.setItem(key, JSON.stringify(entry));
          } else removeShared(key);
        }
      });
    }).then(function(){
      watchedOwners.delete(id);
      return flush();
    }).catch(function(){
      watchedOwners.delete(id);
      if (navigator.onLine) wakeAfter(1000);
    });
  }
  function csrfToken(form){
    var el = (form && form.querySelector ? form : document).querySelector("input[name=csrf]");
    return el && el.value ? el.value : (window.TOGAVSU_PUBLIC_CSRF || "");
  }
  function replayToken(form){
    registerHTMX();
    if (htmxAPI && htmxAPI.getHeaders) {
      try {
        var fresh = header(htmxAPI.getHeaders(form, form), "x-csrf-token");
        if (fresh) return fresh;
      } catch (e) { /* Fall back if the page's header expression fails. */ }
      return csrfToken(form);
    }
    for (var node = form; node && node.getAttribute; node = node.parentElement) {
      var declaration = (node.getAttribute("hx-headers") || node.getAttribute("data-hx-headers") || "").trim();
      if (!declaration) continue;
      if (declaration === "unset") break;
      try {
        var token = header(JSON.parse(declaration), "x-csrf-token");
        if (token) return token;
      } catch (e) { /* A non-JSON declaration can still supply the saved header. */ }
    }
    return csrfToken(form);
  }
  function header(headers, key){
    var name = Object.keys(headers || {}).find(function(name){
      return headers[name] != null && name.toLowerCase() === key;
    });
    return name ? String(headers[name]) : "";
  }
  function contentType(headers){
    return header(headers, "content-type").toLowerCase() || "application/x-www-form-urlencoded";
  }
  function isAutosave(elt){
    return elt && elt.tagName === "FORM" && elt.getAttribute("hx-post") &&
      (elt.getAttribute("data-autosave") === "1" || elt.getAttribute("data-autosave-id") ||
       (elt.getAttribute("hx-include") || "").trim() === "this");
  }
  function formIdentity(elt, posted){
    if (Array.isArray(posted)) {
      if (new Set(posted).size !== 1) return "";
      posted = posted[0];
    }
    var response = elt.getAttribute("data-response-id");
    if (posted && response && posted !== response) return "";
    var id = elt.getAttribute("data-autosave-id");
    if (id) return id;
    response = response || posted;
    var form = elt.getAttribute("data-form-id") || elt.getAttribute("id") || "";
    response = typeof response === "string" ? response : "";
    return response || form ? [response, form] : "";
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
  function responseID(form){
    registerHTMX();
    if (htmxAPI && htmxAPI.getInputValues && htmxAPI.getExpressionVars && htmxAPI.filterValues) {
      var values = htmxAPI.getInputValues(form, "post").formData;
      var extra = htmxAPI.getExpressionVars(form);
      if (Object.hasOwn(extra, "response_id")) {
        var response = extra.response_id;
        values.delete("response_id");
        if (Array.isArray(response)) {
          for (var value of response) values.append("response_id", value);
        } else {
          values.append("response_id", typeof response === "object" ? JSON.stringify(response) : response);
        }
      }
      return htmxAPI.filterValues(values, form).getAll("response_id");
    }
    var input = form.querySelector("input[name=response_id]");
    return input ? [input.value] : [];
  }
  function sameForm(item, params, form){
    if (!isAutosave(form) || saveURL(form.getAttribute("hx-post")) !== saveURL(item.url)) return false;
    var id = item.formId;
    if (!(typeof id === "string" && id) && !(Array.isArray(id) && id[0] && id[1])) return false;
    var posted = params ? params.getAll("response_id") : [];
    var response;
    try { response = responseID(form); }
    catch (e) { return false; }
    if (new Set(posted).size > 1 || new Set(response).size > 1) return false;
    var storedIDs = new Set([item.response, Array.isArray(id) ? id[0] : "", ...posted].filter(Boolean));
    var pageIDs = new Set([form.getAttribute("data-autosave-response"), form.getAttribute("data-response-id"), ...response].filter(Boolean));
    if (storedIDs.size > 1 || pageIDs.size > 1 || storedIDs.values().next().value !== pageIDs.values().next().value) return false;
    return JSON.stringify(id) === JSON.stringify(formIdentity(form, response.length ? response : ""));
  }
  function findForm(item, params){
    if (!document.querySelectorAll) return null;
    var matches = Array.from(document.querySelectorAll("form[hx-post]")).filter(function(form){
      return sameForm(item, params, form);
    });
    return matches.length === 1 ? matches[0] : null;
  }
  function makeEntry(url, body, headers, formId, withCredentials, credentials, response){
    // Reserve room for a rejection status even if storage reaches quota.
    var entry = {id:queueId(), url:saveURL(url), body:body, headers:replayHeaders(headers, false, credentials), at:Date.now(), heldStatus:null, prepared:0};
    var token = header(headers, "x-csrf-token");
    var field = csrfBody(entry, "");
    if (token || field.present) entry.csrfRequired = true;
    if (field.present) entry.csrfField = true;
    if (token || field.token) csrfMemory.set(csrfKey(entry), {header:token, body:field.token});
    entry.body = field.body;
    if (formId) entry.formId = formId;
    entry.response = response || "";
    if (entry.response) {
      entry.revision = EMPTY_REVISION;
    }
    if (withCredentials !== undefined) entry.withCredentials = withCredentials;
    return entry;
  }
  // Preserve the encoding and order of all non-CSRF fields. The empty
  // placeholder records where a fresh token belongs without storing its value.
  function csrfKey(item){ return draftId(item.id).split(".").pop(); }
  function csrfBody(item, replacement){
    if (!isWholeForm(item)) return {body:item.body, present:false, token:""};
    var present = false;
    var token = "";
    var encoded = new URLSearchParams([["csrf", replacement]]).toString();
    var body = item.body.split("&").map(function(part){
      var field = new URLSearchParams(part);
      if (!field.has("csrf")) return part;
      present = true;
      token = token || field.get("csrf") || "";
      return encoded;
    }).join("&");
    return {body:body, present:present, token:token};
  }
  function scrubCSRF(item){
    var changed = false;
    for (var name of Object.keys(item.headers || {})) {
      if (/^x-csrf-token(-uri-autoencoded)?$/i.test(name)) {
        delete item.headers[name];
        item.csrfRequired = true;
        changed = true;
      }
    }
    var field = csrfBody(item, "");
    if (field.present && (!item.csrfField || field.body !== item.body)) {
      item.body = field.body;
      item.csrfField = item.csrfRequired = true;
      changed = true;
    }
    return changed;
  }
  function containsMaskedAnswer(body, names){
    return names.some(function(name){
      return body.getAll(name).some(function(value){ return value !== "" && value !== "__clear__"; });
    });
  }
  function maskedControls(form){
    return Array.from(form?.querySelectorAll?.("[data-autosave-masked='1']") || []).filter(function(input){
      return input?.name;
    });
  }
  function enqueue(url, body, headers, formId, credentials, response, memoryOnly){
    var entry = makeEntry(url, body, headers, formId, undefined, credentials, response);
    if (memoryOnly) entry.memoryOnly = true;
    else if (isWholeForm(entry)) {
      var params = new URLSearchParams(body);
      var form = findForm(entry, params);
      if (containsMaskedAnswer(params, maskedControls(form).map(function(input){ return input.name; }))) entry.memoryOnly = true;
    }
    var context = navigationContext(entry);
    return admit(function(){ return queueEntry(entry, context); });
  }
  function queueEntry(entry, context, form, original){
    pendingPositions.push({entry:entry, context:context, form:form, original:original});
    return placePending();
  }
  function isCredentialHeader(name, credentials){
    var key = name.toLowerCase();
    var base = key.replace(/-uri-autoencoded$/, "");
    return /^(authorization|cookie2?|proxy-authorization|x-csrf-token)$/.test(base) ||
      /^x-togavsu-(public-step|.*(?:token|authorization|csrf|signature)(?:-|$))/.test(base) ||
      (credentials && (credentials.has(key) || credentials.has(base)));
  }
  function credentialHeaders(form){
    var names = [];
    for (var node = form; node && node.getAttribute; node = node.parentElement) {
      var list = node.getAttribute("data-autosave-credential-headers");
      if (list) names.push.apply(names, list.split(/[\s,]+/));
    }
    return names;
  }
  function replayHeaders(headers, offline, credentials){
    var saved = Object.create(null);
    var privateNames = new Set();
    for (var name of credentials || []) privateNames.add(name.toLowerCase());
    for (var name of Object.keys(headers || {})) {
      if ((offline && /^x-togavsu-forms-offline(-uri-autoencoded)?$/i.test(name)) ||
          /^x-togavsu-autosave-(draft|form|check|prepare|revision)$/i.test(name) ||
          isCredentialHeader(name, privateNames) ||
          headers[name] == null || /^(proxy-|sec-)/i.test(name) ||
          /^(accept-charset|accept-encoding|access-control-request-headers|access-control-request-method|connection|content-length|cookie2?|date|dnt|expect|host|keep-alive|origin|referer|set-cookie|te|trailer|transfer-encoding|upgrade|user-agent|via)$/i.test(name)) continue;
      var value = String(headers[name]);
      if (offline && /[\u0000\r\n\u0100-\uFFFF]/.test(value)) {
        // HTMX uses the same escape when XHR cannot set the raw header value.
        value = encodeURIComponent(value);
        saved[name + "-URI-AutoEncoded"] = "true";
      }
      saved[name] = value;
    }
    return saved;
  }
  function usesReceipts(item){
    // A stored draft from before opt-in may already have sent a tagged POST.
    return !!item.response || item.response === undefined;
  }
  function saveResult(item, status, responseURL, redirected, getHeader){
    var protocol = usesReceipts(item);
    if (redirected || status === 307 || status === 308 || (responseURL && saveURL(responseURL) !== saveURL(item.url))) {
      return {status:0, redirected:true, verify:protocol, unknown:true};
    }
    var success = status >= 200 && status < 300;
    // A gateway can lose the upstream response after the write commits.
    var unknown = status === 0 || status === 502 || status === 504;
    var acknowledgment = getHeader("X-Togavsu-Autosave");
    if (!protocol) {
      var confirmed = success && (acknowledgment === "saved" || (status === 204 && !acknowledgment));
      return {status:status, saved:confirmed, unknown:unknown || (success && !confirmed),
        navigation:confirmed ? readNavigation(getHeader) : null, retryAfter:getHeader("Retry-After")};
    }
    var saved = success && acknowledgment === "saved";
    return {
      status:status,
      saved:saved,
      unknown:unknown,
      verify:success && !saved,
      acknowledgment:acknowledgment,
      revision:getHeader(REVISION_HEADER),
      navigation:saved ? readNavigation(getHeader) : null,
      retryAfter:getHeader("Retry-After")
    };
  }
  function readNavigation(getHeader){
    var path = getHeader("HX-Location");
    var redirect = getHeader("HX-Redirect");
    var refresh = getHeader("HX-Refresh") === "true";
    return path !== null || redirect !== null || refresh ? {path:path, redirect:redirect, refresh:refresh} : null;
  }
  function navigationContext(entry, form, target){
    var page = window.location?.href || document.baseURI;
    var body = document.body;
    var params = isWholeForm(entry) ? new URLSearchParams(entry.body) : null;
    form = form || findForm(entry, params);
    var identified = form && sameForm(entry, params, form);
    return function(){
      return page === (window.location?.href || document.baseURI) && body === document.body &&
        target?.isConnected !== false && (!form || (form.isConnected !== false &&
          saveURL(form.getAttribute("hx-post")) === entry.url && (!identified || sameForm(entry, params, form))));
    };
  }
  function applyNavigation(next){
    var htmx = window.htmx;
    var location = htmx?.config?.location || window.location;
    try {
      if (next.path !== null && htmx?.ajax) {
        var path = next.path;
        var options = {};
        if (path.startsWith("{")) {
          options = JSON.parse(path);
          path = options.path;
          delete options.path;
        }
        options.push = options.push ?? "true";
        htmx.ajax("GET", path, options).catch(function(){});
      } else if (location) {
        if (next.redirect !== null) location.href = next.redirect;
        if (next.refresh) location.reload();
      }
    } catch (e) { /* Navigation can be invalid or blocked by the browser. */ }
  }
  function validRevision(value){
    return /^[1-9][0-9]{0,18}$/.test(value) && (value.length < 19 || value <= "9223372036854775807");
  }
  function draftRevision(item){
    return typeof item.revision === "string" ? item.revision.replace(/^0+/, "") : "";
  }
  function draftHeaders(item, idHeader){
    var headers = {};
    var id = draftId(item.id);
    // Earlier per-entry drafts sort by time, before positioned drafts.
    if (!order(id)) id = "0." + String(item.at).padStart(16, "0") + "." + id;
    headers[idHeader] = id;
    if (idHeader !== PREPARE_HEADER && validRevision(draftRevision(item))) {
      headers[REVISION_HEADER] = draftRevision(item);
    }
    var form = item.response || item.formId;
    if (!form && isWholeForm(item)) {
      var responses = new Set(new URLSearchParams(item.body).getAll("response_id"));
      if (responses.size === 1 && responses.values().next().value) form = [responses.values().next().value, ""];
    }
    if (form) headers[FORM_HEADER] = encodeURIComponent(JSON.stringify(form));
    return headers;
  }
  function requestCredentials(item){
    return item.withCredentials === false ? "same-origin" : "include";
  }
  async function fetchResult(item, options){
    var res = await fetch(item.url, options);
    if (res.body) Promise.resolve().then(function(){ return res.body.cancel(); }).catch(function(){});
    return saveResult(item, res.status, res.url, res.redirected || res.type === "opaqueredirect",
      function(name){ return res.headers.get(name); });
  }
  function freshCredentials(item, form, liveHeaders, sourceForm){
    var headers = Object.create(null);
    var privateNames = new Set(credentialHeaders(sourceForm || form).map(function(name){ return name.toLowerCase(); }));
    for (var name of Object.keys(liveHeaders || {})) {
      if (isCredentialHeader(name, privateNames) && !/^(cookie2?$|proxy-|sec-|x-csrf-token(?:-uri-autoencoded)?$)/i.test(name)) headers[name] = liveHeaders[name];
    }
    var fresh = window.TOGAVSU_FORMS_CREDENTIALS?.(item.url, item.formId, form);
    for (var name of Object.keys(fresh || {})) {
      if (/^x-togavsu-autosave-/i.test(name)) continue;
      for (var old of Object.keys(headers)) {
        if (old.toLowerCase() === name.toLowerCase()) delete headers[old];
      }
      headers[name] = fresh[name];
    }
    return headers;
  }
  async function checkSaved(item, prepare, form, original, signal){
    try {
      var headers = Object.assign(freshCredentials(item, form, original?.headers, original?.form),
        draftHeaders(item, prepare ? PREPARE_HEADER : CHECK_HEADER));
      var result = await fetchResult(item, {
        method: "GET", headers: headers, credentials: requestCredentials(item),
        cache: "no-store", redirect: "manual", signal: signal
      });
      if (rejected(result.status) || (result.status === 204 && result.saved)) return result;
      return {
        status:0, retryAfter:result.retryAfter,
        notSaved:result.status === 204 && result.acknowledgment === "not-saved",
        revision:result.revision
      };
    } catch (e) { return {status:0}; }
  }
  async function boundedCheck(item, prepare, form, original, cancel = original?.signal){
    if (cancel?.aborted) return {cancelled:true};
    var check = new AbortController();
    var wait;
    var stop;
    try {
      return await Promise.race([
        checkSaved(item, prepare, form, original, check.signal),
        new Promise(function(resolve){
          wait = window.setTimeout(function(){ resolve({status:0}); }, SAVE_WAIT);
          stop = function(){ resolve({cancelled:true}); };
          cancel?.addEventListener("abort", stop);
        })
      ]);
    } finally {
      window.clearTimeout(wait);
      cancel?.removeEventListener("abort", stop);
      check.abort();
    }
  }
  async function watchSave(item, matchForm, send, beforeCheck, received, original){
    var cancel = original?.signal;
    if (cancel?.aborted) return {cancelled:true, unsent:true};
    var save = new AbortController();
    var checking = new AbortController();
    var wait;
    var startCheck;
    var publishing;
    var reply;
    var recovery = new Promise(function(resolve){
      startCheck = resolve;
      wait = window.setTimeout(startCheck, SAVE_WAIT);
    }).then(function(){
      window.clearTimeout(wait);
      if (cancel?.aborted) return {cancelled:true};
      var known = received?.();
      if (known && !known.verify) return known;
      if (!usesReceipts(item)) return {status:0, unknown:true};
      publishing = beforeCheck();
      return boundedCheck(item, false, matchForm(), original, checking.signal);
    });
    var recovered = recovery.then(function(result){
      var known = received?.() || reply;
      if (!result.saved && known) {
        if (known.saved || (!rejected(result.status) && !known.verify && known.status)) result = known;
        else result.saveRetryAfter = known.retryAfter;
      }
      return {result:result, abandoned:true};
    });
    var stop;
    try {
      var outcome = await Promise.race([
        new Promise(function(resolve){
          stop = function(){
            var known = received?.() || reply;
            resolve({result:known?.saved ? known : {cancelled:true}, abandoned:true});
          };
          cancel?.addEventListener("abort", stop);
        }),
        send(save.signal).catch(function(){ return {status:0, unknown:true}; }).then(function(result){
          reply = result;
          if (result.verify) startCheck();
          if (result.verify || (publishing && !result.status)) return recovered;
          return {result:result};
        }),
        recovered
      ]);
      if (outcome.abandoned) save.abort();
      return outcome.result;
    } finally {
      window.clearTimeout(wait);
      checking.abort();
      cancel?.removeEventListener("abort", stop);
      await publishing;
    }
  }
  function validEntry(item){
    if (typeof item.url !== "string" || !item.url || typeof item.body !== "string") return false;
    if (!document.baseURI) return true;
    try {
      var url = new URL(item.url, document.baseURI);
      return /^https?:$/.test(url.protocol) && !url.username && !url.password;
    } catch (e) { return false; }
  }
  async function post(item, matchForm, params, beforeCheck, original){
    var invalid = {status:400};
    var hdrs;
    try { hdrs = replayHeaders(item.headers, true); }
    catch (e) { return invalid; }
    try {
      if (!Object.keys(hdrs).some(function(name){ return name.toLowerCase() === "content-type"; })) {
        hdrs["Content-Type"] = "application/x-www-form-urlencoded";
      }
      var form = matchForm();
      var fresh = freshCredentials(item, form, original?.headers, original?.form);
      var supplied = (form ? replayToken(form) : "") || header(fresh, "x-csrf-token");
      var remembered = csrfMemory.get(csrfKey(item));
      var csrf = supplied || remembered?.header || remembered?.body || "";
      var body = item.body;
      // A reloaded draft never uses a stale persisted credential. If its
      // matching form or credential callback cannot supply one, hold it.
      if (item.csrfRequired && !csrf) return {status:403};
      for (var name of Object.keys(hdrs)) {
        if (header(fresh, name.toLowerCase())) delete hdrs[name];
      }
      Object.assign(hdrs, fresh);
      if (csrf) {
        for (var name of Object.keys(hdrs)) {
          if (/^x-csrf-token(-uri-autoencoded)?$/i.test(name)) delete hdrs[name];
        }
        hdrs["X-CSRF-Token"] = csrf;
        if (item.csrfField) body = csrfBody(item, supplied || remembered?.body || csrf).body;
      }
      for (var name of Object.keys(hdrs)) {
        if (/^x-togavsu-forms-offline(-uri-autoencoded)?$/i.test(name)) delete hdrs[name];
      }
      hdrs["X-Togavsu-Forms-Offline"] = "1";
      var protocol = usesReceipts(item);
      if (protocol) Object.assign(hdrs, draftHeaders(item, DRAFT_HEADER));
      try { new Headers(hdrs); }
      catch (e) { return invalid; }
      function send(signal){
        return fetchResult(item, {
          method: "POST", headers: hdrs, body: body, credentials: requestCredentials(item),
          redirect: "manual", signal: signal
        });
      }
      return await watchSave(item, matchForm, send, beforeCheck, null, original);
    } catch (e) { return {status:0}; }
  }
  function rejected(status){
    return status >= 300 && status < 500 && status !== 408 && status !== 425 && status !== 429;
  }
  function wakeAfter(delay){
    var now = Date.now();
    // Recheck long Retry-After values in steps the browser timer can represent.
    var at = now + Math.min(delay, 2147483647);
    if (wakeTimer !== undefined && wakeAt <= at && wakeAt >= now) return;
    window.clearTimeout(wakeTimer);
    wakeAt = at;
    wakeTimer = window.setTimeout(function(){
      wakeTimer = undefined;
      return flush();
    }, at - now);
  }
  function retryState(item){
    if (retry && retry.id === draftId(item.id) && retry.at > (item.retryAt || 0)) return retry;
    return {at:item.retryAt || 0, delay:item.retryDelay || 0};
  }
  function retryAfterDelay(value, now){
    var hint = (value || "").trim();
    var wait = /^\d+$/.test(hint) ? Number(hint) * 1000 : Date.parse(hint) - now;
    return Number.isFinite(wait) ? wait : 0;
  }
  async function publishRetry(item, form){
    if (item.memoryOnly) {
      if (!markers.has(item.id)) return true;
      try {
        localStorage.setItem(ENTRY_PREFIX + item.id, JSON.stringify({id:item.id, at:item.at}));
        return true;
      } catch (e) { return false; }
    }
    if (mem.has(item.id)) {
      await storeEntry(item, form);
      return !mem.has(item.id);
    }
    try {
      localStorage.setItem(ENTRY_PREFIX + item.id, JSON.stringify(item));
      forgetMarker(item.id);
      return true;
    } catch (e) { return false; }
  }
  async function deferRetry(item, result, form){
    var now = Date.now();
    var delay = Math.min(60000, (retryState(item).delay || 500) * 2);
    var wait = Math.max(delay, retryAfterDelay(result.retryAfter, now), retryAfterDelay(result.saveRetryAfter, now));
    retry = {id:draftId(item.id), at:now + wait, delay:delay};
    item.retryAt = retry.at;
    item.retryDelay = delay;
    // Keep the send turn until the retry time is shared or has passed.
    var published = !shared;
    while (!published && Date.now() < item.retryAt) {
      published = await withQueue(function(){ return publishRetry(item, form); });
      if (published) break;
      var remaining = item.retryAt - Date.now();
      if (remaining > 0) {
        await new Promise(function(resolve){ window.setTimeout(resolve, Math.min(1000, remaining)); });
      }
    }
    if (published && navigator.onLine) wakeAfter(Math.max(0, item.retryAt - Date.now()));
    return published;
  }
  function notifyFailure(form, status){
    var target = form || document.body;
    if (!target) return;
    var detail = {elt:target, xhr:{status:status}, failed:true};
    if (window.htmx && window.htmx.trigger) window.htmx.trigger(target, "htmx:responseError", detail);
    else target.dispatchEvent(new CustomEvent("htmx:responseError", {bubbles:true, detail:detail}));
  }
  function showUnconfirmedSave(){
    var target = document.body;
    if (!target?.appendChild || target.querySelector("[data-autosave-unconfirmed]")) return;
    var notice = document.createElement("p");
    notice.setAttribute("data-autosave-unconfirmed", "");
    notice.setAttribute("role", "alert");
    notice.textContent = "A save could not be confirmed. Later changes to that form are waiting. Check the saved copy before resuming.";
    target.appendChild(notice);
  }
  function updateUnconfirmedSaves(items){
    unconfirmedIDs = new Set(items.filter(holdsForm).map(function(item){ return item.id; }));
    if (unconfirmedIDs.size) showUnconfirmedSave();
    else document.body?.querySelector("[data-autosave-unconfirmed]")?.remove();
  }
  function showStorageFailure(entry, form){
    if (storageFailures.has(entry)) return;
    var target = form || document.body;
    storageFailures.set(entry, target);
    if (target && target.appendChild && !target.querySelector("[data-autosave-storage-error]")) {
      var notice = document.createElement("p");
      notice.setAttribute("data-autosave-storage-error", "");
      notice.setAttribute("role", "alert");
      notice.textContent = "Save failed. Leave this page open to preserve your changes.";
      target.appendChild(notice);
    }
    Promise.resolve().then(function(){ notifyFailure(form, 507); });
  }
  function clearStorageFailure(entry){
    var form = storageFailures.get(entry);
    if (!storageFailures.delete(entry) || !form) return;
    for (var pending of storageFailures.values()) {
      if (pending === form) return;
    }
    var notice = form.querySelector("[data-autosave-storage-error]");
    if (notice) notice.remove();
  }
  function sameResponse(a, b){
    // Without both response IDs, the queue cannot rule out a route alias.
    var first = formResponse(a);
    var second = formResponse(b);
    return !first || !second || first === second;
  }
  function holdsForm(item){
    return (item.heldStatus === UNCONFIRMED || item.heldStatus === 502) && !usesReceipts(item);
  }
  function formResponse(item){
    if (item.response || item.responseHint) return item.response || item.responseHint;
    if (Array.isArray(item.formId) && item.formId[0]) return item.formId[0];
    if (!isWholeForm(item)) return "";
    var ids = new Set(new URLSearchParams(item.body).getAll("response_id"));
    return ids.size === 1 ? ids.values().next().value : "";
  }
  function sameOrdinaryForm(a, b){
    var first = formResponse(a);
    var second = formResponse(b);
    if (first && second) return first === second;
    return saveURL(a.url) === saveURL(b.url) &&
      (!a.formId || !b.formId || JSON.stringify(a.formId) === JSON.stringify(b.formId));
  }
  async function replayHead(batch){
    var blocked = [];
    var unconfirmed = [];
    for (var item of await readQueue() || []) {
      if (!batch.has(draftId(item.id))) return;
      if (holdsForm(item)) {
        unconfirmed.push(item);
        continue;
      }
      if (unconfirmed.some(function(earlier){ return sameOrdinaryForm(earlier, item); })) continue;
      if (blocked.some(function(earlier){ return sameResponse(earlier, item); })) {
        blocked.push(item);
        continue;
      }
      if (isMarker(item)) {
        // Subscribe before releasing the queue lock so removal can wake us.
        waitingFor = item.id;
        watchOwner(item);
        return;
      }
      var wait = retryState(item).at - Date.now();
      if (wait <= 0) return item;
      wakeAfter(wait);
      if (!item.verifyBeforeRetry) return;
      blocked.push(item);
    }
  }
  async function replay(batch, liveRequest){
    waitingFor = null;
    var head;
    while (head || navigator.onLine) {
      if (!head) {
        head = await withQueue(function(){ return replayHead(batch); });
        if (!navigator.onLine || !head) return;
      }
      var id = draftId(head.id);
      var original = originals.get(id);
      var useXHR = original && original === liveRequest && !head.verifyBeforeRetry;
      originals.delete(id);
      delete head.waiting;
      var params = isWholeForm(head) ? new URLSearchParams(head.body) : null;
      function matchForm(){
        return findForm(head, params);
      }
      var target = (original?.transmit ? original.form : matchForm()) || original?.form;
      var request = original;
      if (!request && target) {
        var cancel = new AbortController();
        request = {signal:cancel.signal, abort:function(){
          if (cancel.signal.aborted) return;
          cancel.abort();
          window.htmx?.trigger(target, "htmx:sendAbort", {elt:target});
        }};
      }
      function beforeCheck(){
        // A tab that picks up this draft during the check must verify it too.
        head.verifyBeforeRetry = true;
        if (shared) return withQueue(function(){ return publishRetry(head, target); }).catch(function(){});
        return Promise.resolve();
      }
      async function sendHead(){
        var protocol = usesReceipts(head);
        if (!protocol && head.prepared === POST_PENDING) return {status:UNCONFIRMED, uncertain:true};
        if (!validEntry(head)) return {status:400};
        if (request?.signal.aborted) return {cancelled:true};
        if (protocol && (head.verifyBeforeRetry || head.prepared === POST_PENDING)) {
          head.verifyBeforeRetry = true;
          // The previous POST may have committed after its first check.
          var checked = await boundedCheck(head, false, matchForm(), request);
          if (!checked.notSaved) return checked;
        }
        // Reserve the server revision before the POST can reach the server.
        // This also finds completed drafts left in storage by a closed tab.
        if (protocol && !head.prepared && !(head.response === undefined && head.verifyBeforeRetry)) {
          var prepared = await boundedCheck(head, true, matchForm(), request);
          if (request?.signal.aborted) return {cancelled:true};
          if (!prepared.notSaved) return prepared;
          if (!validRevision(prepared.revision)) return {status:0, retryAfter:prepared.retryAfter};
          // A retry must keep this reservation, even if the server prunes it.
          head.prepared = 1;
          head.revision = prepared.revision.padStart(EMPTY_REVISION.length, "0");
        }
        if (protocol && !validRevision(draftRevision(head))) return {status:409};
        // A tab that closes during the POST leaves the next tab an interrupted save.
        if (shared && !await withQueue(function(){
          var key = ENTRY_PREFIX + head.id;
          var stored;
          function markOrdinaryPosition(){
            if (protocol || !stored) return true;
            try {
              localStorage.setItem(key, JSON.stringify({
                id:head.id, at:head.at, url:head.url, formId:head.formId,
                response:"", responseHint:formResponse(head), prepared:POST_PENDING, waiting:true
              }));
              return true;
            } catch (e) { return false; }
          }
          try {
            stored = readEntry(key);
          } catch (e) { return false; }
          // A retry that kept the send turn can reuse its pending marker.
          if (stored?.prepared === POST_PENDING) return true;
          if (head.memoryOnly) return markOrdinaryPosition();
          var pending = Object.assign({}, head, {prepared:POST_PENDING});
          delete pending.retryAt;
          delete pending.retryDelay;
          try {
            localStorage.setItem(key, JSON.stringify(pending));
          } catch (e) {
            // If storage can only hold a position, keep using the memory fallback.
            if (typeof stored?.body === "string") return false;
            return markOrdinaryPosition();
          }
          mem.delete(head.id);
          unpublished.delete(head);
          clearStorageFailure(head);
          return true;
        })) return {status:0};
        var result = await (useXHR ? original.transmit(head, matchForm, beforeCheck) : post(head, matchForm, params, beforeCheck, request));
        if (!protocol && (result.unknown || (result.cancelled && !result.unsent))) {
          return {status:result.status === 502 ? 502 : UNCONFIRMED, uncertain:true};
        }
        return result;
      }
      var result;
      if (request && target) activeRequests.set(target, request.abort);
      try { result = await sendHead(); }
      finally {
        if (request && target && activeRequests.get(target) === request.abort) activeRequests.delete(target);
      }
      if (usesReceipts(head) && result.unknown) head.verifyBeforeRetry = true;
      if (useXHR) original.onResult(result);
      var status = result.status;
      if (!shared && !result.saved && !result.cancelled) showStorageFailure(head, target);
      if (!result.saved && !result.cancelled && !result.uncertain && !rejected(status)) {
        if (useXHR && status >= 400 && !result.reported) notifyFailure(target, status);
        var canRelease = await deferRetry(head, result, target);
        if (useXHR) original.onQueued();
        if (canRelease && !head.verifyBeforeRetry) return;
        if (canRelease) head = null;
        // The stored POST may still be marked pending. Retry the in-memory
        // draft before another tab can interpret it as interrupted.
        else if (!navigator.onLine) await new Promise(function(resolve){ resumeOnline = resolve; });
        continue;
      }
      retry = null;
      var completed = new Promise(function(release){
        finished = {
          item:head, status:result.saved || result.cancelled ? 0 : status, form:target,
          notify:!useXHR || !result.reported, release:release, navigation:result.navigation
        };
      });
      // Keep the send turn until other tabs can see the terminal result.
      await withQueue(finishEntry);
      await completed;
      head = null;
    }
  }
  function flush(){
    var cleanup = finished ? withQueue(finishEntry) : Promise.resolve();
    if (!navigator.onLine) return cleanup;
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
            var q = await readQueue();
            if (!q || !q.length) return;
            var batch = new Set(q.map(function(item){ return draftId(item.id); }));
            turn = scheduleReplay(function(){ return replay(batch); });
          });
          await turn;
        } while (flushAgain && navigator.onLine);
      } finally { flushing = null; }
    })();
    return flushing;
  }
  async function deliver(entry, request, reportQueued){
    var turn;
    var form = request.form;
    await admit(async function(){
      if (request.signal.aborted) return;
      var q = await readQueue();
      if (q && !q.length && navigator.onLine) {
        try { position(entry, request.context); }
        catch (e) {
          await queueEntry(entry, request.context, form);
          reportQueued();
          return;
        }
        // Keep the live request's place until its tab gets the send turn.
        originals.set(draftId(entry.id), request);
        await storeEntry(entry, form);
        if (unpublished.has(entry)) liveOnly = entry;
        turn = scheduleReplay(async function(){
          try { await replay(new Set([draftId(entry.id)]), request); }
          finally {
            await withQueue(async function(){
              if (liveOnly === entry) liveOnly = null;
              if (mem.get(entry.id) === entry) await storeEntry(entry, form);
            });
          }
        });
      } else {
        // Keep the request headers in memory for the first queued fetch.
        var original = navigator.onLine && (!q || retryState(q[0]).at <= Date.now() ||
          (q[0].verifyBeforeRetry && !sameResponse(q[0], entry)));
        await queueEntry(entry, request.context, form, original ? request : {
          form:form, signal:request.signal, abort:request.abort
        });
        reportQueued();
      }
    });
    if (!turn && navigator.onLine) flush();
    await turn;
  }
  function heldDrafts(){
    return withQueue(function(){
      return load().filter(function(item){ return !!item.heldStatus; });
    });
  }
  async function recoverDraft(id){
    var recovered = await withQueue(function(){
      var items = load();
      var item = items.find(function(item){ return item.id === id && holdsForm(item); });
      if (!item) return false;
      if (shared) removeShared(ENTRY_PREFIX + id);
      mem.delete(id);
      sharedHolds.delete(id);
      updateUnconfirmedSaves(items.filter(function(draft){ return draft.id !== id; }));
      return true;
    });
    if (recovered && navigator.onLine) flush();
    return recovered;
  }
  function supportsAutosave(elt){
    if (!isAutosave(elt)) return false;
    var encoding = elt.closest ? elt.closest("[hx-encoding], [data-hx-encoding]") : elt;
    var enctype = encoding && (encoding.getAttribute("hx-encoding") || encoding.getAttribute("data-hx-encoding"));
    return (enctype || "").toLowerCase() !== "multipart/form-data" &&
      (elt.getAttribute("enctype") || "").toLowerCase() !== "multipart/form-data";
  }
  function matchesAutosave(request, path){
    var form = request && request.elt;
    return request && String(request.verb).toLowerCase() === "post" && supportsAutosave(form) &&
      typeof path === "string" && saveURL(path) === saveURL(form.getAttribute("hx-post"));
  }
  function reserveRequestSlot(form){
    // HTMX fires confirm after the debounce and before consulting hx-sync.
    // Give each trigger a request slot so HTMX encodes its current body now.
    if (requestSlots.has(form)) requestSlots.get(form).restore();
    var slot = document.createElement("span");
    slot.hidden = true;
    slot.id = "togavsu-autosave-" + queueId();
    var previous = form.getAttribute("hx-sync");
    var selector = "find #" + slot.id;
    form.appendChild(slot);
    form.setAttribute("hx-sync", selector);
    function restore(){
      if (requestSlots.get(form)?.elt !== slot) return;
      requestSlots.delete(form);
      if (form.getAttribute("hx-sync") === selector) {
        if (previous === null) form.removeAttribute("hx-sync");
        else form.setAttribute("hx-sync", previous);
      }
      slot.remove();
    }
    requestSlots.set(form, {elt:slot, restore:restore});
    Promise.resolve().then(restore);
  }
  document.addEventListener("htmx:confirm", function(e){
    var request = e.detail;
    if (!matchesAutosave(request, request && request.path) || !request.issueRequest) return;
    var issue = request.issueRequest;
    var issued = false;
    var continuation;
    Promise.resolve().then(function(){
      if (!e.defaultPrevented) issued = true;
    });
    request.issueRequest = function(skipConfirmation){
      if (issued) return continuation;
      issued = true;
      e.preventDefault();
      reserveRequestSlot(request.elt);
      continuation = issue.call(this, skipConfirmation);
      return continuation;
    };
  }, true);
  document.addEventListener("htmx:confirm", function(e){
    var request = e.detail;
    if (!e.defaultPrevented && matchesAutosave(request, request && request.path)) reserveRequestSlot(request.elt);
  });
  function captureXHRHeaders(xhr, initial){
    var headers = Object.assign(Object.create(null), initial);
    var names = new Map(Object.keys(headers).map(function(name){ return [name.toLowerCase(), name]; }));
    var set = xhr.setRequestHeader;
    xhr.setRequestHeader = function(name, value){
      set.call(this, name, value);
      var key = String(name).toLowerCase();
      var original = names.get(key);
      value = String(value).replace(/^[\t\r\n ]+|[\t\r\n ]+$/g, "");
      if (original) headers[original] += ", " + value;
      else {
        names.set(key, name);
        headers[name] = value;
      }
    };
    xhrHeaders.set(xhr, headers);
  }
  document.addEventListener("htmx:configRequest", function(e){
    var request = e.detail;
    if (!request) return;
    var elt = request.elt;
    var slot = requestSlots.get(elt);
    if (slot) slot.restore();
    if (!matchesAutosave(request, request.path) ||
        contentType(request.headers).split(";")[0].trim() !== "application/x-www-form-urlencoded") return;
    var url = elt.getAttribute("hx-post");
    var params = request.parameters;
    var headers = request.headers;
    if (!url || !params) return;
    registerHTMX();
    // The slot's XHR exists before HTMX opens it or sets any headers.
    if (slot && htmxAPI && htmxAPI.getInternalData) {
      var xhr = htmxAPI.getInternalData(slot.elt).xhr;
      if (xhr) captureXHRHeaders(xhr);
    }
    // Whole-form post: strip empty masked controls so they never overwrite sealed data;
    // strip file inputs entirely (answers come from the upload endpoint only).
    var root = elt;
    if (root && root.querySelectorAll) {
      var masked = maskedControls(root);
      request._togavsuMasked = masked.map(function(input){ return input.name; });
      for (var mi=0; mi<masked.length; mi++){
        var inp = masked[mi];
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
        if (!header(headers, "x-csrf-token")) headers["X-CSRF-Token"] = csrf;
        if (!params.csrf) params.csrf = csrf;
      }
      request._togavsuURL = url;
    } catch (err) {}
  });
  document.addEventListener("htmx:beforeRequest", function(e){
    var detail = e.detail;
    var request = detail && detail.requestConfig;
    var path = detail && detail.pathInfo ? detail.pathInfo.finalRequestPath : request && request.path;
    if (request && request._togavsuURL && matchesAutosave(request, path) && !xhrHeaders.has(detail.xhr)) {
      captureXHRHeaders(detail.xhr, request.headers);
    }
  }, true);
  document.addEventListener("htmx:abort", function(e){
    activeRequests.get(e.detail?.elt || e.target)?.();
  }, true);
  document.addEventListener("htmx:beforeSend", function(e){
    var detail = e.detail;
    var request = detail && detail.requestConfig;
    var path = detail && detail.pathInfo ? detail.pathInfo.finalRequestPath : request && request.path;
    if (!request || !request._togavsuURL || !matchesAutosave(request, path)) return;
    var xhr = detail.xhr;
    var send = xhr.send.bind(xhr);
    xhr.send = function(body){
      if (typeof body !== "string") return send(body);
      var params = new URLSearchParams(body);
      var posted = params.getAll("response_id");
      var credentials = credentialHeaders(request.elt);
      var entry = makeEntry(path, body, xhrHeaders.get(xhr), formIdentity(request.elt, posted.length ? posted : ""),
        !!xhr.withCredentials, credentials, request.elt.getAttribute("data-autosave-response"));
      if (!isWholeForm(entry)) return send(body);
      if (containsMaskedAnswer(params, request._togavsuMasked || [])) entry.memoryOnly = true;
      var queued = false;
      var settled = false;
      var cancel = new AbortController();
      var abort = xhr.abort.bind(xhr);
      xhr.abort = function(){
        if (abandoned || cancel.signal.aborted) return abort();
        // XHR does not emit abort before send() has started.
        try { return abort(); }
        finally { if (!cancel.signal.aborted) xhr.onabort?.(); }
      };
      var abandoned = false;
      var onload = xhr.onload;
      var onabort = xhr.onabort;
      xhr.onload = function(e){
        if (abandoned) return;
        settled = true;
        if (onload) onload.call(this, e);
      };
      xhr.onabort = function(e){
        if (abandoned) return;
        if (cancel.signal.aborted) return;
        if (response?.saved) { settleHTMX(true); return; }
        cancel.abort();
        if (!settled && onabort) onabort.call(this, e);
        else if (settled) window.htmx?.trigger(request.elt, "htmx:sendAbort", detail);
        settled = true;
      };
      // loadend hands a native timeout to the queue and settles HTMX after storage.
      xhr.ontimeout = null;
      function settleHTMX(saved){
        if (!settled && onload) {
          if (saved) {
            detail.successful = true;
            detail.failed = false;
          }
          // Complete HTMX's request bookkeeping without handling a response.
          function skipResponse(e){
            if (e.detail && e.detail.xhr === xhr) e.preventDefault();
          }
          request.elt.addEventListener("htmx:beforeOnLoad", skipResponse, true);
          try { onload.call(xhr); }
          finally { request.elt.removeEventListener("htmx:beforeOnLoad", skipResponse, true); }
          xhr.onload = null;
          settled = true;
        }
      }
      function stopRequest(){ xhr.abort(); }
      function clearActiveRequest(){
        if (activeRequests.get(request.elt) === stopRequest) activeRequests.delete(request.elt);
      }
      function reportQueued(){
        clearActiveRequest();
        if (cancel.signal.aborted || detail.queued) return;
        detail.queued = true;
        settleHTMX();
        window.htmx?.trigger(request.elt, "togavsu:autosaveQueued", detail);
      }
      var response;
      // Never call the native XHR send for an autosave. XHR follows 307/308
      // before exposing responseURL, potentially forwarding the draft and
      // its credentials. Fetch with a manual redirect keeps the POST at its
      // original URL. Bridge only a received response into HTMX bookkeeping.
      async function sendLive(signal, draft){
        if (xhr.readyState !== 1) return {status:0};
        var captured = xhrHeaders.get(xhr);
        var headers = replayHeaders(captured, false, credentials);
        var privateNames = new Set(credentials.map(function(name){ return name.toLowerCase(); }));
        for (var name of Object.keys(captured || {})) {
          if (isCredentialHeader(name, privateNames) && !/^(cookie2?$|proxy-|sec-)/i.test(name)) headers[name] = captured[name];
        }
        var remembered = csrfMemory.get(csrfKey(draft));
        var csrf = header(captured, "x-csrf-token") || remembered?.header || remembered?.body;
        if (csrf) {
          for (var name of Object.keys(headers)) {
            if (/^x-csrf-token(-uri-autoencoded)?$/i.test(name)) delete headers[name];
          }
          headers["X-CSRF-Token"] = csrf;
        }
        if (usesReceipts(draft)) Object.assign(headers, draftHeaders(draft, DRAFT_HEADER));
        var res;
        try {
          res = await fetch(draft.url, {method:"POST", headers:headers, body:body,
            credentials:requestCredentials(draft), redirect:"manual", signal:signal});
        } catch (e) { return {status:0, unknown:true}; }
        response = saveResult(draft, res.status, res.url, res.redirected || res.type === "opaqueredirect",
          function(name){ return res.headers.get(name); });
        // Never present an unconfirmed success or a redirect as a saved page.
        if (response.redirected || !res.status || (!response.saved && res.status >= 200 && res.status < 300)) {
          if (res.body) Promise.resolve().then(function(){ return res.body.cancel(); }).catch(function(){});
          return response;
        }
        var text;
        try { text = await res.text(); }
        catch (e) { return response; } // Acknowledgment headers remain authoritative.
        if (signal.aborted || cancel.signal.aborted) return response;
        var reported = false;
        function responseError(e){ if (e.detail?.xhr === xhr) reported = true; }
        // The native XHR is never transmitted. Shadow its read-only response
        // accessors on this instance for HTMX's existing response handler.
        // Keep HX navigation deferred until the queue has secured later edits.
        var nav = /^hx-(redirect|refresh|location)$/i;
        try {
          Object.defineProperties(xhr, {
            status:{value:res.status, configurable:true},
            statusText:{value:res.statusText || "", configurable:true},
            responseURL:{value:res.url || draft.url, configurable:true},
            responseText:{value:text, configurable:true},
            response:{value:text, configurable:true},
            readyState:{value:4, configurable:true}
          });
          xhr.getResponseHeader = function(name){ return nav.test(name) ? null : res.headers.get(name); };
          xhr.getAllResponseHeaders = function(){ return Array.from(res.headers.entries())
            .filter(function(pair){ return !nav.test(pair[0]); })
            .map(function(pair){ return pair.join(": "); }).join("\r\n"); };
          request.elt.addEventListener("htmx:responseError", responseError, true);
          xhr.onload?.();
        } catch (e) { /* A UI handler cannot undo a confirmed server save. */ }
        finally {
          request.elt.removeEventListener("htmx:responseError", responseError, true);
          response.reported = reported;
        }
        return response;
      }
      function transmit(draft, matchForm, beforeCheck){
        return watchSave(draft, matchForm, function(signal){ return sendLive(signal, draft); }, beforeCheck, function(){ return response; }, this);
      }
      function onResult(result){
        queued = !result.saved && !result.cancelled && !result.uncertain && !rejected(result.status);
        if (!queued) settleHTMX(result.saved);
      }
      if (!activeRequests.has(request.elt)) activeRequests.set(request.elt, stopRequest);
      return deliver(entry, {transmit:transmit, onResult:onResult, onQueued:reportQueued, form:request.elt, headers:xhrHeaders.get(xhr),
        context:navigationContext(entry, request.elt, detail.target),
        signal:cancel.signal, abort:stopRequest}, reportQueued).finally(function(){
        clearActiveRequest();
        if (queued) reportQueued();
      });
    };
  });
  window.addEventListener("storage", function(e){
    if (finished || e.key === null || e.key === ENTRY_PREFIX + waitingFor ||
        e.key === DONE_PREFIX + waitingFor || (e.key.startsWith(ENTRY_PREFIX) &&
          (markers.size || unconfirmedIDs.has(e.key.slice(ENTRY_PREFIX.length))))) flush();
  });
  window.addEventListener("online", function(){
    if (resumeOnline) {
      resumeOnline();
      resumeOnline = null;
    }
    return flush();
  });
  window.TogavsuFormsOffline = {enqueue:enqueue, flush:flush, heldDrafts:heldDrafts, recoverDraft:recoverDraft, key:KEY, csrfToken:csrfToken};
  function onLoad(){
    if (!navigator.onLine) return withQueue(readQueue);
    return flush();
  }
  if (document.readyState === "complete" || document.readyState === "interactive") onLoad();
  else document.addEventListener("DOMContentLoaded", onLoad);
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
	// Raw is an optional JSON client field. Prefer Answers.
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

const autosaveMaxBytes = 1 << 20

// DecodeAutosave reads exactly one JSON AutosavePatch object from r. Body is limited to maxBytes
// (1 MiB when maxBytes <= 0).
func DecodeAutosave(r io.Reader, maxBytes int64) (AutosavePatch, error) {
	if maxBytes <= 0 {
		maxBytes = autosaveMaxBytes
	}
	dec := json.NewDecoder(http.MaxBytesReader(nil, io.NopCloser(r), maxBytes))
	dec.UseNumber()
	var p *AutosavePatch
	if err := dec.Decode(&p); err != nil {
		return AutosavePatch{}, err
	}
	if p == nil {
		return AutosavePatch{}, errors.New("expected an autosave object")
	}
	if _, err := dec.Token(); err != io.EOF {
		if err == nil {
			err = errors.New("unexpected content after autosave object")
		}
		return AutosavePatch{}, err
	}
	return *p, nil
}

// AutosaveFunc loads current answers, applies a patch, and persists them.
// The module owns storage; this only shapes the HTTP dance.
type AutosaveFunc func(r *http.Request, patch AutosavePatch) (Answers, error)

// ErrAutosaveRejected marks a save that cannot succeed on retry. Wrap it to
// return HTTP 422 from AutosaveHandler or AutosaveHandlerForm.
var ErrAutosaveRejected = errors.New("autosave rejected")

// ErrAutosaveTransient marks a save error that can succeed on retry. Wrap it to
// return HTTP 503 from AutosaveHandler or AutosaveHandlerForm.
var ErrAutosaveTransient = errors.New("transient autosave failure")

// AutosaveHandler returns an http.Handler that decodes the whole-form autosave shape
// (JSON or application/x-www-form-urlencoded), calls save, and answers 204 (or 200 with
// the merged answers when ?echo=1) with X-Togavsu-Autosave: saved. Origin: null gets
// CORS so HTMX from sandboxed /p/ and /m/ pages can complete. Prefer AutosaveHandlerForm
// when the form definition is known (required for typed ParseFormAnswers and masked
// empty-preserve).
func AutosaveHandler(save AutosaveFunc) http.Handler {
	return AutosaveHandlerForm(Form{}, save)
}

// AutosaveHandlerForm is AutosaveHandler with a form definition so POSTs are parsed
// by field type and empty masked posts keep stored ciphertext (MergeFormSubmit).
func AutosaveHandlerForm(form Form, save AutosaveFunc) http.Handler {
	return autosaveHandler(form, memoryAutosaveDrafts(save))
}

// AutosaveHandlerWithAuthorization is AutosaveHandler with edit authorization
// and draft receipts.
func AutosaveHandlerWithAuthorization(save AutosaveFunc, authorize AutosaveAuthorize) http.Handler {
	return AutosaveHandlerFormWithAuthorization(Form{}, save, authorize)
}

// AutosaveHandlerFormWithAuthorization is AutosaveHandlerForm with edit
// authorization and draft receipts that last for the handler's lifetime. Use
// PostgresAutosaveHandlerForm to keep receipts through restarts and across instances.
func AutosaveHandlerFormWithAuthorization(form Form, save AutosaveFunc, authorize AutosaveAuthorize) http.Handler {
	return autosaveHandler(form, memoryAutosaveDrafts(save), authorize)
}

func autosaveHandler(form Form, drafts autosaveDrafts, authorize ...AutosaveAuthorize) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		applyFormsOpaqueCORS(w, r)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method == http.MethodGet && (r.Header.Get(autosavePrepareHeader) != "" || r.Header.Get(autosaveCheckHeader) != "") {
			id := r.Header.Get(autosavePrepareHeader)
			prepare := id != ""
			if !prepare {
				id = r.Header.Get(autosaveCheckHeader)
			}
			if !autosaveDraftID.MatchString(id) {
				http.Error(w, "invalid autosave draft", http.StatusBadRequest)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			r, scope, err := authorizeAutosave(r, authorize)
			if errors.Is(err, ErrAutosaveTransient) {
				http.Error(w, "save check failed", http.StatusServiceUnavailable)
				return
			}
			if prepare && scope == "" {
				http.Error(w, "save failed", http.StatusForbidden)
				return
			}
			status := "not-saved"
			if scope != "" {
				draft := autosaveDraft{scope: scope, id: id, revision: r.Header.Get(autosaveRevisionHeader)}
				receipt, err := drafts.check(r, draft, prepare)
				if err != nil {
					http.Error(w, "save check failed", http.StatusServiceUnavailable)
					return
				}
				if receipt.saved && (prepare || draft.revision == "" || receipt.matches(draft)) {
					status = "saved"
				}
				if prepare && receipt != (autosaveReceipt{}) {
					w.Header().Set(autosaveRevisionHeader, fmt.Sprint(receipt.revision))
				}
			}
			w.Header().Set("X-Togavsu-Autosave", status)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method != http.MethodPost && r.Method != http.MethodPut && r.Method != http.MethodPatch {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		id := r.Header.Get(autosaveDraftHeader)
		if id != "" && !autosaveDraftID.MatchString(id) {
			http.Error(w, "invalid autosave draft", http.StatusBadRequest)
			return
		}
		r, scope, err := authorizeAutosave(r, authorize)
		switch {
		case errors.Is(err, ErrAutosaveTransient):
			http.Error(w, "save failed", http.StatusServiceUnavailable)
			return
		case scope == "" && (id != "" || len(authorize) != 0):
			http.Error(w, "save failed", http.StatusForbidden)
			return
		}
		draft := autosaveDraft{scope: scope, id: id, revision: r.Header.Get(autosaveRevisionHeader)}
		r.Body = http.MaxBytesReader(w, r.Body, autosaveMaxBytes)
		patch, err := decodeAutosaveRequest(r, form)
		if err != nil {
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				http.Error(w, "autosave body is too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "invalid autosave body", http.StatusBadRequest)
			return
		}
		patch.form = form
		answers, err := drafts.apply(r, draft, patch)
		if err != nil && !errors.Is(err, errAutosaveDuplicate) {
			status := http.StatusBadRequest
			switch {
			case errors.Is(err, errAutosaveStale):
				http.Error(w, err.Error(), http.StatusConflict)
				return
			case errors.Is(err, ErrAutosaveRejected):
				status = http.StatusUnprocessableEntity
			case errors.Is(err, ErrAutosaveTransient):
				status = http.StatusServiceUnavailable
			case errors.Is(err, errAutosaveCommitUnknown):
				status = http.StatusGatewayTimeout
			}
			http.Error(w, "save failed", status)
			return
		}
		w.Header().Set("X-Togavsu-Autosave", "saved")
		if err == nil && strings.Contains(r.URL.RawQuery, "echo=1") {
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
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, If-Match, If-None-Match, If-Modified-Since, If-Unmodified-Since, X-CSRF-Token, HX-Request, HX-Current-URL, HX-Trigger, HX-Trigger-Name, HX-Target, HX-Prompt, HX-Boosted, HX-History-Restore-Request, X-Togavsu-Context-Token, X-Togavsu-Public-Step, X-Togavsu-Forms-Offline, "+autosaveDraftHeader+", "+autosaveFormHeader+", "+autosaveCheckHeader+", "+autosavePrepareHeader+", "+autosaveRevisionHeader)
	w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, POST, PUT, PATCH, OPTIONS")
	w.Header().Add("Access-Control-Expose-Headers", "Retry-After, X-Togavsu-Autosave, "+autosaveRevisionHeader+", HX-Redirect, HX-Refresh, HX-Location, HX-Trigger, HX-Trigger-After-Swap, HX-Trigger-After-Settle")
	w.Header().Add("Vary", "Origin")
}

func decodeAutosaveRequest(r *http.Request, form Form) (AutosavePatch, error) {
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return AutosavePatch{}, err
	}
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return AutosavePatch{}, io.ErrUnexpectedEOF
	}
	if strings.HasSuffix(media, "/json") || strings.HasSuffix(media, "+json") ||
		(media != "application/x-www-form-urlencoded" && media != "multipart/form-data" && trimmed[0] == '{') {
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
