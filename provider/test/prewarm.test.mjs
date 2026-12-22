import test, { before, after } from "node:test";
import assert from "node:assert/strict";
import { mkdtemp, chmod, rm, readFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createInterface } from "node:readline";
import { PassThrough } from "node:stream";
import { cleanupSessionResources } from "@earendil-works/pi-ai/session-resources";
import { createAdapter, prewarmBinding } from "../pi.mjs";
import { withAuthFile } from "../auth.mjs";
import { complete, prewarm } from "../core.mjs";
import { serve } from "../bridge.mjs";

// Prewarm through the pinned pi serialization and auth, over an injected transport. Synthetic
// credentials only; global fetch and WebSocket fail the test if anything tries to leave the process.
// Proves request shape and fail-closed handling, never provider cache behaviour.
const conversation = "prewarm-wire";
const token = "sk-ant-oat01-SYNTHETIC_NOT_A_CREDENTIAL";
const login = (access, expires = Date.now() + 3_600_000) => ({ type: "oauth", access, refresh: "sk-ant-ort01-SYNTHETIC_REFRESH", expires });
let dir;
let anthropicAuth;
async function authFile(name, credential) {
  const path = join(dir, name);
  await withAuthFile(path, (_, save) => save(credential), { provider: "anthropic" });
  return path;
}
const saved = { fetch: globalThis.fetch, WebSocket: globalThis.WebSocket };
before(async () => {
  globalThis.fetch = () => assert.fail("unexpected network request");
  globalThis.WebSocket = class { constructor() { assert.fail("unexpected WebSocket"); } };
  dir = await mkdtemp(join(tmpdir(), "stead-prewarm-"));
  await chmod(dir, 0o700);
  anthropicAuth = await authFile("anthropic.json", login(token));
});
after(async () => {
  Object.assign(globalThis, saved);
  await rm(dir, { recursive: true, force: true });
});

const json = (body, status = 200) => new Response(JSON.stringify(body), { status, headers: { "content-type": "application/json" } });
const sse = (items, prefix = () => "") => new Response(items.map((item) => `${prefix(item)}data: ${JSON.stringify(item)}\n\n`).join(""),
  { headers: { "content-type": "text/event-stream" } });
const opusId = "claude-opus-5-5";
const opus56Id = "claude-opus-5-6";
const anthropicUsage = { input_tokens: 5, output_tokens: 0, cache_read_input_tokens: 9000, cache_creation_input_tokens: 40,
  cache_creation: { ephemeral_5m_input_tokens: 0, ephemeral_1h_input_tokens: 40 } };
const anthropicWarm = (change = {}) => json({ id: "msg_w", type: "message", role: "assistant", model: opusId, content: [],
  stop_reason: "max_tokens", stop_sequence: null, usage: anthropicUsage, ...change });
function anthropicTurnFor(model) {
  return sse([{ type: "message_start", message: { id: "msg_t", type: "message", role: "assistant", model,
    content: [], stop_reason: null, stop_sequence: null, usage: { input_tokens: 1, output_tokens: 0 } } },
  { type: "content_block_start", index: 0, content_block: { type: "text", text: "" } },
  { type: "content_block_delta", index: 0, delta: { type: "text_delta", text: "ok" } }, { type: "content_block_stop", index: 0 },
  { type: "message_delta", delta: { stop_reason: "end_turn", stop_sequence: null }, usage: { output_tokens: 1 } },
  { type: "message_stop" }], (item) => `event: ${item.type}\n`);
}
const anthropicTurn = () => anthropicTurnFor(opusId);
// One adapter per request and a cleared session mirror the bridge's one process per request.
async function send(method, request, reply, auth = { authFile: anthropicAuth, env: {} }) {
  const calls = [];
  const adapter = createAdapter({ ...auth,
    fetch: async (url, init) => {
      calls.push({ url: String(url), headers: new Headers(init.headers), redirect: init.redirect, body: JSON.parse(init.body) });
      return reply(calls.length);
    } });
  try { return { calls, result: await method(request, adapter) }; }
  catch (error) { error.calls = calls; throw error; }
  finally { cleanupSessionResources(conversation); }
}
async function refused(method, request, reply, code, name, auth) {
  let failure;
  try { await send(method, request, reply, auth); } catch (error) { failure = error; }
  assert.equal(failure?.code, code, `${name}: ${failure?.message}`);
  return failure.calls;
}
// A foreground request with history, a finished tool call and an image-free tool result.
const opus = { id: "w1", method: "complete", provider: "anthropic", model: opusId, system: "You are a synthetic resident.",
  conversation, cacheRetention: "long", thinking: "high", messages: [
    { role: "user", text: "first" },
    { role: "assistant", text: "Checking.", toolCallId: "call_1", toolName: "python_repl", arguments: JSON.stringify({ code: "print(1)" }) },
    { role: "tool", toolCallId: "call_1", toolName: "python_repl", text: "1" },
    { role: "assistant", text: "Done." },
    { role: "user", text: "second" }] };
