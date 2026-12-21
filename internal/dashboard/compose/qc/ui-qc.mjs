// UI visual QC for the ui assignment: opens every shell screen and admin tab as each
// role in headless Chrome, records status, title and console/page errors, failed
// requests and CSP violations, and saves a screenshot of each.
//
//   node ui-qc.mjs plan.json out-dir
//
// plan.json comes from TestUIVisualQC: {base, sessions: {role: [cookie...]}, pages:
// [{name, role, path, expect, width, action, steps, texts, absent}]}. steps are forms
// to submit in turn ({name, click, texts}): each click must land on a 200 page with no
// error notice and the step's texts, and saves <page>-<step>.png. texts must show on
// the page at the end and absent must not. Exit 1 on any unexpected status or error.
import fs from "node:fs";
import path from "node:path";
import { createRequire } from "node:module";

const require = createRequire(process.env.QC_NODE_MODULES ? path.join(process.env.QC_NODE_MODULES, "x.js") : import.meta.url);
const puppeteer = require("puppeteer-core");

const [planFile, outDir] = process.argv.slice(2);
const plan = JSON.parse(fs.readFileSync(planFile, "utf8"));
fs.mkdirSync(outDir, { recursive: true });
const browser = await puppeteer.launch({
  executablePath: process.env.CHROME || "/usr/bin/google-chrome",
  args: ["--no-sandbox", "--disable-gpu", "--font-render-hinting=none"],
});
// missingTexts names each of texts the page doesn't show and each of absent it does.
async function missingTexts(page, texts, absent) {
  if (!(texts || []).length && !(absent || []).length) return [];
  const shown = await page.evaluate(() => document.body ? document.body.innerText : "");
  return [
    ...(texts || []).filter((t) => !shown.includes(t)).map((t) => `the page doesn't show "${t}"`),
    ...(absent || []).filter((t) => shown.includes(t)).map((t) => `the page shows "${t}"`),
  ];
}
const results = [];
let failed = 0;
for (const pg of plan.pages) {
  const ctx = await browser.createBrowserContext();
  const page = await ctx.newPage();
  await page.setViewport({ width: pg.width || 1366, height: pg.height || 900 });
  const base = new URL(plan.base);
  const cookies = (plan.sessions[pg.role] || []).map((c) => ({ name: c.name, value: c.value, domain: base.hostname, path: "/", httpOnly: true }));
  if (cookies.length) await page.setCookie(...cookies);
  const problems = [];
  page.on("console", (m) => {
    if (m.type() !== "error" && m.type() !== "warn" && m.type() !== "warning") return;
    // Chrome logs the document's own expected 403/404 as a console error; that is the
    // status under test, checked below, not a page fault.
    const loc = m.location() || {};
    if ((pg.expect || 200) !== 200 && loc.url === plan.base + pg.path && /Failed to load resource/.test(m.text())) return;
    problems.push(`console.${m.type()}: ${m.text()}`);
  });
  page.on("pageerror", (e) => problems.push(`pageerror: ${e.message}`));
  page.on("requestfailed", (r) => problems.push(`requestfailed: ${r.url()} ${r.failure() && r.failure().errorText}`));
  page.on("response", (r) => {
    const u = r.url();
    if (r.status() >= 400 && u !== plan.base + pg.path) problems.push(`subresource ${r.status()}: ${u}`);
  });
  let status = 0;
  try {
    const res = await page.goto(plan.base + pg.path, { waitUntil: "networkidle0", timeout: 30000 });
    status = res ? res.status() : 0;
    if (pg.action === "search") {
      await page.click("#search-q");
      await page.keyboard.type(pg.query, { delay: 30 });
      await page.waitForSelector("#search-results a[role=option], #search-results .hint", { timeout: 5000 });
      await page.keyboard.press("ArrowDown");
      await new Promise((r) => setTimeout(r, 300));
    } else if (pg.action === "bell") {
      await page.click(".bell summary");
      await page.waitForSelector("#notify-panel .notifications, #notify-panel .hint", { timeout: 5000 });
    } else if (pg.action === "timers") {
      // The Timers button opens the timers popout (the same panel as /billing/timers).
      await page.click("a.icon-btn.timers");
      await page.waitForSelector("#popout:not([hidden]) #timers-panel", { timeout: 5000 });
    } else if (pg.action === "ctrlk") {
      await page.keyboard.down("Control"); await page.keyboard.press("k"); await page.keyboard.up("Control");
      const focused = await page.evaluate(() => document.activeElement && document.activeElement.id);
      if (focused !== "search-q") problems.push("Ctrl-K did not focus the search box");
    } else if (pg.action === "editclick") {
      // In edit mode a widget link must not navigate.
      const before = page.url();
      const link = await page.$(".grid-stack a.widget-title");
      if (link) { await link.click(); await new Promise((r) => setTimeout(r, 500)); }
      if (page.url() !== before) problems.push("a widget link opened while editing: " + page.url());
    } else if (pg.action === "approveall") {
      const first = "#module-qc-mod-one .permissions";
      const second = "#module-qc-mod-two .permissions";
      const compact = pg.query === "compact";
      const panelWidth = { compact: "134px", intermediate: "210px", narrow: "300px" }[pg.query];
      if (panelWidth) {
        await page.$eval(first, (form, width) => { form.style.inlineSize = width; }, panelWidth);
      }
      const before = page.url();
      await page.click(first + ' input[value="decline"]');
      await page.click(first + ' [data-approve-all]');
      const checked = await page.$$eval(first + ' input:checked', radios => radios.map(radio => radio.value));
      if (checked.length !== 2 || checked.some(value => value !== "approve")) {
        problems.push("Approve all did not select both pending permissions");
      }
      if (page.url() !== before || await page.$(second + " input:checked")) {
        problems.push("Approve all navigated or changed decisions on another module");
      }
      await page.click(first + ' input[value="decline"]');
      if (!await page.$(first + ' input[value="decline"]:checked')) {
        problems.push("An individual decision could not be changed after Approve all");
      }
      const rows = await page.$$eval(first + " .permission-row", rows => rows.map(row =>
        [row, ...row.children].map(element => element.getBoundingClientRect().toJSON())));
      const stacked = panelWidth || pg.width === 390;
      if (rows.length !== 2 || rows.some(([row, reason, approve, decline]) =>
        approve.left < row.left || decline.left < row.left ||
        approve.right > row.right + 1 || decline.right > row.right + 1 ||
        Math.abs(approve.left - rows[0][2].left) > 1 || Math.abs(decline.left - rows[0][3].left) > 1 ||
        (compact ? approve.bottom > decline.top : Math.abs(approve.top - decline.top) > 1) ||
        (stacked ? reason.bottom > approve.top : reason.right > approve.left))) {
        problems.push("Permission choices did not align or fit inside their row");
      }
      const overflow = await page.$$eval(first + " .permission-row label", labels =>
        labels.some(label => label.scrollWidth > label.clientWidth + 1));
      if (overflow) problems.push("A permission label overflows its column");
      await page.click(first + ' [data-approve-all]');
    } else if (pg.action === "pasu-inference-phone") {
      await page.waitForSelector("[data-pasu-inference] .pasu-desktop-note", {visible: true});
      await page.waitForFunction(() => document.querySelector("[data-pasu-inference] [data-state]")?.textContent === "Named inference connections loaded.");
      const phone = await page.$eval("[data-pasu-inference]", panel => {
        const visible = element => element && element.getClientRects().length > 0;
        return {
          setupControls: [...panel.querySelectorAll("summary, button:not([data-reload]), input, select")]
            .some(visible),
          reload: visible(panel.querySelector("[data-reload]")),
          tables: [...panel.querySelectorAll("table")].filter(visible).length,
        };
      });
      if (phone.setupControls || !phone.reload || phone.tables !== 2) {
        problems.push("Pasu phone settings must expose read-only tables and reload, not setup actions");
      }
    } else if (pg.action === "pasu-inference") {
      const panel = "[data-pasu-inference]";
      const form = panel + " [data-connection]";
      const click = async (selector, phase) => {
        try {
          await page.locator(selector).setTimeout(20000).click();
        } catch (err) {
          throw new Error(phase + ": " + err.message);
        }
      };
      const status = async (want) => {
        await page.waitForFunction((sel, text) => document.querySelector(sel)?.textContent === text,
          {timeout: 20000}, panel + " [data-state]", want);
      };
      await status("Named inference connections loaded.");
      await click(panel + " details summary", "open connection form");
      for (const [field, value] of Object.entries({
        id: "browser-fixture", endpoint_id: "local-fixture", account_id: "private-fixture",
        base_url: pg.query, key: "synthetic-pasu-browser-key"
      })) {
        await page.type(form + ' [name="' + field + '"]', value);
      }
      await click(form + ' [type="submit"]', "save connection");
      await status("Saved browser-fixture. Only current route approvals will be used.");
      if (await page.$eval(form + ' [name="key"]', field => field.value !== "")) {
        problems.push("Pasu credential field was not cleared after save");
      }
      const firstRow = panel + " [data-connections] tr:first-child";
      await click(firstRow + " button:nth-of-type(2)", "check stored connection");
      await status("Discovered 1 models for browser-fixture.");
      const models = await page.$$eval(panel + " datalist option", items => items.map(o => o.value));
      if (models.length !== 1 || models[0] !== "qc-local-model") problems.push("Pasu check did not expose the synthetic model");
      const catalogGrantRows = await page.$$eval(panel + " [data-markers] tr", items => items.length);
      if (catalogGrantRows !== 0) problems.push("Pasu catalog discovery silently granted model access");

      const route = panel + " [data-route]";
      await page.waitForSelector(panel + " .pasu-desktop-note", {hidden: true});
      await page.focus(panel + " details:nth-of-type(2) summary");
      await page.keyboard.press("Enter");
      await page.waitForSelector(panel + " details[open] [data-route]", {visible:true, timeout:20000});
      await page.type(route + ' [name="model"]', "old-model");
      await page.type(route + ' [name="reference_id"]', "old-evidence");
      await click(route + " [data-pasu-protected]", "set draft protected approval");
      await page.select(route + ' [name="operation"]', "bot_stage");
      if (await page.$eval(route, form => form.elements.reference_id.value || form.elements.allow_protected.checked)) {
        problems.push("Pasu operation change retained another route's privacy attestation");
      }
      await page.type(route + ' [name="reference_id"]', "old-bot-evidence");
      await click(route + " [data-pasu-protected]", "set draft protected bot approval");
      await page.type(route + ' [name="model"]', "-changed");
      if (await page.$eval(route, form => form.elements.reference_id.value || form.elements.allow_protected.checked)) {
        problems.push("Pasu model change retained another route's privacy attestation");
      }
      await page.type(route + ' [name="reference_id"]', "draft-evidence");
      await click(route + " [data-pasu-protected]", "set draft protected approval before reload");
      await page.type(form + ' [name="id"]', "stale-connection-draft");
      const reload = panel + " [data-reload]";
      await page.focus(reload);
      await page.keyboard.press("Enter");
      await status("Named inference connections loaded.");
      if (await page.$eval(form, form => form.elements.id.value || form.elements.base_url.value || form.elements.key.value)) {
        problems.push("Pasu reload retained a stale connection draft");
      }
      if (await page.$eval(route, form => form.elements.model.value || form.elements.reference_id.value || form.elements.allow_protected.checked)) {
        problems.push("Pasu reload retained a draft privacy attestation");
      }
      await page.type(route + ' [name="model"]', "qc-local-model");
      await page.type(route + ' [name="reference_id"]', "qc-private-evidence");
      await page.$eval(route + ' [name="expires_at"]', field => { field.value = "2099-01-01T12:00"; });
      await click(route + " [data-pasu-private]", "attest local private processing");
      await click(route + " [data-pasu-protected]", "permit protected fixture traffic");
      page.once("dialog", dialog => { void dialog.accept(); });
      await page.focus(route + ' [type="submit"]');
      await page.keyboard.press("Enter");
      await status("Saved route approval. Check the effective marker below.");
      const marker = panel + " [data-markers] tr:first-child";
      if (await page.$eval(marker, row => !row.textContent.includes("Local / private infrastructure"))) {
        problems.push("Pasu evidence-backed Local approval did not display the private marker");
      }
      if (await page.$eval(marker, row => !row.textContent.includes("Protected matter data"))) {
        problems.push("Pasu approval did not show the saved protected grant");
      }
      await click(marker + " [data-edit-approval]", "review the saved approval");
      if (await page.$eval(route, form => form.elements.model.value !== "qc-local-model" ||
        form.elements.reference_id.value !== "qc-private-evidence" || !form.elements.allow_protected.checked)) {
        problems.push("Pasu approval editor did not reload the saved model record and grant");
      }
      await click(marker + " [data-revoke-approval]", "revoke the exact approved route");
      await status("Revoked approval for qc-local-model.");
      if (await page.$eval(marker, row => !row.textContent.includes("Blocked / unverified"))) {
        problems.push("Pasu revoked approval still displayed an approved marker");
      }
      page.once("dialog", dialog => { void dialog.accept(); });
      await click(firstRow + " button:nth-of-type(3)", "disconnect the stored fixture");
      await status("Disconnected browser-fixture.");
      if (await page.$(firstRow + " button:nth-of-type(2)")) problems.push("Disconnected Pasu connection still offers a check");
    } else if (pg.action === "collapse") {
      await page.click("#sidebar-toggle");
      await new Promise((r) => setTimeout(r, 400));
    }
    // Forms submitted through the real page: the POST goes through the core and the
    // page it lands on must be a clean 200 without an error notice.
    for (const [i, st] of (pg.steps || []).entries()) {
      const label = `step ${i + 1} (${st.name})`;
      const button = await page.$(st.click);
      if (!button) { problems.push(`${label}: nothing matches ${st.click}`); break; }
      // The save guard fetches the POST and its redirect, then replaces the shell
      // in place. Wait for that exact GET response and the new document contents.
      const action = await button.evaluate(el => el.form.action);
      let destination;
      const answer = page.waitForResponse(r => {
        const method = r.request().method();
        if (method === "POST" && r.url() === action) {
          const location = r.headers()["togavsu-location"];
          if (r.status() !== 204 || !location) throw new Error(`${label}: expected a save redirect, got ${r.status()}`);
          destination = new URL(location, action).href;
        }
        return method === "GET" && r.url() === destination;
      }, { timeout: 30000 });
      const [res] = await Promise.all([answer, button.click()]);
      await page.waitForFunction(href => window.location.href === href && document.readyState === "complete",
        { timeout: 30000 }, res.url());
      await page.waitForNetworkIdle({ timeout: 30000 });
      const landed = new URL(page.url());
      if (!res || res.status() !== 200) problems.push(`${label}: the form landed with status ${res ? res.status() : 0} at ${landed.pathname}${landed.search}`);
      if (landed.searchParams.get("error")) problems.push(`${label}: the form answered an error: ${landed.searchParams.get("error")}`);
      problems.push(...(await missingTexts(page, st.texts, []).catch((e) => ["text check: " + e.message])).map((p) => `${label}: ${p}`));
      await page.screenshot({ path: path.join(outDir, `${pg.name}-${String(i + 1).padStart(2, "0")}-${st.name}.png`), fullPage: !!pg.full });
    }
  } catch (e) {
    problems.push("navigation: " + e.message);
  }
  problems.push(...(await missingTexts(page, pg.texts, pg.absent).catch((e) => ["text check: " + e.message])));
  // Home widgets: rows must get the same gutter as columns, and no widget may overlap another.
  const gridProblems = await page.evaluate(() => {
    const items = [...document.querySelectorAll("#home-grid.gs-ready .grid-stack-item-content")].map((e) => e.getBoundingClientRect());
    const out = [];
    const hGaps = [], vGaps = [];
    for (let i = 0; i < items.length; i++) for (let j = 0; j < items.length; j++) {
      if (i === j) continue;
      const a = items[i], b = items[j];
      const xOverlap = Math.min(a.right, b.right) - Math.max(a.left, b.left);
      const yOverlap = Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top);
      if (xOverlap > 0.5 && yOverlap > 0.5) out.push(`widgets ${i} and ${j} overlap`);
      if (yOverlap > 0.5 && b.left >= a.right - 0.5) hGaps.push(b.left - a.right);
      if (xOverlap > 0.5 && b.top >= a.bottom - 0.5) vGaps.push(b.top - a.bottom);
    }
    // Only the nearest neighbour counts as a gutter.
    const nearest = (gaps) => (gaps.length ? Math.min(...gaps) : null);
    const h = nearest(hGaps), v = nearest(vGaps);
    if (v !== null && v < 15) out.push(`row gutter is ${v.toFixed(1)}px`);
    if (h !== null && v !== null && Math.abs(h - v) > 1) out.push(`row gutter ${v.toFixed(1)}px does not match column gutter ${h.toFixed(1)}px`);
    return out;
  }).catch((e) => ["grid check: " + e.message]);
  problems.push(...gridProblems);
  // Phone-width pages: fail on document horizontal overflow or a control the
  // viewport cannot scroll to (desk-fix settings plain values).
  if ((pg.width || 1366) <= 430) {
    const layoutProblems = await page.evaluate(() => {
      const out = [];
      const doc = document.documentElement;
      if (doc.scrollWidth > doc.clientWidth + 1) {
        out.push(`horizontal overflow: scrollWidth ${doc.scrollWidth} > clientWidth ${doc.clientWidth}`);
      }
      const vw = window.innerWidth, vh = window.innerHeight;
      for (const el of document.querySelectorAll("button, input, select, textarea, a[href], summary")) {
        const r = el.getBoundingClientRect();
        if (r.width < 1 || r.height < 1) continue;
        const style = window.getComputedStyle(el);
        if (style.visibility === "hidden" || style.display === "none") continue;
        // Skip controls inside a closed <details> (Advanced closed).
        const details = el.closest("details");
        if (details && !details.open && !details.querySelector(":scope > summary")?.contains(el)) continue;
        if (r.right > vw + 1 || r.left < -1) {
          out.push(`control unreachable horizontally: ${el.tagName}#${el.id || el.name || ""} at right=${r.right.toFixed(0)} vw=${vw}`);
          break;
        }
        // A fixed-height dashboard widget has its own vertical scrollbar. Its
        // unscrolled descendants can be below the document's scrollHeight but
        // still reachable. Exercise the scroll and verify the control can be
        // hit, rather than assuming its initial document coordinate is final.
        if (r.bottom + window.scrollY > doc.scrollHeight + 1) {
          const scrolls = [];
          let nested = false;
          for (let parent = el.parentElement; parent; parent = parent.parentElement) {
            scrolls.push([parent, parent.scrollLeft, parent.scrollTop]);
            if (/^(auto|scroll)$/.test(getComputedStyle(parent).overflowY) && parent.scrollHeight > parent.clientHeight && parent !== document.scrollingElement) nested = true;
          }
          const sx = window.scrollX, sy = window.scrollY;
          let reachable = false;
          if (nested) {
            try {
              el.scrollIntoView({block: "center", inline: "nearest", behavior: "instant"});
              const visible = el.getBoundingClientRect();
              const x = (Math.max(0, visible.left) + Math.min(vw, visible.right)) / 2;
              const y = (Math.max(0, visible.top) + Math.min(vh, visible.bottom)) / 2;
              const hit = document.elementFromPoint(x, y);
              const userScrollable = scrolls.every(([parent, left, top]) => {
                if (parent === document.scrollingElement) return true;
                const style = getComputedStyle(parent);
                return (parent.scrollLeft === left || /^(auto|scroll)$/.test(style.overflowX)) &&
                  (parent.scrollTop === top || /^(auto|scroll)$/.test(style.overflowY));
              });
              reachable = userScrollable && !!hit && (hit === el || el.contains(hit));
            } finally {
              for (const [parent, left, top] of scrolls) parent.scrollTo({left, top, behavior: "instant"});
              window.scrollTo({left: sx, top: sy, behavior: "instant"});
            }
          }
          if (!reachable) {
            out.push(`control below document and unreachable: ${el.tagName}#${el.id || ""}`);
            break;
          }
        }
        void vh;
      }
      // Multiline Default/value cells must keep one item per line (desk-fix plain values).
      for (const el of document.querySelectorAll(".setting-default, .setting-value")) {
        const text = el.textContent || "";
        if (!text.includes("\n")) continue;
        const style = window.getComputedStyle(el);
        const ws = style.whiteSpace;
        if (ws !== "pre-line" && ws !== "pre-wrap" && ws !== "pre") {
          out.push(`setting plain text collapses newlines: ${el.className} white-space=${ws}`);
          break;
        }
        const line = parseFloat(style.lineHeight) || parseFloat(style.fontSize) * 1.2;
        if (el.getBoundingClientRect().height + 0.5 < line * 1.5) {
          out.push(`setting plain text height does not show multiple lines: ${el.className}`);
          break;
        }
      }
      return out;
    }).catch((e) => ["layout check: " + e.message]);
    problems.push(...layoutProblems);
  }
  const title = await page.title().catch(() => "");
  const file = path.join(outDir, pg.name + ".png");
  await page.screenshot({ path: file, fullPage: !!pg.full });
  const ok = status === (pg.expect || 200) && problems.length === 0;
  if (!ok) failed++;
  results.push({ name: pg.name, role: pg.role, url: pg.path, action: pg.action || undefined, steps: pg.steps ? pg.steps.map((st) => st.name) : undefined, width: pg.width || 1366, status, expect: pg.expect || 200, title, problems, ok });
  console.log(`${ok ? "ok  " : "FAIL"} ${pg.role.padEnd(10)} ${String(status).padEnd(4)} ${pg.path}${pg.action ? " [" + pg.action + "]" : ""}${pg.steps ? " [" + pg.steps.map((st) => st.name).join(", ") + "]" : ""}${problems.length ? "\n     " + problems.join("\n     ") : ""}`);
  await ctx.close();
}
await browser.close();
fs.writeFileSync(path.join(outDir, "qc.json"), JSON.stringify({ chrome: process.env.CHROME || "/usr/bin/google-chrome", pages: results, failed }, null, 1) + "\n");
process.exit(failed ? 1 : 0);
