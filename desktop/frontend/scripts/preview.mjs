#!/usr/bin/env node
// Headless preview of the desktop frontend on fixture data (preview/). Node 22, no dependencies.
//   node scripts/preview.mjs shot  --out shot.png [options]
//   node scripts/preview.mjs shots --outdir DIR [--scenarios a,b|all] [--sizes 1440x900,1000x800] [--themes dark,light] [options]
//   node scripts/preview.mjs probe --expr 'JS expression' [options]          prints the JSON value
//   node scripts/preview.mjs probe --name follow [--sizes ...] [--themes ...] [options]   exit 0 pass, 3 fail
//   node scripts/preview.mjs probe --list
// Options: --scenario, --theme dark|light, --width, --height, --wait ms, --scroll top|bottom|N, --inspector 0|1,
//   --stream ms, --appends n, --section id, --panel kind[:id], --select id|none, --resources phase, --page index|gallery|web (web = the web page's HTTP bridge over the fixture),
//   --native cli|child[,late|,failed|,unknown] (claude-cli conversations with native tools; preview/setup.ts),
//   --open mcp [--mcp new|unknown|refused] (the MCP tab; preview/mcp.ts),
//   --memory path (open a memory file), --signin anthropic|openai-codex (a login already running), --open palette|host|agent[,…] (named surfaces, after --panel),
//   --eval 'JS' (evaluated after ready, then 400 ms; the shot or probe follows),
//   --engine chrome|webkit (default chrome; webkit = WKWebView via scripts/webkit-probe.swift, macOS, offscreen, no focus).
// Every run builds into its own temp dir (or $PREVIEW_OUT) and starts its own browser (Chrome: temp profile,
// --remote-debugging-port=0; WebKit: its own process), so several runs can share one work tree concurrently.

