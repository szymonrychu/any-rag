import { chromium } from "playwright-core";
import { spawn } from "node:child_process";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import http from "node:http";
import net from "node:net";
import os from "node:os";
import path from "node:path";
import assert from "node:assert/strict";

const bin = process.env.SERVER_BIN;
if (!bin) throw new Error("SERVER_BIN is not set");
const example = process.env.EXAMPLE_DIR;
if (!example) throw new Error("EXAMPLE_DIR is not set");

const freePort = () => new Promise((res, rej) => {
  const s = net.createServer();
  s.once("error", rej);
  s.listen(0, "127.0.0.1", () => { const { port } = s.address(); s.close(() => res(port)); });
});

const dir = mkdtempSync(path.join(os.tmpdir(), "any-rag-density-"));
const work = path.join(dir, "work");
mkdirSync(path.join(work, ".any-rag"), { recursive: true });

const embedPort = await freePort();
const embedder = http.createServer((req, res) => {
  let body = "";
  req.on("data", (c) => { body += c; });
  req.on("end", () => {
    const input = [].concat(JSON.parse(body).input);
    res.setHeader("Content-Type", "application/json");
    res.end(JSON.stringify({ object: "list", model: "stub", data: input.map((t, i) => ({ object: "embedding", index: i, embedding: [1, t.length % 7 + 1] })), usage: { prompt_tokens: 1, total_tokens: 1 } }));
  });
});
await new Promise((r) => embedder.listen(embedPort, "127.0.0.1", r));
const config = readFileSync(path.join(example, ".any-rag", "config.yaml"), "utf8").replace(
  /embedders:\n  minilm:\n    kind: local\n    model: [^\n]+\n/,
  `embedders:\n  minilm:\n    kind: openai\n    base_url: http://127.0.0.1:${embedPort}/v1\n    model: stub\n    dimensions: 2\n    api_key: stub\n`,
);
writeFileSync(path.join(work, ".any-rag", "config.yaml"), config);
const docs = path.join(dir, "docs");
mkdirSync(docs);
const alpha = "# Alpha\n\nThe quick brown fox jumps over the lazy dog, and the dog does not mind.\n\n| a | b |\n| - | - |\n| one | two |\n\n```mermaid\nflowchart TD\n  A-->B\n```\n";
writeFileSync(path.join(docs, "alpha.md"), alpha);
writeFileSync(path.join(docs, "beta.md"), "# Beta\n\nSee [alpha](alpha.md). A second document with a very long heading-less line that must wrap inside the page instead of pushing it wider than a phone.\n");

// A hit far down a long document, and one far inside a single long line.
const lines = Array.from({ length: 3000 }, (_, i) => (i % 40 === 0 ? `\n## Section ${i / 40}\n` : i === 2500 ? "the zebrafinch sings here" : `line ${i} of a long document with a few plain words`));
writeFileSync(path.join(docs, "long.md"), "# Long\n" + lines.join("\n") + "\n");
const wide = "plain words. ".repeat(540) + "the quokka sits here. " + "plain words. ".repeat(230);
writeFileSync(path.join(docs, "wide.md"), "# Wide\n\n" + wide + "\n");

const env = Object.fromEntries(Object.entries(process.env).filter(([k]) => !k.startsWith("ANY_RAG_")));
env.HOME = work;
env.XDG_CONFIG_HOME = work;
const run = (args) => new Promise((res, rej) => {
  spawn(bin, args, { cwd: work, env, stdio: ["ignore", "inherit", "inherit"] })
    .on("exit", (code) => (code === 0 ? res() : rej(new Error(`any-rag ${args.join(" ")} exited ${code}`))));
});
await run(["ingest", "--collection", "notes", "--meta", "topic=demo", docs]);

const port = await freePort();
const base = `http://127.0.0.1:${port}`;
const srv = spawn(bin, ["ui", "--listen", `127.0.0.1:${port}`], { cwd: work, env, stdio: ["ignore", "inherit", "inherit"] });
const stop = () => { srv.kill(); embedder.close(); rmSync(dir, { recursive: true, force: true }); };

async function ready() {
  for (let i = 0; i < 300; i++) {
    try { if ((await fetch(base + "/collections")).ok) return; } catch {}
    await new Promise((r) => setTimeout(r, 100));
  }
  throw new Error("ui not ready");
}

