import test from "node:test";
import assert from "node:assert/strict";
import { mkdtemp, rm, chmod, readFile, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { anthropicProvider } from "@earendil-works/pi-ai/providers/anthropic";
import { withAuthFile, oauthKey } from "../auth.mjs";
import { login, parseLoginArgs } from "../login.mjs";
// Actual pinned Pi Anthropic PKCE flow; only the token endpoint is faked. Loopback callback is real.
const TOKEN_URL = "https://platform.claude.com/v1/oauth/token";
const access = "sk-ant-oat01-SYNTHETIC_LOGIN_ACCESS";
const refresh = "sk-ant-ort01-SYNTHETIC_LOGIN_REFRESH";
const codex = { type: "oauth", access: "FAKE_CODEX", refresh: "FAKE_CODEX_REFRESH", accountId: "fake-account", expires: Date.now() + 3_600_000 };
const toAuth = { async toAuth(c) { return { apiKey: c.access }; } };
async function fixture(t) {
  const dir = await mkdtemp(join(tmpdir(), "stead-login-"));
  await chmod(dir, 0o700);
  t.after(() => rm(dir, { recursive: true, force: true }));
  return join(dir, "providers.json");
}
const original = globalThis.fetch;
async function withTokenEndpoint(response, run) {
  const calls = [];
  globalThis.fetch = async (url, init) => {
    if (String(url) !== TOKEN_URL) return original(url, init);
    calls.push(JSON.parse(init.body));
    return response();
  };
  try { return await run(calls); } finally { globalThis.fetch = original; }
}
const tokens = () => Response.json({ access_token: access, refresh_token: refresh, expires_in: 3600 });
// Drives login like the owner: waits for the printed URL, then answers the stdin prompt.
function owner(answer) {
  const lines = [];
  let shown;
  const url = new Promise((resolve) => { shown = resolve; });
  return {
    lines,
    options: {
      provider: "anthropic", notify: (text) => lines.push(text),
      show: (text) => { lines.push(text); shown(new URL(text.split("\n").at(-1))); },
      readLine: async (signal) => answer(await url, signal),
    },
  };
}

test("legacy Codex-only file keeps working and providers are stored side by side", async (t) => {
  const path = await fixture(t);
  await writeFile(path, JSON.stringify({ version: 1, codex }) + "\n", { mode: 0o600 });
  assert.equal(await oauthKey(path, "codex", toAuth), "FAKE_CODEX");
  assert.equal(await oauthKey(path, "anthropic", toAuth), undefined);
  await withAuthFile(path, (_, save) => save({ type: "oauth", access, refresh, expires: Date.now() + 3_600_000 }), { provider: "anthropic" });
  await withAuthFile(path, (_, save) => save({ ...codex, access: "FAKE_CODEX_2" }));
  const saved = JSON.parse(await readFile(path, "utf8"));
  assert.deepEqual(Object.keys(saved), ["version", "codex", "anthropic"]);
  assert.equal(saved.codex.access, "FAKE_CODEX_2");
  assert.equal(await oauthKey(path, "anthropic", toAuth), access);
});

test("unknown providers, malformed credentials and paid-key-looking Anthropic tokens are rejected", async (t) => {
  const path = await fixture(t);
  const anthropic = { type: "oauth", access, refresh, expires: 1 };
  for (const data of [{ version: 1, other: codex }, { version: 2, codex }, { version: 1, anthropic: { ...anthropic, access: "sk-ant-api03-X" } },
    { version: 1, anthropic: { ...anthropic, refresh: "" } }, { version: 1, codex: { ...codex, accountId: undefined } }]) {
    await writeFile(path, JSON.stringify(data), { mode: 0o600 });
    await assert.rejects(oauthKey(path, "anthropic", toAuth), { code: "auth_storage" });
  }
  await assert.rejects(withAuthFile(path, async () => {}, { provider: "kimi" }), { code: "invalid_config" });
});

test("Anthropic login accepts a pasted redirect URL and saves only to the protected file", async (t) => {
  const path = await fixture(t);
  await writeFile(path, JSON.stringify({ version: 1, codex }) + "\n", { mode: 0o600 });
  const run = owner((url) => `${url.searchParams.get("redirect_uri")}?code=PASTED&state=${url.searchParams.get("state")}`);
  await withTokenEndpoint(tokens, async (calls) => {
    await login(path, anthropicProvider().auth.oauth, run.options);
    assert.equal(calls.length, 1);
    assert.equal(calls[0].grant_type, "authorization_code");
    assert.equal(calls[0].code, "PASTED");
    assert.match(calls[0].redirect_uri, /^http:\/\/localhost:\d+\/callback$/);
  });
  const saved = JSON.parse(await readFile(path, "utf8"));
  assert.equal(saved.codex.access, "FAKE_CODEX");
  assert.equal(saved.anthropic.access, access);
  assert.equal(saved.anthropic.refresh, refresh);
  const output = run.lines.join("\n");
  assert.match(output, /https:\/\/claude\.ai\/oauth\/authorize\?/);
  assert.ok(!output.includes(access) && !output.includes(refresh));
});

test("Anthropic browser callback completes login and abandons the stdin prompt", async (t) => {
  const path = await fixture(t);
  let promptSignal;
  const run = owner(async (url, signal) => {
    promptSignal = signal;
    const callback = new URL(url.searchParams.get("redirect_uri"));
    callback.hostname = "127.0.0.1";
    callback.search = new URLSearchParams({ code: "CALLBACK", state: url.searchParams.get("state") });
    const response = await original(callback);
    assert.equal(response.status, 200);
    await new Promise((resolve) => signal.addEventListener("abort", resolve, { once: true }));
    throw new Error("prompt abandoned");
  });
  await withTokenEndpoint(tokens, async (calls) => {
    await login(path, anthropicProvider().auth.oauth, run.options);
    assert.equal(calls[0].code, "CALLBACK");
  });
  assert.equal(promptSignal.aborted, true);
  assert.equal(JSON.parse(await readFile(path, "utf8")).anthropic.access, access);
});

test("Anthropic login failure, state mismatch, cancel and timeout are safe and save nothing", async (t) => {
  const path = await fixture(t);
  const state = (url) => url.searchParams.get("state");
  const cases = [
    [() => new Response(`{"error":"${access}"}`, { status: 400 }), (url) => `CODE#${state(url)}`, {}, "login_failed"],
    [tokens, () => "CODE#wrong-state", {}, "login_failed"],
    [() => Response.json({ access_token: "sk-ant-api03-X", refresh_token: refresh, expires_in: 3600 }), (url) => `CODE#${state(url)}`, {}, "login_failed"],
    [tokens, (_url, signal) => new Promise((_, reject) => signal.addEventListener("abort", reject)), { timeoutMs: 100 }, "login_timeout"],
  ];
  for (const [response, answer, extra, code] of cases) {
    const run = owner(answer);
    await withTokenEndpoint(response, async () => {
      let error;
      try { await login(path, anthropicProvider().auth.oauth, { ...run.options, ...extra }); } catch (e) { error = e; }
      assert.equal(error?.code, code);
      assert.ok(!error.message.includes(access));
    });
    await assert.rejects(readFile(path), { code: "ENOENT" });
  }
  const controller = new AbortController();
  const run = owner(() => { controller.abort(); return new Promise(() => {}); });
  await assert.rejects(login(path, anthropicProvider().auth.oauth, { ...run.options, signal: controller.signal }), { code: "auth_cancelled" });
  await assert.rejects(readFile(path), { code: "ENOENT" });
});

test("login arguments keep Codex as default and accept only codex or anthropic", () => {
  assert.deepEqual(parseLoginArgs(["--auth-file", "/x/a.json"]), { provider: "codex", authFile: "/x/a.json" });
  assert.deepEqual(parseLoginArgs(["--provider", "anthropic", "--auth-file", "/x/a.json"]), { provider: "anthropic", authFile: "/x/a.json" });
  for (const args of [[], ["--provider", "kimi", "--auth-file", "/x"], ["--auth-file", "relative"], ["--provider", "anthropic"]]) {
    assert.throws(() => parseLoginArgs(args), { code: "invalid_config" });
  }
});

test("stdin prompt returns one pasted line and releases stdin when the callback wins", async () => {
  const moduleURL = new URL("../login.mjs", import.meta.url).href;
  const source = `import {readStdinLine} from ${JSON.stringify(moduleURL)};
    process.stdout.write(await readStdinLine() + "\\n");
    const c = new AbortController(); setTimeout(() => c.abort(), 50);
    await readStdinLine(c.signal).catch((e) => process.stdout.write(e.code + "\\n"));`;
  const child = spawn(process.execPath, ["--input-type=module", "-e", source], { stdio: ["pipe", "pipe", "inherit"] });
  let output = "";
  child.stdout.on("data", (chunk) => { output += chunk; });
  child.stdin.write("https://localhost/callback?code=X&state=Y\n");
  const [code] = await once(child, "close");
  child.stdin.destroy();
  assert.equal(code, 0);
  assert.equal(output, "https://localhost/callback?code=X&state=Y\nauth_cancelled\n");
});
