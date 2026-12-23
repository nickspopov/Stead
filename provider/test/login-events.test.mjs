import test from "node:test";
import assert from "node:assert/strict";
import { mkdtemp, rm, chmod, readFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { PassThrough } from "node:stream";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { fileURLToPath } from "node:url";
import { anthropicProvider } from "@earendil-works/pi-ai/providers/anthropic";
import { withAuthFile } from "../auth.mjs";
import { loginEvents, parseLoginArgs } from "../login.mjs";
// Pi's own Anthropic flow with a fake token endpoint, a fake browser and a real loopback callback.
const TOKEN_URL = "https://platform.claude.com/v1/oauth/token";
const access = "sk-ant-oat01-SYNTHETIC_EVENTS_ACCESS";
const refresh = "sk-ant-ort01-SYNTHETIC_EVENTS_REFRESH";
const older = { type: "oauth", access: "sk-ant-oat01-SYNTHETIC_OLDER", refresh, expires: 1 };
const codex = { type: "oauth", access: "FAKE_CODEX", refresh: "FAKE_REFRESH", accountId: "fake-account", expires: Date.now() + 3_600_000 };
const claude = anthropicProvider().auth.oauth;
const original = globalThis.fetch;
globalThis.fetch = async (url, init) => String(url) === TOKEN_URL
  ? Response.json({ access_token: access, refresh_token: refresh, expires_in: 3600 }) : original(url, init);

async function fixture(t, stored) {
  const dir = await mkdtemp(join(tmpdir(), "stead-events-"));
  await chmod(dir, 0o700);
  t.after(() => rm(dir, { recursive: true, force: true }));
  const path = join(dir, "providers.json");
  if (stored) await withAuthFile(path, (_, save) => save(stored), { provider: "anthropic" });
  return path;
}
/** browser signs in at once: it follows the address to the loopback callback. */
const browser = async (address) => {
  const url = new URL(address);
  const callback = new URL(url.searchParams.get("redirect_uri"));
  callback.hostname = "127.0.0.1";
  callback.search = new URLSearchParams({ code: "CALLBACK", state: url.searchParams.get("state") });
  await original(callback);
};
async function run(path, options = {}, oauth = claude) {
  const events = [];
  const input = options.input ?? new PassThrough();
  const ok = await loginEvents(path, oauth, { provider: "anthropic", emit: (e) => events.push(e), open: browser, ...options, input });
  return { ok, events };
}
const stored = async (path) => JSON.parse(await readFile(path, "utf8")).anthropic?.access;

test("a login reports only its stages; neither the address nor a token is an event", async (t) => {
  const path = await fixture(t);
  const opened = [];
  const { ok, events } = await run(path, { open: async (address) => { opened.push(address); await browser(address); } });
  assert.equal(ok, true);
  assert.deepEqual(events, [{ event: "waiting" }, { event: "saving" }, { event: "done" }]);
  assert.equal(opened.length, 1);
  assert.match(opened[0], /^https:\/\/claude\.ai\/oauth\/authorize\?/);
  assert.equal(await stored(path), access);
});

test("a stored login is replaced only when asked, also when it appears during the login", async (t) => {
  const path = await fixture(t, older);
  let opened = 0;
  assert.deepEqual((await run(path, { open: async () => { opened++; } })).events, [{ event: "failed", reason: "exists" }]);
  assert.equal(opened, 0);
  assert.equal(await stored(path), older.access);

  const race = await fixture(t);
  const { events } = await run(race, { open: async (address) => {
    await withAuthFile(race, (_, save) => save(older), { provider: "anthropic" });
    await browser(address);
  } });
  assert.deepEqual(events.at(-1), { event: "failed", reason: "exists" });
  assert.equal(await stored(race), older.access);

  assert.equal((await run(path, { replace: true })).ok, true);
  assert.equal(await stored(path), access);
});

test("ChatGPT shows its short code; open opens the page again", async (t) => {
  const path = await fixture(t);
  const input = new PassThrough();
  const opened = [];
  const { promise: signedIn, resolve: finish } = Promise.withResolvers();
  const oauth = { login: (interaction) => {
    interaction.notify({ type: "device_code", verificationUri: "https://auth.openai.com/codex/device", userCode: "ABCD-1234" });
    return signedIn;
  } };
  const { events } = await run(path, { provider: "codex", input, open: async (address) => {
    opened.push(address);
    if (opened.length === 1) input.write("open\n"); else finish(codex);
  } }, oauth);
  assert.deepEqual(events, [{ event: "waiting", code: "ABCD-1234" }, { event: "saving" }, { event: "done" }]);
  assert.deepEqual(opened, Array(2).fill("https://auth.openai.com/codex/device"));
});

test("the end of the input, a cancel, the time limit, a missing browser and bad storage end it with their reason and save nothing", async (t) => {
  const path = await fixture(t);
  const input = new PassThrough();
  const cases = [
    [{ input, open: async () => input.end() }, "cancelled"],
    [{ signal: AbortSignal.abort() }, "cancelled"],
    [{ open: async () => {}, timeoutMs: 50 }, "timeout"],
    [{ open: async () => { throw new Error("no browser"); } }, "browser"],
  ];
  for (const [options, reason] of cases) {
    const { ok, events } = await run(path, options);
    assert.equal(ok, false);
    assert.deepEqual(events.at(-1), { event: "failed", reason });
  }
  // Pi's flow without a callback server waits for the prompt alone, whose signal it aborts only afterwards.
  const deaf = { login: (interaction) => {
    interaction.notify({ type: "auth_url", url: "https://claude.ai/oauth/authorize?state=x" });
    return interaction.prompt({ type: "manual_code", signal: new AbortController().signal });
  } };
  const ending = new PassThrough();
  const alive = setInterval(() => {}, 1000); // the timers of a login do not hold the process, its input does
  t.after(() => clearInterval(alive));
  assert.deepEqual((await run(path, { open: async () => {}, timeoutMs: 50 }, deaf)).events.at(-1), { event: "failed", reason: "timeout" });
  assert.deepEqual((await run(path, { input: ending, open: async () => ending.end() }, deaf)).events.at(-1), { event: "failed", reason: "cancelled" });
  assert.deepEqual((await run(path, {}, { login: async () => { throw new Error(access); } })).events, [{ event: "failed", reason: "failed" }]);
  await assert.rejects(readFile(path), { code: "ENOENT" });
  await chmod(join(path, ".."), 0o755);
  assert.deepEqual((await run(path)).events, [{ event: "failed", reason: "storage" }]);
});

test("the program prints only events and ends with its outcome", async (t) => {
  const path = await fixture(t, older);
  // A stored login ends it before any browser or network; so does a host that is gone (the end of the input).
  for (const [hostGone, reason] of [[false, "exists"], [true, "cancelled"]]) {
    const child = spawn(process.execPath, [fileURLToPath(new URL("../login.mjs", import.meta.url)),
      "--provider", "anthropic", "--auth-file", path, "--events"], { stdio: ["pipe", "pipe", "pipe"], timeout: 20_000 });
    let output = "";
    for (const stream of [child.stdout, child.stderr]) stream.on("data", (chunk) => { output += chunk; });
    if (hostGone) child.stdin.end();
    const [status] = await once(child, "close");
    assert.deepEqual([status, output], [1, `{"event":"failed","reason":"${reason}"}\n`]);
  }
});

test("--replace belongs to --events", () => {
  assert.deepEqual(parseLoginArgs(["--provider", "anthropic", "--auth-file", "/x/a.json", "--events", "--replace"]),
    { provider: "anthropic", authFile: "/x/a.json", events: true, replace: true });
  assert.throws(() => parseLoginArgs(["--auth-file", "/x/a.json", "--replace"]), { code: "invalid_config" });
});
