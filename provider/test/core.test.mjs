import test from "node:test";
import assert from "node:assert/strict";
import { complete, toContext, TOOL, publicError, providerFailure } from "../core.mjs";
import { createAdapter } from "../pi.mjs";
import { getSupportedThinkingLevels } from "@earendil-works/pi-ai/models";
const model = { provider: "kimi-coding", id: "kimi-for-coding", api: "openai-completions" };
const request = (messages = []) => ({ id: "r1", method: "complete", provider: model.provider, model: model.id, system: "system", messages });
const call = (id, code) => ({ type: "toolCall", id, name: "python_repl", arguments: { code } });
const message = (content = [{ type: "text", text: "answer" }], stopReason = "stop") => ({ role: "assistant", content, ...model, model: model.id, stopReason, usage: {}, timestamp: 1 });
const adapter = (events, observe = () => {}) => ({ getModel: () => model, async *stream(m, c, options) { observe(m, c, options); yield* events; } });
test("complete preserves native reasoning/signatures, text and multiple tool calls", async () => {
  const native = message([{ type: "thinking", thinking: "reason", thinkingSignature: "opaque" },
    { type: "text", text: "working", textSignature: "signed" }, call("a", "1+1"), call("b", "2+2")], "toolUse");
  const result = await complete(request([{ role: "user", text: "do it" }]), adapter([{ type: "text_delta", delta: "partial" }, { type: "done", reason: "toolUse", message: native }]));
  assert.equal(result.text, "working"); assert.equal(result.toolCalls.length, 2);
  assert.deepEqual(result.providerData.message, native);
  const history = [
    { role: "user", text: "do it" },
    { role: "assistant", text: result.text, providerData: result.providerData },
    ...result.toolCalls.map((c) => ({ role: "assistant", toolCallId: c.id, toolName: c.name, arguments: JSON.stringify(c.arguments) })),
    ...result.toolCalls.map((c) => ({ role: "tool", toolCallId: c.id, toolName: c.name, text: "result" })),
  ];
  const replay = toContext(request(history), model);
  assert.equal(replay.messages.length, 5);
  assert.deepEqual(replay.messages[2], native);
  assert.equal(replay.messages.filter((m) => m.role === "assistant").length, 1);
  assert.deepEqual(replay.messages[0].toolsAdded, [TOOL]);
});
test("canonical fallback batches adjacent tool calls and accepts matching results", () => {
  const rows = ["a", "b"].map((id) => ({ role: "assistant", toolCallId: id, toolName: "python_repl", arguments: '{"code":"1"}' }));
  rows.push(...["a", "b"].map((id) => ({ role: "tool", toolCallId: id, toolName: "python_repl", text: "1" })));
  const context = toContext(request(rows), model);
  assert.equal(context.messages[1].content.length, 2);
  assert.equal(context.messages[2].role, "toolResult");
});
test("toolsDisabled removes declarations and refuses returned calls", async () => {
  const r = { ...request(), toolsDisabled: true };
  assert.deepEqual(toContext(r, model).messages[0].toolsAdded, []);
  await assert.rejects(complete(r, adapter([{ type: "done", reason: "toolUse", message: message([call("a", "1")], "toolUse") }])), { code: "invalid_tool_call" });
});
test("partial, length, upstream errors and post-terminal events cannot succeed", async () => {
  for (const events of [[], [{ type: "text_delta", delta: "partial" }],
    [{ type: "done", reason: "length", message: message([], "length") }],
    [{ type: "error", error: { errorMessage: "secret" } }],
    [{ type: "done", reason: "stop", message: message() }, { type: "text_delta", delta: "late" }]]) {
    await assert.rejects(complete(request(), adapter(events)));
  }
});
test("provider failures name status and class but never echo upstream text", () => {
  const failure = providerFailure({ type: "error", reason: "error",
    error: { errorMessage: '529 {"type":"error","error":{"type":"overloaded_error","message":"secret sk-ant-123"}}' } });
  assert.equal(failure.code, "provider_failed");
  assert.equal(failure.message, "Provider request failed or was cancelled (HTTP 529, overloaded_error)");
  assert.equal(providerFailure({ type: "error", reason: "aborted", error: {} }).message, "Provider request failed or was cancelled (aborted)");
  assert.equal(providerFailure({ type: "error", reason: "error", error: { errorMessage: "secret" } }).message, "Provider request failed or was cancelled");
  assert.equal(providerFailure({ type: "error", reason: "error", error: { errorMessage: "OpenAI API error (503): secret" } }).message,
    "Provider request failed or was cancelled (HTTP 503)");
  assert.equal(providerFailure({ type: "error", reason: "error", error: { errorMessage: "Connection error. (fetch failed: connect ECONNREFUSED 10.0.0.1:443)" } }).message,
    "Provider request failed or was cancelled (Connection error)");
  assert.equal(providerFailure({ type: "error", reason: "error", error: { errorMessage: '400 {"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 210000 tokens > 200000 maximum"}}' } }).message,
    "Provider request failed or was cancelled (HTTP 400, invalid_request_error, context_overflow)");
});
test("a limit named only by text counts when the response status is unknown", () => {
  const detail = (httpStatus, errorMessage) => providerFailure({ type: "error", reason: "error", httpStatus, error: { errorMessage } }).message.slice("Provider request failed or was cancelled".length);
  assert.equal(detail(undefined, "You have hit your ChatGPT usage limit."), " (usage limit)");
  assert.equal(detail(400, "You have hit your ChatGPT usage limit."), "");
  assert.equal(detail(429, ""), " (usage limit)");
  assert.equal(detail(429, '429 {"error":{"type":"rate_limit_error"}}'), " (HTTP 429, rate_limit_error)");
});
test("only a rejected request passes its bounded upstream reason", () => {
  const reason = "messages.40.content.1.image.source.base64.data: At least one of the image dimensions exceed max allowed size for many-image requests: 2000 pixels";
  const rejected = providerFailure({ type: "error", reason: "error",
    error: { errorMessage: `400 {"type":"error","error":{"type":"invalid_request_error","message":"${reason}"},"request_id":"req_1"}` } });
  assert.equal(rejected.message, "Provider request failed or was cancelled (HTTP 400, invalid_request_error)");
  assert.deepEqual(publicError(rejected), { code: "provider_failed", message: rejected.message, upstream: reason });
  const long = providerFailure({ type: "error", reason: "error",
    error: { errorMessage: `OpenAI API error (400): ${JSON.stringify({ error: { type: "invalid_request_error", message: "x\n".repeat(400) } })}` } });
  assert.equal(long.upstream.length, 300);
  assert.ok(!/\n/.test(long.upstream));
  for (const errorMessage of ['401 {"type":"error","error":{"type":"authentication_error","message":"secret sk-ant-123"}}',
    '400 {"type":"error","error":{"type":"billing_error","message":"secret"}}',
    '400 {"type":"error","error":{"type":"unsupported_value","message":"value invalid_request_error: secret"}}',
    '400 {"type":"error","error":{"type":"invalid_request_error"},"secret":"sk-ant-123"}',
    '400 refused input, received: {"error":{"type":"invalid_request_error","message":"secret"}}',
    "400 invalid_request_error: secret", "secret"]) {
    assert.deepEqual(Object.keys(publicError(providerFailure({ type: "error", reason: "error", error: { errorMessage } }))), ["code", "message"]);
  }
});
test("malformed or unsupported tool calls never execute", async () => {
  for (const broken of [{ ...call("a", "1"), name: "shell" },
    { ...call("a", "1"), argumentsError: "bad json" },
    { ...call("a", "1"), arguments: {} },
    { ...call("a", "1"), arguments: { code: "1", extra: true } }]) {
    await assert.rejects(complete(request(), adapter([{ type: "done", reason: "toolUse", message: message([broken], "toolUse") }])), { code: "invalid_tool_call" });
  }
});
test("invalid histories, unresolved calls and provider/model changes fail explicitly", () => {
  for (const rows of [
    [{ role: "system", text: "bad" }],
    [{ role: "tool", toolCallId: "orphan", toolName: "python_repl", text: "1" }],
    [{ role: "assistant", toolCallId: "a", toolName: "python_repl", arguments: '{"code":"1"}' }],
    [{ role: "assistant", providerData: { version: 1, provider: "other", model: model.id, message: message() } }],
    [{ role: "assistant", providerData: { version: 1, provider: model.provider, model: "other", message: message() } }],
    [{ role: "assistant", providerData: { version: 1, provider: model.provider, model: model.id, message: { ...message(), api: "other" } } }],
  ]) assert.throws(() => toContext(request(rows), model));
});
test("bounded canonical images become Pi image blocks; URLs and invalid encodings fail", () => {
  const m = { ...model, input: ["text", "image"] };
  const image = { mimeType: "image/png", data: Buffer.from("synthetic-image").toString("base64") };
  const r = request([{ role: "user", text: "look", images: [image] }]);
  assert.deepEqual(toContext(r, m).messages[1].content, [{ type: "text", text: "look" }, { type: "image", ...image }]);
  assert.deepEqual(toContext(request([{ role: "user", text: "", images: [image] }]), m).messages[1].content, [{ type: "image", ...image }]);
  assert.throws(() => toContext(r, model), { code: "unsupported_image" });
  for (const images of [[{ mimeType: "image/svg+xml", data: image.data }], [{ mimeType: "image/png", data: "https://example.com/image" }],
    [{ mimeType: "image/png", data: "!bad" }], Array(11).fill(image),
    [{ mimeType: "image/png", data: Buffer.alloc(5 * 1024 * 1024 + 1).toString("base64") }]]) {
    assert.throws(() => toContext(request([{ role: "user", text: "look", images }]), m));
  }
  assert.throws(() => toContext(request([{ role: "assistant", text: "look", images: [image] }]), m));
});
test("unknown models fail and external errors are redacted", async () => {
  await assert.rejects(complete(request(), { getModel: () => undefined }), { code: "unknown_model" });
  assert.ok(!JSON.stringify(publicError(new Error("access_token=SECRET"))).includes("SECRET"));
});

