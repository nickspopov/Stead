import test from "node:test";
import assert from "node:assert/strict";
import { mkdtemp, chmod, rm } from "node:fs/promises";
import { join } from "node:path";
import { tmpdir } from "node:os";
import * as zlib from "node:zlib";
import { createAdapter, injectAudio } from "../pi.mjs";
import { complete, toContext, listModels } from "../core.mjs";
import { withAuthFile } from "../auth.mjs";

const astra = { provider: "openai-codex", id: "gpt-6.3-astra", api: "openai-codex-responses", input: ["text", "image", "audio"] };
const other = { provider: "openai-codex", id: "gpt-6-sol", api: "openai-codex-responses", input: ["text", "image"] };
const wav = { mimeType: "audio/wav", data: Buffer.from("RIFF\0\0\0\0WAVEfmt ").toString("base64") };
const tiny = { mimeType: "image/png", data: "YQ==" };
const frames = (k) => Array.from({ length: k }, () => tiny);
const call = { role: "assistant", toolCallId: "call_a|fc_a", toolName: "python_repl", arguments: '{"code":"stead.video.view()"}' };
const result = (extra) => ({ role: "tool", toolCallId: "call_a|fc_a", toolName: "python_repl", text: "page", ...extra });
const request = (model, messages) => ({ id: "r1", method: "complete", provider: model.provider, model: model.id, system: "system", messages });

test("tool-result audio and video pages are accepted only for gpt-6.3-astra and stay bounded", () => {
  const page = toContext(request(astra, [call, result({ images: frames(10), audio: wav })]), astra).messages.at(-1);
  assert.equal(page.content.length, 11);
  assert.deepEqual(page.audio, wav);
  assert.throws(() => toContext(request(astra, [call, result({ images: frames(11) })]), astra), { code: "invalid_request" });
  assert.throws(() => toContext(request(other, [call, result({ audio: wav })]), other), { code: "unsupported_audio" });
  assert.throws(() => toContext(request(other, [call, result({ images: frames(3) })]), other), { code: "invalid_request" });
  assert.throws(() => toContext(request({ ...other, input: astra.input }, [call, result({ audio: wav })]), { ...other, input: astra.input }),
    { code: "unsupported_audio" });
  assert.throws(() => toContext(request(astra, [{ role: "user", text: "hear", audio: wav }]), astra), { code: "invalid_request" });
  for (const audio of [{ ...wav, mimeType: "audio/mpeg" }, { ...wav, data: "!bad" }, { ...wav, data: "" }]) {
    assert.throws(() => toContext(request(astra, [call, result({ audio })]), astra), { code: "invalid_request" });
  }
  const half = { mimeType: "image/png", data: Buffer.alloc(3 * 1024 * 1024, 1).toString("base64") };
  assert.doesNotThrow(() => toContext(request(other, [{ role: "user", text: "photos", images: [half, half, tiny] }]), other));
  const halfWav = { ...wav, data: Buffer.alloc(3 * 1024 * 1024, 2).toString("base64") };
  assert.throws(() => toContext(request(astra, [call, result({ images: [half], audio: halfWav })]), astra), { code: "invalid_request" });
});

test("the catalog reports audio input only for gpt-6.3-astra", () => {
  const models = listModels({ id: "m", method: "models" }, createAdapter({ env: {} }));
  const withAudio = models.filter((m) => m.input.includes("audio")).map((m) => `${m.provider}/${m.id}`);
  assert.deepEqual(withAudio, ["openai-codex/gpt-6.3-astra"]);
});

function sse() {
  const item = { type: "message", id: "message-test", role: "assistant", status: "completed", content: [{ type: "output_text", text: "heard" }] };
  return [
    { type: "response.output_item.added", item: { ...item, status: "in_progress", content: [] } },
    { type: "response.content_part.added", part: { type: "output_text", text: "" } },
    { type: "response.output_text.delta", delta: "heard" },
    { type: "response.output_item.done", item },
    { type: "response.completed", response: { status: "completed", usage: { input_tokens: 1, output_tokens: 1, total_tokens: 2 } } },
  ].map((e) => `data: ${JSON.stringify(e)}\n\n`).join("");
}

test("actual pinned Codex adds tool audio to its function_call_output on the compressed wire", async (t) => {
  const dir = await mkdtemp(join(tmpdir(), "stead-codex-audio-")); await chmod(dir, 0o700);
  t.after(() => rm(dir, { recursive: true, force: true }));
  const path = join(dir, "auth.json");
  const token = "fake." + Buffer.from(JSON.stringify({ "https://api.openai.com/auth": { chatgpt_account_id: "test-account" } })).toString("base64") + ".fake";
  await withAuthFile(path, async (_, save) => save({ type: "oauth", access: token, refresh: "fake-refresh", accountId: "test-account", expires: Date.now() + 3_600_000 }));
  let body;
  const a = createAdapter({ authFile: path, env: {}, fetch: async (_url, init) => {
    assert.equal(new Headers(init.headers).get("content-encoding"), "zstd");
    body = JSON.parse(zlib.zstdDecompressSync(init.body).toString("utf8"));
    return new Response(sse(), { headers: { "content-type": "text/event-stream" } });
  } });
  const second = { role: "assistant", toolCallId: "call_b|fc_b", toolName: "python_repl", arguments: '{"code":"1"}' };
  const messages = [{ role: "user", text: "watch" }, call, second,
    result({ text: "", images: frames(2), audio: wav }), { role: "tool", toolCallId: "call_b|fc_b", toolName: "python_repl", text: "2" }];
  assert.equal((await complete(request(astra, messages), a)).text, "heard");
  const outputs = Object.fromEntries(body.input.filter((i) => i.type === "function_call_output").map((i) => [i.call_id, i.output]));
  assert.equal(outputs.call_b, "2");
  const media = outputs.call_a.filter((o) => o.type !== "input_text");
  assert.deepEqual(media.map((o) => o.type), ["input_image", "input_image", "input_audio"]);
  assert.deepEqual(media.at(-1), { type: "input_audio", audio_url: `data:audio/wav;base64,${wav.data}` });
  assert.equal(JSON.stringify(body).split("input_audio").length - 1, 1);

});

test("tool audio without a matching function_call_output fails instead of being dropped", () => {
  const context = { messages: [{ role: "toolResult", toolCallId: "call_z|fc_z", toolName: "python_repl", content: [], audio: wav }] };
  const payload = { input: [{ type: "function_call_output", call_id: "call_y", output: "x" }] };
  assert.throws(() => injectAudio(payload, context), { code: "invalid_request" });
});
