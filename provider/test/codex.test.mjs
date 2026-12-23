import test from "node:test";
import assert from "node:assert/strict";
import { mkdtemp, chmod, rm } from "node:fs/promises";
import { join } from "node:path";
import { tmpdir } from "node:os";
import * as zlib from "node:zlib";
import { createAdapter } from "../pi.mjs";
import { complete, validateAuthorization } from "../core.mjs";
import { withAuthFile } from "../auth.mjs";
function payload(status, usage = { input_tokens: 1, output_tokens: 1, total_tokens: 2, input_tokens_details: { cached_tokens: 0 } }) {
  const item = { type: "message", id: "message-test", role: "assistant", status: "completed", content: [{ type: "output_text", text: "codex-ok" }] };
  return [
    { type: "response.output_item.added", item: { ...item, status: "in_progress", content: [] } },
    { type: "response.content_part.added", part: { type: "output_text", text: "" } },
    { type: "response.output_text.delta", delta: "codex-ok" },
    { type: "response.output_item.done", item },
    { type: status === "completed" ? "response.completed" : "response.incomplete", response: { status,
      incomplete_details: status === "completed" ? null : { reason: "max_output_tokens" },
      ...(usage === null ? {} : { usage }) } },
  ].map((e) => `data: ${JSON.stringify(e)}\n\n`).join("");
}
test("actual pinned Codex adapter uses only explicit protected token and rejects incomplete SSE", async (t) => {
  const dir = await mkdtemp(join(tmpdir(), "stead-codex-")); await chmod(dir, 0o700);
  t.after(() => rm(dir, { recursive: true, force: true }));
  const path = join(dir, "auth.json");
  const token = "fake." + Buffer.from(JSON.stringify({ "https://api.openai.com/auth": { chatgpt_account_id: "test-account" } })).toString("base64") + ".fake";
  await withAuthFile(path, async (_, save) => save({ type: "oauth", access: token, refresh: "fake-refresh", accountId: "test-account", expires: Date.now() + 3_600_000 }));
  let wire;
  let status = "completed";
  let usage = { input_tokens: 20, output_tokens: 7, total_tokens: 27, input_tokens_details: { cached_tokens: 5, cache_write_tokens: 2 } };
  let headers;
  let body;
  const a = createAdapter({ authFile: path, env: {}, fetch: async (url, init) => {
    assert.equal(String(url), "https://chatgpt.com/backend-api/codex/responses");
    headers = new Headers(init.headers);
    const bytes = headers.get("content-encoding") === "zstd" ? zlib.zstdDecompressSync(init.body) : init.body;
    body = JSON.parse(typeof bytes === "string" ? bytes : Buffer.from(bytes).toString("utf8"));
    assert.equal(headers.get("authorization"), "Bearer " + token);
    assert.equal(headers.get("chatgpt-account-id"), "test-account");
    return new Response(wire ?? payload(status, usage), { headers: { "content-type": "text/event-stream" } });
  } });
  const req = { id: "codex-fixture", method: "complete", provider: "openai-codex", model: "gpt-6-sol", system: "system", messages: [{ role: "user", text: "hi" }] };
  const result = await complete({ ...req, conversation: "conv-1" }, a);
  assert.equal(result.text, "codex-ok");
  assert.equal(body.prompt_cache_key, "conv-1");
  assert.equal(headers.get("session-id"), "conv-1");
  assert.equal(headers.get("x-client-request-id"), "conv-1");
  assert.deepEqual(result.usage, { input: 13, output: 7, totalTokens: 27, cacheRead: 5, cacheWrite: 2 });
  assert.equal(result.providerData.message.usage.cacheRead, 5);
  assert.equal(result.providerData.message.usage.cacheWrite, 2);
  for (usage of [null, {}, { input_tokens: 2, output_tokens: 1 }]) {
    assert.equal(Object.hasOwn(await complete(req, a), "usage"), false);
  }
  assert.equal(body.prompt_cache_key, undefined);
  assert.equal(headers.get("session-id"), null);
  usage = { input_tokens: 0, output_tokens: 0, total_tokens: 0 };
  assert.deepEqual((await complete(req, a)).usage, { input: 0, output: 0, totalTokens: 0, cacheRead: 0, cacheWrite: 0 });
  usage = { input_tokens: -1, output_tokens: 1, total_tokens: 0 };
  await assert.rejects(complete(req, a), { code: "invalid_usage" });
  usage = { input_tokens: 1, output_tokens: 1, total_tokens: 2 };
  assert.equal(result.providerData.message.provider, "openai-codex");
  assert.ok(result.providerData.message.content[0].textSignature);
  status = "incomplete";
  // pi reports an incomplete Codex response as a length stop.
  await assert.rejects(complete(req, a), { code: "output_limit" });
  for (const event of [
    { type: "response.incomplete", response: { status, incomplete_details: { reason: "content_filter" } } },
    { type: "response.failed", response: { error: { code: "content_policy_violation", message: "private" } } },
    { type: "response.refusal.delta", delta: "private" },
    { type: "response.output_item.done", item: { type: "message", content: [{ type: "refusal", refusal: "private" }] } },
  ]) {
    wire = `data: ${JSON.stringify(event)}\n\ndata: {"type":"response.completed","response":{"status":"completed"}}\n\n`;
    await assert.rejects(complete(req, a), { code: "provider_refusal" });
  }
});

