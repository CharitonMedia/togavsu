// Two-context Headless Chrome check: owner shares a synthetic SUNFLOWER thread,
// recipient opens it, owner revokes, recipient refreshes the list without reload.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import {createRequire} from "node:module";

const require = createRequire(import.meta.url);
const playwright = require(process.env.PLAYWRIGHT_MODULE || "playwright");
const plan = JSON.parse(fs.readFileSync(process.argv[2], "utf8"));
const outDir = process.argv[3] || "";

function visibility(page, selector) {
  return page.$eval(selector, (node) => {
    const style = getComputedStyle(node);
    return {
      hidden: node.hidden,
      display: style.display,
      offsetParentNull: node.offsetParent === null,
      visible: !!(node.offsetWidth || node.offsetHeight || node.getClientRects().length),
      text: (node.innerText || "").slice(0, 200),
    };
  });
}

async function snapshot(page) {
  return {
    thread: await visibility(page, "[data-chat-thread]"),
    transcript: await visibility(page, "[data-chat-messages]"),
    composer: await visibility(page, "[data-chat-composer]"),
    share: await visibility(page, "[data-chat-share]"),
    filing: await visibility(page, "[data-chat-filing]"),
    list: await page.$eval("[data-chat-list]", (node) => node.innerText),
    notice: await page.$eval("[data-chat-notice]", (node) => node.textContent),
  };
}

function assertHidden(name, state) {
  assert.equal(state.display, "none", name + " display is " + state.display);
  assert.equal(state.visible, false, name + " remained visible in layout: " + JSON.stringify(state));
}

async function openChat(context, cookies) {
  const page = await context.newPage();
  page.setDefaultTimeout(20000);
  await context.addCookies(cookies.map((c) => ({
    name: c.name, value: c.value, url: plan.base, httpOnly: true, secure: false, sameSite: "Lax",
  })));
  const res = await page.goto(plan.base + "/pasu?view=chat");
  assert.equal(res.status(), 200);
  await page.waitForSelector("[data-pasu-chat]");
  await page.waitForSelector("[data-chat-refresh]");
  return page;
}

async function openConversation(page, id) {
  const button = page.locator("[data-chat-list] button[data-conversation-id='" + id + "']");
  await button.waitFor();
  await button.click();
  await page.waitForFunction((want) => {
    const thread = document.querySelector("[data-chat-thread]");
    const messages = document.querySelector("[data-chat-messages]");
    return thread && !thread.hidden && messages && messages.innerText.includes(want);
  }, "SUNFLOWER");
}

const browser = await playwright.chromium.launch({
  executablePath: process.env.CHROME || undefined,
  headless: true,
  args: ["--no-sandbox", "--disable-gpu"],
});
const evidence = {before: null, after: null};
try {
  const ownerCtx = await browser.newContext();
  const recipientCtx = await browser.newContext();
  const owner = await openChat(ownerCtx, plan.ownerCookies);
  const recipient = await openChat(recipientCtx, plan.recipientCookies);

  const loadedHidden = await snapshot(recipient);
  assertHidden("thread pane on load", loadedHidden.thread);
  assert.equal(loadedHidden.composer.visible, true, "the box of a new chat is not ready on load");
  assert.equal(loadedHidden.transcript.visible, false, "a transcript is shown before a chat was opened");
  assertHidden("share form on load", loadedHidden.share);
  assertHidden("filing form on load", loadedHidden.filing);

  await openConversation(owner, plan.conversationId);
  await openConversation(recipient, plan.conversationId);
  evidence.before = await snapshot(recipient);
  assert.equal(evidence.before.thread.visible, true, "recipient thread pane was not visible before refresh");
  assert.match(evidence.before.transcript.text, /SUNFLOWER/);
  assert.equal(evidence.before.transcript.visible, true, "recipient transcript was not visible before refresh");
  assert.match(evidence.before.list, /SUNFLOWER\s+Shared with you/);

  owner.once("dialog", (dialog) => dialog.dismiss());
  await owner.locator("[data-chat-menu]").click();
  await owner.locator("[role=menuitem]", {hasText: "Share with colleagues"}).click();
  await owner.locator("[data-chat-shares] button", {hasText: "Revoke access"}).click();
  await owner.waitForFunction(() => {
    const notice = document.querySelector("[data-chat-notice]");
    return notice && /revoked/i.test(notice.textContent || "");
  });

  await recipient.locator("[data-chat-refresh]").click();
  await recipient.waitForFunction((id) => {
    return ![...document.querySelectorAll("[data-chat-list] button")].some((b) => b.dataset.conversationId === id);
  }, plan.conversationId);
  await recipient.waitForFunction(() => {
    const thread = document.querySelector("[data-chat-thread]");
    return thread && getComputedStyle(thread).display === "none";
  });
  evidence.after = await snapshot(recipient);
  assert.equal(evidence.after.list.includes("SUNFLOWER"), false);
  assertHidden("thread pane", evidence.after.thread);
  assert.equal(evidence.after.transcript.visible, false, "transcript remained visible in layout: " + JSON.stringify(evidence.after.transcript));
  assertHidden("composer", evidence.after.composer);
  assertHidden("share form", evidence.after.share);
  assertHidden("filing form", evidence.after.filing);
  assert.equal(evidence.after.transcript.text.includes("SUNFLOWER"), false, "revoked transcript stayed visible");

  if (outDir) {
    fs.mkdirSync(outDir, {recursive: true});
    await recipient.screenshot({path: path.join(outDir, "pasu-chat-refresh-after.png"), fullPage: true});
    fs.writeFileSync(path.join(outDir, "pasu-chat-refresh-browser.json"), JSON.stringify(evidence, null, 2));
  }
  console.log(JSON.stringify({ok: true, before: evidence.before, after: evidence.after}, null, 2));
} finally {
  await browser.close();
}