import { spawn } from "node:child_process";
import { createReadStream, existsSync, mkdirSync, mkdtempSync, rmSync, statSync, writeFileSync } from "node:fs";
import { createServer } from "node:http";
import { tmpdir } from "node:os";
import { dirname, extname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { pageLib, probes } from "./probes.mjs";
import { webkitEngine } from "./webkit.mjs";

const root = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const chromePath = "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome";
const scenarioNames = ["agents", "long-run", "running", "empty", "many-convs", "now", "memory", "panel-subagent", "reconnect", "first-run", "signin", "signin-failed", "no-home", "long-content", "resources", "deep-anchor", "folded-history", "imported", "navigation", "attention", "background", "reminders", "goals"];
const queryKeys = ["scenario", "theme", "inspector", "stream", "appends", "section", "panel", "select", "resources", "keep", "memory", "open", "signin", "native", "mcp", "board", "profile", "list", "boardOpen", "top", "instructions"];

function usage(message) {
  console.error(`${message}\nusage: preview.mjs shot --out f.png | shots --outdir DIR | probe --expr 'JS' | probe --name NAME | probe --list  [options]`);
  process.exit(2);
}

function parse(argv) {
  const [command, ...rest] = argv;
  const opts = { scenario: "long-run", theme: "dark", width: "1440", height: "900", wait: "300", inspector: "1", page: "index" };
  for (let i = 0; i < rest.length; i++) {
    const key = rest[i].replace(/^--/, "");
    opts[key] = rest[i + 1] === undefined || rest[i + 1].startsWith("--") ? true : rest[++i];
  }
  if (command === "probe" && opts.list) {
    return { command: "list", opts };
  }
  if (command === "shot" && !opts.out) usage("shot needs --out");
  else if (command === "shots" && !opts.outdir) usage("shots needs --outdir");
  else if (command === "probe" && !opts.expr && !opts.name) usage("probe needs --expr or --name");
  else if (command === "probe" && opts.name && !probes[opts.name]) usage(`unknown probe ${opts.name}; known: ${Object.keys(probes).join(", ")}`);
  else if (!["shot", "shots", "probe"].includes(command)) usage(`unknown command ${command}`);
  if (!existsSync(join(root, "preview", `${opts.page}.html`))) {
    usage(`preview/${opts.page}.html does not exist${opts.page === "gallery" ? " yet (W1 adds preview/gallery.html and gallery.ts)" : ""}`);
  }
  return { command, opts };
}

function run(cmd, args) {
  return new Promise((ok, fail) => {
    const p = spawn(cmd, args, { cwd: root, stdio: ["ignore", process.stderr, process.stderr] });
    p.on("exit", (code) => (code === 0 ? ok() : fail(new Error(`${cmd} exited ${code}`))));
  });
}

const build = (out) => run(join(root, "node_modules/.bin/vite"), ["build", "--config", "vite.preview.config.ts", "--logLevel", "warn", "--outDir", out, "--emptyOutDir", "--bypass-lock"]);

const previewVideo = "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";

const types = { ".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".svg": "image/svg+xml", ".png": "image/png", ".woff2": "font/woff2" };

function serve(out) {
  const server = createServer((req, res) => {
    const path = decodeURIComponent(new URL(req.url, "http://x").pathname);
    // __preview.attachMixed/sendMixed: staged ids carry the file name; a sent row's video is index 1, its .ts index 3;
    // a published artifact is the video too.
    if (path.startsWith("/media/") && /(\.mp4|messages\/\d+\/attachments\/1|artifacts\/\d+)$/.test(path)) {
      // A one-second test pattern (ffmpeg testsrc, H.264) for video attachments.
      const video = Buffer.from(previewVideo, "base64");
      res.writeHead(200, { "content-type": "video/mp4", "content-length": video.length, "accept-ranges": "none" });
      res.end(video);
      return;
    }
    if (path.startsWith("/media/") && /(\.ts|messages\/\d+\/attachments\/3)$/.test(path)) {
      res.writeHead(206, { "content-type": "text/plain; charset=utf-8" });
      res.end('import { signal } from "@preact/signals";\n\nexport const count = signal(0);\n\nexport function bump(by = 1): number {\n  count.value += by;\n  return count.value;\n}\n');
      return;
    }
    if (path.startsWith("/media/")) {
      // Media of the fixture (composer thumbnails): a picture whose colour follows the path.
      const hue = (Math.imul([...path].reduce((h, c) => (h * 31 + c.charCodeAt(0)) >>> 0, 7), 2654435761) >>> 0) % 360;
      res.writeHead(200, { "content-type": "image/svg+xml" });
      res.end(`<svg xmlns="http://www.w3.org/2000/svg" width="640" height="400"><rect width="640" height="400" fill="hsl(${hue} 55% 42%)"/><circle cx="430" cy="150" r="90" fill="hsl(${(hue + 140) % 360} 65% 72%)"/></svg>`);
      return;
    }
    const file = resolve(out, "." + (path === "/" ? "/index.html" : path));
    if (!file.startsWith(out) || !existsSync(file) || statSync(file).isDirectory()) {
      res.writeHead(404).end();
      return;
    }
    res.writeHead(200, { "content-type": types[extname(file)] ?? "application/octet-stream" });
    createReadStream(file).pipe(res);
  });
  return new Promise((ok) => server.listen(0, "127.0.0.1", () => ok(server)));
}

function launch(profile) {
  const chrome = spawn(chromePath, ["--headless=new", "--remote-debugging-port=0", "--hide-scrollbars", "--disable-features=IsolateSandboxedIframes", "--no-first-run", "--no-default-browser-check", `--user-data-dir=${profile}`, "about:blank"], {
    stdio: ["ignore", "ignore", "pipe"],
  });
  const ws = new Promise((ok, fail) => {
    let buf = "";
    chrome.stderr.on("data", (d) => {
      buf += d;
      const m = buf.match(/DevTools listening on (ws:\/\/\S+)/);
      if (m) ok(m[1]);
    });
    chrome.on("exit", (code) => fail(new Error(`Chrome exited ${code} before DevTools was ready`)));
  });
  return { chrome, ws };
}

/** cdp connects to the page target and returns send(method, params) and an event hook. */
async function cdp(browserWs) {
  const port = new URL(browserWs).port;
  const pages = await (await fetch(`http://127.0.0.1:${port}/json/list`)).json();
  const socket = new WebSocket(pages.find((t) => t.type === "page").webSocketDebuggerUrl);
  await new Promise((ok, fail) => ((socket.onopen = ok), (socket.onerror = fail)));
  let id = 0;
  const pending = new Map();
  const listeners = [];
  socket.onmessage = (m) => {
    const msg = JSON.parse(m.data);
    if (msg.id && pending.has(msg.id)) {
      const { ok, fail } = pending.get(msg.id);
      pending.delete(msg.id);
      msg.error ? fail(new Error(`${msg.error.message} ${msg.error.data ?? ""}`)) : ok(msg.result);
    } else if (msg.method) {
      listeners.forEach((l) => l(msg));
    }
  };
  const send = (method, params = {}) => new Promise((ok, fail) => (pending.set(++id, { ok, fail }), socket.send(JSON.stringify({ id, method, params }))));
  return { send, on: (l) => listeners.push(l), close: () => socket.close() };
}

/** chromeEngine starts headless Chrome (temp profile) and connects to its page over CDP. */
async function chromeEngine() {
  const profile = mkdtempSync(join(tmpdir(), "stead-preview-"));
  const { chrome, ws } = launch(profile);
  const exited = new Promise((ok) => chrome.on("exit", ok));
  let page;
  let exception = "";
  const close = async () => {
    page?.close();
    chrome.kill();
    await exited;
    rmSync(profile, { recursive: true, force: true, maxRetries: 3 });
  };
  try {
    page = await cdp(await ws);
  } catch (err) {
    await close();
    throw err;
  }
  const { send } = page;
  const evaluate = async (expression) => {
    const r = await send("Runtime.evaluate", { expression, returnByValue: true, awaitPromise: true });
    if (r.exceptionDetails) {
      throw new Error(r.exceptionDetails.exception?.description ?? r.exceptionDetails.text);
    }
    return r.result.value;
  };
  const viewport = (width, height) => send("Emulation.setDeviceMetricsOverride", { width, height, deviceScaleFactor: 2, mobile: false });
  page.on((m) => {
    if (m.method === "Runtime.consoleAPICalled" && ["error", "warning"].includes(m.params.type)) {
      console.error(`[page ${m.params.type}]`, m.params.args.map((a) => a.value ?? a.description).join(" "));
    } else if (m.method === "Runtime.exceptionThrown") {
      exception = m.params.exceptionDetails.exception?.description ?? m.params.exceptionDetails.text;
      console.error("[page exception]", exception);
    } else if (m.method === "Runtime.bindingCalled" && m.params.name === "__previewHost") {
      const msg = JSON.parse(m.params.payload);
      if (msg.op === "viewport") {
        viewport(msg.width, msg.height).then(() => evaluate(`window.__preview._hostDone(${msg.id})`));
      }
    }
  });
  await send("Runtime.enable");
  await send("Page.enable");
  await send("Runtime.addBinding", { name: "__previewHost" });
  const keys = { Enter: ["Enter", "Enter", 13, "\r"], Backspace: ["Backspace", "Backspace", 8, ""], Space: [" ", "Space", 32, " "] };
  return {
    evaluate,
    viewport,
    theme: (theme) => send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: theme }] }),
    navigate: (url) => send("Page.navigate", { url }),
    wheel: (x, y, deltaY) => send("Input.dispatchMouseEvent", { type: "mouseWheel", x, y, deltaX: 0, deltaY }),
    /** key sends one real key press through CDP: a-z, Space, Enter, Backspace. */
    key: async (name, { shift = false, meta = false } = {}) => {
      const [key, code, vk, text] = keys[name] ?? [shift ? name.toUpperCase() : name, `Key${name.toUpperCase()}`, name.toUpperCase().charCodeAt(0), shift ? name.toUpperCase() : name];
      const base = { key, code, windowsVirtualKeyCode: vk, modifiers: (shift ? 8 : 0) | (meta ? 4 : 0) };
      await send("Input.dispatchKeyEvent", { type: text ? "keyDown" : "rawKeyDown", text, unmodifiedText: text, ...base });
      await send("Input.dispatchKeyEvent", { type: "keyUp", ...base });
    },
    screenshot: async (file) => {
      const { data } = await send("Page.captureScreenshot", { format: "png" });
      writeFileSync(file, Buffer.from(data, "base64"));
    },
    exception: () => exception,
    clearException: () => (exception = ""),
    close,
  };
}

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

