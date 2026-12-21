import test, { before, after } from "node:test";
import assert from "node:assert/strict";
import { mkdtemp, rm, chmod } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import * as zlib from "node:zlib";
import { cleanupSessionResources } from "@earendil-works/pi-ai/session-resources";
import { createAdapter, withTemporaryAnthropicModels } from "../pi.mjs";
import { withAuthFile } from "../auth.mjs";
import { complete, listModels, prewarm, validateModel } from "../core.mjs";

const OPUS56 = "claude-opus-5-6";
const OPUS55 = "claude-opus-5-5";
const oauth = "sk-ant-oat01-SYNTHETIC_NOT_A_CREDENTIAL";
const stored = { type: "oauth", access: oauth, refresh: "sk-ant-ort01-SYNTHETIC_REFRESH", expires: Date.now() + 3_600_000 };

let dir;
let authFile;
const globalFetch = globalThis.fetch;

before(async () => {
  globalThis.fetch = () => assert.fail("unexpected network request");
  dir = await mkdtemp(join(tmpdir(), "stead-opus56-"));
  await chmod(dir, 0o700);
  authFile = join(dir, "providers.json");
  await withAuthFile(authFile, (_, save) => save(stored), { provider: "anthropic" });
});

after(async () => {
  globalThis.fetch = globalFetch;
  await rm(dir, { recursive: true, force: true });
});

function block(index, type, data, deltas = []) {
  return [
    { type: "content_block_start", index, content_block: { type, ...data } },
    ...deltas.map((delta) => ({ type: "content_block_delta", index, delta })),
    { type: "content_block_stop", index },
  ];
}

function sse(items) {
  return new Response(
    items.map((item) => `event: ${item.type}\ndata: ${JSON.stringify(item)}\n\n`).join(""),
    { headers: { "content-type": "text/event-stream" } },
  );
}

function reply({ model = OPUS56, blocks, stop = "end_turn" }) {
  return sse([
    {
      type: "message_start",
      message: {
        id: "msg_opus56",
        type: "message",
        role: "assistant",
        model,
        content: [],
        stop_reason: null,
        stop_sequence: null,
        usage: { input_tokens: 12, output_tokens: 0, cache_read_input_tokens: 4, cache_creation_input_tokens: 2 },
      },
    },
    ...blocks,
    { type: "message_delta", delta: { stop_reason: stop, stop_sequence: null }, usage: { output_tokens: 6 } },
    { type: "message_stop" },
  ]);
}

function decodeBody(headers, rawBody) {
  const bytes = headers.get("content-encoding") === "zstd" ? zlib.zstdDecompressSync(rawBody) : rawBody;
  return JSON.parse(typeof bytes === "string" ? bytes : Buffer.from(bytes).toString("utf8"));
}

function fixture(respond) {
  const calls = [];
  const adapter = createAdapter({
    authFile,
    env: {},
    fetch: async (url, init) => {
      assert.match(String(url), /^https:\/\/api\.anthropic\.com\/v1\/messages(?:\?|$)/);
      const headers = new Headers(init.headers);
      const body = decodeBody(headers, init.body);
      calls.push({ url: String(url), headers, body });
      return respond(calls.length, { headers, body });
    },
  });
  return { adapter, calls };
}