const binding = prewarmBinding(token, conversation, opusId);
const warm = (request) => ({ ...request, method: "prewarm", prewarmBinding: prewarmBinding(token, request.conversation ?? conversation, request.model), prewarmDeadlineMs: Date.now() + 60_000 });
const headerList = (headers) => [...headers].filter(([name]) => name !== "content-length");

test("Opus prewarm sends the foreground request once, non-streaming with max_tokens 0, same headers, thread and 1h markers", async () => {
  for (const model of [opusId, opus56Id]) {
    const req = { ...opus, model };
    const ordinary = (await send(complete, req, () => anthropicTurnFor(model))).calls[0];
    const { calls, result } = await send(prewarm, warm(req), () => anthropicWarm({ model }));
    assert.equal(calls.length, 1, model);
    const [call] = calls;
    assert.deepEqual(result, { usage: { input: 5, output: 0, cacheRead: 9000, cacheWrite: 40, totalTokens: 9045 } }, model);
    assert.equal(call.redirect, "error", model);
    assert.equal(call.url, ordinary.url, model);
    assert.deepEqual(headerList(call.headers), headerList(ordinary.headers), model);
    assert.equal(call.body.max_tokens, 0, model);
    assert.equal(Object.hasOwn(call.body, "stream"), false, model);
    const { stream, max_tokens: _max, ...prefix } = ordinary.body;
    assert.equal(stream, true, model);
    const { max_tokens: _zero, ...warmPrefix } = call.body;
    assert.deepEqual(warmPrefix, prefix, model);
    assert.equal(call.body.model, model);
    // What the cache keys on: system, tools, history, thinking, effort and the session thread.
    assert.deepEqual(call.body.thread, { type: "create" }, model);
    assert.equal(call.body.thinking.type, "adaptive", model);
    assert.deepEqual(call.body.messages.at(-1), { role: "system", content: [], output_config: { effort: "high" } }, model);
    assert.deepEqual(call.body.tools.map((tool) => tool.name), ordinary.body.tools.map((tool) => tool.name), model);
    assert.ok(call.body.messages.some((m) => Array.isArray(m.content) && m.content.some((c) => c.type === "tool_use")), model);
    const ttl = { type: "ephemeral", ttl: "1h" };
    assert.equal(JSON.stringify(call.body).match(/"cache_control"/g).length, 4, model);
    assert.deepEqual(call.body.system.map((block) => block.cache_control), [ttl, ttl], model);
    assert.ok(!JSON.stringify(call.body).includes(conversation), model);
  }
});

test("Opus prewarm fails closed on content, tool use, another model, missing usage or output, 5m writes and redirects", async () => {
  const cases = {
    text: () => anthropicWarm({ content: [{ type: "text", text: "hi" }], stop_reason: "end_turn" }),
    "tool use": () => anthropicWarm({ content: [{ type: "tool_use", id: "t", name: "python_repl", input: { code: "1" } }], stop_reason: "tool_use" }),
    "other stop": () => anthropicWarm({ stop_reason: "end_turn" }),
    "served model": () => anthropicWarm({ model: "claude-sonnet-5-5" }),
    output: () => anthropicWarm({ usage: { ...anthropicUsage, output_tokens: 1 } }),
    "no usage": () => anthropicWarm({ usage: undefined }),
    "no cache read": () => anthropicWarm({ usage: { ...anthropicUsage, cache_read_input_tokens: undefined } }),
    "no cache write": () => anthropicWarm({ usage: { ...anthropicUsage, cache_creation_input_tokens: null } }),
    "5m write": () => anthropicWarm({ usage: { ...anthropicUsage, cache_creation: { ephemeral_5m_input_tokens: 40, ephemeral_1h_input_tokens: 0 } } }),
    "not json": () => new Response("ok", { status: 200 }),
    redirect: () => new Response(null, { status: 307, headers: { location: "https://example.invalid/" } }),
  };
  for (const [name, response] of Object.entries(cases)) {
    const calls = await refused(prewarm, warm(opus), response, "invalid_prewarm", name);
    assert.equal(calls.length, 1, name);
  }
});