/** session owns one served build and one browser page (Chrome or WebKit); goto() loads a scenario into it. */
async function session(out, engineName) {
  const server = await serve(out);
  let engine;
  try {
    engine = engineName === "webkit" ? await webkitEngine() : await chromeEngine();
  } catch (err) {
    server.close();
    throw err;
  }
  const evaluate = engine.evaluate;
  const close = async () => {
    await engine.close();
    server.close();
  };

  const waitReady = async (page) => {
    const end = Date.now() + 15_000;
    const ready = page === "index" || page === "web" ? "document.documentElement.dataset.previewReady ?? ''" : "document.readyState === 'complete' ? '1' : ''";
    for (;;) {
      const state = await evaluate(ready);
      if (state === "1") return;
      if (state === "error" || engine.exception()) throw new Error(`the preview failed to start: ${(engine.exception() || "see [page error] above").split("\n")[0]}`);
      if (Date.now() > end) throw new Error("timed out waiting for the preview to be ready");
      await sleep(50);
    }
  };

  /** goto loads opts.page with the scenario query; reload keeps the origin (and localStorage with keep=1). */
  const goto = async (opts) => {
    await engine.viewport(Number(opts.width), Number(opts.height));
    await engine.theme(opts.theme);
    const query = new URLSearchParams();
    for (const key of queryKeys) {
      if (opts[key] !== undefined) query.set(key, opts[key]);
    }
    await evaluate("document.documentElement && delete document.documentElement.dataset.previewReady");
    engine.clearException();
    await engine.navigate(`http://127.0.0.1:${server.address().port}/${opts.page}.html?${query}`);
    await sleep(50);
    await waitReady(opts.page);
    await sleep(Number(opts.wait));
    if (opts.scroll !== undefined) {
      const to = opts.scroll === "top" ? "0" : opts.scroll === "bottom" ? "el.scrollHeight" : String(Number(opts.scroll));
      await evaluate(`(() => { const el = document.querySelector('[data-scroll=transcript]'); if (el) el.scrollTop = ${to}; })()`);
      await sleep(100);
    }
    if (opts.page === "index" || opts.page === "web") await evaluate(pageLib);
    if (opts.eval) {
      await evaluate(opts.eval);
      await sleep(400);
    }
  };

  /** wheelScroller sends a real mouse-wheel gesture over the transcript (deltaY < 0 scrolls up). */
  const wheelScroller = async (deltaY) => {
    const { x, y } = await evaluate("window.__probe.center()");
    const step = deltaY < 0 ? -100 : 100;
    for (let left = deltaY; Math.abs(left) > 0; ) {
      const delta = Math.abs(left) < 100 ? left : step;
      left -= delta;
      await engine.wheel(x, y, delta);
      await sleep(16);
    }
  };

  const screenshot = async (file) => {
    await engine.screenshot(file);
    return file;
  };

  return { engine: engineName ?? "chrome", eval: evaluate, goto, wheelScroller, key: engine.key, screenshot, close };
}

