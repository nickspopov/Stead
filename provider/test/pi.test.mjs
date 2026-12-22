import test from "node:test";
import assert from "node:assert/strict";
import { createAdapter } from "../pi.mjs";
import { complete } from "../core.mjs";
const req = { id: "pi-test", method: "complete", provider: "kimi-coding", model: "kimi-for-coding", system: "system", messages: [{ role: "user", text: "compute" }] };
function sse(chunks) {
  return new Response(chunks.map((chunk) => `data: ${JSON.stringify({ id: "test", model: req.model, choices: [chunk] })}\n\n`).join("") + "data: [DONE]\n\n", { headers: { "content-type": "text/event-stream" } });
}
test("actual pinned Kimi adapter converts tools and replays reasoning over fake HTTP", async () => {
  const bodies = [];
  const fakeFetch = async (url, init) => {
    assert.match(String(url), /^https:\/\/api\.kimi\.com\/coding\/v1\/chat\/completions/);
    bodies.push(JSON.parse(init.body));
    if (bodies.length === 1) return sse([
      { index: 0, delta: { role: "assistant", reasoning_content: "opaque-reasoning" }, finish_reason: null },
      { index: 0, delta: { tool_calls: [
        { index: 0, id: "a", type: "function", function: { name: "python_repl", arguments: '{"code":"1+1"}' } },
        { index: 1, id: "b", type: "function", function: { name: "python_repl", arguments: '{"code":"2+2"}' } },
      ] }, finish_reason: null },
      { index: 0, delta: {}, finish_reason: "tool_calls" },
    ]);
    return sse([{ index: 0, delta: { content: "done" }, finish_reason: null }, { index: 0, delta: {}, finish_reason: "stop" }]);
  };
  const a = createAdapter({ env: { KIMI_API_KEY: "fake-key" }, fetch: fakeFetch });
  const result = await complete(req, a);
  assert.equal(result.toolCalls.length, 2);
  const first = result.toolCalls[0];
  const rows = [req.messages[0],
    { role: "assistant", providerData: result.providerData, toolCallId: first.id, toolName: first.name, arguments: JSON.stringify(first.arguments) },
    ...result.toolCalls.slice(1).map((c) => ({ role: "assistant", toolCallId: c.id, toolName: c.name, arguments: JSON.stringify(c.arguments) })),
    ...result.toolCalls.map((c) => ({ role: "tool", toolCallId: c.id, toolName: c.name, text: "result" })),
  ];
  const next = await complete({ ...req, messages: rows }, a);
  assert.equal(next.text, "done");
  assert.deepEqual(bodies[0].tools.map((t) => t.function.name), ["python_repl"]);
  const assistant = bodies[1].messages.find((m) => m.role === "assistant");
  assert.equal(assistant.reasoning_content, "opaque-reasoning");
  assert.equal(assistant.tool_calls.length, 2);
  assert.equal(bodies[1].messages.filter((m) => m.role === "tool").length, 2);
});
test("actual pinned Kimi parser rejects abrupt SSE without terminal finish", async () => {
  const a = createAdapter({ env: { KIMI_API_KEY: "fake-key" }, fetch: async () => sse([{ index: 0, delta: { content: "partial" }, finish_reason: null }]) });
  await assert.rejects(complete(req, a));
});

test("actual pinned Kimi adapter serializes canonical image bytes as data URIs", async () => {
  const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+a5Z0AAAAASUVORK5CYII=";
  let body;
  const a = createAdapter({ env: { KIMI_API_KEY: "fake-key" }, fetch: async (_url, init) => {
    body = JSON.parse(init.body);
    return sse([{ index: 0, delta: { content: "image-ok" }, finish_reason: null }, { index: 0, delta: {}, finish_reason: "stop" }]);
  } });
  const result = await complete({ ...req, messages: [{ role: "user", text: "look", images: [{ mimeType: "image/png", data: png }] }] }, a);
  assert.equal(result.text, "image-ok");
  const user = body.messages.find((m) => m.role === "user");
  assert.ok(user.content.some((c) => c.type === "image_url" && c.image_url.url === "data:image/png;base64," + png));
});

