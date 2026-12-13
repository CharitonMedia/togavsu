const fs = require("node:fs");
const path = require("node:path");
const { chromium } = require(process.env.TOGAVSU_PLAYWRIGHT || "playwright");

async function main() {
  const out = process.argv[2];
  const { base, cookies } = JSON.parse(fs.readFileSync(0, "utf8"));
  fs.mkdirSync(out, { recursive: true });
  const browser = await chromium.launch({ executablePath: process.env.CHROME || undefined });
  try {
    const context = await browser.newContext();
    await context.addCookies(cookies);
    const page = await context.newPage();
    const problems = [];
    page.on("console", message => {
      if (["error", "warning"].includes(message.type())) problems.push(message.text());
    });
    page.on("pageerror", error => problems.push(error.message));
    page.on("requestfailed", request => problems.push(`${request.url()} ${request.failure()?.errorText}`));
    async function check(name, status, expected, stylesheet = "app.css", fullPage = true) {
      const css = await page.evaluate(file => ({
        font: getComputedStyle(document.body).fontFamily,
        styles: [...document.styleSheets].some(sheet => sheet.href && new URL(sheet.href).pathname === "/ui/static/" + file),
      }), stylesheet);
      const visible = await expected.isVisible();
      const screenshot = path.join(out, name + ".png");
      await page.screenshot({ path: screenshot, fullPage });
      const ok = status === 200 && css.styles && !/^(Times New Roman|serif)$/i.test(css.font) && visible && problems.length === 0;
      return { url: new URL(page.url()).pathname + new URL(page.url()).search, status, css, visible, screenshot, problems: problems.splice(0), ok };
    }

    const tab = await page.goto(base + "/admin?tab=modules");
    const helpLink = page.locator("#paused-matter-clock").getByRole("link", { name: "How to reconnect it" });
    const results = [await check("modules", tab?.status(), helpLink)];
    const [help] = await Promise.all([page.waitForNavigation(), helpLink.click()]);
    const topic = page.getByRole("heading", { name: "Reconnect a module", exact: true });
    const result = await check("module-reconnect-help", help?.status(), topic.first());
    result.disableInstructions = await page.getByText(/If the pause warnings keep coming/).isVisible();
    result.ok &&= result.disableInstructions && result.url === "/help/topics/admin-module-reconnect";
    results.push(result);
    const guide = await page.goto(base + "/help/guide#admin-module-reconnect");
    const guideTopic = page.locator("#admin-module-reconnect").getByRole("heading", { name: "Reconnect a module" });
    results.push(await check("guide-module-reconnect", guide?.status(), guideTopic, "guide.css", false));
    const json = JSON.stringify(results, null, 2);
    fs.writeFileSync(path.join(out, "qc.json"), json + "\n");
    console.log(json);
    if (results.some(result => !result.ok)) process.exitCode = 1;
  } finally {
    await browser.close();
  }
}

main().catch(error => {
  console.error(error);
  process.exitCode = 1;
});