test("Opus prewarm upstream errors pass through once: no retry, no thread resend, no completion", async () => {
  await refused(prewarm, warm(opus), () => anthropicWarm({ stop_reason: "refusal" }), "provider_refusal");
  const overloaded = () => json({ type: "error", error: { type: "overloaded_error", message: "Overloaded" } }, 529);
  const calls = await refused(prewarm, warm(opus), overloaded, "provider_failed");
  assert.equal(calls.length, 1);
  // pi resends a rejected thread request without the thread; a prewarm must not.
  const thread = () => json({ type: "error", error: { type: "invalid_request_error", message: "thread: Extra inputs are not permitted" } }, 400);
  let failure;
  try { await send(prewarm, warm(opus), thread); } catch (error) { failure = error; }
  assert.equal(failure.code, "provider_failed");
  assert.match(failure.upstream, /thread/);
  assert.equal(failure.calls.length, 1);
  // A refused redirect (redirect: "error") or network failure surfaces as a provider failure.
  assert.equal((await refused(prewarm, warm(opus), () => { throw new TypeError("fetch failed"); }, "provider_failed")).length, 1);
});

test("prewarm refuses other models and settings outside the foreground contract before any request", async () => {
  const cases = { dumpFile: { dumpFile: "/tmp/x.json" }, purpose: { purpose: "summary", toolsDisabled: true },
    toolsDisabled: { toolsDisabled: false }, maxOutputTokens: { maxOutputTokens: 1 }, short: { cacheRetention: "short" },
    none: { cacheRetention: "none" }, "default retention": { cacheRetention: undefined }, "no conversation": { conversation: undefined },
    // Codex rejects both generate and prompt_cache_options; it gets no prewarm and no ordinary completion instead.
    codex: { provider: "openai-codex", model: "gpt-6.3-astra" }, kimi: { provider: "kimi-coding", model: "k3" },
    "other Opus": { model: "claude-opus-5" }, "unlisted Opus": { model: "claude-opus-5-7" }, "budget thinking model": { model: "claude-haiku-4-5" } };
  for (const [name, fields] of Object.entries(cases)) {
    const calls = await refused(prewarm, warm({ ...opus, ...fields }), () => assert.fail(name), "unsupported_prewarm", name);
    assert.equal(calls.length, 0, name);
  }
  await refused(prewarm, { ...warm(opus), method: "complete" }, () => assert.fail("sent"), "invalid_request", "complete method");
  await refused(complete, warm(opus), () => assert.fail("sent"), "invalid_request", "complete with prewarm method");
});

test("Opus prewarm keeps the thinking the foreground request would send, with or without a level", async () => {
  for (const thinking of [undefined, "max"]) {
    const ordinary = (await send(complete, { ...opus, thinking }, anthropicTurn)).calls[0].body;
    const call = (await send(prewarm, warm({ ...opus, thinking }), () => anthropicWarm())).calls[0].body;
    assert.equal(call.thinking.type, "adaptive");
    const { stream: _s, max_tokens: _m, ...prefix } = ordinary;
    const { max_tokens: zero, ...warmPrefix } = call;
    assert.equal(zero, 0);
    assert.deepEqual(warmPrefix, prefix);
  }
});

test("bridge dispatches prewarm with a usage-only result and refuses unknown methods", { timeout: 10_000 }, async () => {
  const run = async (frames) => {
    const input = new PassThrough(); const output = new PassThrough();
    const rl = createInterface({ input: output, crlfDelay: Infinity });
    const lines = rl[Symbol.asyncIterator]();
    const adapter = createAdapter({ authFile: anthropicAuth, env: {}, fetch: async () => anthropicWarm() });
    const running = serve(input, output, adapter);
    running.then(() => output.end(), () => output.end());
    const results = [];
    try {
      for (const frame of frames) {
        input.write(JSON.stringify(frame) + "\n");
        const next = await lines.next();
        if (next.done) break;
        results.push(JSON.parse(next.value));
        await new Promise((r) => setImmediate(r));
      }
      input.end();
      await running;
      for await (const line of lines) results.push(JSON.parse(line));
      return results;
    } finally {
      rl.close(); input.end(); cleanupSessionResources(conversation);
    }
  };
  const [ok, unknown, missing] = await run([warm(opus), { ...opus, id: "w2", method: "warm" }, { ...opus, id: "w3", method: undefined }]);
  assert.deepEqual(ok, { id: "w1", ok: true, result: { usage: { input: 5, output: 0, cacheRead: 9000, cacheWrite: 40, totalTokens: 9045 } } });
  assert.deepEqual([unknown.error.code, missing.error.code], ["invalid_request", "invalid_request"]);
});

