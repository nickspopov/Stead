// The bridge's progress frame: once, on the first model output (thinking, text or tool call), never
// on response headers or keepalive pings, and always before the terminal frame.
import test from "node:test";
import assert from "node:assert/strict";
import { PassThrough } from "node:stream";
import { createAdapter } from "../pi.mjs";
import { serve } from "../bridge.mjs";

const req = { id: "progress", method: "complete", provider: "anthropic", model: "claude-sonnet-4-6",
  system: "You are Stead.", messages: [{ role: "user", text: "compute" }] };
const env = { ANTHROPIC_API_KEY: "synthetic-test-only" };
const sse = (type, data) => `event: ${type}\ndata: ${JSON.stringify(data)}\n\n`;
const start = sse("message_start", { type: "message_start", message: { id: "msg_fixture", type: "message", role: "assistant",
  model: req.model, content: [], stop_reason: null, stop_sequence: null, usage: { input_tokens: 10, output_tokens: 0 } } });
const ping = sse("ping", { type: "ping" });
const block = (content, delta) => [
  sse("content_block_start", { type: "content_block_start", index: 0, content_block: content }),
  sse("content_block_delta", { type: "content_block_delta", index: 0, delta }),
  sse("content_block_stop", { type: "content_block_stop", index: 0 })];
const end = (stop) => [sse("message_delta", { type: "message_delta", delta: { stop_reason: stop, stop_sequence: null }, usage: { output_tokens: 4 } }),
  sse("message_stop", { type: "message_stop" })];
// Each output is its first content block, then the rest of the message.
const outputs = {
  thinking: [block({ type: "thinking", thinking: "" }, { type: "thinking_delta", thinking: "hm" }),
    [...block({ type: "text", text: "" }, { type: "text_delta", text: "done" }).map((s) => s.replace('"index":0', '"index":1')), ...end("end_turn")]],
  text: [block({ type: "text", text: "" }, { type: "text_delta", text: "done" }), end("end_turn")],
  tool: [block({ type: "tool_use", id: "toolu_1", name: "python_repl", input: {} },
    { type: "input_json_delta", partial_json: JSON.stringify({ code: "1 + 1" }) }), end("tool_use")],
};

// The upstream sends headers, message_start and pings, then each part once its gate opens.
function upstream(parts, gates) {
  const enc = new TextEncoder();
  return async (_url, init) => new Response(new ReadableStream({
    async start(c) {
      init.signal?.addEventListener("abort", () => c.error(new Error("aborted")));
      c.enqueue(enc.encode(start + ping + ping));
      for (const [i, part] of parts.entries()) {
        await gates[i];
        for (const chunk of part) c.enqueue(enc.encode(chunk));
      }
      if (parts.length) c.close();
    },
  }), { headers: { "content-type": "text/event-stream" } });
}
const gate = () => { let open; const promise = new Promise((r) => { open = r; }); return { promise, open }; };
function bridge(fetch, signal) {
  const input = new PassThrough();
  const output = new PassThrough();
  const frames = [];
  output.on("data", (chunk) => frames.push(...String(chunk).split("\n").filter(Boolean).map((l) => JSON.parse(l))));
  const served = serve(input, output, createAdapter({ env, signal, fetch }));
  input.write(JSON.stringify(req) + "\n");
  return { frames, close: () => { input.end(); return served; } };
}
const tick = (ms) => new Promise((r) => setTimeout(r, ms));

for (const [kind, parts] of Object.entries(outputs)) {
  test(`${kind} output sends one progress frame before the result`, async () => {
    const gates = [gate(), gate()];
    const b = bridge(upstream(parts, gates.map((g) => g.promise)));
    await tick(200);
    assert.deepEqual(b.frames, [], "headers, message_start and pings are not model output");
    gates[0].open();
    await tick(100);
    assert.deepEqual(b.frames, [{ id: "progress", progress: true }], "the first content block is model output");
    gates[1].open();
    await b.close();
    assert.deepEqual(b.frames[0], { id: "progress", progress: true });
    assert.equal(b.frames.length, 2);
    assert.equal(b.frames[1].ok, true, JSON.stringify(b.frames[1]));
    assert.equal(b.frames[1].result.toolCalls.length, kind === "tool" ? 1 : 0);
  });
}

test("a silent upstream sends no frame until it is aborted", async () => {
  const controller = new AbortController();
  const empty = sse("content_block_start", { type: "content_block_start", index: 0, content_block: { type: "text", text: "" } });
  const b = bridge(upstream([[empty], []], [Promise.resolve(), new Promise(() => {})]), controller.signal);
  await tick(300);
  assert.deepEqual(b.frames, []);
  controller.abort();
  await b.close();
  assert.equal(b.frames.length, 1);
  assert.equal(b.frames[0].ok, false);
});
