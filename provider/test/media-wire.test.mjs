import test, { before, after } from "node:test";
import assert from "node:assert/strict";
import { mkdtemp, chmod, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import * as zlib from "node:zlib";
import { cleanupSessionResources } from "@earendil-works/pi-ai/session-resources";
import { createAdapter } from "../pi.mjs";
import { withAuthFile } from "../auth.mjs";
import { complete } from "../core.mjs";

// Offline media wire of the pinned pi adapters for gpt-6.3-astra and claude-opus-5-5: synthetic credentials,
// synthetic media bytes and an injected fetch. It proves request shape, never what a model sees or bills.
let dir;
let auth;
const globalFetch = globalThis.fetch;
before(async () => {
  globalThis.fetch = () => assert.fail("unexpected network request");
  dir = await mkdtemp(join(tmpdir(), "stead-media-wire-"));
  await chmod(dir, 0o700);
  auth = { anthropic: join(dir, "anthropic.json"), "openai-codex": join(dir, "codex.json") };
  await withAuthFile(auth.anthropic, (_, save) => save({ type: "oauth", access: "sk-ant-oat01-SYNTHETIC_NOT_A_CREDENTIAL",
    refresh: "sk-ant-ort01-SYNTHETIC_REFRESH", expires: Date.now() + 3_600_000 }), { provider: "anthropic" });
  const token = "fake." + Buffer.from(JSON.stringify({ "https://api.openai.com/auth": { chatgpt_account_id: "test-account" } })).toString("base64") + ".fake";
  await withAuthFile(auth["openai-codex"], (_, save) => save({ type: "oauth", access: token, refresh: "fake-refresh", accountId: "test-account",
    expires: Date.now() + 3_600_000 }));
});
after(async () => {
  globalThis.fetch = globalFetch;
  await rm(dir, { recursive: true, force: true });
});

const sse = (items, prefix) => new Response(items.map((item) => `${prefix(item)}data: ${JSON.stringify(item)}\n\n`).join(""),
  { headers: { "content-type": "text/event-stream" } });
const replies = {
  anthropic: () => sse([{ type: "message_start", message: { id: "msg_m", type: "message", role: "assistant", model: "claude-opus-5-5",
    content: [], stop_reason: null, stop_sequence: null, usage: { input_tokens: 1, output_tokens: 0 } } },
  { type: "content_block_start", index: 0, content_block: { type: "text", text: "" } },
  { type: "content_block_delta", index: 0, delta: { type: "text_delta", text: "ok" } }, { type: "content_block_stop", index: 0 },
  { type: "message_delta", delta: { stop_reason: "end_turn", stop_sequence: null }, usage: { output_tokens: 1 } },
  { type: "message_stop" }], (item) => `event: ${item.type}\n`),
  "openai-codex": () => {
    const item = { type: "message", id: "msg_m", role: "assistant", status: "completed", content: [{ type: "output_text", text: "ok" }] };
    return sse([{ type: "response.output_item.added", item: { ...item, status: "in_progress", content: [] } },
      { type: "response.content_part.added", part: { type: "output_text", text: "" } },
      { type: "response.output_text.delta", delta: "ok" }, { type: "response.output_item.done", item },
      { type: "response.completed", response: { id: "resp_m", status: "completed", usage: { input_tokens: 1, output_tokens: 1, total_tokens: 2 } } }], () => "");
  },
};
// One adapter per request, as the bridge runs one process per request. Returns the decoded body, or the
// bridge error with the number of provider requests made (which must be zero).
async function wire(request) {
  const bodies = [];
  const adapter = createAdapter({ authFile: auth[request.provider], env: {}, fetch: async (_url, init) => {
    const bytes = new Headers(init.headers).get("content-encoding") === "zstd" ? zlib.zstdDecompressSync(init.body) : init.body;
    bodies.push(JSON.parse(typeof bytes === "string" ? bytes : Buffer.from(bytes).toString("utf8")));
    return replies[request.provider]();
  } });
  try {
    await complete(request, adapter);
    assert.equal(bodies.length, 1);
    return bodies[0];
  } catch (error) {
    return { error: error.code, requests: bodies.length };
  } finally { cleanupSessionResources("media-wire"); }
}

// Distinct synthetic payloads keep identity and order visible; the bridge checks base64, MIME and size, not pixels.
const image = (name, mimeType = "image/png") => ({ mimeType, data: Buffer.from(`synthetic ${name}`).toString("base64") });
const sized = (bytes, fill) => ({ mimeType: "image/png", data: Buffer.alloc(bytes, fill).toString("base64") });
const wav = { mimeType: "audio/wav", data: Buffer.from("RIFF\0\0\0\0WAVEfmt synthetic").toString("base64") };
const MiB = 1024 * 1024;
const photos = [image("photo 1", "image/jpeg"), image("photo 2")];
const cell = image("cell");
const frames = Array.from({ length: 10 }, (_, i) => image(`frame ${i}`, "image/jpeg"));
const call = (id, code) => ({ role: "assistant", toolCallId: id, toolName: "python_repl", arguments: JSON.stringify({ code }) });
const result = (id, extra) => ({ role: "tool", toolCallId: id, toolName: "python_repl", ...extra });
// Raw mixed history: owner photos, an image-only attach_image cell, a video page; video is the page as stored
// (Astra) or as the engine projects it for other models (two frames, audio left out with a note).
const history = (page) => [
  { role: "user", text: "two photos", images: photos },
  { role: "assistant", text: "looking" }, call("call_a|fc_a", "attach_image('a.png')"),
  result("call_a|fc_a", { text: "", images: [cell] }),
  call("call_b|fc_b", "stead.video.view(path=...)"),
  result("call_b|fc_b", { text: '{"timestamps":[0,1,2,3,4,5,6,7,8,9]}', ...page }),
  { role: "user", text: "what changed?" }];
const stored = { images: frames, audio: wav };
const projected = { images: frames.slice(0, 2) };
const foreground = (provider, model, messages) => ({ id: "f", method: "complete", provider, model, system: "SYSTEM",
  conversation: "media-wire", cacheRetention: "long", thinking: "high", messages });
const summary = (provider, model, images, extra = {}) => ({ id: "s", method: "complete", provider, model, system: "FOLD SYSTEM",
  purpose: "summary", toolsDisabled: true, maxOutputTokens: 16000, messages: [{ role: "user", text: "TRANSCRIPT AND LEGEND", images, ...extra }] });
const ASTRA = ["openai-codex", "gpt-6.3-astra"];
const OPUS = ["anthropic", "claude-opus-5-5"];
const dataURL = (i) => `data:${i.mimeType};base64,${i.data}`;
const codexImage = (i) => ({ type: "input_image", detail: "auto", image_url: dataURL(i) });
const anthropicImage = (i) => ({ type: "image", source: { type: "base64", media_type: i.mimeType, data: i.data } });
const withoutCache = (value) => JSON.parse(JSON.stringify(value, (key, v) => key === "cache_control" ? undefined : v));

test("Astra foreground: photos, an image-only cell and a video page with audio, bytes unchanged, detail auto", async () => {
  const body = await wire(foreground(...ASTRA, history(stored)));
  const items = body.input.filter((item) => item.role === "user" || item.type === "function_call_output");
  assert.deepEqual(items[0], { role: "user", content: [{ type: "input_text", text: "two photos" }, ...photos.map(codexImage)] });
  // An image-only cell carries no text part: Stead sends no empty text and pi adds no placeholder on this API.
  assert.deepEqual(items[1], { type: "function_call_output", call_id: "call_a", output: [codexImage(cell)] });
  assert.deepEqual(items[2], { type: "function_call_output", call_id: "call_b", output: [
    { type: "input_text", text: '{"timestamps":[0,1,2,3,4,5,6,7,8,9]}' }, ...frames.map(codexImage),
    { type: "input_audio", audio_url: dataURL(wav) }] });
  assert.deepEqual(items[3], { role: "user", content: [{ type: "input_text", text: "what changed?" }] });
  const details = JSON.stringify(body).match(/"detail":"[a-z]+"/g);
  assert.deepEqual([...new Set(details)], ['"detail":"auto"']);
  assert.equal(details.length, 13);
});

test("Opus foreground: the engine's projection of the same history as base64 blocks, no detail field", async () => {
  const body = await wire(foreground(...OPUS, history(projected)));
  const messages = withoutCache(body.messages);
  assert.deepEqual(messages[0], { role: "user", content: [{ type: "text", text: "two photos" }, ...photos.map(anthropicImage)] });
  const results = messages.flatMap((m) => Array.isArray(m.content) ? m.content.filter((c) => c.type === "tool_result") : []);
  // Pi adds a placeholder text before an image-only tool result on this API; call IDs lose the "|".
  assert.deepEqual(results, [
    { type: "tool_result", tool_use_id: "call_a_fc_a", content: [{ type: "text", text: "(see attached image)" }, anthropicImage(cell)], is_error: false },
    { type: "tool_result", tool_use_id: "call_b_fc_b", content: [{ type: "text", text: '{"timestamps":[0,1,2,3,4,5,6,7,8,9]}' },
      ...frames.slice(0, 2).map(anthropicImage)], is_error: false }]);
  assert.doesNotMatch(JSON.stringify(body), /"detail"|input_audio|"audio"/);
  // The final breakpoint sits on the last user text, after every image of the history.
  assert.deepEqual(body.messages.at(-2).content.at(-1), { type: "text", text: "what changed?", cache_control: { type: "ephemeral", ttl: "1h" } });
});

test("Opus refuses an unprojected video page or audio before any provider request", async () => {
  assert.deepEqual(await wire(foreground(...OPUS, history(stored))), { error: "invalid_request", requests: 0 });
  assert.deepEqual(await wire(foreground(...OPUS, history({ ...projected, audio: wav }))), { error: "unsupported_audio", requests: 0 });
});

test("tool-free summary: one user row, text first, then images in the given order, on both models", async () => {
  const images = Array.from({ length: 10 }, (_, i) => image(`attached ${i + 1}`));
  const astra = await wire(summary(...ASTRA, images));
  assert.equal(astra.input.some((item) => item.type === "additional_tools"), false);
  assert.equal(astra.prompt_cache_key, undefined);
  assert.deepEqual(astra.reasoning, { effort: "low", summary: "auto" });
  assert.equal(astra.max_output_tokens, 16000);
  assert.deepEqual(astra.input.at(-1), { role: "user", content: [{ type: "input_text", text: "TRANSCRIPT AND LEGEND" }, ...images.map(codexImage)] });
  const opus = await wire(summary(...OPUS, images));
  assert.equal(opus.tools, undefined);
  assert.equal(opus.thread, undefined);
  assert.equal(opus.max_tokens, 16000);
  assert.deepEqual(opus.messages.at(-1), { role: "system", content: [], output_config: { effort: "low" } });
  const row = opus.messages.at(-2);
  assert.deepEqual(withoutCache(row), { role: "user", content: [{ type: "text", text: "TRANSCRIPT AND LEGEND" }, ...images.map(anthropicImage)] });
  // Without cacheRetention the breakpoint has the default TTL and lands on the last image.
  assert.deepEqual(row.content.at(-1).cache_control, { type: "ephemeral" });
});

test("summary hard limits: ten images per row, 5 MiB per image, 12 MiB per request, no audio on a user row", async () => {
  for (const model of [ASTRA, OPUS]) {
    const eleven = Array.from({ length: 11 }, (_, i) => image(`over ${i}`));
    assert.deepEqual(await wire(summary(...model, eleven)), { error: "invalid_request", requests: 0 });
    assert.deepEqual(await wire(summary(...model, [sized(5 * MiB + 1, 1)])), { error: "invalid_request", requests: 0 });
    assert.deepEqual(await wire(summary(...model, [sized(4 * MiB, 1), sized(4 * MiB, 2), sized(4 * MiB + 1, 3)])), { error: "invalid_request", requests: 0 });
    assert.deepEqual(await wire(summary(...model, [image("only")], { audio: wav })), { error: "invalid_request", requests: 0 });
    const full = await wire(summary(...model, [sized(5 * MiB, 1), sized(5 * MiB, 2), sized(2 * MiB, 3)]));
    assert.equal(full.error, undefined);
  }
});

test("foreground history shares the 12 MiB decoded media budget across rows", async () => {
  const heavy = history({ images: [sized(5 * MiB, 3)] });
  heavy[0] = { ...heavy[0], images: [sized(4 * MiB, 1), sized(3 * MiB, 2)] };
  for (const model of [ASTRA, OPUS]) {
    assert.deepEqual(await wire(foreground(...model, heavy)), { error: "invalid_request", requests: 0 });
  }
});