const pages = ["/", "/collections", "/jobs", "/meta?key=topic&value=demo", "/collections/notes", "/documents/notes/alpha.md", "/graph"];
const viewports = [[360, 800], [768, 1024], [1280, 800]];
const failures = [];
let browser;
try {
  await ready();
  browser = await chromium.launch();
  for (const [width, height] of viewports) {
    const page = await browser.newPage({ viewport: { width, height } });
    const problems = [];
    page.on("console", (m) => { if (m.type() === "error") problems.push("console: " + m.text()); });
    page.on("pageerror", (e) => problems.push("pageerror: " + e.message));
    await page.addInitScript(() => {
      document.addEventListener("securitypolicyviolation", (e) => console.error("csp: " + e.violatedDirective + " " + e.blockedURI));
    });
    for (const p of pages) {
      await page.goto(base + p, { waitUntil: "networkidle" });
      const m = await page.evaluate((narrow) => {
        const de = document.documentElement;
        const tr = document.querySelector("tr");
        const fields = narrow ? [...document.querySelectorAll("input:not([type=hidden]):not([type=checkbox]):not([type=radio]), select")].map((e) => parseFloat(getComputedStyle(e).fontSize)) : [];
        return { over: de.scrollWidth - de.clientWidth, row: tr ? tr.getBoundingClientRect().height : 0, fields };
      }, width <= 360);
      const at = `${width}px ${p}`;
      if (p === "/documents/notes/alpha.md") {
        await page.waitForSelector("figure.mermaid svg", { timeout: 10000 }).catch(() => {});
        const d = await page.evaluate(() => {
          const pre = document.querySelector("pre.src");
          const fig = pre && pre.querySelectorAll("figure.mermaid");
          const prev = fig && fig.length ? fig[0].previousElementSibling : null;
          return { svgs: document.querySelectorAll("figure.mermaid svg").length, spans: document.querySelectorAll("pre.src span[data-n]").length, after: prev ? prev.textContent.trim() : "" };
        });
        if (d.svgs !== 1) failures.push(`${at}: ${d.svgs} mermaid svg, want 1`);
        if (d.after !== "```") failures.push(`${at}: figure not after the closing fence`);
        const lines = alpha.split("\n").length - 1;
        if (d.spans !== lines) failures.push(`${at}: ${d.spans} source spans, want ${lines}`);
      }
      if (m.over > 0) failures.push(`${at}: horizontal overflow ${m.over}px`);
      if (m.row > 72) failures.push(`${at}: first row ${m.row}px, max 72`);
      for (const f of m.fields) if (f < 16) failures.push(`${at}: field font ${f}px, min 16`);
    }
    for (const word of width === 768 ? [] : ["zebrafinch", "quokka"]) {
      const at = `${width}px hit ${word}`;
      await page.goto(`${base}/search?q=${word}&method=lexical`, { waitUntil: "networkidle" });
      const href = await page.locator('a[href*="#hit"]').first().getAttribute("href");
      await page.goto(base + href, { waitUntil: "networkidle" });
      const m = await page.evaluate(async (word) => {
        await new Promise((r) => setTimeout(r, 300));
        const hit = document.getElementById("hit");
        const top = hit ? hit.getBoundingClientRect().top : -1;
        // The word the search was for must be in the marked part; a part can be
        // taller than a phone screen, so it may sit below the fold.
        const walk = document.createTreeWalker(document.querySelector("pre.src"), NodeFilter.SHOW_TEXT);
        let marked = false;
        for (let n = walk.nextNode(); n; n = walk.nextNode()) {
          if (!n.data.includes(word)) continue;
          marked = !!n.parentElement.closest("mark, span.hl");
          break;
        }
        const de = document.documentElement;
        return { top, marked, height: window.innerHeight, over: de.scrollWidth - de.clientWidth };
      }, word);
      if (m.top < 0 || m.top >= m.height) failures.push(`${at}: #hit at ${m.top}px of ${m.height}`);
      if (!m.marked) failures.push(`${at}: the word is not in the marked part`);
      if (m.over > 0) failures.push(`${at}: horizontal overflow ${m.over}px`);
    }
    for (const p of problems) failures.push(`${width}px: ${p}`);
    await page.close();
  }
  const gpage = await browser.newPage({ viewport: { width: 1280, height: 800 } });
  const gproblems = [];
  gpage.on("console", (m) => { if (m.type() === "error") gproblems.push("console: " + m.text()); });
  await gpage.goto(base + "/graph", { waitUntil: "networkidle" });
  await gpage.waitForFunction(() => document.getElementById("gstat") && document.getElementById("gstat").textContent.trim() !== "");
  const full = gpage.getByRole("button", { name: "Fullscreen" });
  await full.click();
  const gbox = await gpage.evaluate(() => {
    const r = document.getElementById("graph").getBoundingClientRect();
    return { w: r.width, h: r.height, cls: document.getElementById("gwrap").classList.contains("is-full") };
  });
  if ((await full.getAttribute("aria-pressed")) !== "true") failures.push("graph: Fullscreen not pressed after click");
  if (!gbox.cls) failures.push("graph: #gwrap lacks is-full");
  if (gbox.w < 1280 || gbox.h < 800 * 0.7) failures.push(`graph: fullscreen canvas ${gbox.w}x${gbox.h}`);
  await gpage.keyboard.press("Escape");
  if ((await full.getAttribute("aria-pressed")) !== "false") failures.push("graph: Escape did not leave fullscreen");
  for (const p of gproblems) failures.push("graph: " + p);
  await gpage.close();
  const page = await browser.newPage({ viewport: { width: 1280, height: 800 } });
  const epaper = () => page.evaluate(() => {
    const b = document.querySelector("button");
    return { contrast: document.documentElement.dataset.contrast, color: getComputedStyle(document.body).color, bg: getComputedStyle(document.body).backgroundColor, td: b ? getComputedStyle(b).transitionDuration : "" };
  });
  await page.goto(base + "/search?theme=epaper", { waitUntil: "networkidle" });
  const on = await epaper();
  if (on.contrast !== "epaper") failures.push(`epaper: data-contrast ${on.contrast}, want epaper`);
  if (on.color !== "rgb(0, 0, 0)" || on.bg !== "rgb(255, 255, 255)") failures.push(`epaper: body ${on.color} on ${on.bg}`);
  if (on.td !== "0s") failures.push(`epaper: button transition-duration ${on.td}`);
  await page.goto(base + "/search", { waitUntil: "networkidle" });
  const kept = await epaper();
  if (kept.contrast !== "epaper") failures.push(`epaper: not persisted, data-contrast ${kept.contrast}`);
  await page.goto(base + "/search?theme=standard", { waitUntil: "networkidle" });
  const off = await epaper();
  if (off.contrast !== undefined) failures.push(`epaper: theme=standard left data-contrast ${off.contrast}`);
  await page.close();
} finally {
  if (browser) await browser.close();
  stop();
}
assert.equal(failures.length, 0, "density check failed:\n" + failures.join("\n"));
console.log("density ok");
