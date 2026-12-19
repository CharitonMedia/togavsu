// Opens the new-contact page in headless Chrome and checks Create uses the live
// form. The server-rendered review submits that form, including a correction and a
// cleared email. The fetch review does the same and does not keep a snapshot form.
import fs from "node:fs";
import path from "node:path";
import { createRequire } from "node:module";

const require = createRequire(process.env.QC_NODE_MODULES ? path.join(process.env.QC_NODE_MODULES, "x.js") : import.meta.url);
const puppeteer = require("puppeteer-core");
const plan = JSON.parse(fs.readFileSync(process.argv[2], "utf8"));
const browser = await puppeteer.launch({
  executablePath: process.env.CHROME || "/usr/bin/google-chrome",
  args: ["--no-sandbox", "--disable-gpu"],
});
const page = await browser.newPage();
const base = new URL(plan.base);
await page.setCookie(...plan.cookies.map((c) => ({ name: c.name, value: c.value, domain: base.hostname, path: "/" })));
const problems = [];
page.on("pageerror", (e) => problems.push("pageerror: " + e.message));

async function live(page) {
  return page.evaluate(() => {
    const form = document.getElementById("contact-form");
    const data = form ? new FormData(form) : null;
    const cap = form ? form.querySelector('input[name="capture"]') : null;
    return {
      given: data ? data.get("given_name") : null,
      email: data ? data.get("email") : null,
      capture: cap ? cap.value : "",
      snapshot: !!document.getElementById("contact-capture-apply"),
      liveButton: !!document.querySelector('button[form="contact-form"]'),
    };
  });
}

await page.goto(plan.base + "/practice/contacts/new", { waitUntil: "networkidle0", timeout: 30000 });
await page.evaluate(() => {
  const form = document.getElementById("contact-capture-form");
  form.replaceWith(form.cloneNode(true));
});
await page.type("#contact-capture-text", "Server Person\nserver.person@example.test\n");
await Promise.all([
  page.waitForNavigation({ waitUntil: "networkidle0", timeout: 30000 }),
  page.click("#contact-capture-form button[type=submit]"),
]);
await page.$eval('input[name="given_name"]', (el) => { el.value = "Server Corrected"; });
await page.$eval('input[name="email"]', (el) => { el.value = ""; });
let got = await live(page);
if (got.given !== "Server Corrected" || got.email !== "" || got.snapshot || !got.liveButton || !got.capture) {
  problems.push("server-rendered review " + JSON.stringify(got));
} else {
  await Promise.all([
    page.waitForNavigation({ waitUntil: "networkidle0", timeout: 30000 }),
    page.click('button[form="contact-form"]'),
  ]);
  const text = await page.evaluate(() => document.body.innerText);
  if (!text.includes("Server Corrected") || text.includes("server.person@example.test")) {
    problems.push("server-rendered create kept the snapshot");
  }
}

await page.goto(plan.base + "/practice/contacts/new", { waitUntil: "networkidle0", timeout: 30000 });
await page.type("#contact-capture-text", "Fetch Person\nfetch.person@example.test\n");
await page.click("#contact-capture-form button[type=submit]");
await page.waitForFunction(() => {
  const el = document.querySelector('#contact-form input[name="given_name"]');
  return el && el.value.length > 0;
}, { timeout: 8000 });
await page.$eval('#contact-form input[name="given_name"]', (el) => { el.value = "Fetch Corrected"; });
await page.$eval('#contact-form input[name="email"]', (el) => { el.value = ""; });
got = await live(page);
if (got.given !== "Fetch Corrected" || got.email !== "" || got.snapshot || !got.capture) {
  problems.push("fetch review " + JSON.stringify(got));
} else {
  const editCapture = await page.evaluate(() => {
    const edit = document.getElementById("edit-layout");
    return edit ? new URL(edit.href, location.href).searchParams.get("capture") : null;
  });
  if (!got.capture || editCapture !== got.capture) {
    problems.push("fetch customize link " + JSON.stringify({ capture: got.capture, editCapture }));
  }
  await Promise.all([
    page.waitForNavigation({ waitUntil: "networkidle0", timeout: 30000 }),
    page.click("#contact-form button.primary"),
  ]);
  const text = await page.evaluate(() => document.body.innerText);
  if (!text.includes("Fetch Corrected") || text.includes("fetch.person@example.test")) {
    problems.push("fetch create kept the snapshot");
  }
}

await page.goto(plan.base + "/practice/contacts/new?edit=1", { waitUntil: "networkidle0", timeout: 30000 });
await page.type("#contact-capture-text", "Customize Person\ncustomize.person@example.test\n");
await page.click("#contact-capture-form button[type=submit]");
await page.waitForFunction(() => {
  const el = document.querySelector('#contact-form input[name="given_name"]');
  return el && el.value === "Customize Person";
}, { timeout: 8000 });
const customize = await page.evaluate(() => {
  const capEl = document.querySelector('#contact-form input[name="capture"]');
  const capture = capEl ? capEl.value : "";
  const done = document.getElementById("edit-done");
  const backs = Array.from(document.querySelectorAll('input[name="back"]'));
  const backOK = backs.length > 0 && backs.every((el) => {
    try {
      return new URL(el.value, location.href).searchParams.get("capture") === capture;
    } catch (e) {
      return false;
    }
  });
  return {
    capture,
    editing: !!done,
    doneCapture: done ? new URL(done.href, location.href).searchParams.get("capture") : null,
    donePath: done ? new URL(done.href, location.href).pathname : null,
    backOK,
  };
});
if (!customize.capture || !customize.editing || customize.doneCapture !== customize.capture || !customize.backOK) {
  problems.push("customize fetch links " + JSON.stringify(customize));
} else {
  await Promise.all([
    page.waitForNavigation({ waitUntil: "networkidle0", timeout: 30000 }),
    page.click("#edit-done"),
  ]);
  got = await live(page);
  const review = await page.evaluate(() => {
    const el = document.getElementById("contact-capture-review");
    return {
      review: el ? el.innerText : "",
      editing: !!document.getElementById("edit-done"),
    };
  });
  if (got.capture !== customize.capture || got.given !== "Customize Person" || review.editing ||
      !review.review.includes("Customize Person") || !review.review.includes("customize.person@example.test")) {
    problems.push("done lost the customize fetch review " + JSON.stringify({ got, review }));
  }
}

await browser.close();
if (problems.length) {
  console.error(problems.join("\n"));
  process.exit(1);
}
console.log("ok server-rendered");
console.log("ok fetch");
console.log("ok customize-done");