test("actual pinned Codex serializes tool-result images and applies catalog thinking aliases", async (t) => {
  const dir = await mkdtemp(join(tmpdir(), "stead-codex-image-")); await chmod(dir, 0o700);
  t.after(() => rm(dir, { recursive: true, force: true }));
  const path = join(dir, "auth.json");
  const token = "fake." + Buffer.from(JSON.stringify({ "https://api.openai.com/auth": { chatgpt_account_id: "test-account" } })).toString("base64") + ".fake";
  await withAuthFile(path, async (_, save) => save({ type: "oauth", access: token, refresh: "fake-refresh", accountId: "test-account", expires: Date.now() + 3_600_000 }));
  const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+a5Z0AAAAASUVORK5CYII=";
  let body;
  const a = createAdapter({ authFile: path, env: {}, fetch: async (_url, init) => {
    const bytes = new Headers(init.headers).get("content-encoding") === "zstd" ? zlib.zstdDecompressSync(init.body) : init.body;
    body = JSON.parse(typeof bytes === "string" ? bytes : Buffer.from(bytes).toString("utf8"));
    return new Response(payload("completed"), { headers: { "content-type": "text/event-stream" } });
  } });
  const req = { id: "codex-image", method: "complete", provider: "openai-codex", model: "gpt-6-sol", system: "system", messages: [
    { role: "user", text: "look" },
    { role: "assistant", toolCallId: "image-call", toolName: "python_repl", arguments: '{"code":"show()"}' },
    { role: "tool", toolCallId: "image-call", toolName: "python_repl", text: "rendered", images: [{ mimeType: "image/png", data: png }] },
  ] };
  for (const thinking of ["minimal", "low", "medium", "high", "xhigh", "max"]) {
    const result = await complete({ ...req, thinking }, a);
    assert.equal(result.text, "codex-ok");
    assert.equal(body.reasoning.effort, thinking === "minimal" ? "low" : thinking);
    const imageBlocks = body.input.flatMap((m) => Array.isArray(m.output) ? m.output : []).filter((c) => c.type === "input_image");
    assert.ok(imageBlocks.some((c) => c.image_url === "data:image/png;base64," + png));
    const textBlocks = body.input.flatMap((m) => Array.isArray(m.output) ? m.output : []).filter((c) => c.type === "input_text");
    assert.ok(!textBlocks.some((c) => c.text.includes(png)));
  }
  await assert.rejects(complete({ ...req, thinking: "off" }, a), { code: "unsupported_thinking" });
  for (const [model, effort] of [["gpt-6-sol", "none"], ["gpt-6-astra", "low"]]) {
    await complete({ ...req, model, purpose: "summary", toolsDisabled: true, maxOutputTokens: 8192 }, a);
    assert.equal(body.reasoning.effort, effort);
    // Pi 1.6.1 serializes maxTokens for Codex as max_output_tokens.
    assert.equal(body.max_output_tokens, 8192);
    assert.equal(body.max_tokens, undefined);
  }
});

test("parallel actual Pi completions release shared auth lock before fake HTTP completes", async (t) => {
  const dir = await mkdtemp(join(tmpdir(), "stead-codex-parallel-")); await chmod(dir, 0o700);
  t.after(() => rm(dir, { recursive: true, force: true }));
  const path = join(dir, "auth.json");
  const token = "fake." + Buffer.from(JSON.stringify({ "https://api.openai.com/auth": { chatgpt_account_id: "test-account" } })).toString("base64") + ".fake";
  await withAuthFile(path, async (_, save) => save({ type: "oauth", access: token, refresh: "fake-refresh", accountId: "test-account", expires: Date.now() + 3_600_000 }));
  let entered;
  let release;
  const blocked = new Promise((resolve) => { release = resolve; });
  const ready = new Promise((resolve) => { entered = resolve; });
  const first = createAdapter({ authFile: path, env: {}, fetch: async () => {
    entered(); await blocked;
    return new Response(payload("completed"), { headers: { "content-type": "text/event-stream" } });
  } });
  const second = createAdapter({ authFile: path, env: {}, fetch: async () =>
    new Response(payload("completed"), { headers: { "content-type": "text/event-stream" } }) });
  const req = { id: "parallel", method: "complete", provider: "openai-codex", model: "gpt-6-sol", system: "system", messages: [{ role: "user", text: "hi" }] };
  const pending = complete(req, first);
  await ready;
  try { assert.equal((await complete(req, second)).text, "codex-ok"); }
  finally { release(); }
  assert.equal((await pending).text, "codex-ok");
});