test("actual pinned Kimi serializes tool-result images and exact supported thinking", async () => {
  const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+a5Z0AAAAASUVORK5CYII=";
  let body;
  let fetched = 0;
  const a = createAdapter({ env: { KIMI_API_KEY: "fake-key" }, fetch: async (_url, init) => {
    fetched++;
    body = JSON.parse(init.body);
    return sse([{ index: 0, delta: { content: "image-ok" }, finish_reason: null }, { index: 0, delta: {}, finish_reason: "stop" }]);
  } });
  const messages = [{ role: "user", text: "show image" },
    { role: "assistant", toolCallId: "image-call", toolName: "python_repl", arguments: '{"code":"show()"}' },
    { role: "tool", toolCallId: "image-call", toolName: "python_repl", text: "rendered", images: [{ mimeType: "image/png", data: png }] }];
  for (const thinking of ["low", "high", "max"]) {
    const result = await complete({ ...req, model: "k3", thinking, messages }, a);
    assert.equal(result.text, "image-ok");
    assert.equal(body.reasoning_effort, thinking);
    assert.ok(JSON.stringify(body.messages).includes("data:image/png;base64," + png));
    const textBlocks = body.messages.flatMap((m) => typeof m.content === "string" ? [m.content] :
      (m.content ?? []).filter((c) => c.type === "text").map((c) => c.text));
    assert.ok(!textBlocks.some((text) => text.includes(png)));
    assert.ok(body.messages.some((m) => Array.isArray(m.content) && m.content.some((c) => c.type === "image_url" && c.image_url.url === "data:image/png;base64," + png)));
  }
  const before = fetched;
  for (const thinking of ["off", "minimal", "medium", "xhigh"]) {
    await assert.rejects(complete({ ...req, model: "k3", thinking }, a), { code: "unsupported_thinking" });
  }
  assert.equal(fetched, before);
  await complete({ ...req, model: "kimi-for-coding-highspeed", thinking: "medium" }, a);
  assert.deepEqual(body.thinking, { type: "enabled" });
  assert.equal(body.reasoning_effort, undefined);
});

test("actual pinned Kimi usage is unknown without complete service counters, not SDK initialized zero", async () => {
  let reported;
  let choiceUsage = false;
  const a = createAdapter({ env: { KIMI_API_KEY: "fake-key" }, fetch: async () => new Response(
    "data: " + JSON.stringify({ id: "usage", model: req.model, choices: [{ index: 0, delta: { content: "ok" }, finish_reason: "stop",
      ...(choiceUsage ? { usage: reported } : {}) }],
      ...(reported === undefined || choiceUsage ? {} : { usage: reported }) }) + "\n\ndata: [DONE]\n\n",
    { headers: { "content-type": "text/event-stream" } }) });
  for (reported of [undefined, {}, { prompt_tokens: 10, completion_tokens: 4 }]) {
    const result = await complete(req, a);
    assert.equal(Object.hasOwn(result, "usage"), false);
  }
  reported = { prompt_tokens: 0, completion_tokens: 0, total_tokens: 0 };
  assert.deepEqual((await complete(req, a)).usage, { input: 0, output: 0, totalTokens: 0, cacheRead: 0, cacheWrite: 0 });
  reported = { prompt_tokens: 20, completion_tokens: 7, total_tokens: 27, prompt_tokens_details: { cached_tokens: 5, cache_write_tokens: 2 } };
  const result = await complete(req, a);
  assert.deepEqual(result.usage, { input: 13, output: 7, totalTokens: 27, cacheRead: 5, cacheWrite: 2 });
  assert.equal(result.providerData.message.usage.cacheRead, 5);
  assert.equal(result.providerData.message.usage.cacheWrite, 2);
  choiceUsage = true;
  assert.deepEqual((await complete(req, a)).usage, result.usage);
  choiceUsage = false;
  for (reported of [[], "bad", { prompt_tokens: -1, completion_tokens: 2, total_tokens: 1 },
    { prompt_tokens: "2", completion_tokens: 2, total_tokens: 4 },
    { prompt_tokens: 2, completion_tokens: 2, total_tokens: 4, cached_tokens: -1 }]) {
    await assert.rejects(complete(req, a), { code: "invalid_usage" });
  }
});

