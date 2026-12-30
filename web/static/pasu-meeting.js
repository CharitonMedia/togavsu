// The page of a meeting: it listens, and shows who has what and what was said while the meeting
// goes on. Everything that it shows comes from the server, so a reload loses nothing.
(function () {
  "use strict";
  var csrf = (document.querySelector('meta[name="csrf-token"]') || {}).content || "";
  var note = document.querySelector("[data-meet-note]");

  function say(text) {
    if (!note || note.textContent === (text || "")) return;
    note.textContent = text || "";
    note.hidden = !text;
  }

  async function api(method, path, body) {
    var set = {method: method, credentials: "same-origin", headers: {Accept: "application/json"}};
    if (method !== "GET") set.headers["X-CSRF-Token"] = csrf;
    if (body !== undefined) { set.headers["Content-Type"] = "application/json"; set.body = JSON.stringify(body); }
    var res = await fetch("/api/v1/pasu/meetings" + path, set);
    var out = await res.json().catch(function () { return null; });
    if (!res.ok) {
      var err = new Error((out && (out.message || (out.error && out.error.message))) || "That didn't work. Try again.");
      err.status = res.status;
      throw err;
    }
    return out;
  }

  document.querySelectorAll("[data-meet-new]").forEach(function (b) {
    b.addEventListener("click", async function () {
      b.disabled = true;
      try {
        var m = await api("POST", "", {bot_id: b.getAttribute("data-meet-new"), title: ""});
        window.location.href = "/pasu/meetings/" + encodeURIComponent(m.id) + "?listen=1";
      } catch (e) { say(e.message); b.disabled = false; }
    });
  });

  var root = document.querySelector("[data-pasu-meeting]");
  if (!root) return;
  var id = root.getAttribute("data-pasu-meeting");
  var at = function (name) { return root.querySelector("[data-meet-" + name + "]"); };
  var zone = document.documentElement.getAttribute("data-time-zone") || undefined;
  var m = null, lines = [], base = 0, sound = null, stage = "loading", starting = false, stopping = false, ending = false, inRound = false, away = "", hears = "", silent = "";
  var longest = 5 * 3600; // a bot listens no longer than this to one meeting
  var drawn = {cards: "", voices: "", sum: ""}, seenCards = null;

  function el(tag, className, text) {
    var x = document.createElement(tag);
    if (className) x.className = className;
    if (text !== undefined) x.textContent = text;
    return x;
  }

  function clock(s) {
    s = Math.max(0, Math.floor(s));
    var h = Math.floor(s / 3600), min = Math.floor(s / 60) % 60;
    return (h ? h + ":" + String(min).padStart(2, "0") : String(min)) + ":" + String(s % 60).padStart(2, "0");
  }

  function elapsed() { return (Date.now() - base) / 1000; }

  function person(uid) { return m.staff.filter(function (p) { return p.id === uid; })[0]; }

  function chip(p) {
    var c = el("span", "pasu-who" + (p ? "" : " is-nobody"), p ? p.initials : "?");
    c.setAttribute("aria-hidden", "true");
    if (p) c.setAttribute("data-tint", p.tint);
    return c;
  }

  // choose is a list of the staff, for whose voice it is or who gets a card.
  function choose(label, none, now, change) {
    var s = el("select");
    s.setAttribute("aria-label", label);
    s.appendChild(new Option(none, ""));
    m.staff.forEach(function (p) { s.appendChild(new Option(p.name, p.id, false, p.id === now)); });
    s.value = now || "";
    s.addEventListener("change", function () { s.disabled = true; change(s.value); });
    return s;
  }

  async function act(path, body) {
    try { take(await api("POST", "/" + id + path, body), true); say(""); }
    catch (e) { say(e.message); drawn = {cards: "", voices: "", sum: ""}; show(); }
  }

  // ---------------------------------------------------------------- what it shows

  // take keeps what the server says. whole means that all lines came along.
  function take(v, whole) {
    m = v;
    base = Date.now() - v.elapsed * 1000;
    if (whole) lines = v.lines;
    show();
  }

  function stageNow() {
    if (stopping && m.state !== "done") return "ending";
    if (sound && sound.on()) return "on"; // the server may think that the page is gone
    return m.state === "on" ? "start" : m.state;
  }

  function show() {
    if (!m) return;
    stage = stageNow();
    root.setAttribute("data-stage", stage);
    at("title").textContent = m.title;
    at("live").hidden = stage !== "on";
    at("start").hidden = stage !== "start" || !m.runs;
    at("round").hidden = stage !== "on" || !inRound;
    at("delete").hidden = stage !== "done" || !m.runs;
    var begun = m.pieces.length > 0 || m.cards.length > 0;
    at("over").hidden = !begun;
    at("rest").hidden = stage !== "ending" || !m.runs || !m.problem && !m.missing;
    at("go").textContent = begun ? "Go on listening" : "Start listening";
    at("start-title").textContent = begun ? "The meeting is still open" : "Put this phone or computer where it hears everybody";
    var day = new Date(m.started_at).toLocaleString([], {timeZone: zone, weekday: "long", month: "long", day: "numeric", hour: "numeric", minute: "2-digit"});
    at("line").textContent = stage === "on" ? (inRound ? m.bot_name + " is learning the voices." : m.bot_name + " is listening.") :
      stage === "ending" ? m.bot_name + " is writing it up" + (sound.waiting() ? ". Keep this page open until the rest of the sound is sent." : m.missing ? ". The phone or computer that listened still has " + (m.missing === 1 ? "one minute" : m.missing + " minutes") + " of it. Open this page there." :
        m.waiting ? ". " + (m.waiting === 1 ? "One minute" : m.waiting + " minutes") + " of sound to go." : ".") :
      stage === "done" ? day : m.runs ? "Ready when you are." : m.bot_name + " isn't listening right now.";
    var face = at("face").querySelector(".bot-look");
    if (face) face.setAttribute("href", "/ui/static/pasu-faces.svg#look-" + (stage === "on" || stage === "ending" ? "working" : "idle"));
    say(away || hears || silent || (stage !== "done" && m.problem) || "");
    voices();
    cards();
    said();
    var sum = JSON.stringify(m.summary);
    if (sum !== drawn.sum) {
      drawn.sum = sum;
      at("sum").hidden = !m.summary.length;
      at("summary").replaceChildren.apply(at("summary"), m.summary.map(function (s) { return el("li", "", s); }));
    }
  }

  function voices() {
    var is = JSON.stringify([m.voices, m.runs]);
    if (is === drawn.voices || document.activeElement && at("voices").contains(document.activeElement) && document.activeElement.tagName === "SELECT" && !document.activeElement.disabled) return;
    drawn.voices = is;
    at("voices").hidden = !m.voices.length;
    at("voices").replaceChildren.apply(at("voices"), m.voices.map(function (v) {
      var p = person(v.user_id), box = el("div", "meet-voice" + (p ? "" : " is-open"));
      box.appendChild(chip(p));
      if (p && !m.runs) box.appendChild(el("span", "", p.name));
      if (!p) {
        box.appendChild(el("span", "", "Who said"));
        box.appendChild(el("q", "", v.said.length > 60 ? v.said.slice(0, 60) + "…" : v.said));
      }
      if (m.runs) box.appendChild(choose("Whose voice is " + v.voice, p ? "Not them" : "Choose", v.user_id, function (uid) { act("/voices", {voice: v.voice, user_id: uid}); }));
      return box;
    }));
  }

  function day(s) {
    return new Date(s + "T12:00:00Z").toLocaleDateString([], {timeZone: "UTC", weekday: "short", month: "short", day: "numeric"});
  }

  function card(c) {
    var li = el("li", "meet-card" + (c.maybe ? " is-maybe" : "") + (c.off ? " is-off" : "") + (seenCards && !seenCards[c.id] ? " is-new" : ""));
    li.setAttribute("data-card", c.id);
    var title = el("a", "meet-card-title", c.title);
    title.href = "/pasu?view=firm&card=" + encodeURIComponent(c.task_id);
    li.appendChild(title);
    var facts = el("p", "meet-card-facts");
    if (c.maybe && !c.off) facts.appendChild(el("span", "meet-maybe", "Maybe"));
    if (c.due) facts.appendChild(el("span", "pasu-due", "Due " + day(c.due)));
    if (c.again) facts.appendChild(el("span", "pasu-lane-tag", "Was on the board already"));
    if (c.state === "done") facts.appendChild(el("span", "pasu-lane-tag", "Done"));
    li.appendChild(facts);
    if (c.maybe && !c.off) li.appendChild(el("p", "", c.why));
    if (c.quote) {
      var q = el("blockquote", "", (c.by ? c.by + ": " : "") + "“" + c.quote + "” "), when = el("a", "", clock(c.at));
      when.href = "#at-" + Math.floor(c.at);
      when.addEventListener("click", function (e) { e.preventDefault(); goTo(c.at); });
      q.appendChild(when);
      li.appendChild(q);
    }
    if (m.runs && !c.again && c.state !== "done") {
      var foot = el("p", "meet-card-foot"), press = function (text, decision) {
        var b = el("button", "", text);
        b.type = "button";
        b.addEventListener("click", function () { foot.querySelectorAll("button, select").forEach(function (x) { x.disabled = true; }); act("/cards", {card_id: c.id, decision: decision}); });
        foot.appendChild(b);
      };
      if (c.off) press("Put it back", "back");
      else {
        foot.appendChild(choose("Who does it: " + c.title, "Nobody yet", c.who, function (uid) { act("/cards", {card_id: c.id, decision: "give", user_id: uid}); }));
        if (c.maybe) press("It’s right", "right");
        press("Not a task", "off");
      }
      li.appendChild(foot);
    }
    return li;
  }

  function cards() {
    at("cards-empty").hidden = m.cards.length > 0 || stage === "start" && !m.pieces.length;
    if (stage === "done") at("cards-empty").textContent = "No assignments were heard.";
    var is = JSON.stringify([m.cards, m.runs]);
    if (is === drawn.cards || document.activeElement && document.activeElement.tagName === "SELECT" && !document.activeElement.disabled && at("people").contains(document.activeElement)) return;
    drawn.cards = is;
    var groups = {}, order = [], live = 0;
    m.cards.forEach(function (c) {
      var key = c.off ? "off" : c.who || "nobody";
      if (!groups[key]) { groups[key] = []; order.push(key); }
      groups[key].push(c);
      if (!c.off) live++;
    });
    var place = function (key) { return key === "nobody" ? 1 : key === "off" ? 2 : 0; };
    order.sort(function (a, b) { return place(a) - place(b); });
    at("count").hidden = !live;
    at("count").textContent = live;
    at("undo").hidden = !m.runs || !m.cards.some(function (c) { return !c.off && !c.again; });
    at("people").replaceChildren.apply(at("people"), order.map(function (key) {
      var box = el("section", "meet-person"), p = person(key), h = el("h4");
      box.setAttribute("data-person", key);
      if (key !== "off") h.appendChild(chip(p));
      h.appendChild(document.createTextNode((p ? p.name : key === "off" ? "Taken off the board" : "Nobody yet") + " (" + groups[key].length + ")"));
      box.appendChild(h);
      var ul = el("ul");
      groups[key].forEach(function (c) { ul.appendChild(card(c)); });
      box.appendChild(ul);
      return box;
    }));
    seenCards = {};
    m.cards.forEach(function (c) { seenCards[c.id] = true; });
  }

  function said() {
    var list = at("lines"), is = JSON.stringify(lines);
    if (is === list.getAttribute("data-is")) return;
    list.setAttribute("data-is", is);
    var low = list.scrollHeight - list.scrollTop - list.clientHeight < 60;
    at("lines-empty").hidden = lines.length > 0;
    list.replaceChildren.apply(list, lines.map(function (l) {
      var li = el("li"), t = el("time", "", clock(l.at));
      li.id = "at-" + Math.floor(l.at);
      li.appendChild(t);
      if (l.who) li.appendChild(el("b", "", l.who));
      li.appendChild(document.createTextNode(l.text));
      return li;
    }));
    if (low) list.scrollTop = list.scrollHeight;
  }

  // goTo shows what was said at a time: the last line that began by then.
  function goTo(s) {
    var line = null;
    lines.forEach(function (l) { if (Math.floor(l.at) <= Math.floor(s)) line = l; });
    var li = line && document.getElementById("at-" + Math.floor(line.at));
    if (!li) return;
    at("words").open = true;
    history.replaceState(null, "", "#" + li.id);
    window.location.replace("#" + li.id);
    li.scrollIntoView({block: "center"});
  }

  // ---------------------------------------------------------------- listening

  var bars = at("level").querySelectorAll("i"), past = [];

  function makeSound() {
    return window.PasuMeetingSound.create({
      meeting: id, csrf: csrf, clock: elapsed,
      level: function (v) {
        past = past.concat(v).slice(-bars.length);
        bars.forEach(function (b, i) { b.style.setProperty("--level", String(past[i] || 0)); });
        at("time").textContent = clock(elapsed());
      },
      pulse: function (is) {
        var text = is.silent ? "Nothing has been heard for a while. Is the microphone on, and near enough?" : "";
        if (text !== silent) { silent = text; show(); }
      },
      roundOver: roundDone,
      lost: function () { hears = "The microphone stopped. " + m.bot_name + " takes it again as soon as it can."; show(); },
      back: function (gap) {
        if (gap < 10) { hears = ""; show(); return; }
        var long = gap < 90 ? "about " + Math.round(gap / 10) * 10 + " seconds" : "about " + Math.round(gap / 60) + " minutes";
        hears = "The microphone was off for " + long + ". What was said then is missing, so say again what matters.";
        inRound = false;
        show();
        setTimeout(function () { hears = ""; show(); }, 60000);
      },
      sent: function (left, why) {
        away = !why ? "" : why === "signed out" ? "You were signed out. Sign in again in another tab. The meeting is kept here meanwhile." :
          "No connection. " + m.bot_name + " still listens, and the sound is kept here until it is back.";
        show();
      },
      refused: function (text) {
        away = text;
        show();
        if (stopping && !ending) end(false); // the bot needn't wait for that piece
      }
    });
  }

  async function start() {
    if (starting || !m || !m.runs || m.state !== "on") return;
    if (!window.PasuMeetingSound.possible()) {
      say(window.isSecureContext ? "This browser can't record. Use a current Chrome, Edge, Firefox or Safari." : "Browsers give the microphone only to pages that open with https.");
      return;
    }
    starting = true;
    at("go").disabled = true;
    try {
      inRound = m.pieces.length === 0 && sound.fresh();
      if (!await sound.start(inRound)) inRound = false;
      hears = "";
    } catch (e) {
      inRound = false;
      hears = e && (e.name === "NotAllowedError" || e.name === "SecurityError") ? "The microphone is blocked for this page. Allow it in the browser, then press Start listening." :
        e && e.name === "NotFoundError" ? "No microphone was found." : "The microphone did not start. Try again.";
    }
    starting = false;
    at("go").disabled = false;
    show();
  }

  function roundDone() {
    if (!inRound) return;
    inRound = false;
    sound.roundDone();
    show();
  }

  async function end(now) {
    stopping = ending = true;
    inRound = false;
    show();
    await sound.stop();
    for (;;) {
      try { take(await api("POST", "/" + id + "/end", {rest: sound.rest(), now: !!now}), true); break; }
      catch (e) {
        if (e.status && e.status < 500 && e.status !== 401 && e.status !== 403) { say(e.message); break; }
        away = "No connection. The meeting is kept here, and it is sent as soon as there is one. Keep this page open.";
        show();
        await new Promise(function (done) { setTimeout(done, 5000); });
      }
    }
    ending = false;
  }

  at("go").addEventListener("click", start);
  at("round-done").addEventListener("click", roundDone);
  at("round-skip").addEventListener("click", roundDone);
  at("end").addEventListener("click", function () {
    if (window.confirm("End the meeting? " + m.bot_name + " stops listening and writes it up.")) end(false);
  });
  at("over").addEventListener("click", function () { end(false); });
  at("now").addEventListener("click", function () {
    if (window.confirm("Finish now? What isn't written down yet is left out.")) end(true);
  });
  at("undo").addEventListener("click", function () {
    if (window.confirm("Take all of this meeting's tasks off the board? You can put each one back.")) act("/cards", {card_id: "", decision: "off"});
  });
  at("delete").addEventListener("click", async function () {
    if (!window.confirm("Delete what was said, for good? The tasks stay on the board.")) return;
    try { await api("DELETE", "/" + id); window.location.href = "/pasu/meetings"; } catch (e) { say(e.message); }
  });
  window.addEventListener("beforeunload", function (e) { if (sound && (sound.on() || sound.waiting())) e.preventDefault(); });

  // Somebody who sits in a meeting is not idle, so the shell must not sign them out.
  setInterval(function () { if (sound && sound.on()) document.dispatchEvent(new Event("mousemove")); }, 30000);

  async function look() {
    if (document.visibilityState === "visible" || sound.on()) {
      try {
        var v = await api("GET", "/" + id + "?from_line=" + lines.length); // without the lines
        if (v.version !== m.version) v = await api("GET", "/" + id);
        take(v, v.lines.length === v.line_count);
        if (sound.on() && !stopping && v.state !== "on" && v.elapsed > longest) end(false);
      }
      catch (e) { if (e.status === 404) { say("This meeting was deleted."); return; } }
    }
    setTimeout(look, stage === "done" ? 15000 : 3000);
  }

  (async function () {
    sound = makeSound();
    try { take(await api("GET", "/" + id), true); } catch (e) { say(e.message); return; }
    if (m.runs) await sound.left(m.pieces);
    show();
    if (window.location.hash.indexOf("#at-") === 0) goTo(Number(window.location.hash.slice(4)));
    if (new URLSearchParams(window.location.search).get("listen")) {
      history.replaceState(null, "", window.location.pathname);
      start();
    }
    setTimeout(look, 3000);
  })();
})();