test("actual Pi auth preflight shares one rotation with concurrent completion and leaks no token", async (t) => {
  const dir = await mkdtemp(join(tmpdir(), "stead-codex-auth-preflight-")); await chmod(dir, 0o700);
  t.after(() => rm(dir, { recursive: true, force: true }));
  const path = join(dir, "auth.json");
  const token = "fake." + Buffer.from(JSON.stringify({ "https://api.openai.com/auth": { chatgpt_account_id: "test-account" } })).toString("base64") + ".rotated";
  await withAuthFile(path, async (_, save) => save({ type: "oauth", access: "old-fake-token", refresh: "fake-refresh", accountId: "test-account", expires: 0 }));
  const originalFetch = globalThis.fetch;
  let rotations = 0, modelCalls = 0, entered, release;
  const ready = new Promise((resolve) => { entered = resolve; });
  const held = new Promise((resolve) => { release = resolve; });
  globalThis.fetch = async (url, init) => {
    assert.equal(String(url), "https://auth.openai.com/oauth/token");
    assert.equal(new URLSearchParams(init.body).get("grant_type"), "refresh_token");
    rotations++; entered(); await held;
    return Response.json({ access_token: token, refresh_token: "fake-rotated-refresh", expires_in: 3600 });
  };
  const adapter = createAdapter({ authFile: path, env: {}, fetch: async (_url, init) => {
    modelCalls++;
    assert.equal(new Headers(init.headers).get("authorization"), "Bearer " + token);
    return new Response(payload("completed"), { headers: { "content-type": "text/event-stream" } });
  } });
  const request = { id: "preflight", method: "validateAuthorization", provider: "openai-codex", model: "gpt-6-sol", thinking: "high" };
  const admission = validateAuthorization(request, adapter);
  await ready;
  const completion = complete({ ...request, method: "complete", system: "system", messages: [{ role: "user", text: "hi" }] }, adapter);
  try {
    assert.equal(modelCalls, 0);
    release();
    const [authorization, result] = await Promise.all([admission, completion]);
    assert.deepEqual(authorization, {});
    assert.equal(result.text, "codex-ok");
    assert.equal(rotations, 1);
    assert.equal(modelCalls, 1);
    assert.deepEqual(await validateAuthorization(request, adapter), {});
    assert.equal(rotations, 1);
    assert.equal(modelCalls, 1);
    assert.ok(!JSON.stringify(authorization).includes(token));
  } finally {
    release(); await Promise.allSettled([admission, completion]); globalThis.fetch = originalFetch;
  }
});

test("Codex: no login yet asks for the sign-in; a refused one and a usage limit keep their class", async (t) => {
  const dir = await mkdtemp(join(tmpdir(), "stead-codex-")); await chmod(dir, 0o700);
  t.after(() => rm(dir, { recursive: true, force: true }));
  const req = { id: "first", method: "complete", provider: "openai-codex", model: "gpt-6-sol", system: "system", messages: [{ role: "user", text: "hi" }] };
  // A new home has neither the file nor its directory.
  for (const authFile of [undefined, join(dir, "auth.json"), join(dir, "missing", "auth.json")]) {
    await assert.rejects(validateAuthorization({ ...req, method: "validateAuthorization" }, createAdapter({ authFile, env: {} })),
      { code: "auth_required", message: /^Not signed in to ChatGPT\. .*--provider codex / });
  }
  const path = join(dir, "auth.json");
  const token = "fake." + Buffer.from(JSON.stringify({ "https://api.openai.com/auth": { chatgpt_account_id: "test-account" } })).toString("base64") + ".fake";
  await withAuthFile(path, async (_, save) => save({ type: "oauth", access: token, refresh: "fake-refresh", accountId: "test-account", expires: Date.now() + 3_600_000 }));
  for (const [status, error, want] of [
    [401, { code: "token_expired", message: "Signed out" }, "Provider request failed or was cancelled (HTTP 401)"],
    [429, { type: "usage_limit_reached", message: "Limit" }, "Provider request failed or was cancelled (usage limit)"],
    [400, { type: "other", message: "401 is not the status" }, "Provider request failed or was cancelled"],
    [400, { type: "other", message: "the usage limit is not the reason" }, "Provider request failed or was cancelled"],
    [429, "slow down, private", "Provider request failed or was cancelled (usage limit)"],
    [429, "rate_limit_error, private", "Provider request failed or was cancelled (rate_limit_error, usage limit)"],
  ]) {
    const respond = () => typeof error === "string" ? new Response(error, { status }) : Response.json({ error }, { status });
    const adapter = createAdapter({ authFile: path, env: {}, fetch: async () => respond() });
    await assert.rejects(complete(req, adapter), { code: "provider_failed", message: want });
  }
});
