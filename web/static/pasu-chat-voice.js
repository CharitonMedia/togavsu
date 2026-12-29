// PasuChatVoice: talk instead of typing. The microphone records until Done, the server turns the
// sound into words, and the words go into the message box to be read and fixed. Nothing is sent
// from here. The recording stays in this page until it has become words, so a failed try can be
// repeated without saying it all again.
//
//   var voice = window.PasuChatVoice.create({
//     root: element,          // [data-chat-voice], the line above the box
//     button: element,        // the microphone
//     csrf: "…",
//     api: api,               // api(method, path) of pasu-chat.js
//     chat: function () {},   // which chat is open
//     place: function () {},  // the same as a query, for the server
//     hear: function (text) {}, // puts the words in the box
//     changed: function () {},
//     say: function (text, action, run) {} // action is the label of a button
//   });
//   voice.busy()              // somebody talks, or the words are on their way
window.PasuChatVoice = (function () {
  "use strict";
  var kinds = ["audio/webm;codecs=opus", "audio/mp4", "audio/ogg;codecs=opus", "audio/webm"];

  function clock(seconds) {
    return Math.floor(seconds / 60) + ":" + String(Math.floor(seconds % 60)).padStart(2, "0");
  }

  // refused says why the browser gives no microphone, and what to do.
  function refused(e) {
    if (e && (e.name === "NotAllowedError" || e.name === "SecurityError")) return "Your browser is keeping the microphone from this page. Allow it in the browser's settings for this site, then press the microphone again.";
    if (e && (e.name === "NotFoundError" || e.name === "OverconstrainedError")) return "No microphone was found. Connect one, then press the microphone again.";
    if (e && e.name === "NotReadableError") return "Another program is using the microphone. Close it there, then try again.";
    return "The microphone did not start. Try again.";
  }

  function create(opts) {
    var root = opts.root, button = opts.button;
    var words = root.querySelector("[data-voice-words]");
    var time = root.querySelector("[data-voice-time]");
    var bars = root.querySelectorAll("[data-voice-level] i");
    var drop = root.querySelector("[data-voice-drop]");
    var go = root.querySelector("[data-voice-go]");
    // off, asking (for the microphone), on, typing, failed, or held: the words are here, but the
    // chat that they were said in is not open any more.
    var state = "off";
    var turn = 0; // what a cancelled turn still brings is let go
    var rec = null, stream = null, sound = null, chunks = [], started = 0, tick = null, meter = null, call = null, awake = null;
    var saidIn = "", place = "", text = "", most = 900;

    function busy() { return state !== "off"; }

    function show(next, line, yes, no) {
      state = next;
      root.hidden = next === "off";
      root.setAttribute("data-voice", next);
      words.textContent = line || "";
      go.hidden = !yes;
      go.textContent = yes || "";
      drop.hidden = !no;
      drop.textContent = no || "";
      button.setAttribute("aria-pressed", String(next === "on"));
      button.disabled = next !== "off" && next !== "on";
      button.setAttribute("aria-label", next === "on" ? "Done talking" : "Talk instead of typing");
      button.title = next === "on" ? "Done talking" : "Voice typing";
      opts.changed();
    }

    function quiet() {
      clearInterval(tick);
      if (stream) stream.getTracks().forEach(function (t) { t.onended = null; t.stop(); });
      if (meter) meter.close().catch(function () {});
      if (awake) awake.release().catch(function () {});
      tick = stream = meter = awake = rec = null;
    }

    function off() {
      turn++;
      if (call) call.abort();
      if (rec) { rec.onstop = null; if (rec.state !== "inactive") rec.stop(); }
      quiet();
      call = sound = null;
      chunks = [];
      text = "";
      show("off");
    }

    // level draws how loud it is, so that a dead microphone shows at once.
    function level() {
      var Sound = window.AudioContext || window.webkitAudioContext;
      if (!Sound) return function () {};
      try {
        meter = new Sound();
        var ear = meter.createAnalyser();
        // It is read ten times a second, and a shorter stretch of sound would let short sounds pass unseen.
        while (ear.fftSize < meter.sampleRate / 10) ear.fftSize *= 2;
        meter.createMediaStreamSource(stream).connect(ear);
        var wave = new Uint8Array(ear.fftSize), past = [];
        return function () {
          ear.getByteTimeDomainData(wave);
          var top = 0;
          for (var i = 0; i < wave.length; i++) top = Math.max(top, Math.abs(wave[i] - 128) / 128);
          past = past.concat(Math.min(1, top * 2)).slice(-bars.length);
          bars.forEach(function (bar, i) { bar.style.setProperty("--level", String(past[i] || 0)); });
        };
      } catch (e) { return function () {}; }
    }

    async function start() {
      var mine = ++turn;
      opts.say("");
      if (!navigator.mediaDevices || !window.MediaRecorder) {
        opts.say(window.isSecureContext ? "This browser can't record. Use a current Chrome, Edge, Firefox or Safari." : "Browsers give the microphone only to pages that open with https.");
        return;
      }
      saidIn = opts.chat();
      place = opts.place();
      show("asking", "Starting the microphone…", "", "Cancel");
      try {
        // Ask before anybody talks for nothing.
        var can = await opts.api("GET", "/voice" + place);
        if (mine !== turn) return;
        if (!can.ready) { off(); opts.say(can.why); return; }
        most = can.max_seconds;
        var got = await navigator.mediaDevices.getUserMedia({audio: {echoCancellation: true, noiseSuppression: true}});
        if (mine !== turn) { got.getTracks().forEach(function (t) { t.stop(); }); return; }
        stream = got;
        var kind = kinds.find(function (k) { return MediaRecorder.isTypeSupported(k); });
        rec = new MediaRecorder(stream, kind ? {mimeType: kind, audioBitsPerSecond: 32000} : {audioBitsPerSecond: 32000});
      } catch (e) {
        if (mine !== turn) return;
        off();
        opts.say(e && e.status ? e.message : refused(e));
        return;
      }
      chunks = [];
      rec.ondataavailable = function (e) { if (e.data && e.data.size) chunks.push(e.data); };
      rec.onstop = function () { // Done, the longest time, or a microphone that was unplugged
        sound = new Blob(chunks, {type: rec.mimeType.split(";")[0]});
        quiet();
        type();
      };
      rec.start(1000);
      started = Date.now();
      show("on", "Listening…", "Done", "Cancel");
      var draw = level();
      time.textContent = clock(0);
      tick = setInterval(function () {
        var seconds = (Date.now() - started) / 1000;
        time.textContent = clock(seconds);
        draw();
        if (seconds > most - 60) words.textContent = "Listening… " + clock(Math.max(0, most - seconds)) + " left";
        if (seconds >= most) done();
      }, 100);
      // A phone that goes to sleep stops the recording.
      if (navigator.wakeLock) navigator.wakeLock.request("screen").then(function (lock) { if (mine === turn && state === "on") awake = lock; else lock.release(); }, function () {});
    }

    function done() {
      if (state === "on" && rec && rec.state !== "inactive") rec.stop();
    }

    async function type() {
      var mine = ++turn;
      show("typing", "Turning it into words…", "", "Cancel");
      // The chat may have got a matter or a file since the first word.
      if (opts.chat() === saidIn) place = opts.place();
      call = new AbortController();
      try {
        var res = await fetch("/api/v1/pasu/chat/voice" + place, {method: "POST", credentials: "same-origin", signal: call.signal,
          headers: {Accept: "application/json", "Content-Type": sound.type, "X-CSRF-Token": opts.csrf}, body: sound});
        var out = await res.json().catch(function () { return null; });
        if (mine !== turn) return;
        if (!res.ok) throw new Error((out && (out.message || (out.error && out.error.message))) || "The recording did not become words.");
        text = ((out && out.text) || "").trim();
      } catch (e) {
        if (mine !== turn) return;
        call = null;
        show("failed", (e instanceof TypeError ? "Togavsu did not answer." : e.message) + " Your recording is still here.", "Try again", "Throw it away");
        return;
      }
      call = null;
      if (!text) { off(); opts.say("No words were heard. Check that the right microphone is on, then try again."); return; }
      if (opts.chat() === saidIn) { put(); return; }
      show("held", "You said this in another chat: “" + (text.length > 140 ? text.slice(0, 140) + "…" : text) + "”", "Put it here", "Throw it away");
    }

    function put() {
      var said = text;
      off();
      opts.hear(said);
    }

    button.addEventListener("click", function () { if (state === "on") done(); else if (state === "off") start(); });
    go.addEventListener("click", function () { if (state === "on") done(); else if (state === "failed") type(); else if (state === "held") put(); });
    drop.addEventListener("click", function () {
      if (state !== "on" || Date.now() - started < 10000) { off(); return; }
      // One wrong press must not lose what took minutes to say.
      rec.onstop = function () {
        var kept = new Blob(chunks, {type: rec.mimeType.split(";")[0]});
        off();
        opts.say("Thrown away. Nothing was typed.", "Use it after all", function () {
          if (busy()) return;
          sound = kept;
          type();
        });
      };
      rec.stop();
    });
    window.addEventListener("beforeunload", function (e) { if (state !== "off" && state !== "asking") e.preventDefault(); });
    return {busy: busy};
  }

  return {create: create};
})();
