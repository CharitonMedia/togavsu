// Records a meeting in pieces of about a minute and brings each to the server. A piece is kept in
// this browser from its first seconds until the server has it, so a lost connection, a closed tab
// or a dead battery costs at most the last few seconds.
window.PasuMeetingSound = (function () {
  "use strict";

  var kinds = ["audio/webm;codecs=opus", "audio/webm", "audio/mp4", "audio/ogg;codecs=opus"];
  var pieceSeconds = 60, longest = 75, keepEvery = 5000;

  // ---------------------------------------------------------------- what this browser keeps

  // shelf keeps pieces in the browser's database. Without one they stay in memory.
  function shelf(meeting) {
    var memory = {};
    var open = new Promise(function (done) {
      try {
        var ask = window.indexedDB.open("togavsu-meetings", 1);
        ask.onupgradeneeded = function () { ask.result.createObjectStore("pieces"); };
        ask.onsuccess = function () { done(ask.result); };
        ask.onerror = ask.onblocked = function () { done(null); };
      } catch (e) { done(null); }
    });
    function key(n) { return meeting + "/" + String(n).padStart(5, "0"); }
    async function run(mode, fn) {
      var db = await open;
      if (!db) return undefined;
      return new Promise(function (done) {
        try {
          var tx = db.transaction("pieces", mode), ask = fn(tx.objectStore("pieces"));
          tx.oncomplete = function () { done(ask && ask.result); };
          tx.onerror = tx.onabort = function () { done(undefined); };
        } catch (e) { done(undefined); }
      });
    }
    return {
      put: function (p) { memory[p.n] = p; return run("readwrite", function (s) { return s.put(p, key(p.n)); }); },
      drop: function (n) { delete memory[n]; return run("readwrite", function (s) { return s.delete(key(n)); }); },
      all: async function () {
        var kept = await run("readonly", function (s) { return s.getAll(IDBKeyRange.bound(meeting + "/", meeting + "/~")); });
        (kept || []).forEach(function (p) { if (!memory[p.n]) memory[p.n] = p; });
        return Object.keys(memory).map(function (n) { return memory[n]; }).sort(function (a, b) { return a.n - b.n; });
      }
    };
  }

  // ---------------------------------------------------------------- bringing them to the server

  function courier(opts, kept) {
    var ready = {}; // pieces that are whole, by number
    var busy = false, wait = 0, timer = null;

    function left() { return Object.keys(ready).length; }

    async function go() {
      if (busy) return;
      busy = true;
      clearTimeout(timer);
      while (left()) {
        var n = Math.min.apply(null, Object.keys(ready).map(Number)), p = ready[n], sound = new Blob(p.chunks, {type: p.type});
        var res = null, out = null;
        if (sound.size) {
          try {
            res = await fetch("/api/v1/pasu/meetings/" + opts.meeting + "/pieces/" + n + "?at=" + p.at.toFixed(2) + "&seconds=" + Math.max(p.seconds, .1).toFixed(2), {
              method: "PUT", credentials: "same-origin", headers: {Accept: "application/json", "Content-Type": p.type.split(";")[0], "X-CSRF-Token": opts.csrf}, body: sound});
            out = await res.json().catch(function () { return null; });
          } catch (e) { res = null; }
        }
        // A refusal that would come again is final. Everything else is tried until it works.
        var final = !sound.size || res && (res.ok || [400, 404, 409, 413, 422].indexOf(res.status) >= 0);
        if (final) {
          wait = 0;
          delete ready[n];
          await kept.drop(n);
          if (res && !res.ok) opts.refused((out && (out.message || (out.error && out.error.message))) || "The meeting didn't take a piece of the sound.");
          else opts.sent(left(), "");
          continue;
        }
        wait = Math.min(wait ? wait * 2 : 2, 30);
        opts.sent(left(), res && (res.status === 401 || res.status === 403) ? "signed out" : "offline");
        break;
      }
      busy = false;
      if (left()) timer = setTimeout(go, wait * 1000);
    }

    window.addEventListener("online", function () { wait = 0; go(); });
    return {add: function (p) { ready[p.n] = p; go(); }, left: left, rest: function () { return Object.keys(ready).map(Number).filter(function (n) { return ready[n].chunks.length; }); }, go: function () { wait = 0; go(); }};
  }

  // ---------------------------------------------------------------- listening

  // create makes the recorder of one meeting. clock answers the meeting's seconds so far.
  function create(opts) {
    var kept = shelf(opts.meeting), post = courier(opts, kept);
    var stream = null, meter = null, ear = null, wave = null, awake = null, tick = null;
    var now = null, next = 1, quiet = 0, heardAt = 0, loud = 0, beat = 0, on = false, stops = 0, reviving = false, going = [];

    // record starts one piece. The recorder hands over what it has every few seconds.
    function record(n) {
      var type = kinds.find(function (k) { return MediaRecorder.isTypeSupported(k); }) || "";
      var set = {audioBitsPerSecond: 32000};
      if (type) set.mimeType = type;
      var rec = new MediaRecorder(stream, set);
      var p = {n: n, at: opts.clock(), seconds: 0, type: rec.mimeType || type || "audio/webm", chunks: []};
      var began = performance.now();
      rec.ondataavailable = function (e) {
        if (!e.data || !e.data.size) return;
        p.chunks.push(e.data);
        p.seconds = (performance.now() - began) / 1000;
        beat = Date.now();
        kept.put(p);
      };
      var over = new Promise(function (done) { rec.onstop = function () { p.seconds = Math.min((performance.now() - began) / 1000, 178); post.add(p); done(); }; });
      rec.start(keepEvery);
      var one = {rec: rec, piece: p, over: over, began: began};
      going.push(one);
      over.then(function () { going.splice(going.indexOf(one), 1); });
      return one;
    }

    function finish(one) {
      if (one && one.rec.state !== "inactive") one.rec.stop();
      return one ? one.over : Promise.resolve();
    }

    // turn starts the next piece before it ends the last one, so that no word falls between.
    function turn() {
      var old = now;
      try { now = record(next); next++; } catch (e) {
        finish(old).then(function () { if (on) { now = record(next); next++; } });
        return;
      }
      setTimeout(function () { finish(old); }, 300);
    }

    function look() {
      var top = 0;
      if (ear && meter.state === "running") {
        ear.getByteTimeDomainData(wave);
        for (var i = 0; i < wave.length; i++) top = Math.max(top, Math.abs(wave[i] - 128) / 128);
      } else top = .5; // nobody can tell, so only the clock cuts
      loud = Math.max(loud * .995, top);
      quiet = top < Math.max(.02, loud * .12) ? quiet + 1 : 0;
      if (top > .01) heardAt = Date.now();
      opts.level(Math.min(1, top * 3));
      var long = now ? (performance.now() - now.began) / 1000 : 0;
      if (now && now.piece.n > 0 && (long > longest || long > pieceSeconds - 15 && quiet >= 4)) turn(); // between two sentences
      if (now && now.piece.n === 0 && long > 170) opts.roundOver();
      opts.pulse({silent: Date.now() - heardAt > 45000});
      if (Date.now() - beat > 20000) revive();
    }

    // revive takes the microphone again, after a phone slept or another program had it. What came
    // before is a piece of its own, and the page says how long nobody listened.
    async function revive() {
      if (!on || reviving || document.visibilityState !== "visible") return;
      reviving = true;
      var old = now, from = beat;
      now = null;
      finish(old);
      free();
      try {
        if (!await open()) { reviving = false; return; }
        now = record(next);
        next++;
        heardAt = beat = Date.now();
        opts.back((beat - from) / 1000);
      } catch (e) { beat = Date.now(); opts.lost(); } // tried again in a while
      reviving = false;
      stay();
    }

    async function stay() {
      if (!on || !navigator.wakeLock || document.visibilityState !== "visible" || awake && !awake.released) return;
      try { awake = await navigator.wakeLock.request("screen"); } catch (e) { awake = null; }
      if (!on && awake) { awake.release().catch(function () {}); awake = null; }
    }

    // open takes the microphone, and gives it back at once when the meeting ended meanwhile.
    async function open() {
      var before = stops;
      // Voices across a table: no echo to take out, and no quiet voice to take for noise.
      var got = await navigator.mediaDevices.getUserMedia({audio: {echoCancellation: false, noiseSuppression: false, autoGainControl: true}});
      if (stops !== before) { got.getTracks().forEach(function (t) { t.stop(); }); return false; }
      stream = got;
      stream.getAudioTracks()[0].onended = function () { opts.lost(); revive(); };
      var Sound = window.AudioContext || window.webkitAudioContext;
      if (Sound) {
        meter = new Sound();
        ear = meter.createAnalyser();
        while (ear.fftSize < meter.sampleRate / 10) ear.fftSize *= 2; // all of the sound between two looks
        wave = new Uint8Array(ear.fftSize);
        meter.createMediaStreamSource(stream).connect(ear);
      }
      return true;
    }

    function free() {
      if (stream) stream.getTracks().forEach(function (t) { t.onended = null; t.stop(); });
      if (meter) meter.close().catch(function () {});
      stream = meter = ear = null;
    }

    function close() {
      on = false;
      clearInterval(tick);
      free();
      if (awake) awake.release().catch(function () {});
      awake = now = null;
    }

    document.addEventListener("visibilitychange", function () {
      stay();
      if (on && (Date.now() - beat > 10000 || stream && stream.getAudioTracks()[0].readyState === "ended")) revive();
    });
    document.addEventListener("click", function () { if (meter && meter.state === "suspended") meter.resume(); });

    return {
      // left brings what an earlier visit to this page could not, and says how many pieces there are.
      left: async function (known) {
        var mine = await kept.all();
        mine.forEach(function (p) { if (known.indexOf(p.n) < 0) post.add(p); else kept.drop(p.n); });
        next = Math.max.apply(null, [0].concat(known, mine.map(function (p) { return p.n; }))) + 1;
        return mine.length;
      },
      start: async function (round) {
        if (!await open()) return false;
        try { if (round) now = record(0); else { now = record(next); next++; } } catch (e) { free(); throw e; }
        on = true;
        heardAt = beat = Date.now();
        tick = setInterval(look, 100);
        stay();
        return true;
      },
      roundDone: turn,
      stop: async function () {
        clearInterval(tick);
        on = false;
        stops++; // a microphone that is only being asked for isn't taken any more
        await Promise.all(going.map(finish)); // the one before may still be ending
        close();
      },
      on: function () { return on; },
      waiting: post.left,
      again: post.go,
      rest: post.rest,
      fresh: function () { return next === 1; } // nothing was said yet
    };
  }

  return {create: create, possible: function () { return !!(navigator.mediaDevices && window.MediaRecorder); }};
})();