test("summary cap reaches pinned Kimi wire while normal calls retain SDK defaults", async () => {
  const bodies = [];
  const a = createAdapter({ env: { KIMI_API_KEY: "fake-key" }, fetch: async (_url, init) => {
    bodies.push(JSON.parse(init.body));
    return sse([{ index: 0, delta: { content: "summary" }, finish_reason: "stop" }]);
  } });
  await complete(req, a);
  await complete({ ...req, maxOutputTokens: 8192, toolsDisabled: true }, a);
  assert.equal(bodies[0].max_tokens, a.getModel(req.provider, req.model).maxTokens);
  assert.equal(bodies[1].max_tokens, 8192);
  assert.equal(bodies[1].tools, undefined);
});

test("capped Kimi length stop rejects partial and reasoning-only summaries as output_limit", async () => {
  for (const delta of [{ content: "partial summary" }, { reasoning_content: "private reasoning" }]) {
    const a = createAdapter({ env: { KIMI_API_KEY: "fake-key" }, fetch: async () => sse([
      { index: 0, delta, finish_reason: null },
      { index: 0, delta: {}, finish_reason: "length" },
    ]) });
    await assert.rejects(complete({ ...req, toolsDisabled: true, maxOutputTokens: 8192 }, a), { code: "output_limit" });
  }
});

test("minimum-thinking summaries use the actual Kimi supported minimum, not foreground effort", async () => {
  let body;
  const a = createAdapter({ env: { KIMI_API_KEY: "fake-key" }, fetch: async (_url, init) => {
    body = JSON.parse(init.body);
    return sse([{ index: 0, delta: { content: "summary" }, finish_reason: "stop" }]);
  } });
  await complete({ ...req, model: "k3", thinking: "max" }, a);
  assert.equal(body.reasoning_effort, "max");
  await complete({ ...req, model: "k3", purpose: "summary", toolsDisabled: true, maxOutputTokens: 8192 }, a);
  assert.equal(body.reasoning_effort, "low");
  assert.equal(body.max_tokens, 8192);
  await complete({ ...req, model: "kimi-for-coding-highspeed", purpose: "summary", toolsDisabled: true, maxOutputTokens: 8192 }, a);
  assert.deepEqual(body.thinking, { type: "enabled" });
  assert.equal(body.reasoning_effort, undefined);
});

test("Kimi distinguishes policy signals from ordinary assistant and error text", async () => {
  const run = response => complete(req, createAdapter({ env: { KIMI_API_KEY: "fake-key" }, fetch: async () => response }));
  const filtered = { code: "provider_refusal", message: "Provider declined the request (content_filter)" };
  await assert.rejects(run(sse([{ index: 0, delta: {}, finish_reason: "content_filter" }])), filtered);
  await assert.rejects(run(sse([{ index: 0, delta: { refusal: "private" }, finish_reason: "stop" }])), { code: "provider_refusal" });
  const rejected = (code, status = 400) => Response.json({ error: { code, message: "content_filter" } }, { status });
  await assert.rejects(run(rejected("content_policy_violation", 429)), filtered);
  await assert.rejects(run(rejected("content_policy_violation")), filtered);
  await assert.rejects(run(rejected("bad_request")), { code: "provider_failed" });
  assert.equal((await run(sse([{ index: 0, delta: { content: "refusal" }, finish_reason: "stop" }]))).text, "refusal");
});

test("Kimi policy stops do not need a subsequent chunk or EOF", { timeout: 3000 }, async () => {
  for (const payload of [
    { error: { code: "content_policy_violation", message: "prompt is too long" } },
    { choices: [{ index: 0, delta: {}, finish_reason: "content_filter" }] },
  ]) {
    const fetch = async () => new Response(new ReadableStream({ start(controller) {
      for (const piece of ["dat", `a: ${JSON.stringify(payload)}\r\n`, "\r\n"]) controller.enqueue(Buffer.from(piece));
    } }), { headers: { "content-type": "text/event-stream" } });
    await assert.rejects(complete(req, createAdapter({ env: { KIMI_API_KEY: "fake-key" }, fetch })), { code: "provider_refusal" });
  }
});

test("Kimi SDK also consumes a final SSE error without a blank separator", async () => {
  const fetch = async () => new Response('data: {"error":{"code":"content_policy_violation","message":"prompt is too long"}}\n',
    { headers: { "content-type": "text/event-stream" } });
  await assert.rejects(complete(req, createAdapter({ env: { KIMI_API_KEY: "fake-key" }, fetch })), { code: "provider_refusal" });
});
