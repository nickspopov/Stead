import { pathToFileURL } from "node:url";
import { isAbsolute } from "node:path";
import { createInterface } from "node:readline";
import { spawn } from "node:child_process";
import { openaiCodexProvider } from "@earendil-works/pi-ai/providers/openai-codex";
import { anthropicProvider } from "@earendil-works/pi-ai/providers/anthropic";
import { providerLabel, validCredential, withAuthFile } from "./auth.mjs";
import { BridgeError, publicError } from "./core.mjs";
export const ANTHROPIC_LOGIN_TIMEOUT_MS = 10 * 60_000;
const writer = (stream) => (text) => stream.write(text + "\n");
const loginExists = () => new BridgeError("login_exists", "A login is already stored; nothing was replaced");
const unexpected = () => new BridgeError("login_failed", "Unexpected OAuth interaction; login stopped");
// One pasted line from the owner; the prompt is abandoned when the browser callback wins.
export function readStdinLine(signal) {
  return new Promise((resolve, reject) => {
    const lines = createInterface({ input: process.stdin, terminal: false });
    const finish = () => { signal?.removeEventListener("abort", abort); lines.close(); };
    const abort = () => { finish(); reject(new BridgeError("auth_cancelled", "Auth operation cancelled")); };
    lines.once("line", (line) => { finish(); resolve(line); });
    signal?.addEventListener("abort", abort, { once: true });
    if (signal?.aborted) abort();
  });
}
// visit(uri, code) gets the address to open and, for Codex, the short code to enter there.
function codexInteraction(visit) {
  return {
    async prompt(prompt) {
      if (prompt.type !== "select" || !prompt.options.some((o) => o.id === "device_code")) throw unexpected();
      return "device_code";
    },
    notify(event) {
      if (event.type === "device_code") {
        const uri = new URL(event.verificationUri);
        if (uri.protocol !== "https:" || uri.hostname !== "auth.openai.com" || typeof event.userCode !== "string") {
          throw new BridgeError("login_failed", "Unexpected OAuth verification URL");
        }
        visit(uri, event.userCode);
      }
    },
  };
}
function anthropicInteraction(notify, visit, readLine, signal) {
  return {
    async prompt(prompt) {
      if (prompt.type === "select" && prompt.options.some((o) => o.id === "browser")) return "browser";
      if (prompt.type === "manual_code") {
        notify("Waiting for the browser sign-in. If the browser cannot reach this machine, paste the final redirect URL or code here and press Enter.");
        // Pi ends the prompt only for the callback; without a callback server the login's own end must reach it.
        return readLine(AbortSignal.any([prompt.signal, signal]));
      }
      throw unexpected();
    },
    notify(event) {
      if (event.type === "auth_url") {
        const uri = new URL(event.url);
        if (uri.protocol !== "https:" || uri.hostname !== "claude.ai" || uri.pathname !== "/oauth/authorize") {
          throw new BridgeError("login_failed", "Unexpected OAuth authorization URL");
        }
        visit(uri);
      } else if (event.type === "progress" && typeof event.message === "string") notify(event.message);
    },
  };
}
export async function login(authFile, oauth, { provider = "codex", notify = writer(process.stderr),
  show = writer(process.stdout), readLine = readStdinLine, signal = new AbortController().signal,
  timeoutMs = provider === "anthropic" ? ANTHROPIC_LOGIN_TIMEOUT_MS : undefined, replace = true, saving = () => {},
  visit = (uri, code) => code === undefined ? show(`Open this URL in a browser and sign in to Claude:\n${uri.href}`)
    : notify(`Open ${uri.href} and enter code: ${code}`) } = {}) {
  const label = providerLabel(provider);
  if (!authFile) throw new BridgeError("invalid_config", "Explicit --auth-file /absolute/private/auth.json required");
  // Check storage first; the interactive flow itself runs without holding the auth lock.
  const refuse = (current) => { if (current && !replace) throw loginExists(); };
  await withAuthFile(authFile, async (current) => refuse(current), { signal, provider });
  const timeout = timeoutMs === undefined ? undefined : AbortSignal.timeout(timeoutMs);
  const loginSignal = timeout ? AbortSignal.any([signal, timeout]) : signal;
  let credential;
  try {
    credential = await oauth.login({ signal: loginSignal, ...(provider === "anthropic"
      ? anthropicInteraction(notify, visit, readLine, loginSignal) : codexInteraction(visit)) }, { agentName: "stead" });
  } catch (error) {
    if (signal.aborted) throw new BridgeError("auth_cancelled", "Auth operation cancelled");
    if (timeout?.aborted) throw new BridgeError("login_timeout", `${label} login timed out; no credential was saved`);
    if (error instanceof BridgeError) throw error;
    throw new BridgeError("login_failed", `${label} login failed; no credential was saved`);
  }
  if (!validCredential(credential, provider)) throw new BridgeError("login_failed", `${label} login returned an incomplete credential; nothing was saved`);
  saving();
  // Without replace, a login that another program stored meanwhile stays.
  await withAuthFile(authFile, (current, save) => { refuse(current); return save(credential); }, { signal, provider });
  notify(`${label} login saved to the explicit protected auth file.`);
}
function openBrowser(address) {
  return new Promise((resolve, reject) => {
    if (process.platform !== "darwin") return reject(new Error("no browser"));
    const child = spawn("/usr/bin/open", [address], { stdio: "ignore" });
    child.once("error", reject);
    child.once("exit", (code) => code === 0 ? resolve() : reject(new Error("no browser")));
  });
}
const REASONS = { auth_cancelled: "cancelled", login_timeout: "timeout", login_exists: "exists", auth_lock_busy: "busy", auth_lock: "storage", auth_storage: "storage" };
// The login as events for the host: waiting (code: what the owner enters in the browser), saving, then done or failed with
// a reason of REASONS, "browser" or "failed". It opens the browser itself: the one-time address is never an event.
// The input line "open" opens it again; the end of the input, also when the host dies, cancels.
export async function loginEvents(authFile, oauth, { provider, replace = false, input = process.stdin, emit, open = openBrowser,
  signal = new AbortController().signal, timeoutMs = ANTHROPIC_LOGIN_TIMEOUT_MS }) {
  const ended = new AbortController();
  let address;
  let noBrowser = false;
  const visitAddress = () => { open(address).catch(() => { noBrowser = true; ended.abort(); }); };
  const lines = createInterface({ input, terminal: false });
  lines.on("line", (line) => { if (line === "open" && address) visitAddress(); });
  lines.once("close", () => ended.abort());
  try {
    await login(authFile, oauth, {
      provider, replace, timeoutMs, signal: AbortSignal.any([signal, ended.signal]), notify: () => {},
      // The browser is on this computer, so its callback arrives and nobody pastes a code.
      readLine: (abandoned) => new Promise((_, reject) => {
        const stop = () => reject(unexpected());
        if (abandoned.aborted) stop(); else abandoned.addEventListener("abort", stop, { once: true });
      }),
      visit: (uri, code) => { address = uri.href; emit({ event: "waiting", ...(code === undefined ? {} : { code }) }); visitAddress(); },
      saving: () => emit({ event: "saving" }),
    });
    emit({ event: "done" });
    return true;
  } catch (error) {
    emit({ event: "failed", reason: noBrowser ? "browser" : REASONS[error?.code] ?? "failed" });
    return false;
  } finally { lines.close(); }
}
export function parseLoginArgs(args) {
  const events = args.includes("--events");
  const replace = args.includes("--replace");
  args = args.filter((arg) => arg !== "--events" && arg !== "--replace");
  let provider = "codex";
  if (args[0] === "--provider") { provider = args[1]; args = args.slice(2); }
  if (!["codex", "anthropic"].includes(provider) || args.length !== 2 || args[0] !== "--auth-file" || !isAbsolute(args[1]) || (replace && !events)) {
    throw new BridgeError("invalid_config", "Usage: node provider/login.mjs [--provider codex|anthropic] --auth-file /absolute/private/auth.json [--events [--replace]]");
  }
  return { provider, authFile: args[1], ...(events ? { events, replace } : {}) };
}
if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  const controller = new AbortController();
  process.once("SIGINT", () => controller.abort());
  process.once("SIGTERM", () => controller.abort());
  try {
    const { provider, authFile, events, replace } = parseLoginArgs(process.argv.slice(2));
    const oauth = (provider === "anthropic" ? anthropicProvider() : openaiCodexProvider()).auth.oauth;
    if (events) {
      process.stdout.on("error", () => controller.abort()); // the host is gone
      const emit = (event) => process.stdout.write(JSON.stringify(event) + "\n");
      if (!await loginEvents(authFile, oauth, { provider, replace, emit, signal: controller.signal })) process.exitCode = 1;
      process.stdin.destroy();
    } else await login(authFile, oauth, { provider, signal: controller.signal });
  } catch (error) {
    const safe = publicError(error);
    process.stderr.write(`${safe.code}: ${safe.message}\n`); process.exitCode = 1;
  }
}
