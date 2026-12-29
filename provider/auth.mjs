import { constants } from "node:fs";
import { open, rename, unlink, lstat } from "node:fs/promises";
import { spawn } from "node:child_process";
import { fileURLToPath } from "node:url";
import { dirname, isAbsolute } from "node:path";
import { randomUUID } from "node:crypto";
import { BridgeError } from "./core.mjs";
export const AUTH_LOCK_TIMEOUT_MS = 30_000;
const fail = () => { throw new BridgeError("auth_storage", "Auth storage must be an explicit private path (directory 0700, file and lock 0600, current owner)"); };
const cancelled = () => new BridgeError("auth_cancelled", "Auth operation cancelled");
const checkSignal = (signal) => { if (signal?.aborted) throw cancelled(); };
const signInCommand = (provider) => `In a terminal on the computer that runs Stead, run: stead auth login --provider ${provider}` +
  " (if the command is not found: ~/.local/bin/stead). Then try again.";
const ACCOUNTS = { codex: "ChatGPT", anthropic: "Claude" };
export const signInNeeded = (provider) => new BridgeError("auth_required", `Not signed in to ${ACCOUNTS[provider]}. ${signInCommand(provider)}`);
const PROVIDERS = { codex: "Codex", anthropic: "Anthropic" };
export const providerLabel = (provider) => {
  if (!Object.hasOwn(PROVIDERS, provider)) throw new BridgeError("invalid_config", "Auth provider must be codex or anthropic");
  return PROVIDERS[provider];
};
export function validCredential(c, provider = "codex") {
  return c?.type === "oauth" && typeof c.access === "string" && c.access.length > 0 &&
    typeof c.refresh === "string" && c.refresh.length > 0 && Number.isFinite(c.expires) &&
    (provider !== "codex" || (typeof c.accountId === "string" && c.accountId.length > 0)) &&
    // Pi selects its subscription (Bearer) transport only for this token family.
    (provider !== "anthropic" || /^sk-ant-oat\S+$/.test(c.access));
}
function validStore(data) {
  return data?.version === 1 && Object.keys(data).every((key) => key === "version" ||
    (Object.hasOwn(PROVIDERS, key) && validCredential(data[key], key)));
}
async function checkParent(path) {
  if (!path || !isAbsolute(path)) fail();
  const st = await lstat(dirname(path));
  if (!st.isDirectory() || st.isSymbolicLink() || st.uid !== process.getuid() || (st.mode & 0o777) !== 0o700) fail();
}
async function readStore(path) {
  let file;
  try {
    file = await open(path, constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK);
    const st = await file.stat();
    if (!st.isFile() || st.uid !== process.getuid() || (st.mode & 0o777) !== 0o600 || st.size > 64 * 1024) fail();
    const data = JSON.parse(await file.readFile("utf8"));
    if (!validStore(data)) fail();
    return data;
  } catch (error) {
    if (error.code === "ENOENT") return { version: 1 };
    fail();
  } finally { await file?.close(); }
}
// readCredential reads a stored login without the lock, so it never holds up a run: writers replace
// the file in one step. It cannot save. Undefined when nothing is stored.
export async function readCredential(path, provider) {
  providerLabel(provider);
  if (path && isAbsolute(path) && await lstat(path).then(() => false, (error) => error.code === "ENOENT")) return undefined;
  await checkParent(path);
  return (await readStore(path))[provider];
}
async function writeStore(path, data) {
  if (!validStore(data)) fail();
  const temp = `${path}.${randomUUID()}.tmp`;
  let file;
  try {
    file = await open(temp, "wx", 0o600);
    await file.writeFile(JSON.stringify(data) + "\n");
    await file.sync(); await file.close(); file = undefined;
    await rename(temp, path);
    const dir = await open(dirname(path), "r");
    try { await dir.sync(); } finally { await dir.close(); }
  } finally {
    await file?.close();
    await unlink(temp).catch((e) => { if (e.code !== "ENOENT") throw e; });
  }
}
async function acquireLock(path, signal, lockTimeoutMs) {
  checkSignal(signal);
  if (!Number.isSafeInteger(lockTimeoutMs) || lockTimeoutMs < 0 || lockTimeoutMs > AUTH_LOCK_TIMEOUT_MS) {
    throw new BridgeError("invalid_config", "Invalid auth lock wait bound");
  }
  const file = await open(`${path}.lock`, constants.O_CREAT | constants.O_RDWR | constants.O_NOFOLLOW | constants.O_NONBLOCK, 0o600);
  let helper;
  let closed;
  try {
    const st = await file.stat();
    if (!st.isFile() || st.uid !== process.getuid() || (st.mode & 0o777) !== 0o600) fail();
    checkSignal(signal);
    helper = spawn(process.env.STEAD_AUTH_LOCK_PYTHON || "python3",
      ["-I", fileURLToPath(new URL("auth-lock.py", import.meta.url)), String(lockTimeoutMs)],
      { stdio: ["pipe", "pipe", "ignore", file.fd], env: { PATH: process.env.PATH || "/usr/bin:/bin" } });
    helper.stdin.on("error", () => {});
    let startupError;
    helper.once("error", () => { startupError = true; });
    closed = new Promise((resolve) => helper.once("close", (code) => resolve(code)));
    let cleanup;
    try { await new Promise((resolve, reject) => {
      let response = "";
      const abort = () => reject(cancelled());
      const data = (chunk) => {
        response += chunk.toString();
        if (response === "ready\n") resolve();
        else if (!"ready\n".startsWith(response)) reject(new BridgeError("auth_lock", "Auth lock helper protocol failed"));
      };
      signal?.addEventListener("abort", abort, { once: true });
      helper.stdout.on("data", data);
      closed.then((code) => reject(new BridgeError(!startupError && code === 2 ? "auth_lock_busy" : "auth_lock",
        !startupError && code === 2 ? "Auth lock wait timed out; another auth operation is running" : "Auth lock helper failed to start or acquire lock")));
      if (signal?.aborted) abort();
      cleanup = () => { signal?.removeEventListener("abort", abort); helper.stdout.off("data", data); };
    }); } finally { cleanup?.(); }
    checkSignal(signal);
    return async () => { helper.stdin.end(); await closed; await file.close(); };
  } catch (error) {
    if (helper) { helper.stdin.end(); helper.kill("SIGTERM"); await closed; }
    await file.close();
    if (error instanceof BridgeError) throw error;
    throw new BridgeError("auth_lock", "Auth lock helper failed");
  }
}
export async function withAuthFile(path, operation, { signal, lockTimeoutMs = AUTH_LOCK_TIMEOUT_MS, provider = "codex" } = {}) {
  providerLabel(provider);
  let release;
  try {
    checkSignal(signal);
    await checkParent(path);
    release = await acquireLock(path, signal, lockTimeoutMs);
    checkSignal(signal);
    const store = await readStore(path);
    checkSignal(signal);
    return await operation(store[provider], (credential) => {
      checkSignal(signal);
      return writeStore(path, { ...store, [provider]: credential });
    });
  } catch (error) {
    if (error instanceof BridgeError) throw error;
    checkSignal(signal);
    fail();
  } finally { await release?.(); }
}