const list = (v, all) => (v === undefined || v === "all" ? all : String(v).split(","));
const sizes = (opts) => list(opts.sizes, [`${opts.width}x${opts.height}`]).map((s) => s.split("x"));

async function main() {
  const { command, opts } = parse(process.argv.slice(2));
  if (command === "list") {
    for (const [name, p] of Object.entries(probes)) console.log(`${name.padEnd(16)} ${p.about}`);
    return 0;
  }
  const out = process.env.PREVIEW_OUT ? resolve(process.env.PREVIEW_OUT) : mkdtempSync(join(tmpdir(), "stead-preview-dist-"));
  const s = { close: async () => {} };
  const cleanup = async () => {
    await s.close();
    if (!process.env.PREVIEW_OUT) rmSync(out, { recursive: true, force: true });
  };
  process.on("SIGINT", () => cleanup().then(() => process.exit(130)));
  process.on("SIGTERM", () => cleanup().then(() => process.exit(143)));
  try {
    await build(out);
    Object.assign(s, await session(out, opts.engine));
    if (command === "shot") {
      await s.goto(opts);
      console.log(await s.screenshot(resolve(opts.out)));
      return 0;
    }
    if (command === "shots") {
      mkdirSync(resolve(opts.outdir), { recursive: true });
      for (const scenario of list(opts.scenarios, scenarioNames)) {
        for (const theme of list(opts.themes, [opts.theme])) {
          for (const [width, height] of sizes(opts)) {
            await s.goto({ ...opts, scenario, theme, width, height });
            console.log(await s.screenshot(resolve(opts.outdir, `${scenario}-${theme}-${width}.png`)));
          }
        }
      }
      return 0;
    }
    if (opts.expr) {
      await s.goto(opts);
      console.log(JSON.stringify(await s.eval(opts.expr), null, 2));
      return 0;
    }
    const probe = probes[opts.name];
    const base = { ...opts, ...Object.fromEntries(Object.entries(probe.defaults).filter(([k]) => !process.argv.includes(`--${k}`))) };
    const results = [];
    for (const theme of list(opts.themes, [base.theme])) {
      for (const [width, height] of sizes(base)) {
        const run = { ...base, theme, width, height };
        await s.goto(run);
        results.push({ probe: opts.name, scenario: run.scenario, theme, width: Number(width), height: Number(height), ...(await probe.run(s, run)) });
      }
    }
    console.log(JSON.stringify(results.length === 1 ? results[0] : { probe: opts.name, pass: results.every((r) => r.pass), results }, null, 2));
    return results.every((r) => r.pass) ? 0 : 3;
  } finally {
    await cleanup();
  }
}

main().then(
  (code) => process.exit(code),
  (err) => {
    console.error(err.message ?? err);
    process.exit(1);
  },
);