test("thinking validates exact per-model levels before stream and forwards reasoning", async () => {
  const m = { ...model, reasoning: true, thinkingLevelMap: { off: null, minimal: null, medium: null, xhigh: null, max: "max" } };
  let observed;
  const a = { getModel: () => m, async *stream(_m, _context, options) {
    observed = options;
    yield { type: "done", reason: "stop", message: message() };
  } };
  for (const thinking of ["low", "high", "max"]) {
    await complete({ ...request(), thinking }, a);
    assert.equal(observed.reasoning, thinking);
  }
  await complete(request(), a);
  assert.equal(observed.reasoning, undefined);
  for (const thinking of ["", "off", "minimal", "medium", "xhigh", "maximum", null, 3, {}]) {
    observed = undefined;
    await assert.rejects(complete({ ...request(), thinking }, a), { code: "unsupported_thinking" });
    assert.equal(observed, undefined);
  }
  await assert.rejects(complete({ ...request(), thinking: "low" }, adapter([])), { code: "unsupported_thinking" });
});
test("tool-result images use image blocks and share the user/history decoded budget", () => {
  const m = { ...model, input: ["text", "image"] };
  const image = { mimeType: "image/png", data: Buffer.alloc(5 * 1024 * 1024, 1).toString("base64") };
  const toolRows = [
    { role: "assistant", toolCallId: "a", toolName: "python_repl", arguments: '{"code":"image()"}' },
    { role: "tool", toolCallId: "a", toolName: "python_repl", text: "shown", images: [image] },
  ];
  const extra = { ...image, data: Buffer.alloc(2 * 1024 * 1024, 2).toString("base64") };
  const rows = [{ role: "user", text: "look", images: [image, extra] }, ...toolRows];
  const context = toContext(request(rows), m);
  assert.deepEqual(context.messages.at(-1).content, [{ type: "text", text: "shown" }, { type: "image", ...image }]);
  const tiny = { mimeType: "image/png", data: "YQ==" };
  assert.throws(() => toContext(request([...rows, { role: "user", images: [tiny] }]), m));
  assert.throws(() => toContext(request(toolRows), model), { code: "unsupported_image" });
  for (const images of [[tiny, tiny, tiny], [{ ...tiny, mimeType: "image/svg+xml" }], [{ ...tiny, data: "!bad" }],
    [{ ...tiny, data: Buffer.alloc(5 * 1024 * 1024 + 1).toString("base64") }]]) {
    assert.throws(() => toContext(request([toolRows[0], { ...toolRows[1], images }]), m));
  }
});

