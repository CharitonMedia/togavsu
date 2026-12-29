// The Bots page: give a bot a job, see what came of it, and what a bot knows and may do.
//
// What holds here (P07-04):
// - A model that is picked is saved as the person's own choice for that bot's next job. It
//   changes nothing for others, and nothing about jobs that wait or run.
// - A choice that can't be used any more stays in view and holds the job back. What was written
//   stays in the box, nothing is started, and no other model takes its place.
(function () {
  "use strict";
  var root = document.querySelector("[data-pasu-bots]");
  if (!root) return;
  var csrf = (document.querySelector('meta[name="csrf-token"]') || {}).content || "";
  var base = "/api/v1/pasu/bots";
  var isAdmin = root.dataset.botsAdmin === "true";
  var at = function (name) { return root.querySelector("[data-" + name + "]"); };

  var noticeEl = at("bots-notice");
  var form = at("bot-run-form");
  var inputEl = at("bot-run-input");
  var pickEl = at("bot-pick");
  var matterEl = at("bot-run-matter");
  var startBtn = at("bot-run-submit");
  var saveOffer = at("bot-save-offer");
  var saveEl = at("bot-run-save");
  var saveWhere = at("bot-save-where");
  var saveKind = at("bot-save-kind");
  var namespaceEl = at("bot-run-namespace");
  var saveName = at("bot-save-name");
  var blockedEl = at("bot-blocked");
  var filterEl = at("bots-filter");
  var jobsEl = at("bot-runs");
  var emptyEl = at("bot-runs-empty");
  var moreBtn = at("bot-runs-more");
  var aboutEl = at("bot-about");
  var learned = at("learned");
  var notesEl = at("bot-notes");
  var notesNs = at("bot-icm-ns");
  var notesList = at("bot-icm-list");
  var notesMatter = at("bot-icm-matter");
  var archivedEl = at("bots-archived");
  var seesEl = at("bot-sees");
  var everyEl = at("bot-every"); // a job that a bot does again and again
  var regularEl = at("bots-regular");

  var me = null;
  var bots = []; // the ones that can be given a job, or were once
  var bot = null; // the one that the next job goes to
  var picker = null;
  var poll = null;
  var opening = 0;
  var coming = false; // another bot was picked and isn't here yet, so nothing starts

  async function api(method, path, body, from) {
    var options = {method: method, credentials: "same-origin", headers: {Accept: "application/json"}};
    if (method !== "GET") options.headers["X-CSRF-Token"] = csrf;
    if (body !== undefined) {
      options.headers["Content-Type"] = "application/json";
      options.body = JSON.stringify(body);
    }
    var res = await fetch((from || base) + path, options);
    var out = await res.json().catch(function () { return null; });
    if (!res.ok) {
      var err = new Error((out && (out.message || (out.error && out.error.message))) || "That could not be done.");
      err.status = res.status;
      throw err;
    }
    return out;
  }

  // pages reads a whole list, one page after the other.
  async function pages(route, key, mark) {
    var rows = [], cursor = "";
    for (;;) {
      var page = (await api("GET", route + (cursor ? "&cursor=" + encodeURIComponent(cursor) : "")))[key] || [];
      if (!page.length) return rows;
      rows.push.apply(rows, page);
      var next = page[page.length - 1][mark];
      if (!next || next === cursor) return rows;
      cursor = next;
    }
  }

  function make(tag, className, text) {
    var el = document.createElement(tag);
    if (className) el.className = className;
    if (text) el.textContent = text;
    return el;
  }

  function button(label, run, className) {
    var b = make("button", className, label);
    b.type = "button";
    b.addEventListener("click", async function () {
      b.disabled = true;
      try { await run(); } catch (e) { notice(e.message); }
      b.disabled = false;
    });
    return b;
  }

  // written is something that a model wrote, drawn as headings, lists and tables.
  function written(text) {
    return window.PasuMarkdown ? window.PasuMarkdown.render(text) : make("p", "", text);
  }

  function fold(title, inside, open) {
    var d = make("details");
    d.open = !!open;
    d.appendChild(make("summary", "", title));
    d.appendChild(inside);
    return d;
  }

  function notice(text) {
    noticeEl.textContent = text || "";
    noticeEl.hidden = !text;
  }

  function hold(text) {
    blockedEl.textContent = text ? text + " What you wrote is kept." : "";
    blockedEl.hidden = !text;
    ready();
  }

  function held() {
    var sel = picker ? picker.getSelection() : null;
    return !!(sel && sel.blocked) || !blockedEl.hidden;
  }

  function ready() {
    startBtn.disabled = coming || !bot || !bot.enabled || bot.archived || !picker || !picker.getSelection() || held();
  }

  function when(value) {
    var d = new Date(value);
    if (!Number.isFinite(d.getTime())) return value || "";
    var zone = document.documentElement.getAttribute("data-time-zone") || undefined; // the firm's
    var day = function (x) { return x.toLocaleDateString([], {timeZone: zone}); };
    var time = d.toLocaleTimeString([], {timeZone: zone, hour: "numeric", minute: "2-digit"});
    return day(d) === day(new Date()) ? time : d.toLocaleDateString([], {timeZone: zone, month: "short", day: "numeric"}) + ", " + time;
  }

  var whose = {user: "your notes", firm: "the firm's notes", matter: "the matter's notes"};

  // ---------------------------------------------------------------- the bots

  function option(b) { return new Option(b.name + (b.enabled ? "" : " (paused)"), b.id); }

  async function loadBots() {
    var all = await pages("?include_archived=true", "bots", "id");
    bots = all.filter(function (b) { return !b.archived; });
    pickEl.replaceChildren();
    var shown = filterEl.value;
    filterEl.replaceChildren(new Option("Every bot", ""));
    bots.forEach(function (b) { pickEl.appendChild(option(b)); filterEl.appendChild(new Option(b.name, b.id)); });
    filterEl.value = shown;
    if (bot) pickEl.value = bot.id;
    if (archivedEl) drawArchived(all.filter(function (b) { return b.archived; }));
  }

  function mayEdit(b) { return b.kind === "firm" ? isAdmin : !me || b.owner_id === me.id; }

  function drawArchived(gone) {
    var list = at("bots-archived-list");
    archivedEl.hidden = !gone.length;
    list.replaceChildren();
    gone.forEach(function (b) {
      var li = make("li", "", b.name + (b.role ? ", " + b.role : "") + " ");
      if (mayEdit(b)) li.appendChild(button("Bring back", async function () {
        await api("PATCH", "/" + encodeURIComponent(b.id), {version: b.version, archived: false});
        notice(b.name + " is back.");
        await loadBots();
        if (window.PasuRail) window.PasuRail.refresh();
      }));
      list.appendChild(li);
    });
  }

  async function openBot(id) {
    var mine = ++opening, next;
    coming = true;
    pickEl.value = id;
    ready();
    try {
      next = await api("GET", "/" + encodeURIComponent(id));
    } catch (e) {
      if (mine === opening) {
        coming = false;
        pickEl.value = bot ? bot.id : ""; // the one that a job still goes to
        ready();
      }
      throw e;
    }
    if (mine !== opening) return;
    coming = false;
    bot = next;
    pickEl.value = bot.id;
    drawSave();
    drawEvery();
    drawAbout();
    picker.reset();
    hold("");
    // What was saved is enough to show the choice. The list of models is asked for only when
    // somebody opens it (P05-02).
    var sel = bot.selection;
    if (sel && sel.connection_id && sel.model) {
      picker.setSavedSelection(sel, null);
      var why = picker.blockedReason();
      if (sel.blocked) hold(why || "The model that you picked can't be used any more. Pick another.");
      else if (why) hold(why);
    }
    if (!bot.enabled) hold(bot.name + " is paused.");
    ready();
  }

  // drawSave offers only the places where this bot may write.
  function drawSave() {
    var places = (bot.effective_write_namespaces || []).filter(function (ns) { return whose[ns] && (ns !== "matter" || matterEl.value); });
    var was = namespaceEl.value;
    namespaceEl.replaceChildren();
    places.forEach(function (ns) { namespaceEl.appendChild(new Option(whose[ns], ns)); });
    namespaceEl.value = places.indexOf(was) >= 0 ? was : places[0] || "";
    saveOffer.hidden = !places.length;
    if (!places.length) saveEl.checked = false;
    saveWhere.hidden = !saveEl.checked;
  }

  function drawAbout() {
    if (!aboutEl) return;
    aboutEl.hidden = false;
    at("bot-about-title").textContent = "What " + bot.name + " knows and may do";
    var reads = (bot.effective_read_namespaces || []).filter(function (ns) { return whose[ns]; }).map(function (ns) { return whose[ns]; });
    var writes = (bot.effective_write_namespaces || []).filter(function (ns) { return whose[ns]; }).map(function (ns) { return whose[ns]; });
    var list = function (all) { return all.length < 2 ? all.join("") : all.slice(0, -1).join(", ") + " and " + all[all.length - 1]; };
    at("bot-effective").textContent = (reads.length ? "It reads " + list(reads) + ". " : "It reads no notes. ") +
      (writes.length ? "It can save something in " + list(writes) + ", and only after you say yes. " : "It can't save anything. ") +
      "It can't change tasks, files or records.";
    if (aboutEl.open) loadLearned();
  }

  // ---------------------------------------------------------------- jobs

  var states = {
    queued: "Waiting its turn", running: "Working on it", awaiting_approval: "Needs you", complete: "Done",
    failed: "Didn't finish", paused: "Stopped partway", cancelled: "Stopped"
  };

  function drawJob(r) {
    var li = make("li", "bots-job-card is-" + r.state);
    var of = bots.find(function (b) { return b.id === r.bot_id; });
    var head = make("p", "bots-job-head");
    if (of && of.face && window.PasuRail) head.appendChild(window.PasuRail.face(of.face, r.state === "running" ? "working" : r.state === "awaiting_approval" ? "asking" : "idle"));
    head.appendChild(make("b", "", r.bot_name || (of && of.name) || "A bot"));
    head.appendChild(make("span", "bots-state", states[r.state] || r.state));
    head.appendChild(make("time", "muted", when(r.created_at)));
    li.appendChild(head);
    li.appendChild(make("p", "bots-asked", r.input));

    var asks = r.state === "awaiting_approval" && r.pending_approval;
    var acts = make("div", "bots-acts");
    var act = function (path, body, done) {
      return async function () {
        await api("POST", "/runs/" + encodeURIComponent(r.id) + path, body);
        notice(done);
        await loadJobs(false, r.id);
        if (window.PasuRail) window.PasuRail.refresh();
      };
    };
    var others = r.sees_days && me && r.actor_id !== me.id;
    if (others) li.appendChild(make("p", "muted", "What it wrote is only for the person who asked."));
    if (asks && !others) {
      li.appendChild(make("p", "", (r.bot_name || "It") + " wants to save this in " + (whose[asks.target_namespace] || "the notes") + ", as " + asks.target_path + "."));
      li.appendChild(fold("Read it first", written(asks.payload || r.output || ""), true));
      acts.appendChild(button("Yes, save it", act("/approve", {decision: "approve"}, "Saved."), "bots-yes"));
      acts.appendChild(button("No", act("/approve", {decision: "deny"}, "Nothing was saved.")));
    } else if (r.output) {
      li.appendChild(fold("Read what it wrote", written(r.output)));
    }
    if (r.error) li.appendChild(make("p", "bots-why", r.error));
    if (r.shown) li.appendChild(fold("Check it against your tasks and dates", written(r.shown)));

    if (r.state === "queued" || r.state === "running" || asks) acts.appendChild(button("Stop", act("/cancel", undefined, "Stopped.")));
    // A job that was turned down is over. One that broke off carries on from the last step that
    // it noted, and any other starts again.
    var denied = r.pending_approval && r.pending_approval.status === "denied";
    if (!denied && (r.state === "failed" || r.state === "paused" || r.state === "cancelled")) {
      var midway = r.state !== "cancelled" && (r.checkpoints || []).some(function (c) { return c && c.status === "started"; });
      acts.appendChild(button(midway ? "Carry on where it stopped" : "Try again", async function () {
        if (r.bot_id && (coming || !bot || r.bot_id !== bot.id)) {
          if (changing) empty(); // the form no longer changes the other bot's regular job
          await openBot(r.bot_id);
          if (!bot || bot.id !== r.bot_id) return; // somebody picked another one meanwhile
        }
        if (held()) { notice(blockedEl.textContent || "Pick a model first."); return; }
        var sel = picker.getSelection();
        await act(midway ? "/resume" : "/retry", sel && sel.connection_id && sel.model ? {
          connection_id: sel.connection_id, connection_revision: sel.connection_revision, model: sel.model, effort: sel.effort
        } : {}, midway ? "It carries on." : "It starts again.")();
      }));
    }
    if (acts.children.length) li.appendChild(acts);

    var how = [r.model + (r.effort ? ", " + r.effort + " effort" : ""), "over " + r.connection_id];
    if (r.matter_id) how.push("about a matter, so only over a connection that may read client files");
    if (r.actor_id && me && r.actor_id !== me.id) how.push("asked by someone else");
    li.appendChild(fold("How it was done", make("p", "muted", how.join(" · "))));
    return li;
  }

  var jobs = [];
  var reading = 0;

  // loadJobs reads the next older jobs, or the newest again. Those keep the older ones that
  // were opened, and one of these that can have changed is read by itself.
  async function loadJobs(older, touched) {
    var mine = ++reading;
    var out = await api("GET", "/runs?bot_id=" + encodeURIComponent(filterEl.value) + (older && jobs.length ? "&cursor=" + encodeURIComponent(jobs[jobs.length - 1].id) : ""));
    if (mine !== reading) return;
    var got = out.runs || [];
    var known = {};
    got.forEach(function (r) { known[r.id] = true; });
    var rest = jobs.filter(function (r) { return !known[r.id]; });
    if (!older && out.more) {
      rest = await Promise.all(rest.map(function (r) {
        if (r.id !== touched && ["queued", "running", "awaiting_approval"].indexOf(r.state) < 0) return r;
        return api("GET", "/runs/" + encodeURIComponent(r.id)).catch(function () { return r; });
      }));
      if (mine !== reading) return;
    }
    if (older || !jobs.length || !out.more) moreBtn.hidden = !out.more;
    jobs = older ? rest.concat(got) : out.more ? got.concat(rest) : got;
    drawJobs();
  }

  function drawJobs() {
    // What somebody opened to read stays open when the list is drawn again.
    var open = {};
    jobsEl.querySelectorAll("details").forEach(function (d) { if (d.open && d.dataset.of) open[d.dataset.of] = true; });
    var first = jobs.filter(function (r) { return r.state === "awaiting_approval"; });
    jobsEl.replaceChildren();
    first.concat(jobs.filter(function (r) { return r.state !== "awaiting_approval"; })).forEach(function (r) {
      var li = drawJob(r);
      li.querySelectorAll("details").forEach(function (d, i) {
        d.dataset.of = r.id + i + r.state;
        if (open[d.dataset.of]) d.open = true;
      });
      jobsEl.appendChild(li);
    });
    emptyEl.hidden = jobs.length > 0;
    if (poll) clearTimeout(poll);
    poll = null;
    if (jobs.some(function (r) { return r.state === "queued" || r.state === "running"; })) poll = setTimeout(again, 2500);
  }

  function again() {
    if (root.isConnected === false) return; // the page was drawn anew
    if (document.hidden) { poll = setTimeout(again, 2500); return; }
    loadJobs().catch(function () { poll = setTimeout(again, 10000); });
  }

  form.addEventListener("submit", async function (e) {
    e.preventDefault();
    if (!bot || coming) return;
    var who = bot; // another one may be picked while this job is sent
    var sel = picker.getSelection();
    if (!sel) { notice("Pick a model first."); return; }
    if (sel.blocked) { hold(sel.blocked_reason); return; }
    if (changing && !everyEl.value) { notice("Pick how often under When, or press Leave it as it was."); everyEl.focus(); return; }
    var body = {
      input: inputEl.value, matter_id: matterEl.value || "",
      connection_id: sel.connection_id, connection_revision: sel.connection_revision, model: sel.model, effort: sel.effort,
      requested_action: "", action_namespace: "", action_path: "",
      sees_days: seesEl ? Number(seesEl.value) : 0
    };
    if (saveEl.checked) {
      var slug = saveName.value.trim().toLowerCase().replace(/\.md$/, "").replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "");
      if (!slug) { notice("Give what it writes a name."); saveName.focus(); return; }
      body.requested_action = "icm_write";
      body.action_namespace = namespaceEl.value;
      if (saveKind.value === "skill") {
        if (body.matter_id) { notice("Steps for bots are for the whole office. Pick The office under About."); return; }
        body.action_path = (body.action_namespace === "firm" ? "skill-drafts/" : "skills/") + slug + "/SKILL.md";
        body.input = "Write only reusable SKILL.md Markdown for " + slug + ", with when to use it, the steps, and how to check the result. Leave out names and private details.\n" + body.input;
      } else {
        body.action_path = "outputs/" + slug + ".md";
      }
    }
    startBtn.disabled = true;
    try {
      if (everyEl && everyEl.value) { await setUp(body, who); return; }
      var run = await api("POST", "/" + encodeURIComponent(who.id) + "/runs", body);
      empty();
      notice((run.state === "queued" ? who.name + " starts as soon as it is its turn." : who.name + " is working on it.") + (run.warnings && run.warnings.length ? " " + run.warnings.join(" ") : ""));
      if (filterEl.value && filterEl.value !== who.id) filterEl.value = "";
      await loadJobs();
      if (window.PasuRail) window.PasuRail.refresh();
    } catch (err) {
      notice(err.message); // what was written stays, and nothing else is tried
      if (err.status === 409 && bot === who) hold(err.message);
    } finally {
      ready();
    }
  });

  // empty makes the form ready for another job.
  function empty() {
    changing = null;
    inputEl.value = "";
    saveEl.checked = false;
    saveName.value = "";
    matterEl.value = "";
    if (everyEl) { everyEl.value = ""; seesEl.value = "0"; }
    drawSave();
    drawEvery();
  }

  // ---------------------------------------------------------------- regular jobs

  var schedules = "/api/v1/pasu/schedules";
  var changing = null; // the regular job that the form changes

  function drawEvery() {
    if (!everyEl) return;
    var every = everyEl.value;
    at("bot-on-week").hidden = every !== "week";
    at("bot-on-month").hidden = every !== "month";
    at("bot-clock").hidden = at("bot-tell-offer").hidden = !every;
    at("bot-change-off").hidden = !changing;
    startBtn.textContent = changing ? "Save" : every ? "Set it up" : "Start";
    var grant = at("bot-grant"); // a bot works by itself only when that is allowed
    grant.hidden = !every || !bot || bot.background_grant;
    grant.replaceChildren();
    if (grant.hidden) return;
    grant.append(bot.name + " may not work by itself yet. ");
    var of = bot;
    if (mayEdit(of)) grant.append(button("Allow it", async function () {
      var now = await api("PATCH", "/" + encodeURIComponent(of.id), {version: of.version, background_grant: true});
      if (bot === of) bot = now; // unless another one was picked meanwhile
      drawEvery();
      notice(now.name + " may do regular jobs now.");
    }));
    else grant.append("An administrator can allow it.");
  }

  function clock(at) {
    var p = at.split(":");
    return new Date(Date.UTC(2026, 1, 1, p[0], p[1])).toLocaleTimeString([], {timeZone: "UTC", hour: "numeric", minute: "2-digit"});
  }

  function often(s) {
    var day = new Date(Date.UTC(2026, 1, 1 + s.weekday)).toLocaleDateString([], {timeZone: "UTC", weekday: "long"}); // a Sunday, and on
    return {day: "Every day", weekday: "Every weekday", week: "Every " + day, month: "Every month on day " + s.day}[s.every] + " at " + clock(s.at);
  }

  function setOf(s) {
    var set = {};
    ["bot_id", "input", "matter_id", "sees_days", "connection_id", "connection_revision", "model", "effort", "requested_action", "action_namespace", "action_path",
      "every", "weekday", "day", "at", "tell", "paused"].forEach(function (k) { if (s[k] !== undefined) set[k] = s[k]; });
    return set;
  }

  async function setUp(job, who) {
    var set = Object.assign(job, {
      bot_id: who.id, every: everyEl.value, weekday: Number(at("bot-weekday").value), day: Number(at("bot-day").value),
      at: at("bot-at").value, tell: at("bot-tell").value, paused: false
    });
    var saved = changing ? await api("PUT", "/" + encodeURIComponent(changing.id), Object.assign({version: changing.version}, set), schedules) :
      await api("POST", "", set, schedules);
    empty();
    notice(who.name + " does this " + often(saved).replace("Every", "every") + ". Next: " + when(saved.next_at) + ".");
    await loadRegular();
  }

  async function loadRegular() {
    if (!regularEl) return;
    var all = (await api("GET", "", undefined, schedules)).schedules;
    var list = at("bots-regular-list");
    regularEl.hidden = !all.length;
    list.replaceChildren();
    all.forEach(function (s) { list.appendChild(regular(s)); });
  }

  function regular(s) {
    var li = make("li", "bots-job-card" + (s.paused ? " is-paused" : ""));
    var of = bots.find(function (b) { return b.id === s.bot_id; });
    var head = make("p", "bots-job-head");
    if (of && of.face && window.PasuRail) head.appendChild(window.PasuRail.face(of.face, "idle"));
    head.appendChild(make("b", "", (of && of.name) || "A bot that is gone"));
    head.appendChild(make("span", "bots-state", s.paused ? "Paused" : often(s)));
    if (s.next_at) head.appendChild(make("time", "muted", "Next: " + when(s.next_at)));
    li.appendChild(head);
    li.appendChild(make("p", "bots-asked", s.input));
    if (s.problem) li.appendChild(make("p", "bots-why", "Last time: " + s.problem));
    var acts = make("div", "bots-acts");
    var route = "/" + encodeURIComponent(s.id);
    acts.appendChild(button("Do it now", async function () {
      await api("POST", route + "/run", undefined, schedules);
      notice("It is under Jobs.");
      await loadJobs();
    }));
    acts.appendChild(button(s.paused ? "Start again" : "Pause", async function () {
      await api("PUT", route, Object.assign(setOf(s), {version: s.version, paused: !s.paused}), schedules);
      notice(s.paused ? "It goes on as before." : "It is paused.");
      await loadRegular();
    }));
    if (of) acts.appendChild(button("Change", function () { return change(s); }));
    acts.appendChild(button("Delete", async function () {
      if (!window.confirm("Delete this regular job? What it did stays under Jobs.")) return;
      await api("DELETE", route, undefined, schedules);
      if (changing && changing.id === s.id) empty();
      notice("It is deleted.");
      await loadRegular();
    }));
    li.appendChild(acts);
    return li;
  }

  // change puts a regular job back in the form.
  async function change(s) {
    await openBot(s.bot_id);
    if (!bot || bot.id !== s.bot_id) return; // somebody picked another one meanwhile
    if (s.matter_id) await fillMatters();
    changing = s;
    fill(s);
    picker.setSavedSelection({connection_id: s.connection_id, connection_revision: s.connection_revision, model: s.model, effort: s.effort || ""}, null);
    drawEvery();
    ready();
    form.scrollIntoView({block: "center"});
    inputEl.focus();
  }

  function fill(s) {
    // The list of matters may not go back to an older one.
    if (s.matter_id && !Array.prototype.some.call(matterEl.options, function (o) { return o.value === s.matter_id; })) {
      matterEl.appendChild(new Option("The matter of this job", s.matter_id));
    }
    matterEl.value = s.matter_id || "";
    seesEl.value = String(s.sees_days || 0);
    everyEl.value = s.every;
    at("bot-weekday").value = String(s.weekday);
    at("bot-day").value = String(s.day || 1);
    at("bot-at").value = s.at;
    at("bot-tell").value = s.tell;
    var skill = /\/SKILL\.md$/.test(s.action_path || "");
    inputEl.value = skill ? s.input.replace(/^Write only reusable SKILL\.md[^\n]*\n/, "") : s.input;
    saveEl.checked = !!s.requested_action;
    saveKind.value = skill ? "skill" : "note";
    saveName.value = (s.action_path || "").replace(/\/SKILL\.md$/, "").replace(/\.md$/, "").replace(/^.*\//, "").replace(/-/g, " ");
    drawSave();
    if (s.action_namespace) namespaceEl.value = s.action_namespace;
    drawEvery();
  }

  if (everyEl) {
    everyEl.addEventListener("change", drawEvery);
    at("bot-change-off").addEventListener("click", empty);
  }

  // matters fills a list of matters when somebody goes to it, or when it is called.
  function matters(select, first) {
    async function fill() {
      select.removeEventListener("focus", fill);
      try {
        var page = await api("GET", "/matters", undefined, "/api/v1");
        var was = select.value;
        select.replaceChildren(new Option(first, ""));
        (page.data || []).forEach(function (m) { select.appendChild(new Option(m.name || m.number || m.id, m.id)); });
        select.value = was;
      } catch (e) { notice(e.message); select.addEventListener("focus", fill); }
    }
    select.addEventListener("focus", fill);
    return fill;
  }
  var fillMatters = matters(matterEl, "The office");
  matterEl.addEventListener("change", function () {
    if (bot) drawSave();
  });
  saveEl.addEventListener("change", function () { saveWhere.hidden = !saveEl.checked; });
  pickEl.addEventListener("change", function () { openBot(pickEl.value).catch(function (e) { notice(e.message); }); });
  filterEl.addEventListener("change", function () { jobs = []; loadJobs().catch(function (e) { notice(e.message); }); });
  moreBtn.addEventListener("click", function () { loadJobs(true).catch(function (e) { notice(e.message); }); });

  // ---------------------------------------------------------------- what it learned

  var learning = 0;
  async function loadLearned(command, name, version) {
    if (!bot || !learned) return;
    var mine = ++learning, id = bot.id;
    var items = at("learned-items");
    var status = at("learned-status");
    try {
      var out = command ? await api("PUT", "/icm", {namespace: "learned", scope_id: id, path: name, content: command, expected_version: version}) :
        await api("GET", "/icm?namespace=learned&scope_id=" + encodeURIComponent(id));
      if (mine !== learning || bot.id !== id) return;
      var state = out.learning;
      var skills = Object.entries(state.skills || {});
      status.textContent = skills.length ? "" : "Nothing yet. It learns when you correct its work.";
      items.replaceChildren();
      skills.forEach(function (entry) {
        var name = entry[0], skill = entry[1];
        var ask = function (label, what) {
          return button(label, async function () {
            if (what === "forget" && !window.confirm("Forget this for good?")) return;
            await loadLearned(what, name, state.version);
          });
        };
        var card = make("section", "bots-note");
        card.appendChild(make("h5", "", name.replace(/[-_]/g, " ")));
        if (skill.text) card.appendChild(written(skill.text));
        var acts = make("div", "bots-acts");
        if (skill.pending) {
          card.appendChild(make("p", "", "It would like to change this to:"));
          card.appendChild(written(skill.pending));
          acts.appendChild(ask("Yes, keep it", "approve"));
          acts.appendChild(ask("No", "reject"));
        }
        if (skill.history && skill.history.length) {
          var old = make("div");
          skill.history.forEach(function (text) { old.appendChild(written(text)); });
          card.appendChild(fold("How it was before", old));
          acts.appendChild(ask("Go back to that", "rollback"));
        }
        acts.appendChild(ask("Forget", "forget"));
        card.appendChild(acts);
        items.appendChild(card);
      });
    } catch (err) {
      if (mine === learning) status.textContent = err.message;
    }
  }

  // ---------------------------------------------------------------- notes

  // Two notes are read before every answer. The rest is what jobs saved, for people to read.
  var standing = {"CONTEXT.md": "What to know", "AGENTS.md": "How to work"};
  var says = {
    user: "Only you see these. Your own bots read the first two before every answer.",
    firm: "Everyone in the firm can read these, and an administrator writes them. Keep client information out of them.",
    matter: "These are about one matter. A bot reads them only in that matter's chats and jobs, over connections that may read client files."
  };

  function place() { return {namespace: notesNs.value, scope_id: notesNs.value === "matter" ? notesMatter.value : ""}; }

  async function loadNotes() {
    var of = place();
    at("bot-icm-about").hidden = of.namespace !== "matter";
    at("bot-icm-says").textContent = says[of.namespace];
    if (of.namespace === "matter" && !of.scope_id) { notesList.replaceChildren(); return; }
    var docs = await pages("/icm?namespace=" + of.namespace + (of.scope_id ? "&scope_id=" + encodeURIComponent(of.scope_id) : ""), "documents", "path");
    var now = place();
    if (now.namespace !== of.namespace || now.scope_id !== of.scope_id) return;
    notesList.replaceChildren();
    var may = of.namespace !== "firm" || isAdmin;
    Object.keys(standing).forEach(function (path) {
      var doc = docs.find(function (d) { return d.path === path; }) || {path: path, content: "", version: 0};
      notesList.appendChild(note(doc, of, may));
    });
    docs.filter(function (d) { return !standing[d.path]; }).forEach(function (d) { notesList.appendChild(note(d, of, may)); });
  }

  function note(doc, of, may) {
    var li = make("li", "bots-note");
    var name = standing[doc.path] || doc.path.replace(/^outputs\//, "").replace(/\/SKILL\.md$/, "").replace(/\.md$/, "").replace(/[-_]+/g, " ");
    li.appendChild(make("h5", "", name));
    if (standing[doc.path]) li.appendChild(make("p", "muted", "Bots read this before every answer."));
    var gone = !doc.content.trim();
    if (gone) li.appendChild(make("p", "muted", doc.version ? "Empty now." : "Nothing here yet."));
    else if (standing[doc.path]) li.appendChild(written(doc.content));
    else li.appendChild(fold("Read it", written(doc.content)));

    // A note that somebody else changed in the meantime is never written over.
    var save = async function (text, done) {
      await api("PUT", "/icm", Object.assign({path: doc.path, content: text, expected_version: doc.version}, of));
      notice(done);
      await loadNotes();
    };
    var before = (doc.history || []).filter(function (h) { return h.content; }).reverse();
    if (before.length) {
      var list = make("div", "bots-learned");
      before.forEach(function (h) {
        var old = make("section", "bots-note");
        old.appendChild(make("p", "muted", "Until it was changed, from " + when(new Date(h.updated_at / 1000).toISOString())));
        old.appendChild(written(h.content));
        if (may) old.appendChild(button("Go back to this", function () { return save(h.content, "The note is as it was."); }));
        list.appendChild(old);
      });
      li.appendChild(fold("How it was before", list));
    }
    if (!may) return li;
    var acts = make("div", "bots-acts");
    acts.appendChild(button(gone ? "Write it" : "Change", function () {
      var box = make("textarea");
      box.rows = Math.min(20, doc.content.split("\n").length + 3);
      box.maxLength = 32000;
      box.value = doc.content;
      box.setAttribute("aria-label", name);
      var row = make("div", "bots-acts");
      row.appendChild(button("Save", function () { return save(box.value, "The note is saved."); }, "bots-yes"));
      row.appendChild(button("Cancel", function () { li.replaceWith(note(doc, of, may)); }));
      li.replaceChildren(make("h5", "", name), box, row);
      box.focus();
    }));
    if (!gone) acts.appendChild(button("Take it out", async function () {
      if (!window.confirm("Take out what this note says? You can bring it back under How it was before.")) return;
      await save("", "The note is empty now.");
    }));
    li.appendChild(acts);
    return li;
  }

  if (notesEl) {
    var read = function () {
      notesList.replaceChildren(); // what is on view belongs to the place that was picked
      loadNotes().catch(function (e) { notice(e.message); });
    };
    matters(notesMatter, "Pick a matter");
    notesEl.addEventListener("toggle", function () { if (notesEl.open) read(); });
    notesNs.addEventListener("change", read);
    notesMatter.addEventListener("change", read);
    if ((window.location || {}).hash === "#bot-notes") notesEl.open = true;
  }
  if (aboutEl) aboutEl.addEventListener("toggle", function () { if (aboutEl.open && bot) loadLearned(); });

  // ---------------------------------------------------------------- the model

  if (!window.PasuPicker) { notice("The list of models could not be loaded."); return; }
  function picked(sel) {
    var why = sel ? sel.blocked_reason : "";
    hold(why || (bot && !bot.enabled ? bot.name + " is paused." : ""));
  }
  picker = window.PasuPicker.create({
    mount: at("bot-picker"),
    label: "Model",
    load: function () {
      var q = [];
      if (bot) q.push("bot_id=" + encodeURIComponent(bot.id));
      if (matterEl.value) q.push("matter_id=" + encodeURIComponent(matterEl.value));
      if (seesEl && seesEl.value !== "0") q.push("sees_days=" + seesEl.value);
      return window.PasuPicker.pages(function (cursor) {
        return api("GET", "/models?" + q.concat(cursor ? ["cursor=" + encodeURIComponent(cursor)] : []).join("&"));
      });
    },
    onChange: async function (sel) {
      picked(sel);
      if (!bot || coming || !sel) return;
      try {
        await api("PUT", "/" + encodeURIComponent(bot.id) + "/selection", {
          connection_id: sel.connection_id, connection_revision: sel.connection_revision, model: sel.model, effort: sel.effort});
      } catch (err) { notice(err.message); }
    },
    onRefresh: picked
  });

  (async function () {
    try {
      var res = await fetch("/api/v1/me", {credentials: "same-origin", headers: {Accept: "application/json"}});
      me = await res.json();
    } catch (e) { me = null; }
    try {
      await loadBots();
      var wanted = new URLSearchParams((window.location || {}).search || "").get("bot");
      var named = bots.find(function (b) { return b.id === wanted; });
      if (named) filterEl.value = named.id;
      if (bots.length) await openBot((named || bots.find(function (b) { return b.enabled; }) || bots[0]).id);
      var from = new URLSearchParams((window.location || {}).search || "").get("ready");
      var option = named && everyEl && from && document.querySelector('[data-bot-ready] option[value="' + from.replace(/[^a-z]/g, "") + '"]');
      if (option && option.dataset.job) { // a bot that was made from a ready one, with the job that suits it
        fill(JSON.parse(option.dataset.job));
        notice(named.name + " is ready, and here is its regular job. Change what you like and press Set it up, or press the bot at the left to talk.");
      }
      await Promise.all([loadJobs(), loadRegular()]);
    } catch (e) { notice(e.message); }
  })();
})();
