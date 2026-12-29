// Pictures and videos in AI Chat, in a real browser, on a desktop and on a phone.
//
//   node pasu-make-qc.mjs plan.json screenshot-folder
//
// plan.json comes from TestPasuMakeBrowser: {base, cookies, made}. This script draws the
// picture and records the video that the stand-in for Google gives back, and puts them in
// the made folder. Exit 1 on any failed step.
import {createRequire} from "node:module";
import fs from "node:fs";
import path from "node:path";

const [planName, out] = process.argv.slice(2);
const plan = JSON.parse(fs.readFileSync(planName, "utf8"));
const require = createRequire(path.join(process.env.PUPPETEER_CORE, "package.json"));
const puppeteer = require("puppeteer-core");
const browser = await puppeteer.launch({executablePath: process.env.CHROME, headless: true, args: ["--no-sandbox"]});
let failed = false;
function check(ok, what) {
  console.log((ok ? "ok   " : "FAIL ") + what);
  if (!ok) failed = true;
}

// draw makes a courthouse at dusk, and a slow push in on it.
async function draw() {
  const page = await browser.newPage();
  const drawn = await page.evaluate(async () => {
    const c = document.createElement("canvas");
    c.width = 1280; c.height = 720;
    document.body.append(c);
    const g = c.getContext("2d");
    const paint = (zoom) => {
      g.setTransform(1, 0, 0, 1, 0, 0);
      const sky = g.createLinearGradient(0, 0, 0, 560);
      sky.addColorStop(0, "#1d2b52"); sky.addColorStop(0.6, "#8a5a7d"); sky.addColorStop(1, "#f0a868");
      g.fillStyle = sky; g.fillRect(0, 0, 1280, 720);
      g.setTransform(zoom, 0, 0, zoom, 640 * (1 - zoom), 420 * (1 - zoom));
      g.fillStyle = "#2b2f3a"; g.fillRect(-400, 560, 2080, 400);
      g.fillStyle = "#d9cdb8"; g.fillRect(330, 330, 620, 230);
      g.beginPath(); g.moveTo(300, 330); g.lineTo(640, 200); g.lineTo(980, 330); g.fill();
      g.fillStyle = "#b8aa92"; g.fillRect(300, 322, 680, 16);
      for (let i = 0; i < 7; i++) { g.fillStyle = "#f2e9d8"; g.fillRect(360 + i * 86, 345, 34, 215); g.fillStyle = "#ffd98a"; if (i < 6) g.fillRect(404 + i * 86, 400, 26, 90); }
      for (let i = 0; i < 5; i++) { g.fillStyle = i % 2 ? "#a89b85" : "#c4b79f"; g.fillRect(300 - i * 26, 560 + i * 18, 680 + i * 52, 18); }
    };
    paint(1);
    const picture = c.toDataURL("image/png");
    const type = ["video/mp4;codecs=avc1.42E01E", "video/mp4;codecs=vp9", "video/mp4"].find((t) => MediaRecorder.isTypeSupported(t));
    if (!type) throw new Error("this Chrome records no mp4");
    const parts = [];
    const recorder = new MediaRecorder(c.captureStream(20), {mimeType: type});
    recorder.ondataavailable = (e) => parts.push(e.data);
    const stopped = new Promise((done) => { recorder.onstop = done; });
    recorder.start();
    for (let i = 0; i < 40; i++) { paint(1 + i / 100); await new Promise((r) => setTimeout(r, 50)); }
    recorder.stop();
    await stopped;
    const bytes = new Uint8Array(await new Blob(parts).arrayBuffer());
    let text = "";
    for (const b of bytes) text += String.fromCharCode(b);
    return {picture: picture.split(",")[1], clip: btoa(text)};
  });
  fs.writeFileSync(path.join(plan.made, "picture.png"), Buffer.from(drawn.picture, "base64"));
  fs.writeFileSync(path.join(plan.made, "clip.mp4"), Buffer.from(drawn.clip, "base64"));
  await page.close();
}