// pi-ai 1.10.0 discards the structured error. Accept only its exact HTTP 400
// wrapper and a complete JSON body, never an error description or stack fragment.
function isAnthropicInvalidGrant(error) {
  const url = "https://platform.claude.com/v1/oauth/token";
  const http = `HTTP request failed. status=400; url=${url}; body=`;
  const prefix = `Anthropic token refresh request failed. url=${url}; details=Error: ${http}`;
  if (!(error instanceof Error) || typeof error.message !== "string" || !error.message.startsWith(prefix)) return false;
  const parts = error.message.slice(prefix.length).split(`; stack=Error: ${http}`, 3);
  if (parts.length !== 2 || !parts[1].startsWith(`${parts[0]}\n    at postJson (`)) return false;
  try { return JSON.parse(parts[0])?.error === "invalid_grant"; }
  catch { return false; }
}

// Returns undefined when this provider has no stored login; one lock covers refresh, key and account.
export async function oauthAuth(path, provider, oauth, signal) {
  // Before the first login there is no file, and in a new home no directory either.
  if (path && isAbsolute(path) && await lstat(path).then(() => false, (error) => error.code === "ENOENT")) return undefined;
  return withAuthFile(path, async (credential, save) => {
    if (!credential) return undefined;
    if (credential.expires <= Date.now() + 60_000) {
      const failed = () => new BridgeError("auth_refresh", `The sign-in to ${ACCOUNTS[provider]} could not be renewed. Check the internet connection; if it works, sign in again. ${signInCommand(provider)}`);
      const revoked = () => new BridgeError("auth_refresh", `The ${ACCOUNTS[provider]} sign-in expired or was revoked. Sign in again. ${signInCommand(provider)}`);
      try { credential = await oauth.refresh(credential, signal); }
      catch (error) { checkSignal(signal); throw provider === "anthropic" && isAnthropicInvalidGrant(error) ? revoked() : failed(); }
      if (!validCredential(credential, provider)) throw failed();
      await save(credential);
    }
    return { apiKey: (await oauth.toAuth(credential)).apiKey, accountId: credential.accountId };
  }, { signal, provider });
}
export async function oauthKey(path, provider, oauth, signal) {
  return (await oauthAuth(path, provider, oauth, signal))?.apiKey;
}
export function parseAuthArgs(args) {
  if (args.length === 0) return process.env.STEAD_AUTH_FILE || undefined;
  if (args.length !== 2 || args[0] !== "--auth-file" || !isAbsolute(args[1])) {
    throw new BridgeError("invalid_config", "Usage: node provider/bridge.mjs [--auth-file /absolute/private/auth.json]");
  }
  return args[1];
}