test("Opus 5.6 temporary catalog entry matches verified metadata and yields to native entry", () => {
  const adapter = createAdapter({ env: {} });
  const opus55 = adapter.getModel("anthropic", OPUS55);
  const opus56 = adapter.getModel("anthropic", OPUS56);
  assert.ok(opus55 && opus56);
  assert.equal(opus56.id, OPUS56);
  assert.equal(opus56.name, "Claude Opus 5.6");
  assert.equal(opus56.provider, "anthropic");
  assert.equal(opus56.api, "anthropic-messages");
  assert.equal(opus56.contextWindow, 1_000_000);
  assert.equal(opus56.maxTokens, 128_000);
  assert.deepEqual(opus56.cost, { input: 4, output: 20, cacheRead: 0.2, cacheWrite: 5 });
  assert.equal(opus56.reasoning, true);
  assert.deepEqual(opus56.input, ["text", "image"]);
  assert.deepEqual(opus56.compat, {
    forceAdaptiveThinking: true,
    supportsTemperature: false,
    supportsMidConvoEffort: true,
    supportsMidConvoSystemMessages: true,
    supportsMidConvoToolChanges: true,
    supportsStrictTools: true,
  });
  // Ensure cloning did not alias nested objects with Opus 5.5.
  assert.notEqual(opus56.cost, opus55.cost);
  assert.notEqual(opus56.compat, opus55.compat);
  assert.notEqual(opus56.thinkingLevelMap, opus55.thinkingLevelMap);

  const catalog = listModels({ id: "cat", method: "models" }, adapter);
  const listed56 = catalog.filter((m) => m.provider === "anthropic" && m.id === OPUS56);
  assert.equal(listed56.length, 1);
  assert.equal(listed56[0].name, "Claude Opus 5.6");
  assert.equal(listed56[0].contextWindow, 1_000_000);
  assert.deepEqual(listed56[0].thinkingLevels, ["low", "medium", "high", "xhigh", "max"]);

  for (const level of ["low", "medium", "high", "xhigh", "max"]) {
    validateModel({ id: "v", method: "validateModel", provider: "anthropic", model: OPUS56, thinking: level }, adapter);
  }
  for (const level of ["off", "minimal"]) {
    assert.throws(
      () => validateModel({ id: "v", method: "validateModel", provider: "anthropic", model: OPUS56, thinking: level }, adapter),
      { code: "unsupported_thinking" },
    );
  }

  // Native catalog wins automatically when present.
  const native56 = { ...structuredClone(opus55), id: OPUS56, name: "Claude Opus 5.6 (native)", maxTokens: 256_000 };
  const merged = withTemporaryAnthropicModels([opus55, native56]);
  assert.equal(merged.filter((m) => m.id === OPUS56).length, 1);
  assert.equal(merged.find((m) => m.id === OPUS56).name, "Claude Opus 5.6 (native)");
  assert.equal(merged.find((m) => m.id === OPUS56).maxTokens, 256_000);
});

test("Opus 5.6 real serializer sends canonical 5.6 ID, OAuth tools, normal reply, and tool roundtrip", async () => {
  const conversation = "opus56-roundtrip";
  const { adapter, calls } = fixture((n) => {
    if (n === 1) {
      return reply({
        blocks: [
          ...block(0, "thinking", { thinking: "", signature: "" }, [
            { type: "thinking_delta", thinking: "plan" },
            { type: "signature_delta", signature: "sig-turn-1" },
          ]),
          ...block(1, "text", { text: "" }, [{ type: "text_delta", text: "checking" }]),
          ...block(2, "tool_use", { id: "toolu_1", name: "python_repl", input: {} }, [
            { type: "input_json_delta", partial_json: '{"code":"print(42)"}' },
          ]),
        ],
        stop: "tool_use",
      });
    }
    return reply({
      blocks: [
        ...block(0, "thinking", { thinking: "", signature: "" }, [
          { type: "thinking_delta", thinking: "done" },
          { type: "signature_delta", signature: "sig-turn-2" },
        ]),
        ...block(1, "text", { text: "" }, [{ type: "text_delta", text: "answer is 42" }]),
      ],
      stop: "end_turn",
    });
  });

  try {
    const req1 = {
      id: "t1",
      method: "complete",
      provider: "anthropic",
      model: OPUS56,
      thinking: "medium",
      conversation,
      cacheRetention: "long",
      system: "You are Stead.",
      messages: [{ role: "user", text: "compute 42" }],
    };
    const r1 = await complete(req1, adapter);
    assert.equal(r1.text, "checking");
    assert.deepEqual(r1.toolCalls, [{ id: "toolu_1", name: "python_repl", arguments: { code: "print(42)" } }]);
    assert.equal(r1.providerData.model, OPUS56);
    assert.equal(r1.servedModel, undefined);
    // Opus 5.6 on long retention with subscription login emits an opaque prewarmBinding.
    assert.match(r1.prewarmBinding, /^[0-9a-f]{64}$/);

    // Mirror Stead's one-process-per-request bridge so pi does not continue an in-process thread.
    cleanupSessionResources(conversation);

    const req2 = {
      ...req1,
      id: "t2",
      messages: [
        ...req1.messages,
        { role: "assistant", providerData: r1.providerData },
        { role: "tool", toolCallId: "toolu_1", toolName: "python_repl", text: "42\n" },
      ],
    };
    const r2 = await complete(req2, adapter);
    assert.equal(r2.text, "answer is 42");
    assert.deepEqual(r2.toolCalls, []);
    assert.equal(r2.providerData.model, OPUS56);
    assert.equal(r2.prewarmBinding, r1.prewarmBinding);

    assert.equal(calls.length, 2);
    for (const call of calls) {
      assert.equal(call.body.model, OPUS56);
      assert.equal(JSON.stringify(call.body).includes(OPUS55), false);
      assert.equal(call.headers.get("authorization"), `Bearer ${oauth}`);
      const pyTool = call.body.tools.find((t) => t.name === "python_repl");
      assert.ok(pyTool, "python_repl tool serialized");
      assert.deepEqual(pyTool.input_schema, {
        type: "object",
        properties: { code: { type: "string" } },
        required: ["code"],
        additionalProperties: false,
      });
    }
    const turn2ToolResult = calls[1].body.messages.find(
      (m) => m.role === "user" && Array.isArray(m.content) && m.content.some((c) => c.type === "tool_result" && c.tool_use_id === "toolu_1"),
    );
    assert.ok(turn2ToolResult, "tool_result serialized on continuation turn");
  } finally {
    cleanupSessionResources(conversation);
  }
});

