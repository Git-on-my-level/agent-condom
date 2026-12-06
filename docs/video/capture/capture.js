// Usage: node capture.js <variant> <width> <height> <fps> <outdir> [t1,t2,...]
// Renders ../explainer.html deterministically, one screenshot per frame (or one
// per listed time, for keyframe review). Env: SPEED (time multiplier, default 1),
// CHROME (browser path), ANIM (page file next to this directory).
const puppeteer = require("puppeteer-core");
const path = require("path");
const fs = require("fs");

(async () => {
  const [variant, w, h, fps, outdir, times] = process.argv.slice(2);
  fs.mkdirSync(outdir, {recursive: true});
  const browser = await puppeteer.launch({
    executablePath: process.env.CHROME || "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
    headless: true, args: ["--disable-gpu", "--hide-scrollbars"],
  });
  const timer = setTimeout(() => { console.error("capture timed out"); process.exit(3); }, 20 * 60 * 1000);
  try {
    const page = await browser.newPage();
    await page.setViewport({width: +w, height: +h, deviceScaleFactor: 1});
    const url = "file://" + path.resolve(__dirname, "..", process.env.ANIM || "explainer.html") + "?v=" + variant;
    page.on("pageerror", e => { console.error("page error:", e.message); process.exit(4); });
    await page.goto(url);
    const list = times
      ? times.split(",").map(Number)
      : [...Array(Math.round((await page.evaluate(() => DURATION())) * fps / (+(process.env.SPEED || 1)))).keys()].map(i => i / fps * (+(process.env.SPEED || 1)));
    for (let i = 0; i < list.length; i++) {
      await page.evaluate(t => render(t), list[i]);
      const name = times ? `key-${String(list[i]).replace(".", "_")}.png` : `f${String(i).padStart(5, "0")}.png`;
      await page.screenshot({path: path.join(outdir, name)});
    }
    console.log(`captured ${list.length} frames to ${outdir}`);
  } finally {
    clearTimeout(timer);
    await browser.close();
  }
})();