test("image count per row: user up to 10, tool result up to 2", () => {
  const m = { ...model, input: ["text", "image"] };
  const tiny = { mimeType: "image/png", data: "YQ==" };
  const n = (k) => Array.from({ length: k }, () => tiny);
  assert.equal(toContext(request([{ role: "user", text: "look", images: n(10) }]), m).messages[1].content.length, 11);
  assert.throws(() => toContext(request([{ role: "user", text: "look", images: n(11) }]), m), { code: "invalid_request" });
  const call = { role: "assistant", toolCallId: "a", toolName: "python_repl", arguments: '{"code":"image()"}' };
  const tool = (k) => ({ role: "tool", toolCallId: "a", toolName: "python_repl", text: "shown", images: n(k) });
  assert.equal(toContext(request([call, tool(2)]), m).messages.at(-1).content.length, 3);
  assert.throws(() => toContext(request([call, tool(3)]), m), { code: "invalid_request" });
});

test("complete reports servedModel only when another model answered", async () => {
  const finish = (native) => complete(request(), adapter([{ type: "done", reason: "stop", message: native }]));
  assert.equal((await finish({ ...message(), responseModel: "kimi-fallback" })).servedModel, "kimi-fallback");
  for (const native of [message(), { ...message(), responseModel: model.id }]) {
    assert.equal(Object.hasOwn(await finish(native), "servedModel"), false);
  }
});

