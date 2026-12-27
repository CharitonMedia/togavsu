// Real-browser check that Pasu chat [hidden] containers are not displayed.
import assert from "node:assert/strict";
import path from "node:path";
import {createRequire} from "node:module";
import {pathToFileURL} from "node:url";

const require = createRequire(import.meta.url);
const playwright = require(process.env.PLAYWRIGHT_MODULE || "playwright");
const fixtureArg = process.argv[2];
const fixture = fixtureArg.startsWith("http://") || fixtureArg.startsWith("https://") || fixtureArg.startsWith("file:")
  ? fixtureArg
  : pathToFileURL(path.resolve(fixtureArg)).href;
const chrome = process.env.CHROME;

function visibility(page, selector) {
  return page.$eval(selector, (node) => {
    const style = getComputedStyle(node);
    return {
      hidden: node.hidden,
      display: style.display,
      offsetParent: node.offsetParent === null,
      visible: !!(node.offsetWidth || node.offsetHeight || node.getClientRects().length),
    };
  });
}

const browser = await playwright.chromium.launch({
  executablePath: chrome || undefined,
  headless: true,
  args: ["--no-sandbox", "--disable-gpu"],
});
try {
  const page = await browser.newPage();
  await page.goto(fixture);
  const selectors = {
    thread: "[data-chat-thread]",
    transcript: "[data-chat-messages]",
    composer: "[data-chat-composer]",
    share: "[data-chat-share]",
    filing: "[data-chat-filing]",
  };
  const report = {};
  for (const [name, selector] of Object.entries(selectors)) {
    report[name] = await visibility(page, selector);
    if (name !== "transcript") {
      assert.equal(report[name].hidden, true, name + " is missing the hidden attribute");
      assert.equal(report[name].display, "none", name + " stayed displayed while hidden: " + JSON.stringify(report[name]));
    }
    assert.equal(report[name].visible, false, name + " remained visible in layout: " + JSON.stringify(report[name]));
  }
  console.log(JSON.stringify({ok: true, report}, null, 2));
} finally {
  await browser.close();
}
