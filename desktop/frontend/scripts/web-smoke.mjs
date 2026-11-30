#!/usr/bin/env node
// Real-path smoke test of the web page (web gateway + host HTTP API): a real `stead host` over a temp
// root with two profiles (default, kira) and the acceptance fake provider, the root web gateway on loopback
// (host.json "web"), the BUILT dist/web.html in headless Chrome. It signs in with a device token, checks
// the conversation list, sends a message through the composer, waits for the reply that arrives through
// the merged event stream, renders a board and clicks one action in it, and takes screenshots on that path.
//   node scripts/web-smoke.mjs --stead /tmp/stead --python python3.13 [--out DIR]
// Exit 0 pass, 1 fail. Node 22, Chrome, no dependencies. Never touches the live home.

import { spawn, spawnSync } from "node:child_process";
import { copyFileSync, cpSync, mkdirSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const frontend = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const repo = resolve(frontend, "../..");
const chromePath = "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome";
const args = Object.fromEntries(process.argv.slice(2).join(" ").split("--").filter(Boolean).map((a) => a.trim().split(/\s+/)));
if (!args.stead || !args.python) {
  console.error("usage: web-smoke.mjs --stead BIN --python PYTHON [--out DIR]");
  process.exit(2);
}
const out = resolve(args.out ?? mkdtempSync(join(tmpdir(), "stead-web-smoke-shots-")));
mkdirSync(out, { recursive: true });
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

const root = mkdtempSync(join(tmpdir(), "stead-web-smoke-"));
const steadRoot = join(root, "root");
const home = join(steadRoot, "agents", "default");
const fixture = join(root, "fixture-repo");
mkdirSync(join(fixture, "provider"), { recursive: true });
mkdirSync(join(fixture, "desktop/frontend"), { recursive: true });
copyFileSync(join(repo, "tests/acceptance/fake_provider.py"), join(fixture, "provider/bridge.mjs"));
cpSync(join(repo, "python"), join(fixture, "python"), { recursive: true, filter: (p) => !p.includes("__pycache__") });
symlinkSync(join(frontend, "dist"), join(fixture, "desktop/frontend/dist"));
const env = { PATH: process.env.PATH, LANG: process.env.LANG ?? "en_US.UTF-8", TMPDIR: process.env.TMPDIR ?? "/tmp", HOME: root };
const stead = (...a) => {
  const r = spawnSync(args.stead, a, { env, encoding: "utf8", timeout: 30_000 });
  if (r.status !== 0) throw new Error(`stead ${a.join(" ")} exited ${r.status}: ${r.stderr}`);
  return r.stdout;
};
const freePort = () => new Promise((ok) => { const s = createServer().listen(0, "127.0.0.1", () => { const p = s.address().port; s.close(() => ok(p)); }); });

const checks = [];
const check = (name, pass, detail = "") => (checks.push({ name, pass: !!pass, detail }), console.log(`${pass ? "PASS" : "FAIL"} ${name} ${detail}`));
let daemon, chrome, socket;
try {
  stead("init", "--home", home, "--repo", fixture, "--python", args.python, "--node", args.python, "--model", "fixture");
  const kira = join(steadRoot, "agents", "kira");
  stead("init", "--home", kira, "--repo", fixture, "--python", args.python, "--node", args.python, "--model", "fixture");
  writeFileSync(join(kira, "config.json"), JSON.stringify({ ...JSON.parse(readFileSync(join(kira, "config.json"), "utf8")), name: "Kira" }));
  const port = await freePort();
  writeFileSync(join(steadRoot, "host.json"), JSON.stringify({ python: args.python, node: args.python, repository: fixture, web: { listen: `127.0.0.1:${port}` } }));
  const token = stead("web", "token", "create", "browser", "--root", steadRoot).match(/steadw_\S+/)[0];
  daemon = spawn(args.stead, ["host", "--root", steadRoot], { env, stdio: ["ignore", "ignore", "pipe"] });
  let log = "";
  daemon.stderr.on("data", (d) => (log += d));
  const base = `http://127.0.0.1:${port}`;
  for (let i = 0; i < 100 && !log.includes("Web gateway listening"); i++) await sleep(100);
  check("host serves the gateway", log.includes("Web gateway listening"), log.trim().split("\n").at(-1));
  const bearer = (path) => fetch(`${base}${path}`, { headers: { Authorization: `Bearer ${token}` } });
  let listed = [];
  for (let i = 0; i < 100; i++) {
    listed = (await (await bearer("/v1/profiles")).json()).profiles ?? [];
    if (listed.length === 2 && listed.every((p) => p.state === "running")) break;
    await sleep(100);
  }
  check("both profiles run behind one gateway", listed.map((p) => `${p.id}:${p.state}`).join(",") === "default:running,kira:running", JSON.stringify(listed));
  check("a second profile is reachable through the gateway", (await bearer("/v1/profiles/kira/conversations")).ok);
  const created = await fetch(`${base}/v1/profiles/default/commands`, {
    method: "POST",
    headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json" },
    body: JSON.stringify({ request_id: "web-smoke-create", type: "conversation.create", payload: { name: "Web smoke" } }),
  });
  check("Bearer client creates a conversation", created.ok, `HTTP ${created.status}`);

  const profile = mkdtempSync(join(tmpdir(), "stead-web-smoke-chrome-"));
  chrome = spawn(chromePath, ["--headless=new", "--remote-debugging-port=0", "--hide-scrollbars", "--no-first-run", "--no-default-browser-check", `--user-data-dir=${profile}`, "about:blank"], { stdio: ["ignore", "ignore", "pipe"] });
  const ws = await new Promise((ok, fail) => {
    let buf = "";
    chrome.stderr.on("data", (d) => { buf += d; const m = buf.match(/DevTools listening on (ws:\/\/\S+)/); if (m) ok(m[1]); });
    chrome.on("exit", (c) => fail(new Error(`Chrome exited ${c}`)));
  });
  const pages = await (await fetch(`http://127.0.0.1:${new URL(ws).port}/json/list`)).json();
  socket = new WebSocket(pages.find((t) => t.type === "page").webSocketDebuggerUrl);
  await new Promise((ok, fail) => ((socket.onopen = ok), (socket.onerror = fail)));
  let id = 0;
  const pending = new Map();
  const exceptions = [];
  socket.onmessage = (m) => {
    const msg = JSON.parse(m.data);
    if (msg.id && pending.has(msg.id)) {
      const { ok, fail } = pending.get(msg.id);
      pending.delete(msg.id);
      msg.error ? fail(new Error(msg.error.message)) : ok(msg.result);
    } else if (msg.method === "Runtime.consoleAPICalled" && ["error", "warning"].includes(msg.params.type)) {
      console.error(`[page ${msg.params.type}]`, msg.params.args.map((a) => a.value ?? a.description).join(" "));
    } else if (msg.method === "Runtime.exceptionThrown") {
      exceptions.push(msg.params.exceptionDetails.exception?.description ?? msg.params.exceptionDetails.text);
    }
  };
  const send = (method, params = {}) => new Promise((ok, fail) => (pending.set(++id, { ok, fail }), socket.send(JSON.stringify({ id, method, params }))));
  const returnKey = async () => {
    for (const type of ["keyDown", "keyUp"]) await send("Input.dispatchKeyEvent", { type, key: "Enter", code: "Enter", windowsVirtualKeyCode: 13, ...(type === "keyDown" ? { text: "\r" } : {}) });
  };
  const evaluate = async (expression) => (await send("Runtime.evaluate", { expression, returnByValue: true, awaitPromise: true })).result.value;
  const until = async (expression, what, ms = 15_000) => {
    const end = Date.now() + ms;
    while (Date.now() < end) {
      if (await evaluate(expression).catch(() => false)) return true;
      await sleep(100);
    }
    check(what, false, "timed out");
    return false;
  };
  const viewport = (width, height) => send("Emulation.setDeviceMetricsOverride", { width, height, deviceScaleFactor: 2, mobile: width < 760 });
  const shot = async (name) => {
    await sleep(400);
    const { data } = await send("Page.captureScreenshot", { format: "png" });
    writeFileSync(join(out, name), Buffer.from(data, "base64"));
    console.log(`shot ${join(out, name)}`);
  };
  await send("Runtime.enable");
  await send("Page.enable");
  await viewport(390, 844);
  // A phone: touch input (coarse pointer, no hover), so the composer treats Return as a newline.
  await send("Emulation.setTouchEmulationEnabled", { enabled: true, maxTouchPoints: 5 });

  await send("Page.navigate", { url: `${base}/` });
  await until("location.pathname === '/login' && !!document.querySelector('input[name=token]')", "unauthenticated page redirects to /login");
  check("sign-in form", await evaluate("location.pathname") === "/login");
  await evaluate("(() => { document.querySelector('input[name=token]').value = 'steadw_wrong'; document.querySelector('form').submit(); })()");
  await until("location.search === '?error=invalid' && document.body.innerText.includes('That token is not valid.')", "a failed sign-in redirects back to the form with the error");
  check("failed sign-in is POST-redirect-GET", await evaluate("location.pathname + location.search") === "/login?error=invalid");
  await evaluate(`(() => { document.querySelector('input[name=token]').value = ${JSON.stringify(token)}; document.querySelector('form').submit(); })()`);
  await until("location.pathname === '/' && document.querySelectorAll('.conv-row').length > 0", "conversation list renders after sign-in");
  if (!(await evaluate("document.querySelectorAll('.conv-row').length"))) {
    console.error("debug:", await evaluate("Promise.all([window.go.main.App.Home(), window.go.main.App.Profiles(), window.go.main.App.Conversations('default', '', 50, '')].map((p) => p.catch(String))).then(JSON.stringify)"));
  }
  check("signed in, list rendered (phone list screen)", await evaluate("document.querySelector('.shell').dataset.phone") === "list");
  check("session cookie is HttpOnly (not visible to scripts)", await evaluate("!document.cookie.includes('stead')"));
  await shot("real-list-390.png");

  await evaluate("document.querySelector('.conv-row').click()");
  await until("!!document.querySelector('textarea') && document.querySelector('.shell').dataset.phone === 'detail'", "conversation opens with the composer");
  const before = await evaluate("(document.body.innerText.match(/userCount/g) || []).length");
  await shot("real-conversation-390.png");
  // Phone: Return is a newline (the soft keyboard has no Shift+Return); the Send button sends.
  await evaluate("document.querySelector('textarea').focus()");
  await send("Input.insertText", { text: "line one" });
  await returnKey();
  await send("Input.insertText", { text: "line two" });
  await sleep(200);
  check("Return inserts a newline on a phone and sends nothing", (await evaluate("document.querySelector('textarea').value")) === "line one\nline two" && (await evaluate("(document.body.innerText.match(/line one/g) || []).length")) === 0, JSON.stringify(await evaluate("document.querySelector('textarea').value")));
  check("textarea font is at least 16 px on a phone", (await evaluate("parseFloat(getComputedStyle(document.querySelector('textarea')).fontSize)")) >= 16);
  await evaluate("(() => { const t = document.querySelector('textarea'); t.select(); document.execCommand('delete'); })()");
  await send("Input.insertText", { text: JSON.stringify({ mode: "echo" }) });
  await evaluate("document.querySelector('button.send').click()");
  const replied = await until(`(document.body.innerText.match(/userCount/g) || []).length > ${before}`, "reply arrives through the event stream", 30_000);
  check("message sent, reply rendered via SSE", replied, `userCount mentions ${before} -> ${await evaluate("(document.body.innerText.match(/userCount/g) || []).length")}`);
  check("no horizontal overflow at 390", await evaluate("document.documentElement.scrollWidth <= innerWidth"));
  await shot("real-reply-390.png");

  // A Mermaid block renders: the sandboxed frame (origin "null") loads its module from the gateway and answers a height.
  await evaluate("window.__mermaid = []; addEventListener('message', (e) => { if (e.data && (typeof e.data.height === 'number' || typeof e.data.error === 'string')) window.__mermaid.push(e.data); }); true");
  await evaluate("document.querySelector('textarea').focus()");
  await send("Input.insertText", { text: "```mermaid\ngraph TD; Phone-->Gateway\n```" });
  await evaluate("document.querySelector('button.send').click()");
  await until("window.__mermaid.length > 0", "Mermaid frame answers", 20_000);
  const diagram = await evaluate("JSON.stringify(window.__mermaid)");
  check("Mermaid diagram renders on the web page", /"height":[1-9]/.test(diagram) && !diagram.includes("error"), diagram);
  await until("(document.body.innerText.match(/userCount/g) || []).length > 1", "reply to the diagram message", 30_000);
  await sleep(500);
  await evaluate("document.querySelector('.mermaid-card')?.scrollIntoView({ block: 'center' })");
  await shot("real-mermaid-390.png");

  // A board renders on the web page and one owner click in it reaches the agent as a board action.
  const boardHTML = `<button style="position:fixed;left:0;top:0;width:100%;height:160px;font-size:28px" onclick="SteadBoard.send({ok:1},{label:'Approve'})">Approve</button>`;
  const boardCode = `import stead\nstead.call('board.write', scope='global', title='Smoke board', html=${JSON.stringify(boardHTML)})`;
  await evaluate("document.querySelector('textarea').focus()");
  await send("Input.insertText", { text: JSON.stringify({ mode: "tool", code: boardCode }) });
  await evaluate("document.querySelector('button.send').click()");
  let board = {};
  for (let i = 0; i < 100 && !board.revision; i++) {
    board = await (await bearer("/v1/profiles/default/boards/global")).json();
    await sleep(100);
  }
  check("agent wrote the global board", board.revision >= 1 && board.title === "Smoke board", JSON.stringify(board).slice(0, 120));
  await evaluate("document.querySelector('.phone-back')?.click(); true");
  await until("[...document.querySelectorAll('.nav-item')].some((b) => b.textContent.includes('Board'))", "Board section in the navigation");
  await evaluate("[...document.querySelectorAll('.nav-item')].find((b) => b.textContent.includes('Board')).click()");
  await until("!!document.querySelector('.board-host iframe.board-frame')", "board frame renders");
  check("board frame is sandboxed without same origin", await evaluate("document.querySelector('iframe.board-frame').getAttribute('sandbox') === 'allow-scripts'"));
  await sleep(800);
  await shot("real-board-390.png");
  await evaluate("window.__board = []; addEventListener('message', (e) => e.data && e.data.steadBoard === 1 && window.__board.push(e.data.type)); true");
  const rect = await evaluate("(() => { const r = document.querySelector('iframe.board-frame').getBoundingClientRect(); return { x: r.left + 60, y: r.top + 40 }; })()");
  // A tap (touch emulation is on): touchStart/touchEnd make the click inside the frame.
  await send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [{ x: rect.x, y: rect.y }] });
  await send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
  await until("window.__board.includes('send')", "a click in the board sends an action");
  let acted = false;
  for (let i = 0; i < 100 && !acted; i++) {
    const conversations = (await (await bearer("/v1/profiles/default/conversations")).json()).conversations ?? [];
    for (const c of conversations) {
      const page = await (await bearer(`/v1/profiles/default/conversations/${encodeURIComponent(c.id)}/history?before=0&limit=50`)).json();
      acted ||= JSON.stringify(page).includes("board action: Approve");
    }
    if (!acted) await sleep(150);
  }
  check("board action arrived as input to the conversation", acted);
  await evaluate("document.querySelector('.phone-back')?.click(); [...document.querySelectorAll('.nav-item')].find((b) => b.textContent.includes('Conversations'))?.click(); true");
  await until("document.querySelectorAll('.conv-row').length > 0", "back to the conversation list");
  await evaluate("document.querySelector('.conv-row').click()");
  await until("!!document.querySelector('textarea') && document.querySelector('.shell').dataset.phone === 'detail'", "conversation reopens");

  await evaluate("document.querySelector('.main-bar button:last-of-type, .main-bar [aria-label*=panel i]') && [...document.querySelectorAll('.main-bar button')].at(-1).click()");
  await until("!!document.querySelector('.panel-overlay')", "side panel opens as a sheet");
  await sleep(600);
  const sheet = await evaluate("(() => { const r = document.querySelector('.panel-overlay').getBoundingClientRect(); const scrolled = [...document.querySelectorAll('*')].filter((e) => e.scrollLeft > 0).map((e) => e.className + ':' + e.scrollLeft); const wide = [...document.querySelectorAll('*')].map((e) => [e.getBoundingClientRect().right, e.tagName + '.' + String(e.className).slice(0, 40)]).sort((a, b) => b[0] - a[0]).slice(0, 4); return { left: Math.round(r.left), width: Math.round(r.width), inner: innerWidth, scrollW: document.documentElement.scrollWidth, scrolled, wide }; })()");
  check("side panel is a full-screen sheet", sheet.left === 0 && sheet.width === sheet.inner, JSON.stringify(sheet));
  await shot("real-panel-390.png");
  // Browser Back walks the phone screens: panel -> conversation -> list, and never leaves the app.
  await evaluate("history.back()");
  await until("!document.querySelector('.panel-overlay') && document.querySelector('.shell').dataset.phone === 'detail'", "browser Back closes the side panel");
  check("browser Back closes the side panel, the conversation stays", await evaluate("!document.querySelector('.panel-overlay') && !!document.querySelector('textarea')"));
  await evaluate("history.back()");
  await until("document.querySelector('.shell').dataset.phone === 'list'", "browser Back returns to the list");
  check("browser Back returns to the list", await evaluate("location.pathname === '/' && document.querySelector('.shell').dataset.phone === 'list'"));
  await evaluate("history.back()");
  await sleep(1500);
  await until("location.pathname === '/' && document.querySelectorAll('.conv-row').length > 0", "Back from the list stays in the app (the sign-in page redirects a signed-in browser)");
  check("Back from the list never shows the sign-in form", await evaluate("location.pathname === '/' && !document.querySelector('input[name=token]')"), await evaluate("location.href"));
  // An overlay is the top screen: Back closes the search palette and keeps the list.
  await evaluate("document.querySelector('.sb-bar button[aria-label=Search]').click()");
  await until("!!document.querySelector('.palette')", "search palette opens");
  await evaluate("history.back()");
  await until("!document.querySelector('.palette')", "browser Back closes the palette");
  check("browser Back closes the palette, the list stays", await evaluate("location.pathname === '/' && document.querySelector('.shell').dataset.phone === 'list'"));
  await evaluate("[...document.querySelectorAll('.nav-item')].find((b) => b.textContent.includes('Now')).click()");
  await until("!!document.querySelector('.phone-back') && document.body.innerText.includes('Now')", "Now opens on a phone");
  await shot("real-now-390.png");
  await evaluate("document.querySelector('.phone-back').click()");
  await evaluate("[...document.querySelectorAll('.nav-item')].find((b) => b.textContent.includes('Memory')).click()");
  await until("!!document.querySelector('.phone-back') && !!document.querySelector('.mem')", "Memory opens on a phone");
  await until("document.querySelectorAll('.mem-row').length > 0 || document.body.innerText.includes('No committed memory')", "Memory tree loads");
  const visibleBox = (selector) => `(() => { const e = document.querySelector('${selector}'); if (!e || !e.getClientRects().length) return null; const r = e.getBoundingClientRect(); return { left: Math.round(r.left), right: Math.round(r.right), width: Math.round(r.width) }; })()`;
  const tree = await evaluate(visibleBox(".mem-tree"));
  check("Memory on a phone shows the file list full-width, no reader beside it", tree?.width === 390 && !(await evaluate(visibleBox(".mem-reader"))), JSON.stringify({ tree, reader: await evaluate(visibleBox(".mem-reader")) }));
  await shot("real-memory-390.png");
  if (await evaluate("!!document.querySelector('.mem-row:not([aria-expanded])')")) {
    await evaluate("document.querySelector('.mem-row:not([aria-expanded])').click()");
    await until("!!document.querySelector('.mem-file')", "a memory file opens");
    await sleep(300);
    const source = await evaluate("(() => { const b = [...document.querySelectorAll('.mem-head button')].find((x) => x.textContent === 'Source'); const r = b.getBoundingClientRect(); return { left: Math.round(r.left), right: Math.round(r.right), height: Math.round(r.height) }; })()");
    check("a memory file is full-screen with Source reachable", !(await evaluate(visibleBox(".mem-tree"))) && (await evaluate(visibleBox(".mem-reader")))?.width === 390 && source.right <= 390 && source.height >= 44, JSON.stringify(source));
    await shot("real-memory-file-390.png");
    await evaluate("history.back()");
    await until("!!document.querySelector('.mem-tree') && !document.querySelector('.mem-file')", "browser Back closes the memory file");
    check("browser Back from a memory file returns to the file list", await evaluate("!!document.querySelector('.phone-back') && !document.querySelector('.mem-file')"));
  } else {
    check("memory fixture has a file to open", false, await evaluate("document.querySelector('.mem')?.innerText"));
  }

  await viewport(1440, 900);
  await evaluate("document.querySelector('.phone-back')?.click()");
  await evaluate("[...document.querySelectorAll('.nav-item')].find((b) => b.textContent.includes('Conversations')).click(); document.querySelector('.conv-row').click()");
  await until("!document.querySelector('.shell').dataset.phone && !!document.querySelector('textarea')", "desktop layout at 1440");
  await shot("real-conversation-1440.png");

  check("API refuses a request without credentials", await evaluate("fetch('/v1/info', { credentials: 'omit' }).then((r) => r.status === 401)"));
  await evaluate("fetch('/logout', { method: 'POST', credentials: 'same-origin' })");
  check("signed out: API answers 401", await evaluate("fetch('/v1/info').then((r) => r.status === 401)"));
  check("no page exceptions", exceptions.length === 0, exceptions.join(" | ").slice(0, 300));
} catch (err) {
  check("smoke run", false, err.stack ?? String(err));
} finally {
  socket?.close();
  chrome?.kill();
  try { spawnSync(args.stead, ["stop", "--home", steadRoot], { env, timeout: 15_000 }); } catch {}
  daemon?.kill();
  await sleep(300);
  rmSync(root, { recursive: true, force: true, maxRetries: 3 });
}
const failed = checks.filter((c) => !c.pass);
console.log(failed.length ? `FAILED ${failed.length}/${checks.length}` : `ALL ${checks.length} PASS; shots in ${out}`);
process.exit(failed.length ? 1 : 0);