test("usage distinguishes missing, partial and known zero; preserves opaque cache/cost metadata", async () => {
  const finish = (native, extra = {}) => complete(request(), adapter([{ type: "done", reason: "stop", message: native, ...extra }]));
  for (const usage of [undefined, null, {}, { input: 3 }, { input: 3, output: 1 }]) {
    const result = await finish({ ...message(), usage });
    assert.equal(Object.hasOwn(result, "usage"), false);
  }
  const usage = { input: 11, output: 7, totalTokens: 29, cacheRead: 8, cacheWrite: 3, reasoning: 2, cost: { total: 0.123 } };
  const native = { ...message(), usage };
  const result = await finish(native);
  assert.deepEqual(result.usage, { input: 11, output: 7, totalTokens: 29, cacheRead: 8, cacheWrite: 3 });
  assert.deepEqual(result.providerData.message, native);
  assert.equal(result.providerData.message.usage, usage);
  const zeros = { input: 0, output: 0, totalTokens: 0 };
  assert.deepEqual((await finish({ ...message(), usage: zeros })).usage, zeros);
  assert.equal(Object.hasOwn(await finish(native, { usageReported: false }), "usage"), false);
  for (const bad of [-1, 0.5, Number.NaN, Infinity, Number.MAX_SAFE_INTEGER + 1, "1", null]) {
    for (const key of ["input", "output", "totalTokens", "cacheRead", "cacheWrite", "reasoning"]) {
      await assert.rejects(finish({ ...message(), usage: { ...usage, [key]: bad } }), { code: "invalid_usage" });
    }
  }
  await assert.rejects(finish({ ...message(), usage: [] }), { code: "invalid_usage" });
});

test("output-token allowance is opt-in and validated before inference", async () => {
  const observations = [];
  const a = adapter([{ type: "done", reason: "stop", message: message() }], (_m, _c, options) => observations.push(options));
  await complete(request(), a);
  assert.deepEqual(observations[0], { reasoning: undefined });
  await complete({ ...request(), maxOutputTokens: 8192 }, a);
  assert.deepEqual(observations[1], { reasoning: undefined, maxTokens: 8192 });
  for (const maxOutputTokens of [null, 0, -1, 1.5, "8192", true, {}, [], NaN, Infinity, Number.MAX_SAFE_INTEGER + 1]) {
    await assert.rejects(complete({ ...request(), maxOutputTokens }, a), { code: "invalid_request" });
  }
  assert.equal(observations.length, 2);
});

test("conversation becomes the stream sessionId only when sent and must be a nonempty string", async () => {
  const observations = [];
  const a = adapter([{ type: "done", reason: "stop", message: message() }], (_m, _c, options) => observations.push(options));
  await complete({ ...request(), conversation: "conv-1" }, a);
  assert.deepEqual(observations[0], { reasoning: undefined, sessionId: "conv-1" });
  await complete(request(), a);
  assert.equal(Object.hasOwn(observations[1], "sessionId"), false);
  for (const conversation of ["", null, 1, {}, []]) {
    await assert.rejects(complete({ ...request(), conversation }, a), { code: "invalid_request" });
  }
  assert.equal(observations.length, 2);
});

test("cacheRetention becomes the stream option only when sent and must be none, short or long", async () => {
  const observations = [];
  const a = adapter([{ type: "done", reason: "stop", message: message() }], (_m, _c, options) => observations.push(options));
  await complete({ ...request(), cacheRetention: "long" }, a);
  assert.deepEqual(observations[0], { reasoning: undefined, cacheRetention: "long" });
  await complete(request(), a);
  assert.equal(Object.hasOwn(observations[1], "cacheRetention"), false);
  for (const cacheRetention of ["", "LONG", "1h", null, 1, {}]) {
    await assert.rejects(complete({ ...request(), cacheRetention }, a), { code: "invalid_request" });
  }
  assert.equal(observations.length, 2);
});

