// Run from repository root with Playwright and optionally CHROME set.
const { chromium } = require("playwright");
const assert = require("node:assert/strict");
(async () => {
  const browser = await chromium.launch({ executablePath: process.env.CHROME });
  try {
    const page = await browser.newPage();
    // Keep the absolutely positioned accessible labels from the last column.
    await page.setContent(`<body class="shell"><aside class="sidebar"></aside>
      <header class="topbar"><button class="icon-btn">☰</button>
      <form class="search"><input type="search"><select id="search-scope"><option>All matters</option></select></form>
      <a class="icon-btn timers">◷<span class="label">Timers</span></a>
      <details class="menu bell"><summary class="icon-btn">♢ <span class="count">123</span></summary></details>
      <a class="icon-btn">?<span class="label">Help</span></a>
      <details class="menu quick"><summary class="icon-btn">+<span class="label">New</span></summary></details>
      <details class="menu user"><summary class="chip">AA</summary></details></header>
      <main class="page area-trust"><div class="matter-grid one"><div class="matter-main">
      <section class="card panel"><div class="panel-body"><div class="table-wrap">
      <table class="ledger"><tr><td style="min-width:1100px">Payment</td>
      <td><label class="sr">Reason</label><input><button>Reverse</button></td></tr></table>
      </div></div></section></div></div>
      <div class="matter-grid dt-grid one"><div class="matter-main"><section class="card panel">
      <div class="scroll"><table class="dt-table"><tr><th style="min-width:850px">File</th>
      <th><span class="sr-only">Actions</span><a href="#">Review</a></th></tr></table>
      </div></section></div></div></main>`);
    await page.addStyleTag({ path: "web/static/app.css" });
    for (const width of [390,430,600,699,700,701,720,768,800,820,900,960,1000,1024,1100,1280,1366,1536]) {
      await page.setViewportSize({ width, height: 768 });
      const errors = await page.evaluate(() => {
        const errors = [];
        if (document.documentElement.scrollWidth > innerWidth) errors.push("page overflow");
        for (const selector of [".bell summary",".user summary",".search input"]) {
          const box = document.querySelector(selector).getBoundingClientRect();
          if (box.width < 24 || box.left < 0 || box.right > innerWidth) errors.push(selector);
        }
        for (const el of document.querySelectorAll(".table-wrap,.scroll")) {
          el.scrollLeft = el.scrollWidth;
          if (el.querySelector("table").getBoundingClientRect().right > innerWidth + 1) errors.push(el.className);
          el.scrollLeft = 0;
        }
        return errors;
      });
      assert.deepEqual(errors, [], String(width) + "px " + errors.join(", "));
    }
    console.log("18 viewport widths passed");
  } finally { await browser.close(); }
})();