test("an Opus long foreground turn on the subscription login returns an opaque binding; API keys and other settings get none", async () => {
  const dumpFile = join(dir, "dump.json");
  const { result } = await send(complete, { ...opus, dumpFile }, anthropicTurn);
  assert.equal(result.prewarmBinding, binding);
  assert.match(result.prewarmBinding, /^[0-9a-f]{64}$/);
  for (const text of [JSON.stringify(result.providerData), await readFile(dumpFile, "utf8")]) {
    assert.ok(!text.includes(binding) && !text.includes(token));
  }
  const apiKey = { env: { ANTHROPIC_API_KEY: "sk-ant-api03-SYNTHETIC_NOT_A_CREDENTIAL" } };
  assert.equal((await send(complete, opus, anthropicTurn, apiKey)).result.prewarmBinding, undefined);
  for (const fields of [{ cacheRetention: "short" }, { conversation: undefined }, { model: "claude-opus-5" }, { maxOutputTokens: 100 },
    { purpose: "summary", toolsDisabled: true }]) {
    assert.equal((await send(complete, { ...opus, ...fields }, anthropicTurn)).result.prewarmBinding, undefined, JSON.stringify(fields));
  }
  // The binding of the foreground turn admits a prewarm on the same login.
  assert.equal((await send(prewarm, { ...warm(opus), prewarmBinding: result.prewarmBinding }, () => anthropicWarm())).calls.length, 1);
});

test("prewarm stops before sending when the login is missing, replaced, near expiry or only an API key exists", async () => {
  globalThis.fetch = () => assert.fail("a prewarm must not refresh the login");
  const apiKey = { env: { ANTHROPIC_API_KEY: "sk-ant-api03-SYNTHETIC_NOT_A_CREDENTIAL" } };
  const cases = {
    "API key only": apiKey,
    "API key with an empty login store": { ...apiKey, authFile: join(dir, "missing.json") },
    "replaced login": { authFile: await authFile("replaced.json", login("sk-ant-oat01-SYNTHETIC_OTHER")), env: {} },
    "expired login": { authFile: await authFile("expired.json", login(token, Date.now() - 1)), env: {} },
    "expiring login": { authFile: await authFile("expiring.json", login(token, Date.now() + 30_000)), ...apiKey },
  };
  for (const [name, auth] of Object.entries(cases)) {
    assert.equal((await refused(prewarm, warm(opus), () => assert.fail(name), "prewarm_route_changed", name, auth)).length, 0, name);
  }
  const otherConversation = { ...warm(opus), prewarmBinding: prewarmBinding(token, "another-conversation", opusId) };
  assert.equal((await refused(prewarm, otherConversation, () => assert.fail("sent"), "prewarm_route_changed", "conversation")).length, 0);
  const otherModel56 = { ...warm({ ...opus, model: opus56Id }), prewarmBinding: prewarmBinding(token, conversation, opusId) };
  assert.equal((await refused(prewarm, otherModel56, () => assert.fail("sent"), "prewarm_route_changed", "5.5 binding on 5.6")).length, 0);
  const otherModel55 = { ...warm(opus), prewarmBinding: prewarmBinding(token, conversation, opus56Id) };
  assert.equal((await refused(prewarm, otherModel55, () => assert.fail("sent"), "prewarm_route_changed", "5.6 binding on 5.5")).length, 0);
});

test("prewarm needs a binding and an absolute deadline, and rechecks the deadline right before sending", async () => {
  for (const [name, fields] of Object.entries({ "no binding": { prewarmBinding: undefined }, "short binding": { prewarmBinding: "ab" },
    "upper case": { prewarmBinding: binding.toUpperCase() }, "no deadline": { prewarmDeadlineMs: undefined },
    "fractional deadline": { prewarmDeadlineMs: Date.now() + 0.5 }, "string deadline": { prewarmDeadlineMs: String(Date.now() + 60_000) } })) {
    assert.equal((await refused(prewarm, { ...warm(opus), ...fields }, () => assert.fail(name), "unsupported_prewarm", name)).length, 0, name);
  }
  // A deadline already past stops before the login is read or the request built.
  const untouched = { getModel: () => assert.fail("model"), prewarm: () => assert.fail("adapter") };
  await assert.rejects(prewarm({ ...warm(opus), prewarmDeadlineMs: Date.now() }, untouched), { code: "prewarm_expired" });
  // The deadline passes after admission (for example the machine slept while the bridge started).
  const realNow = Date.now;
  const start = realNow();
  const request = { ...warm(opus), prewarmDeadlineMs: start + 1_000 };
  let reads = 0;
  Date.now = () => (reads++ === 0 ? start : start + 2_000);
  let calls;
  try { calls = await refused(prewarm, request, () => assert.fail("sent"), "prewarm_expired", "slept"); }
  finally { Date.now = realNow; }
  assert.equal(calls.length, 0);
});