test("Opus 5.6 edited/folded history sends thinking-binding-controls beta and drop_block", async () => {
  const conversation = "opus56-folded";
  const { adapter, calls } = fixture(() =>
    reply({
      blocks: [
        ...block(0, "thinking", { thinking: "", signature: "" }, [
          { type: "thinking_delta", thinking: "retained" },
          { type: "signature_delta", signature: "sig-orig" },
        ]),
        ...block(1, "text", { text: "" }, [{ type: "text_delta", text: "ok" }]),
      ],
    }),
  );

  try {
    const req1 = {
      id: "f1",
      method: "complete",
      provider: "anthropic",
      model: OPUS56,
      thinking: "high",
      conversation,
      cacheRetention: "long",
      system: "You are Stead.",
      messages: [{ role: "user", text: "original prefix" }],
    };
    const r1 = await complete(req1, adapter);

    // Mirror Stead's one-process-per-request bridge before sending the edited/folded prefix.
    cleanupSessionResources(conversation);

    // Simulate folded/edited prefix before an earlier assistant turn carrying thinking blocks.
    const req2 = {
      ...req1,
      id: "f2",
      thinking: "max",
      messages: [
        { role: "user", text: "[Folded summary of earlier turns]" },
        { role: "assistant", providerData: r1.providerData },
        { role: "user", text: "continue after fold" },
      ],
    };
    const r2 = await complete(req2, adapter);
    assert.equal(r2.text, "ok");

    assert.equal(calls.length, 2);
    for (const call of calls) {
      assert.equal(call.body.model, OPUS56);
      assert.equal(JSON.stringify(call.body).includes(OPUS55), false);
      const betas = (call.headers.get("anthropic-beta") ?? "").split(",").map((s) => s.trim());
      assert.ok(betas.includes("thinking-binding-controls-2026-08-01"), `missing binding beta in ${betas.join(",")}`);
      assert.deepEqual(call.body.thinking, {
        type: "adaptive",
        display: "summarized",
        block_binding: { prefix_mismatch_behavior: "drop_block" },
      });
    }
    const foldedAssistant = calls[1].body.messages.find((m) => m.role === "assistant");
    assert.ok(
      foldedAssistant?.content?.some((c) => c.type === "thinking" && c.signature === "sig-orig"),
      "preserved thinking block stays in folded history alongside drop_block",
    );
  } finally {
    cleanupSessionResources(conversation);
  }
});

test("Opus 5.6 schema_enforcement_failed fails closed without partial tool calls or retries", async () => {
  const conversation = "opus56-schema-fail";
  const { adapter, calls } = fixture(() =>
    reply({
      blocks: [
        ...block(0, "text", { text: "" }, [{ type: "text_delta", text: "partial" }]),
        ...block(1, "tool_use", { id: "toolu_bad", name: "python_repl", input: {} }, [
          { type: "input_json_delta", partial_json: '{"code":"print(1)"}' },
        ]),
      ],
      stop: "schema_enforcement_failed",
    }),
  );

  try {
    await assert.rejects(
      complete(
        {
          id: "sf1",
          method: "complete",
          provider: "anthropic",
          model: OPUS56,
          thinking: "medium",
          conversation,
          system: "You are Stead.",
          messages: [{ role: "user", text: "run tool" }],
        },
        adapter,
      ),
      { code: "provider_failed" },
    );
    assert.equal(calls.length, 1);
    assert.equal(calls[0].body.model, OPUS56);
  } finally {
    cleanupSessionResources(conversation);
  }
});