try {
  await draw();
  const page = await browser.newPage();
  page.setDefaultTimeout(20000);
  await page.setViewport({width: 1366, height: 900});
  page.on("pageerror", (e) => check(false, "page error: " + e.message));
  page.on("console", (m) => { if (m.type() === "error") check(false, "console error: " + m.text()); });
  await page.setCookie(...plan.cookies.map((c) => ({name: c.name, value: c.value, url: plan.base})));
  const shot = (name) => page.screenshot({path: path.join(out, "pasu-make-" + name + ".png")});
  const visible = (s) => page.waitForSelector(s, {visible: true});
  const shows = (s, text) => page.waitForFunction((q, t) => [...document.querySelectorAll(q)].some((n) => n.innerText.includes(t)), {}, s, text);
  const press = async (s, label) => (await visible(`${s} ::-p-xpath(.//button[contains(normalize-space(), "${label}")])`)).click();
  const box = "[data-chat-text]", kind = "[data-chat-kind]", go = "[data-chat-send-label]", note = "[data-chat-making]";
  const last = ".pasu-chat-message:last-child";
  const loaded = (s) => page.waitForFunction((q) => { const n = document.querySelector(q); return n && (n.naturalWidth > 0 || n.readyState >= 2); }, {}, s);
  const fits = async (what) => {
    const at = await page.evaluate(() => {
      const box = document.querySelector("[data-chat-composer]").getBoundingClientRect();
      const bar = document.querySelector(".tabbar");
      const floor = bar && getComputedStyle(bar).display !== "none" ? bar.getBoundingClientRect().top : innerHeight;
      return {wide: document.documentElement.scrollWidth - innerWidth, bottom: Math.round(floor - box.bottom), top: Math.round(box.top)};
    });
    check(at.wide <= 0 && at.bottom >= 0 && at.top > 0, what + " fits the window: " + JSON.stringify(at));
  };

  // A new chat has no conversation yet, and a picture can be its first message.
  await page.goto(plan.base + "/pasu?view=chat", {waitUntil: "networkidle0"});
  await visible(box);
  await page.select(kind, "picture");
  await shows(go, "Make picture · about 5¢");
  await shows(note, "Keep client details out");
  await page.type(box, "Our courthouse at dusk, warm light in the windows, room for a title in the sky");
  await fits("asking for a picture");
  await shot("1-ask");
  await page.keyboard.press("Enter");
  await shows(last, "Making the picture… You can leave this page while it works.");
  await loaded(last + " img");
  await shows("[data-chat-list] [aria-current]", "Our courthouse at dusk");
  check((await page.$eval(kind, (n) => n.value)) === "", "the next message asks for a reply again");
  check(await page.$eval(go, (n) => n.hidden), "and Send is Send again");
  await shot("2-picture");

  // A video starts from it, and goes on while nobody has the page open.
  await press(last, "Make a video from it");
  await shows(go, "Make video · about 56¢");
  await page.select("[data-chat-length]", "15");
  await shows(go, "Make video · about $1.04");
  await page.select("[data-chat-length]", "8");
  await shows("[data-chat-from]", "Starting from this picture");
  await page.type(box, "A slow push in toward the doors as the lights come on, quiet evening sounds");
  await fits("asking for a video");
  await shot("3-ask-video");
  await page.click("[data-chat-send]");
  await shows(last, "Making the video… You can leave this page while it works.");
  await page.goto("about:blank");
  await page.goto(plan.base + "/pasu?view=chat", {waitUntil: "networkidle0"});
  await (await visible("[data-chat-list] button[data-conversation-id]")).click();
  await loaded(last + " video");
  check(true, "the video was made while the page was closed");
  await page.$eval(last + " video", (v) => { v.currentTime = 0.5; v.dataset.mark = "same"; });
  await shot("4-video");

  // A copy goes to a matter.
  const first = ".pasu-chat-message:nth-child(2)";
  await press(first, "Save to files");
  await page.waitForFunction((q) => document.querySelectorAll(q + " .pasu-chat-save option").length > 1, {}, first);
  await page.$eval(first + " .pasu-chat-save select", (s) => { s.selectedIndex = 1; s.dispatchEvent(new Event("change")); });
  await visible(first + " .pasu-chat-save label:nth-of-type(2)");
  await press(first + " .pasu-chat-save", "Save");
  await shows(first, "Saved to Estate of Browser as AI picture - ");
  check(true, "a picture is saved to a matter");

  // Changing it, and changing one's mind.
  await press(first, "Change it");
  await shows("[data-chat-from]", "Changing this picture");
  await page.click("[data-chat-from-clear]");
  check(await page.$eval("[data-chat-from]", (n) => n.hidden), "Start fresh lets go of the picture");
  await press(first, "Change it");
  await page.type(box, "At night, with stars");
  await shows(go, "Make picture · about 5¢");
  await page.keyboard.press("Enter");
  await shows(last, "Making the picture…");
  await loaded(last + " img");
  check((await page.$$eval("video", (all) => all.filter((v) => v.dataset.mark === "same").length)) === 1, "the video kept its place while the chat went on");

  // A matter's chat may hold client information, and this key isn't cleared for that.
  await page.click("[data-chat-new]");
  await visible("[data-chat-greeting]");
  await page.select(kind, "video");
  await shows(go, "about 56¢");
  await page.click("[data-chat-matter-button]");
  await press("[data-chat-matter-list]", "Estate of Browser");
  await shows(note, "may not read client files");
  await page.type(box, "x");
  check(await page.$eval("[data-chat-send]", (n) => n.disabled), "it can't be sent there");
  await shot("5-matter");

  // A phone.
  await page.evaluate(() => { document.querySelector("[data-chat-text]").value = ""; sessionStorage.clear(); });
  await page.setViewport({width: 390, height: 844, isMobile: true, hasTouch: true, deviceScaleFactor: 2});
  await page.goto(plan.base + "/pasu?view=chat", {waitUntil: "networkidle0"});
  await visible(box);
  await page.select(kind, "video");
  await shows(go, "about 56¢");
  await fits("asking for a video on a phone");
  const small = await page.$$eval(".pasu-chat-dock button, .pasu-chat-dock select", (all) => all.map((b) => [b.getAttribute("aria-label") || b.innerText, b.getBoundingClientRect()]).filter(([, r]) => r.width && r.height < 44).map(([n]) => n));
  check(!small.length, "every control is big enough for a finger: " + JSON.stringify(small));
  await shot("6-phone-ask");
  await page.tap("[data-chat-side-open]");
  await page.waitForFunction(() => document.querySelector("[data-chat-side]").getBoundingClientRect().left === 0);
  await page.tap("[data-chat-list] button[data-conversation-id]");
  await loaded(last + " img");
  await page.waitForFunction(() => document.querySelector("[data-chat-side]").getBoundingClientRect().right <= 0);
  await fits("pictures on a phone");
  await shot("7-phone-chat");
} catch (e) {
  check(false, e.stack || String(e));
} finally {
  await browser.close();
}
process.exit(failed ? 1 : 0);