test("minimum thinking follows each pinned model's supported ordering only when requested", async () => {
  for (const m of createAdapter({ env: {} }).getModels()) {
    const observations = [];
    const a = { getModel: () => m, async *stream(_m, _c, options) {
      observations.push(options);
      yield { type: "done", reason: "stop", message: { ...message(), api: m.api, provider: m.provider, model: m.id } };
    } };
    const r = { ...request(), provider: m.provider, model: m.id };
    await complete(r, a);
    await complete({ ...r, purpose: "summary", toolsDisabled: true, maxOutputTokens: 8192 }, a);
    assert.deepEqual(observations[0], { reasoning: undefined });
    assert.equal(observations[1].reasoning, getSupportedThinkingLevels(m)[0]);
    assert.ok(m.maxTokens >= 8192);
  }
  for (const purpose of [null, "", "other", true, 1, {}, []]) {
    await assert.rejects(complete({ ...request(), purpose, toolsDisabled: true }, adapter([])), { code: "invalid_request" });
  }
});

test("summary purpose cannot enable tools", async () => {
  for (const toolsDisabled of [undefined, false]) {
    await assert.rejects(complete({ ...request(), purpose: "summary", toolsDisabled }, adapter([])), { code: "invalid_request" });
  }
});

test("canonical Codex-style call IDs are mapped to Anthropic's ID grammar on call and result only", () => {
  const codexId = "call_8f3a|fc_05d2";
  const history = [{ role: "user", text: "run" },
    { role: "assistant", text: "", toolCallId: codexId, toolName: "python_repl", arguments: JSON.stringify({ code: "1" }) },
    { role: "tool", text: "{\"stdout\":\"1\"}", toolCallId: codexId, toolName: "python_repl" },
    { role: "user", text: "next" }];
  const anthropic = { provider: "anthropic", id: "claude-opus-5-5", api: "anthropic-messages" };
  const ctx = toContext({ ...request(history), provider: anthropic.provider, model: anthropic.id }, anthropic);
  const callId = ctx.messages[2].content.find((c) => c.type === "toolCall").id;
  assert.equal(callId, "call_8f3a_fc_05d2"); assert.equal(ctx.messages[3].toolCallId, callId);
  assert.match(callId, /^[A-Za-z0-9_-]+$/);
  const kimi = toContext(request(history), model);
  assert.equal(kimi.messages[2].content.find((c) => c.type === "toolCall").id, codexId);
  assert.equal(kimi.messages[3].toolCallId, codexId);
});

test("contextWindow replaces the stream model window only when sent and lifts pi's output clamp", async () => {
  const { clampMaxTokensToContext } = await import("@earendil-works/pi-ai/api/simple-options");
  const catalog = { ...model, contextWindow: 272000, maxTokens: 128000 };
  const seen = [];
  const a = { getModel: () => catalog, async *stream(m) { seen.push(m); yield { type: "done", reason: "stop", message: message() }; } };
  const big = { messages: [{ role: "user", content: "x".repeat(4 * 300000), timestamp: 0 }] };
  await complete({ ...request(), contextWindow: 872000 }, a);
  await complete(request(), a);
  assert.equal(seen[0].contextWindow, 872000); assert.equal(seen[1], catalog);
  assert.equal(clampMaxTokensToContext(seen[1], big, 128000), 1);
  assert.ok(clampMaxTokensToContext(seen[0], big, 128000) >= 32768);
  for (const contextWindow of [0, -1, 1.5, "872000", null, {}]) {
    await assert.rejects(complete({ ...request(), contextWindow }, a), { code: "invalid_request" });
  }
  assert.equal(seen.length, 2);
});

test("dumpFile reaches the adapter only as an absolute path", async () => {
  const seen = [];
  const a = { getModel: () => model, async *stream(_m, _c, options) { seen.push(options.dumpFile); yield { type: "done", reason: "stop", message: message() }; } };
  await complete({ ...request(), dumpFile: "/tmp/stead-dump.json" }, a);
  await complete(request(), a);
  assert.deepEqual(seen, ["/tmp/stead-dump.json", undefined]);
  for (const dumpFile of ["", "relative.json", null, 1]) {
    await assert.rejects(complete({ ...request(), dumpFile }, a), { code: "invalid_request" });
  }
});
test("summary output is clamped to the model limit and a length stop is a distinct failure", async () => {
  const limited = { ...model, maxTokens: 16000 };
  const seen = [];
  const a = (events) => ({ getModel: () => limited, async *stream(_m, _c, options) { seen.push(options.maxTokens); yield* events; } });
  const summary = { ...request([{ role: "user", text: "summarize" }]), purpose: "summary", toolsDisabled: true, maxOutputTokens: 32768 };
  await complete(summary, a([{ type: "done", reason: "stop", message: message() }]));
  await complete({ ...summary, maxOutputTokens: 4000 }, a([{ type: "done", reason: "stop", message: message() }]));
  assert.deepEqual(seen, [16000, 4000]);
  await assert.rejects(complete(summary, a([{ type: "done", reason: "length", message: message(undefined, "length") }])), { code: "output_limit" });
});
