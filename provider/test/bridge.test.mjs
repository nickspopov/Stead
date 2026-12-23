import test from "node:test";
import assert from "node:assert/strict";
import { PassThrough } from "node:stream";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { mkdtemp, chmod, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { withAuthFile } from "../auth.mjs";
import { serve } from "../bridge.mjs";
import { MAX_REQUEST_FRAME_BYTES, MAX_RESPONSE_FRAME_BYTES } from "../core.mjs";
const model = { id: "kimi-for-coding", api: "openai-completions", provider: "kimi-coding" };
const req = { id: "1", method: "complete", provider: model.provider, model: model.id, system: "test", messages: [{ role: "user", text: "hi" }] };
const terminal = { role: "assistant", model: model.id, api: model.api, provider: model.provider, content: [{ type: "text", text: "ok" }], stopReason: "stop", usage: {}, timestamp: 0 };
function fixture(adapter) {
  const input = new PassThrough(); const output = new PassThrough(); let text = "";
  output.on("data", (chunk) => { text += chunk.toString(); });
  const running = serve(input, output, adapter);
  return { input, running, frames: () => text.trim().split("\n").filter(Boolean).map(JSON.parse) };
}
test("NDJSON frame can be split across byte chunks; success is one correlated frame", async () => {
  const f = fixture({ getModel: () => model, async *stream() { yield { type: "done", reason: "stop", message: terminal }; } });
  const frame = JSON.stringify(req) + "\n";
  f.input.write(frame.slice(0, 20)); f.input.end(frame.slice(20)); await f.running;
  assert.equal(f.frames().length, 1); assert.equal(f.frames()[0].id, "1"); assert.equal(f.frames()[0].ok, true);
});
test("frame split into many byte chunks, including inside a UTF-8 character, parses once", async () => {
  let system;
  const f = fixture({ getModel: () => model, async *stream(_, context) {
    system = context.messages[0].content; yield { type: "done", reason: "stop", message: terminal }; } });
  const frame = Buffer.from(JSON.stringify({ ...req, system: "Grüße ünïcode" }) + "\n" + JSON.stringify({ ...req, id: "2" }));
  for (let i = 0; i < frame.length; i += 3) f.input.write(frame.subarray(i, i + 3));
  f.input.end(); await f.running;
  assert.equal(system, "Grüße ünïcode");
  assert.deepEqual(f.frames().map((r) => [r.id, r.ok]), [["1", true], [null, false]]);
  assert.equal(f.frames()[1].error.code, "truncated_frame");
});
test("busy requests rejected while full terminal output is pending", async () => {
  let release; let entered;
  const ready = new Promise((r) => { entered = r; });
  const f = fixture({ getModel: () => model, async *stream() { entered(); await new Promise((r) => { release = r; }); yield { type: "done", reason: "stop", message: terminal }; } });
  f.input.write(JSON.stringify(req) + "\n"); await ready;
  f.input.write(JSON.stringify({ ...req, id: "2" }) + "\n");
  await new Promise((r) => setImmediate(r));
  release(); f.input.end(); await f.running;
  assert.equal(f.frames().find((r) => r.id === "2").error.code, "busy");
  assert.equal(f.frames().find((r) => r.id === "1").ok, true);
});
test("malformed, truncated and oversized frames fail explicitly", async () => {
  const f = fixture({}); f.input.end("bad\n{\"id\":"); await f.running;
  assert.deepEqual(f.frames().map((r) => r.error.code), ["invalid_json", "truncated_frame"]);
  const large = fixture({}); large.input.end(Buffer.alloc(MAX_REQUEST_FRAME_BYTES + 1, 32));
  await assert.rejects(large.running, { code: "frame_too_large" });
  assert.equal(large.frames()[0].ok, false);
});
test("request frame limit is exact: 64 MiB succeeds, one byte more is rejected", async () => {
  assert.equal(MAX_REQUEST_FRAME_BYTES, 64 * 1024 * 1024);
  let system;
  const sized = (bytes) => JSON.stringify({ ...req, system: "s".repeat(bytes - JSON.stringify({ ...req, system: "" }).length) });
  const f = fixture({ getModel: () => model, async *stream(_, context) {
    system = context.messages[0].content; yield { type: "done", reason: "stop", message: terminal }; } });
  f.input.end(sized(MAX_REQUEST_FRAME_BYTES) + "\n"); await f.running;
  assert.equal(f.frames()[0].ok, true);
  assert.ok(system.length > MAX_RESPONSE_FRAME_BYTES);
  const large = fixture({}); large.input.end(sized(MAX_REQUEST_FRAME_BYTES + 1) + "\n");
  await assert.rejects(large.running, { code: "frame_too_large" });
});
test("oversized terminal output fails without returning partial content", async () => {
  const tooLarge = { ...terminal, content: [{ type: "text", text: "x".repeat(MAX_RESPONSE_FRAME_BYTES) }] };
  const f = fixture({ getModel: () => model, async *stream() { yield { type: "done", reason: "stop", message: tooLarge }; } });
  f.input.end(JSON.stringify(req) + "\n"); await f.running;
  assert.equal(f.frames().length, 1);
  assert.equal(f.frames()[0].error.code, "frame_too_large");
  assert.equal(f.frames()[0].result, undefined);
});
test("pinned actual Pi bridge starts without credentials and emits no startup/log frames", async () => {
  const child = spawn(process.execPath, [new URL("../bridge.mjs", import.meta.url).pathname], {
    env: { PATH: process.env.PATH }, stdio: ["pipe", "pipe", "pipe"],
  });
  let stdout = "", stderr = "";
  child.stdout.on("data", (x) => { stdout += x; }); child.stderr.on("data", (x) => { stderr += x; });
  child.stdin.end(JSON.stringify(req) + "\n");
  const [exit] = await once(child, "exit");
  assert.equal(exit, 0, stderr);
  const frames = stdout.trim().split("\n").map(JSON.parse);
  assert.equal(frames.length, 1); assert.equal(frames[0].id, "1");
  assert.equal(frames[0].error.code, "auth_required"); assert.equal(stderr, "");
});

test("models method returns only the real pinned supported catalog without credentials or network", async () => {
  const child = spawn(process.execPath, [new URL("../bridge.mjs", import.meta.url).pathname], {
    env: { PATH: process.env.PATH }, stdio: ["pipe", "pipe", "pipe"],
  });
  let stdout = "", stderr = "";
  child.stdout.on("data", (x) => { stdout += x; }); child.stderr.on("data", (x) => { stderr += x; });
  child.stdin.end(JSON.stringify({ id: "catalog", method: "models" }) + "\n");
  const [exit] = await once(child, "exit");
  assert.equal(exit, 0, stderr);
  const frames = stdout.trim().split("\n").map(JSON.parse);
  assert.equal(frames.length, 1);
  assert.equal(frames[0].id, "catalog");
  assert.equal(frames[0].ok, true);
  const { createAdapter } = await import("../pi.mjs");
  const { thinkingLevels } = await import("../core.mjs");
  const expected = createAdapter({ env: {} }).getModels().map((m) => {
    const { provider, id, name, contextWindow, input, reasoning } = m;
    const levels = thinkingLevels(m);
    const priceTiers = m.cost.tiers?.map((t) => ({ above: t.inputTokensAbove, input: t.input / m.cost.input, output: t.output / m.cost.output }));
    return { provider, id, name, contextWindow, input, reasoning, ...(levels.length ? { thinkingLevels: levels } : {}), ...(priceTiers ? { priceTiers } : {}) };
  });
  assert.deepEqual(frames[0].result, expected);
  assert.deepEqual([...new Set(expected.map((m) => m.provider))].sort(), ["anthropic", "kimi-coding", "openai-codex"]);
  assert.ok(expected.some((m) => m.id === "k3"));
  assert.ok(expected.every((m) => m.id && m.name && m.contextWindow > 0 && m.input.includes("text") && typeof m.reasoning === "boolean"));
  assert.equal(stderr, "");
});
test("catalog response uses normal correlation, validation and frame bound", async () => {
  const f = fixture({ getModels: () => [ { ...model, name: "model", contextWindow: 100, input: ["text"], reasoning: true },
    { ...model, provider: "unapproved-provider" } ] });
  f.input.end(JSON.stringify({ id: "catalog", method: "models" }) + "\n");
  await f.running;
  assert.equal(f.frames()[0].result.length, 1);
  const invalid = fixture({ getModels: () => [] });
  invalid.input.end(JSON.stringify({ method: "models" }) + "\n");
  await invalid.running;
  assert.equal(invalid.frames()[0].error.code, "invalid_request");
  const large = fixture({ getModels: () => [{ ...model, name: "x".repeat(MAX_RESPONSE_FRAME_BYTES) }] });
  large.input.end(JSON.stringify({ id: "large", method: "models" }) + "\n");
  await large.running;
  assert.equal(large.frames()[0].error.code, "frame_too_large");
});

test("actual bridge validates model/thinking without credentials or network", async () => {
  for (const [model, thinking, error] of [
    ["k3", "high"], ["k3", "max"], ["k3", undefined],
    ["k3", "off", "unsupported_thinking"], ["k3", "medium", "unsupported_thinking"],
    ["not-a-model", "high", "unknown_model"],
  ]) {
    const child = spawn(process.execPath, [new URL("../bridge.mjs", import.meta.url).pathname], {
      env: { PATH: process.env.PATH }, stdio: ["pipe", "pipe", "pipe"],
    });
    let stdout = "", stderr = "";
    child.stdout.on("data", (x) => { stdout += x; }); child.stderr.on("data", (x) => { stderr += x; });
    child.stdin.end(JSON.stringify({ id: "validate", method: "validateModel", provider: "kimi-coding", model, thinking }) + "\n");
    const [exit] = await once(child, "exit");
    assert.equal(exit, 0, stderr);
    const frames = stdout.trim().split("\n").map(JSON.parse);
    assert.equal(frames.length, 1);
    assert.equal(frames[0].id, "validate");
    assert.equal(frames[0].ok, !error);
    if (error) assert.equal(frames[0].error.code, error);
    else assert.deepEqual(frames[0].result, {});
    assert.equal(stderr, "");
  }
});
test("validateModel shares completion validation without invoking stream", async () => {
  const { createAdapter } = await import("../pi.mjs");
  const { validateModel, complete } = await import("../core.mjs");
  const a = createAdapter({ env: {} });
  a.stream = () => { throw new Error("stream must not run for validation failures"); };
  const request = { ...req, method: "validateModel", model: "k3", thinking: "high" };
  assert.deepEqual(validateModel(request, a), {});
  for (const fields of [{ thinking: "off" }, { thinking: "medium" }, { model: "unknown" }, { provider: "unapproved" }]) {
    let validationError;
    try { validateModel({ ...request, ...fields }, a); } catch (error) { validationError = error; }
    assert.ok(validationError?.code);
    await assert.rejects(complete({ ...request, ...fields, method: "complete" }, a), { code: validationError.code });
  }
  for (const fields of [{ id: "" }, { id: "x".repeat(257) }, { method: "wrong" }]) {
    assert.throws(() => validateModel({ ...request, ...fields }, a), { code: "invalid_request" });
  }
});

test("actual bridge authorization preflight checks configured presence and emits no key", async () => {
  const run = async (request, env = {}) => {
    const child = spawn(process.execPath, [new URL("../bridge.mjs", import.meta.url).pathname], {
      env: { PATH: process.env.PATH, ...env }, stdio: ["pipe", "pipe", "pipe"],
    });
    let stdout = "", stderr = "";
    child.stdout.on("data", (x) => { stdout += x; }); child.stderr.on("data", (x) => { stderr += x; });
    child.stdin.end(JSON.stringify(request) + "\n");
    const [exit] = await once(child, "close");
    assert.equal(exit, 0, stderr);
    assert.equal(stderr, "");
    return { frame: JSON.parse(stdout), stdout };
  };
  const request = { id: "admission", method: "validateAuthorization", provider: "kimi-coding", model: "k3", thinking: "high" };
  for (const env of [{}, { KIMI_API_KEY: "   " }]) {
    assert.equal((await run(request, env)).frame.error.code, "auth_required");
  }
  const success = await run(request, { KIMI_API_KEY: "SECRET_FAKE_KIMI" });
  assert.deepEqual(success.frame, { id: "admission", ok: true, result: {} });
  assert.ok(!success.stdout.includes("SECRET_FAKE_KIMI"));
  assert.equal((await run({ ...request, thinking: "medium" })).frame.error.code, "unsupported_thinking");
  assert.equal((await run({ ...request, model: "unknown" })).frame.error.code, "unknown_model");
  assert.equal((await run({ ...request, provider: "openai-codex", model: "gpt-6-sol" })).frame.error.code, "auth_required");
});
test("authorization preflight reuses model validator and redacts unexpected errors", async () => {
  const { validateAuthorization } = await import("../core.mjs");
  let checked = false;
  const adapter = { getModel: () => model, checkAuthorization: async (selected) => { checked = true; assert.equal(selected, model); return "SECRET"; } };
  const request = { id: "auth", method: "validateAuthorization", provider: model.provider, model: model.id };
  assert.deepEqual(await validateAuthorization(request, adapter), {});
  assert.equal(checked, true);
  checked = false;
  await assert.rejects(validateAuthorization({ ...request, thinking: "off" }, adapter), { code: "unsupported_thinking" });
  assert.equal(checked, false);
  await assert.rejects(validateAuthorization({ ...request, id: "" }, adapter), { code: "invalid_request" });
  const f = fixture({ getModel: () => model, checkAuthorization: async () => { throw new Error("SECRET token/body"); } });
  f.input.end(JSON.stringify(request) + "\n"); await f.running;
  assert.equal(f.frames()[0].error.code, "provider_failed");
  assert.ok(!JSON.stringify(f.frames()).includes("SECRET"));
});

test("actual bridge Codex authorization preflight accepts private fake token and returns only empty object", async (t) => {
  const dir = await mkdtemp(join(tmpdir(), "stead-preflight-wire-")); await chmod(dir, 0o700);
  t.after(() => rm(dir, { recursive: true, force: true }));
  const path = join(dir, "auth.json");
  await withAuthFile(path, async (_, save) => save({ type: "oauth", access: "SECRET_FAKE_CODEX", refresh: "SECRET_FAKE_REFRESH", accountId: "fake-account", expires: Date.now() + 3600000 }));
  const child = spawn(process.execPath, [new URL("../bridge.mjs", import.meta.url).pathname, "--auth-file", path], {
    env: { PATH: process.env.PATH }, stdio: ["pipe", "pipe", "pipe"],
  });
  let stdout = "", stderr = "";
  child.stdout.on("data", (x) => { stdout += x; }); child.stderr.on("data", (x) => { stderr += x; });
  child.stdin.end(JSON.stringify({ id: "codex-auth", method: "validateAuthorization", provider: "openai-codex", model: "gpt-6-sol", thinking: "high" }) + "\n");
  const [exit] = await once(child, "close");
  assert.equal(exit, 0, stderr);
  assert.equal(stderr, "");
  assert.deepEqual(JSON.parse(stdout), { id: "codex-auth", ok: true, result: {} });
  assert.ok(!stdout.includes("SECRET"));
});
