import { pathToFileURL } from "node:url";
import { isAbsolute } from "node:path";
import { createInterface } from "node:readline";
import { openaiCodexProvider } from "@earendil-works/pi-ai/providers/openai-codex";
import { anthropicProvider } from "@earendil-works/pi-ai/providers/anthropic";
import { providerLabel, validCredential, withAuthFile } from "./auth.mjs";
import { BridgeError, publicError } from "./core.mjs";
export const ANTHROPIC_LOGIN_TIMEOUT_MS = 10 * 60_000;
const writer = (stream) => (text) => stream.write(text + "\n");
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
function codexInteraction(notify) {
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
        notify(`Open ${uri.href} and enter code: ${event.userCode}`);
      }
    },
  };
}
function anthropicInteraction(notify, show, readLine) {
  return {
    async prompt(prompt) {
      if (prompt.type === "select" && prompt.options.some((o) => o.id === "browser")) return "browser";
      if (prompt.type === "manual_code") {
        notify("Waiting for the browser sign-in. If the browser cannot reach this machine, paste the final redirect URL or code here and press Enter.");
        return readLine(prompt.signal);
      }
      throw unexpected();
    },
    notify(event) {
      if (event.type === "auth_url") {
        const uri = new URL(event.url);
        if (uri.protocol !== "https:" || uri.hostname !== "claude.ai" || uri.pathname !== "/oauth/authorize") {
          throw new BridgeError("login_failed", "Unexpected OAuth authorization URL");
        }
        show(`Open this URL in a browser and sign in to Claude:\n${uri.href}`);
      } else if (event.type === "progress" && typeof event.message === "string") notify(event.message);
    },
  };
}
export async function login(authFile, oauth, { provider = "codex", notify = writer(process.stderr),
  show = writer(process.stdout), readLine = readStdinLine, signal = new AbortController().signal,
  timeoutMs = ANTHROPIC_LOGIN_TIMEOUT_MS } = {}) {
  const label = providerLabel(provider);
  if (!authFile) throw new BridgeError("invalid_config", "Explicit --auth-file /absolute/private/auth.json required");
  // Check storage first; the interactive flow itself runs without holding the auth lock.
  await withAuthFile(authFile, async () => {}, { signal, provider });
  const timeout = provider === "anthropic" ? AbortSignal.timeout(timeoutMs) : undefined;
  const loginSignal = timeout ? AbortSignal.any([signal, timeout]) : signal;
  let credential;
  try {
    credential = await oauth.login({ signal: loginSignal, ...(provider === "anthropic"
      ? anthropicInteraction(notify, show, readLine) : codexInteraction(notify)) }, { agentName: "stead" });
  } catch (error) {
    if (signal.aborted) throw new BridgeError("auth_cancelled", "Auth operation cancelled");
    if (timeout?.aborted) throw new BridgeError("login_timeout", `${label} login timed out; no credential was saved`);
    if (error instanceof BridgeError) throw error;
    throw new BridgeError("login_failed", `${label} login failed; no credential was saved`);
  }
  if (!validCredential(credential, provider)) throw new BridgeError("login_failed", `${label} login returned an incomplete credential; nothing was saved`);
  await withAuthFile(authFile, (_current, save) => save(credential), { signal, provider });
  notify(`${label} login saved to the explicit protected auth file.`);
}
export function parseLoginArgs(args) {
  let provider = "codex";
  if (args[0] === "--provider") { provider = args[1]; args = args.slice(2); }
  if (!["codex", "anthropic"].includes(provider) || args.length !== 2 || args[0] !== "--auth-file" || !isAbsolute(args[1])) {
    throw new BridgeError("invalid_config", "Usage: node provider/login.mjs [--provider codex|anthropic] --auth-file /absolute/private/auth.json");
  }
  return { provider, authFile: args[1] };
}
if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  const controller = new AbortController();
  process.once("SIGINT", () => controller.abort());
  process.once("SIGTERM", () => controller.abort());
  try {
    const { provider, authFile } = parseLoginArgs(process.argv.slice(2));
    const oauth = (provider === "anthropic" ? anthropicProvider() : openaiCodexProvider()).auth.oauth;
    await login(authFile, oauth, { provider, signal: controller.signal });
  } catch (error) {
    const safe = publicError(error);
    process.stderr.write(`${safe.code}: ${safe.message}\n`); process.exitCode = 1;
  }
}
