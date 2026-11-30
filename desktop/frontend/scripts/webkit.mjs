// WebKit engine for scripts/preview.mjs --engine webkit: compiles scripts/webkit-probe.swift with the system
// swiftc (cached in the temp dir by source hash) and drives it over JSON lines. macOS only; the WKWebView lives
// in an offscreen window of a process that never activates, so it takes no focus and shows nothing.

import { spawn } from "node:child_process";
import { createHash } from "node:crypto";
import { existsSync, mkdirSync, readFileSync, renameSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { createInterface } from "node:readline";
import { fileURLToPath } from "node:url";

const source = resolve(dirname(fileURLToPath(import.meta.url)), "webkit-probe.swift");

function compile() {
  const hash = createHash("sha256").update(readFileSync(source)).digest("hex").slice(0, 12);
  // WebKit keeps per-process caches in $TMPDIR/<executable name>, so the binary lives in a directory of its own.
  const bin = join(tmpdir(), `stead-webkit-probe-${hash}`, "webkit-probe");
  if (existsSync(bin)) return Promise.resolve(bin);
  mkdirSync(dirname(bin), { recursive: true });
  return new Promise((ok, fail) => {
    const p = spawn("swiftc", ["-O", source, "-o", `${bin}.part`], { stdio: ["ignore", process.stderr, process.stderr] });
    p.on("exit", (code) => (code === 0 ? (renameSync(`${bin}.part`, bin), ok(bin)) : fail(new Error(`swiftc exited ${code}`))));
  });
}

/** webkitEngine starts the WebKit host; the returned object has the same shape as the Chrome engine in preview.mjs. */
export async function webkitEngine() {
  const child = spawn(await compile(), [], { stdio: ["pipe", "pipe", "inherit"] });
  const exited = new Promise((ok) => child.on("exit", ok));
  let id = 0;
  let exception = "";
  const pending = new Map();
  const request = (op, params = {}) =>
    new Promise((ok, fail) => {
      pending.set(++id, { ok, fail });
      child.stdin.write(JSON.stringify({ id, op, ...params }) + "\n");
    });
  const evaluate = async (expression) => JSON.parse((await request("eval", { js: expression })).json);
  const viewport = async (width, height) => {
    await request("resize", { width, height });
    // WebKit applies the new size asynchronously; wait until the page sees it.
    for (let i = 0; i < 100 && (await evaluate(`window.innerWidth === ${width} && window.innerHeight === ${height}`)) !== true; i++) {
      await new Promise((r) => setTimeout(r, 20));
    }
  };
  createInterface({ input: child.stdout }).on("line", (line) => {
    const msg = JSON.parse(line);
    if (msg.id) {
      const { ok, fail } = pending.get(msg.id);
      pending.delete(msg.id);
      msg.error ? fail(new Error(msg.error)) : ok(msg);
    } else if (msg.event === "error") {
      console.error("[webkit]", msg.message);
    } else if (msg.event === "host") {
      const host = JSON.parse(msg.payload);
      if (host.op === "viewport") {
        viewport(host.width, host.height).then(() => evaluate(`window.__preview._hostDone(${host.id})`));
      } else if (host.op === "exception") {
        exception = host.message;
        console.error("[page exception]", exception);
      }
    }
  });
  child.on("exit", (code) => pending.forEach(({ fail }) => fail(new Error(`webkit-probe exited ${code}`))));
  return {
    evaluate,
    viewport,
    theme: (theme) => request("theme", { dark: theme === "dark" }),
    navigate: (url) => request("load", { url }),
    wheel: (x, y, dy) => request("wheel", { x, y, dy }),
    /** key sends one native AppKit key press (keyDown + keyUp) to the web view: a-z, Space, Enter, Backspace. */
    key: (key, { shift = false, meta = false } = {}) => request("key", { key, shift, meta }),
    screenshot: (file) => request("snapshot", { path: file }),
    exception: () => exception,
    clearException: () => (exception = ""),
    close: async () => {
      child.stdin.end();
      await exited;
    },
  };
}
