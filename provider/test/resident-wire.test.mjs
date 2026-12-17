import test, { before, after } from "node:test";
import assert from "node:assert/strict";
import { mkdtemp, chmod, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import * as zlib from "node:zlib";
import { getPromptCacheTtlMs, isCacheWarmingReplayable } from "@earendil-works/pi-ai";
import { cleanupSessionResources } from "@earendil-works/pi-ai/session-resources";
import { createAdapter } from "../pi.mjs";
import { withAuthFile } from "../auth.mjs";
import { complete, toContext } from "../core.mjs";

// Resident R0: offline wire shape of the two adapters a Resident would run on. Synthetic credentials
// and an injected fetch only; nothing leaves the process. Proves request shape, never provider cache hits.
const conversation = "resident-r0";
let dir;
let anthropicAuth;
let codexAuth;
const globalFetch = globalThis.fetch;
before(async () => {
  globalThis.fetch = () => assert.fail("unexpected network request");
  dir = await mkdtemp(join(tmpdir(), "stead-resident-wire-"));
  await chmod(dir, 0o700);
  anthropicAuth = join(dir, "anthropic.json");
  await withAuthFile(anthropicAuth, (_, save) => save({ type: "oauth", access: "sk-ant-oat01-SYNTHETIC_NOT_A_CREDENTIAL",
    refresh: "sk-ant-ort01-SYNTHETIC_REFRESH", expires: Date.now() + 3_600_000 }), { provider: "anthropic" });
  codexAuth = join(dir, "codex.json");
  const token = "fake." + Buffer.from(JSON.stringify({ "https://api.openai.com/auth": { chatgpt_account_id: "test-account" } })).toString("base64") + ".fake";
  await withAuthFile(codexAuth, (_, save) => save({ type: "oauth", access: token, refresh: "fake-refresh", accountId: "test-account",
    expires: Date.now() + 3_600_000 }));
});
after(async () => {
  globalThis.fetch = globalFetch;
  await rm(dir, { recursive: true, force: true });
});

const sse = (items, prefix) => new Response(items.map((item) => `${prefix(item)}data: ${JSON.stringify(item)}\n\n`).join(""),
  { headers: { "content-type": "text/event-stream" } });
function anthropicReply(stop = "end_turn") {
  return sse([{ type: "message_start", message: { id: "msg_r0", type: "message", role: "assistant", model: "claude-opus-5-5",
    content: [], stop_reason: null, stop_sequence: null, usage: { input_tokens: 1, output_tokens: 0 } } },
  { type: "content_block_start", index: 0, content_block: { type: "text", text: "" } },
  { type: "content_block_delta", index: 0, delta: { type: "text_delta", text: "ok" } }, { type: "content_block_stop", index: 0 },
  { type: "message_delta", delta: { stop_reason: stop, stop_sequence: null }, usage: { output_tokens: 1 } },
  { type: "message_stop" }], (item) => `event: ${item.type}\n`);
}
function codexReply() {
  const item = { type: "message", id: "msg_r0", role: "assistant", status: "completed", content: [{ type: "output_text", text: "ok" }] };
  return sse([{ type: "response.output_item.added", item: { ...item, status: "in_progress", content: [] } },
    { type: "response.content_part.added", part: { type: "output_text", text: "" } },
    { type: "response.output_text.delta", delta: "ok" }, { type: "response.output_item.done", item },
    { type: "response.completed", response: { id: "resp_r0", status: "completed",
      usage: { input_tokens: 1, output_tokens: 1, total_tokens: 2 } } }], () => "");
}
// One adapter per request and a cleared session mirror the bridge's one process per request
// (internal/provider/provider.go): pi's in-process thread state never carries over.
async function send(provider, request, reply) {
  const calls = [];
  const adapter = createAdapter({ authFile: provider === "anthropic" ? anthropicAuth : codexAuth, env: {},
    fetch: async (url, init) => {
      const headers = new Headers(init.headers);
      const bytes = headers.get("content-encoding") === "zstd" ? zlib.zstdDecompressSync(init.body) : init.body;
      calls.push({ url: String(url), headers, body: JSON.parse(typeof bytes === "string" ? bytes : Buffer.from(bytes).toString("utf8")) });
      return reply();
    } });
  try { return { result: await complete(request, adapter), call: calls[0] }; }
  finally { cleanupSessionResources(conversation); assert.equal(calls.length, 1); }
}
const opus = { id: "r0", method: "complete", provider: "anthropic", model: "claude-opus-5-5", system: "You are a synthetic resident.",
  conversation, cacheRetention: "long", thinking: "high", messages: [{ role: "user", text: "first" }] };
const astra = { ...opus, provider: "openai-codex", model: "gpt-6.3-astra" };
const nextTurn = (request, first) => ({ ...request, thinking: "max",
  messages: [...request.messages, { role: "assistant", providerData: first.providerData }, { role: "user", text: "second" }] });
// What pi treats as the same message for an Anthropic thread prefix: markers move, and a string
// content equals one text block.
const sameMeaning = (messages) => JSON.parse(JSON.stringify(messages, (key, value) =>
  key === "cache_control" ? undefined : key === "content" && typeof value === "string" ? [{ type: "text", text: value }] : value));

test("pi warming policy: Opus has 5m/1h TTLs and replays under adaptive thinking; Astra has no TTL", () => {
  const adapter = createAdapter({ env: {} });
  const claude = adapter.getModel("anthropic", "claude-opus-5-5");
  const codex = adapter.getModel("openai-codex", "gpt-6.3-astra");
  assert.equal(getPromptCacheTtlMs(claude, { cacheRetention: "short" }), 300_000);
  assert.equal(getPromptCacheTtlMs(claude, { cacheRetention: "long" }), 3_600_000);
  assert.equal(getPromptCacheTtlMs(claude, { cacheRetention: "none" }), undefined);
  assert.equal(isCacheWarmingReplayable(claude, { reasoning: "high" }), true);
  for (const cacheRetention of ["short", "long"]) assert.equal(getPromptCacheTtlMs(codex, { cacheRetention }), undefined);
});

test("Opus ordinary turns: four 1h breakpoints, fresh thread each process, prefix kept across an effort change", async () => {
  const one = await send("anthropic", opus, anthropicReply);
  const two = await send("anthropic", nextTurn(opus, one.result), anthropicReply);
  const [first, second] = [one.call.body, two.call.body];
  const ttl = { type: "ephemeral", ttl: "1h" };
  assert.deepEqual(first.system.map((block) => block.cache_control), [ttl, ttl]);
  assert.deepEqual(first.tools.map((tool) => [tool.name, tool.cache_control]),
    [["python_repl", ttl], ["__pi_deferred_placeholder__", undefined]]);
  assert.deepEqual(first.messages.at(0).content.at(-1).cache_control, ttl);
  assert.equal(JSON.stringify(first).match(/"cache_control"/g).length, 4);
  // Effort rides in a trailing system message; the top-level effort stays in the cached prefix.
  assert.deepEqual(first.messages.at(-1), { role: "system", content: [], output_config: { effort: "high" } });
  assert.deepEqual(second.messages.at(-1), { role: "system", content: [], output_config: { effort: "max" } });
  assert.deepEqual(first.output_config, { effort: "low" });
  const { messages: firstMessages, ...firstRest } = first;
  const { messages: secondMessages, ...secondRest } = second;
  assert.deepEqual(secondRest, firstRest);
  assert.deepEqual(firstRest.thread, { type: "create" });
  assert.deepEqual(sameMeaning(secondMessages.slice(0, firstMessages.length)), sameMeaning(firstMessages));
  // Not byte-identical: the earlier user turn loses its marker and becomes a string.
  assert.notDeepEqual(secondMessages.slice(0, firstMessages.length), firstMessages);
  assert.equal(secondMessages.at(-2).content.at(-1).cache_control.ttl, "1h");
  assert.ok(!JSON.stringify(first).includes(conversation));
});

test("only a reused Opus process would continue the thread, sending the new turn without system or tools", async () => {
  const calls = [];
  const adapter = createAdapter({ authFile: anthropicAuth, env: {}, fetch: async (_url, init) => {
    calls.push(JSON.parse(init.body));
    return anthropicReply();
  } });
  try {
    const first = await complete(opus, adapter);
    await complete(nextTurn(opus, first), adapter);
  } finally { cleanupSessionResources(conversation); }
  assert.deepEqual(calls[1].thread, { type: "continue", previous_message_id: "msg_r0" });
  assert.equal(calls[1].system, undefined);
  assert.equal(calls[1].tools, undefined);
  // The thread already holds the reply, so only the new user turn and its effort marker are sent.
  assert.deepEqual(calls[1].messages.map((m) => m.role), ["user", "system"]);
});

test("Opus retention: short drops the ttl, none drops every breakpoint; the rest of the body is unchanged", async () => {
  const bodies = {};
  for (const cacheRetention of ["long", "short", "none"]) bodies[cacheRetention] = (await send("anthropic", { ...opus, cacheRetention }, anthropicReply)).call.body;
  assert.equal(bodies.short.system[0].cache_control.ttl, undefined);
  assert.equal(bodies.short.system[0].cache_control.type, "ephemeral");
  assert.ok(!JSON.stringify(bodies.none).includes("cache_control"));
  // pi opens a thread only when caching is on.
  assert.equal(bodies.none.thread, undefined);
  const { thread: _thread, ...longRest } = bodies.long;
  assert.deepEqual(sameMeaning(bodies.short), sameMeaning(bodies.long));
  assert.deepEqual(sameMeaning(bodies.none), sameMeaning(longRest));
});

test("Opus warm replay through complete keeps the ordinary body but max_tokens and fails as output_limit", async () => {
  const ordinary = (await send("anthropic", opus, anthropicReply)).call.body;
  await assert.rejects(send("anthropic", { ...opus, maxOutputTokens: 1 }, () => anthropicReply("max_tokens")), { code: "output_limit" });
  const warm = (await send("anthropic", { ...opus, maxOutputTokens: 1 }, anthropicReply)).call.body;
  assert.equal(warm.max_tokens, 1);
  assert.deepEqual({ ...warm, max_tokens: ordinary.max_tokens }, ordinary);
});

test("Astra ordinary turns: cache key and session headers, no retention field, input is an exact prefix", async () => {
  const one = await send("openai-codex", astra, codexReply);
  const two = await send("openai-codex", nextTurn(astra, one.result), codexReply);
  const [first, second] = [one.call.body, two.call.body];
  assert.equal(one.call.url, "https://chatgpt.com/backend-api/codex/responses");
  assert.equal(first.prompt_cache_key, conversation);
  assert.equal(one.call.headers.get("session-id"), conversation);
  assert.equal(one.call.headers.get("x-client-request-id"), conversation);
  assert.equal(first.store, false);
  assert.ok(!/retention|previous_response_id/.test(JSON.stringify(first)));
  // Tools and the system prompt lead the input; there are no top-level tools or instructions.
  assert.deepEqual(first.input.slice(0, 2).map((item) => [item.type, item.role]), [["additional_tools", "developer"], [undefined, "developer"]]);
  assert.equal(first.input[1].content, astra.system);
  assert.equal(first.tools, undefined);
  assert.equal(first.instructions, undefined);
  assert.deepEqual(second.input.slice(0, first.input.length), first.input);
  // An effort change is a trailing configuration item; the top-level effort stays.
  assert.deepEqual(second.input.at(-1), { type: "configuration_update", reasoning: { effort: "max" } });
  const { input: _first, ...firstRest } = first;
  const { input: _second, ...secondRest } = second;
  assert.deepEqual(secondRest, firstRest);
});

test("Astra retention: long and short send the same request, none drops the key and session headers", async () => {
  const calls = {};
  for (const cacheRetention of ["long", "short", "none"]) calls[cacheRetention] = (await send("openai-codex", { ...astra, cacheRetention }, codexReply)).call;
  assert.deepEqual(calls.short.body, calls.long.body);
  assert.deepEqual([...calls.short.headers], [...calls.long.headers]);
  const { prompt_cache_key: key, ...rest } = calls.long.body;
  assert.equal(key, conversation);
  assert.deepEqual(calls.none.body, rest);
  for (const name of ["session-id", "x-client-request-id"]) assert.equal(calls.none.headers.get(name), null);
});

test("Astra one-token replay is clamped to 16 output tokens and otherwise matches the ordinary request", async () => {
  const ordinary = (await send("openai-codex", astra, codexReply)).call.body;
  const warm = (await send("openai-codex", { ...astra, maxOutputTokens: 1 }, codexReply)).call.body;
  assert.equal(warm.max_output_tokens, 16);
  assert.deepEqual({ ...warm, max_output_tokens: ordinary.max_output_tokens }, ordinary);
});

// Resident folds in the raw conversation (proposal): each selected fold stands at the position of the
// messages it replaces as a host notice (user) and its lossy memory as plain assistant text, with no
// native data. Unselected spans stay raw, tool groups whole.
const notice = (fold) => ({ role: "user", text: `[host context] Fold F${fold} replaces earlier messages here; recall reads the originals.` });
const memory = (fold) => ({ role: "assistant", text: `Memory of fold F${fold}.` });
const foldPair = (fold) => [notice(fold), memory(fold)];
const exchange = (n, answer = { role: "assistant", text: `answer ${n}` }) => [{ role: "user", text: `ask ${n}` },
  { role: "assistant", text: "", toolCallId: `call_${n}|fc_${n}`, toolName: "python_repl", arguments: JSON.stringify({ code: `${n}` }) },
  { role: "tool", text: `${n}`, toolCallId: `call_${n}|fc_${n}`, toolName: "python_repl" }, answer];
function anthropicThinkingReply() {
  return sse([{ type: "message_start", message: { id: "msg_r0", type: "message", role: "assistant", model: "claude-opus-5-5",
    content: [], stop_reason: null, stop_sequence: null, usage: { input_tokens: 1, output_tokens: 0 } } },
  { type: "content_block_start", index: 0, content_block: { type: "thinking", thinking: "", signature: "" } },
  { type: "content_block_delta", index: 0, delta: { type: "thinking_delta", thinking: "weighing" } },
  { type: "content_block_delta", index: 0, delta: { type: "signature_delta", signature: "SYNTHETIC_SIGNATURE" } },
  { type: "content_block_stop", index: 0 }, { type: "content_block_start", index: 1, content_block: { type: "text", text: "" } },
  { type: "content_block_delta", index: 1, delta: { type: "text_delta", text: "ok" } }, { type: "content_block_stop", index: 1 },
  { type: "message_delta", delta: { stop_reason: "end_turn", stop_sequence: null }, usage: { output_tokens: 1 } },
  { type: "message_stop" }], (item) => `event: ${item.type}\n`);
}
function codexReasoningReply() {
  const reasoning = { type: "reasoning", id: "rs_r0", summary: [], encrypted_content: "SYNTHETIC_ENCRYPTED" };
  const item = { type: "message", id: "msg_r0", role: "assistant", status: "completed", phase: "final_answer",
    content: [{ type: "output_text", text: "ok", annotations: [] }] };
  return sse([{ type: "response.output_item.added", item: reasoning }, { type: "response.output_item.done", item: reasoning },
    { type: "response.output_item.added", item: { ...item, status: "in_progress", content: [] } },
    { type: "response.content_part.added", part: { type: "output_text", text: "" } },
    { type: "response.output_text.delta", delta: "ok" }, { type: "response.output_item.done", item },
    { type: "response.completed", response: { id: "resp_r0", status: "completed",
      usage: { input_tokens: 1, output_tokens: 1, total_tokens: 2 } } }], () => "");
}
// Two selections of one history: B shows exchange 2 as fold F2 where A shows it raw. Exchange 3 ends in a
// native reply; a raw tail of six exchanges follows.
const layouts = (native) => {
  const tail = [...exchange(3, { role: "assistant", providerData: native }), ...[4, 5, 6, 7, 8, 9].flatMap((n) => exchange(n)),
    { role: "user", text: "now" }];
  return { a: [...foldPair(1), ...exchange(2), ...tail], b: [...foldPair(1), ...foldPair(2), ...tail] };
};
const blockCount = (messages) => messages.reduce((n, m) => n + (typeof m.content === "string" ? 1 : m.content.length), 0);

test("Opus fold pairs: user notice and plain assistant memory in place, raw groups whole, one end breakpoint", async () => {
  const native = (await send("anthropic", opus, anthropicThinkingReply)).result.providerData;
  const { a, b } = layouts(native);
  const first = (await send("anthropic", { ...opus, messages: a }, anthropicReply)).call.body;
  const shape = first.messages.slice(0, 13).map((m) => [m.role, typeof m.content === "string" ? m.content : m.content.map((c) => c.type)]);
  assert.deepEqual(shape, [["user", notice(1).text], ["assistant", ["text"]], ["user", "ask 2"], ["assistant", ["tool_use"]],
    ["user", ["tool_result"]], ["assistant", ["text"]], ["user", "ask 3"], ["assistant", ["tool_use"]], ["user", ["tool_result"]],
    // pi marks the effort of a native reply only; the memory has none.
    ["system", []], ["assistant", ["thinking", "text"]], ["user", "ask 4"], ["assistant", ["tool_use"]]]);
  assert.deepEqual(first.messages[1].content, [{ type: "text", text: memory(1).text }]);
  assert.equal(first.messages[10].content[0].signature, "SYNTHETIC_SIGNATURE");
  assert.ok(!first.system.some((block) => block.text.includes("Memory of fold")));
  assert.equal(JSON.stringify(first).match(/"cache_control"/g).length, 4);
  assert.equal(first.messages.at(-2).content.at(-1).cache_control.ttl, "1h");

  // Appending a turn keeps the whole earlier request as a prefix.
  const reply = (await send("anthropic", { ...opus, messages: a }, anthropicThinkingReply)).result.providerData;
  const next = (await send("anthropic", { ...opus, messages: [...a, { role: "assistant", providerData: reply }, { role: "user", text: "later" }] },
    anthropicReply)).call.body;
  assert.deepEqual(sameMeaning(next.messages.slice(0, first.messages.length - 1)), sameMeaning(first.messages.slice(0, -1)));

  // Selecting F2 keeps the request through F1 and diverges at the F2 notice.
  const second = (await send("anthropic", { ...opus, messages: b }, anthropicReply)).call.body;
  const { messages: firstMessages, ...firstRest } = first;
  const { messages: secondMessages, ...secondRest } = second;
  assert.deepEqual(secondRest, firstRest);
  assert.deepEqual(sameMeaning(secondMessages.slice(0, 2)), sameMeaning(firstMessages.slice(0, 2)));
  assert.deepEqual(secondMessages[2].content, notice(2).text);
  // No breakpoint marks that surviving prefix, and the end breakpoint is more than Anthropic's lookback of
  // about 20 blocks past it, so after a selection change only system and tools can be read from cache.
  assert.ok(!JSON.stringify(secondMessages.slice(0, 2)).includes("cache_control"));
  assert.ok(blockCount(secondMessages.slice(2)) > 20);
});

test("Astra fold pairs: user notice and positional msg_pi memory in place, reasoning kept with its native reply", async () => {
  const native = (await send("openai-codex", astra, codexReasoningReply)).result.providerData;
  const { a, b } = layouts(native);
  const first = (await send("openai-codex", { ...astra, messages: a }, codexReply)).call.body;
  const items = first.input.slice(2);
  assert.deepEqual(items.slice(0, 2), [{ role: "user", content: [{ type: "input_text", text: notice(1).text }] },
    { type: "message", role: "assistant", content: [{ type: "output_text", text: memory(1).text, annotations: [] }], status: "completed", id: "msg_pi_1" }]);
  assert.deepEqual(items.slice(2, 11).map((item) => item.type ?? item.role), ["user", "function_call", "function_call_output", "message",
    "user", "function_call", "function_call_output", "reasoning", "message"]);
  assert.equal(items[9].encrypted_content, "SYNTHETIC_ENCRYPTED");
  assert.deepEqual([items[10].id, items[10].phase], ["msg_r0", "final_answer"]);
  assert.ok(!items.some((item) => item.type === "configuration_update"));

  const reply = (await send("openai-codex", { ...astra, messages: a }, codexReasoningReply)).result.providerData;
  const next = (await send("openai-codex", { ...astra, messages: [...a, { role: "assistant", providerData: reply }, { role: "user", text: "later" }] },
    codexReply)).call.body;
  assert.deepEqual(next.input.slice(0, first.input.length), first.input);

  const second = (await send("openai-codex", { ...astra, messages: b }, codexReply)).call.body;
  assert.deepEqual(second.input.slice(0, 4), first.input.slice(0, 4));
  assert.deepEqual(second.input[4], { role: "user", content: [{ type: "input_text", text: notice(2).text }] });
  assert.equal(second.input[5].id, "msg_pi_3");
  const { input: _first, ...firstRest } = first;
  const { input: _second, ...secondRest } = second;
  assert.deepEqual(secondRest, firstRest);
});

test("a fold pair cannot split a tool group, and an assistant row right after a memory joins it", async () => {
  const [ask, call, result] = exchange(2);
  const claude = createAdapter({ env: {} }).getModel("anthropic", "claude-opus-5-5");
  assert.throws(() => toContext({ ...opus, messages: [ask, call, ...foldPair(1), result, { role: "user", text: "now" }] }, claude),
    { code: "invalid_request" });
  const joined = [...foldPair(1), { role: "assistant", text: "raw reply" }, { role: "user", text: "now" }];
  const anthropic = (await send("anthropic", { ...opus, messages: joined }, anthropicReply)).call.body;
  assert.deepEqual(anthropic.messages[1].content, [{ type: "text", text: memory(1).text }, { type: "text", text: "raw reply" }]);
  const codex = (await send("openai-codex", { ...astra, messages: joined }, codexReply)).call.body;
  assert.deepEqual(codex.input.slice(3, 5).map((item) => item.id), ["msg_pi_1", "msg_pi_1_1"]);
});