test("Opus 5.6 prewarm matches foreground prefix, binds to model/session/token, and leaves 5.5 and other models intact", async () => {
  const conversation = "conv-pw56";
  const warmJson = (model) =>
    new Response(
      JSON.stringify({
        id: "msg_pw",
        type: "message",
        role: "assistant",
        model,
        content: [],
        stop_reason: "max_tokens",
        stop_sequence: null,
        usage: {
          input_tokens: 4,
          output_tokens: 0,
          cache_read_input_tokens: 8000,
          cache_creation_input_tokens: 0,
          cache_creation: { ephemeral_5m_input_tokens: 0, ephemeral_1h_input_tokens: 0 },
        },
      }),
      { status: 200, headers: { "content-type": "application/json" } },
    );

  const req56 = {
    id: "c56",
    method: "complete",
    provider: "anthropic",
    model: OPUS56,
    thinking: "high",
    conversation,
    cacheRetention: "long",
    system: "You are Stead.",
    messages: [{ role: "user", text: "hi" }],
  };

  try {
    const turnFx = fixture(() =>
      reply({
        model: OPUS56,
        blocks: block(0, "text", { text: "" }, [{ type: "text_delta", text: "opus56-ok" }]),
      }),
    );
    const r56 = await complete(req56, turnFx.adapter);
    assert.match(r56.prewarmBinding, /^[0-9a-f]{64}$/);
    cleanupSessionResources(conversation);

    const warmFx = fixture(() => warmJson(OPUS56));
    const pwRes = await prewarm(
      {
        ...req56,
        id: "pw56",
        method: "prewarm",
        prewarmBinding: r56.prewarmBinding,
        prewarmDeadlineMs: Date.now() + 60_000,
      },
      warmFx.adapter,
    );
    assert.deepEqual(pwRes, { usage: { input: 4, output: 0, cacheRead: 8000, cacheWrite: 0, totalTokens: 8004 } });
    assert.equal(warmFx.calls.length, 1);
    const { stream, max_tokens: _m, ...fgPrefix } = turnFx.calls[0].body;
    const { max_tokens: zero, ...pwPrefix } = warmFx.calls[0].body;
    assert.equal(stream, true);
    assert.equal(zero, 0);
    assert.equal(Object.hasOwn(warmFx.calls[0].body, "stream"), false);
    assert.deepEqual(pwPrefix, fgPrefix);
    cleanupSessionResources(conversation);

    // Cross-model binding from 5.6 is rejected on 5.5 without any network call.
    const crossFx = fixture(() => assert.fail("cross-model prewarm must not send"));
    await assert.rejects(
      prewarm(
        {
          ...req56,
          id: "pw55-cross",
          method: "prewarm",
          model: OPUS55,
          prewarmBinding: r56.prewarmBinding,
          prewarmDeadlineMs: Date.now() + 60_000,
        },
        crossFx.adapter,
      ),
      { code: "prewarm_route_changed" },
    );
    assert.equal(crossFx.calls.length, 0);

    // Unlisted models remain unsupported before any network call.
    for (const model of ["claude-opus-5-7", "claude-sonnet-5"]) {
      const badFx = fixture(() => assert.fail("unsupported model must not send"));
      await assert.rejects(
        prewarm(
          {
            ...req56,
            id: "pw-bad",
            method: "prewarm",
            model,
            prewarmBinding: r56.prewarmBinding,
            prewarmDeadlineMs: Date.now() + 60_000,
          },
          badFx.adapter,
        ),
        { code: "unsupported_prewarm" },
      );
      assert.equal(badFx.calls.length, 0);
    }

    // Opus 5.5 still works and still emits its own prewarmBinding.
    const fx55 = fixture(() =>
      reply({
        model: OPUS55,
        blocks: block(0, "text", { text: "" }, [{ type: "text_delta", text: "opus55-ok" }]),
      }),
    );
    const r55 = await complete(
      {
        ...req56,
        id: "c55",
        model: OPUS55,
        conversation: "conv-55",
      },
      fx55.adapter,
    );
    assert.equal(r55.text, "opus55-ok");
    assert.equal(r55.providerData.model, OPUS55);
    assert.match(r55.prewarmBinding, /^[0-9a-f]{64}$/);
    assert.notEqual(r55.prewarmBinding, r56.prewarmBinding);
    assert.equal(fx55.calls.length, 1);
    assert.equal(fx55.calls[0].body.model, OPUS55);
  } finally {
    cleanupSessionResources(conversation);
    cleanupSessionResources("conv-55");
  }
});
