// From repository root with playwright-core installed: node tests/e2e/decision-setup.cjs
const { chromium } = require("playwright-core");
const fs = require("node:fs");
const assert = require("node:assert/strict");

(async () => {
  const browser = await chromium.launch({executablePath: process.env.CHROMIUM_PATH});
  try {
    const page = await browser.newPage();
    page.setDefaultTimeout(10000);
    const template = fs.readFileSync("web/templates/doctender/admin.html", "utf8");
    const markup = template.match(/<details data-decision-setup>[\s\S]*?<\/details>/)[0]
      .replace(/{{range .Cats}}.*{{end}}{{end}}/, '<span hidden data-active-key="letter"></span>');
    const requests = [];
    page.on("request", r => requests.push(r.url()));
    await page.setContent("<!doctype html><html><body>" + markup + "</body></html>");
    await page.addStyleTag({path: "web/static/app.css"});
    await page.addScriptTag({path: "web/static/decision-setup.js"});
    const f = name => page.locator("[data-" + name + "]");
    await page.locator("summary").click();
    await f("build").click();
    assert.match(await f("status").innerText(), /Complete/);
    for (const key of ["practice","types","risks"]) await f(key).fill("synthetic " + key);
    await f("build").click();
    assert.match(await f("prompt").inputValue(), /letter/);
    for (const bad of ["bad", '{"criteria":{}}', '{"criteria":{"letter":"ok","extra":"x"}}']) {
      await f("response").fill(bad);
      await f("check").click();
      assert(await f("review").isHidden());
    }
    const criteria = {letter: "A client letter"};
    await f("response").fill(JSON.stringify({criteria,suggestions:["new key"]}));
    await f("check").click();
    assert(await f("download").isDisabled());
    await f("approve").check();
    const pending = page.waitForEvent("download");
    await f("download").click();
    const download = await pending;
    assert.equal(download.suggestedFilename(), "question.json");
    const config = JSON.parse(fs.readFileSync(await download.path(), "utf8"));
    assert.deepEqual(config.category.criteria, criteria);
    assert.equal(config.category.type, "choice");
    assert(!JSON.stringify(config).includes("new key"));
    await f("response").fill("{}");
    assert(await f("download").isDisabled());
    await f("clear").click();
    assert.equal(await f("prompt").inputValue(), "");
    assert.deepEqual(requests, []);
    console.log("Wizard browser checks passed");
  } finally {
    await browser.close();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
