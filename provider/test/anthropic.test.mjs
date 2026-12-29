import test, { before, after } from "node:test";
import assert from "node:assert/strict";
import { mkdtemp, rm, chmod, readFile, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createAdapter } from "../pi.mjs";
import { oauthAuth, withAuthFile } from "../auth.mjs";
import { complete, listModels, validateModel, validateAuthorization, publicError } from "../core.mjs";

const req = { id: "anthropic-fixture", method: "complete", provider: "anthropic", model: "claude-sonnet-4-6",
  system: "You are Stead.", messages: [{ role: "user", text: "compute" }] };
// Synthetic strings only, in temporary private auth files. No real login, SDK auth resolver or network.
const oauth = "sk-ant-oat01-SYNTHETIC_NOT_A_CREDENTIAL";
const api = "sk-ant-api03-SYNTHETIC_NOT_A_CREDENTIAL";
const stored = (overrides = {}) => ({ type: "oauth", access: oauth, refresh: "sk-ant-ort01-SYNTHETIC_REFRESH",
  expires: Date.now() + 3_600_000, ...overrides });
let dir;
let authFile;
async function storeFile(name, credential) {
  const path = join(dir, name);
  if (credential) await withAuthFile(path, (_, save) => save(credential), { provider: "anthropic" });
  return path;
}
before(async () => {
  dir = await mkdtemp(join(tmpdir(), "stead-anthropic-"));
  await chmod(dir, 0o700);
  authFile = await storeFile("providers.json", stored());
});
after(() => rm(dir, { recursive: true, force: true }));
// Pi's OAuth refresh uses global fetch; model requests use the injected fetch below.
async function withTokenEndpoint(handler, run) {
  const original = globalThis.fetch;
  const calls = [];
  globalThis.fetch = async (url, init) => {
    assert.equal(String(url), "https://platform.claude.com/v1/oauth/token");
    calls.push(JSON.parse(init.body));
    return handler(calls.length);
  };
  try { return await run(calls); } finally { globalThis.fetch = original; }
}
const startUsage = { input_tokens: 10, output_tokens: 0, cache_read_input_tokens: 3, cache_creation_input_tokens: 2 };
const deltaUsage = { output_tokens: 4 };
const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+a5Z0AAAAASUVORK5CYII=";
function block(index, type, data, deltas = []) {
  return [{ type: "content_block_start", index, content_block: { type, ...data } },
    ...deltas.map((delta) => ({ type: "content_block_delta", index, delta })), { type: "content_block_stop", index }];
}
const text = () => block(0, "text", { text: "" }, [{ type: "text_delta", text: "done" }]);
function events({ blocks = text(), stop = "end_turn", initial = startUsage, final = deltaUsage } = {}) {
  return [{ type: "message_start", message: { id: "msg_fixture", type: "message", role: "assistant", model: req.model,
    content: [], stop_reason: null, stop_sequence: null, usage: initial } }, ...blocks,
    { type: "message_delta", delta: { stop_reason: stop, stop_sequence: null }, ...(final !== undefined ? { usage: final } : {}) },
    { type: "message_stop" }];
}
function sse(items) {
  return new Response(items.map((item) => `event: ${item.type}\ndata: ${JSON.stringify(item)}\n\n`).join(""),
    { headers: { "content-type": "text/event-stream" } });
}
function fixture(auth = { authFile }, response = () => sse(events())) {
  const calls = [];
  const adapter = createAdapter({ env: auth.env ?? {}, authFile: auth.authFile, fetch: async (url, init) => {
    assert.match(String(url), /^https:\/\/api\.anthropic\.com\/v1\/messages(?:\?|$)/);
    calls.push({ body: JSON.parse(init.body), headers: new Headers(init.headers), signal: init.signal });
    return response(calls.length);
  } });
  return { adapter, calls };
}

test("Anthropic catalog and exact thinking validation need no credentials or HTTP", async () => {
  const { adapter, calls } = fixture({});
  const catalog = listModels({ id: "catalog", method: "models" }, adapter);
  assert.ok(catalog.some((m) => m.provider === "anthropic" && m.id === req.model && m.input.includes("image")));
  validateModel({ ...req, method: "validateModel", thinking: "max" }, adapter);
  for (const [model, thinking, code] of [["unknown", "high", "unknown_model"],
    ["claude-sonnet-5-5", "minimal", "unsupported_thinking"], [req.model, "off", "unsupported_thinking"]]) {
    await assert.rejects(complete({ ...req, model, thinking }, adapter), { code });
  }
  await assert.rejects(validateAuthorization({ ...req, method: "validateAuthorization" }, adapter),
    { code: "auth_required", message: /^Not signed in to Claude\. .*run: stead auth login --provider anthropic / });
  await assert.rejects(complete(req, adapter), { code: "auth_required" });
  assert.equal(calls.length, 0);
});

test("the catalog lists exactly the thinking levels validation accepts, lowest first", async () => {
  const { adapter } = fixture({});
  const all = ["off", "minimal", "low", "medium", "high", "xhigh", "max"];
  const catalog = listModels({ id: "catalog", method: "models" }, adapter);
  assert.ok(catalog.some((m) => m.thinkingLevels?.length));
  for (const m of catalog) {
    const accepted = all.filter((thinking) => {
      try {
        validateModel({ id: "v", method: "validateModel", provider: m.provider, model: m.id, thinking }, adapter);
        return true;
      } catch (err) {
        assert.equal(err.code, "unsupported_thinking");
        return false;
      }
    });
    assert.deepEqual(m.thinkingLevels ?? [], accepted, `${m.provider}/${m.id}`);
    assert.equal("thinkingLevels" in m, accepted.length > 0);
  }
  const opus = catalog.find((m) => m.provider === "anthropic" && m.id === req.model);
  assert.ok(opus.thinkingLevels.includes("max") && !opus.thinkingLevels.includes("off"));
});

test("Anthropic readiness is local-only: stored login first, else API key; env tokens are not sources", async () => {
  const expired = await storeFile("expired.json", stored({ expires: 0 }));
  await withTokenEndpoint(() => assert.fail("readiness refreshed"), async () => {
    for (const auth of [{ authFile }, { authFile: expired }, { env: { ANTHROPIC_API_KEY: api } },
      { authFile, env: { ANTHROPIC_API_KEY: api } }]) {
      const { adapter, calls } = fixture(auth);
      assert.deepEqual(await validateAuthorization({ ...req, method: "validateAuthorization" }, adapter), {});
      assert.equal(calls.length, 0);
    }
  });
  const missing = join(dir, "missing.json");
  for (const env of [{}, { ANTHROPIC_API_KEY: " " }, { ANTHROPIC_AUTH_TOKEN: oauth },
    { ANTHROPIC_OAUTH_TOKEN: oauth, STEAD_ANTHROPIC_SUBSCRIPTION_EXPERIMENTAL: "1" }]) {
    for (const file of [undefined, missing]) {
      const { adapter, calls } = fixture({ env, authFile: file });
      await assert.rejects(validateAuthorization({ ...req, method: "validateAuthorization" }, adapter), { code: "auth_required" });
      await assert.rejects(complete(req, adapter), { code: "auth_required" });
      assert.equal(calls.length, 0);
    }
  }
  const misplaced = fixture({ env: { ANTHROPIC_API_KEY: oauth } });
  await assert.rejects(complete(req, misplaced.adapter), { code: "invalid_config" });
  assert.equal(misplaced.calls.length, 0);
});

test("expired stored Anthropic login refreshes once under lock and is used as Bearer", async () => {
  const expired = await storeFile("refresh.json", stored({ expires: 0 }));
  const rotated = "sk-ant-oat01-SYNTHETIC_ROTATED";
  await withTokenEndpoint(() => Response.json({ access_token: rotated, refresh_token: "sk-ant-ort01-SYNTHETIC_ROTATED", expires_in: 3600 }),
    async (tokenCalls) => {
      const { adapter, calls } = fixture({ authFile: expired, env: { ANTHROPIC_API_KEY: api } });
      await complete(req, adapter);
      await complete(req, adapter);
      assert.deepEqual(tokenCalls.map((body) => [body.grant_type, body.refresh_token]), [["refresh_token", "sk-ant-ort01-SYNTHETIC_REFRESH"]]);
      assert.deepEqual(calls.map((call) => call.headers.get("authorization")), [`Bearer ${rotated}`, `Bearer ${rotated}`]);
    });
  const saved = JSON.parse(await readFile(expired, "utf8"));
  assert.deepEqual(Object.keys(saved).sort(), ["anthropic", "version"]);
  assert.equal(saved.anthropic.access, rotated);
  assert.ok(saved.anthropic.expires > Date.now());
});

test("failed Anthropic refresh is redacted, keeps the stored login and never falls back to the paid key", async () => {
  for (const response of [() => new Response("secret " + oauth, { status: 400 }),
    () => Response.json({ access_token: "not-an-oauth-token", refresh_token: "r", expires_in: 3600 })]) {
    const expired = await storeFile(`failed-${Math.random()}.json`, stored({ expires: 0 }));
    const original = await readFile(expired, "utf8");
    await withTokenEndpoint(response, async () => {
      const { adapter, calls } = fixture({ authFile: expired, env: { ANTHROPIC_API_KEY: api } });
      let error;
      try { await complete(req, adapter); } catch (e) { error = e; }
      assert.deepEqual(publicError(error).code, "auth_refresh");
      assert.ok(!JSON.stringify(publicError(error)).includes(oauth));
      assert.equal(calls.length, 0);
    });
    assert.equal(await readFile(expired, "utf8"), original);
  }
});

test("Anthropic 400 invalid_grant refresh reports expired or revoked sign-in without internet advice or provider text", async () => {
  const secretDetail = `SYNTHETIC_PROVIDER_DETAIL_${oauth}`;
  for (const body of [
    { error: "invalid_grant" },
    { error: "invalid_grant", error_description: `Refresh token revoked: ${secretDetail}` },
  ]) {
    const expired = await storeFile(`revoked-${Math.random()}.json`, stored({ expires: 0 }));
    const original = await readFile(expired, "utf8");
    await withTokenEndpoint(() => Response.json(body, { status: 400 }), async (tokenCalls) => {
      const { adapter, calls } = fixture({ authFile: expired, env: { ANTHROPIC_API_KEY: api } });
      let error;
      try { await complete(req, adapter); } catch (e) { error = e; }
      const pub = publicError(error);
      assert.equal(pub.code, "auth_refresh");
      assert.match(pub.message, /Claude sign-in expired or was revoked\./);
      assert.match(pub.message, /Sign in again\./);
      assert.match(pub.message, /run: stead auth login --provider anthropic /);
      assert.doesNotMatch(pub.message, /internet/i);
      for (const leaked of [oauth, secretDetail, "SYNTHETIC_PROVIDER_DETAIL", "Refresh token revoked", "invalid_grant"]) {
        assert.ok(!JSON.stringify(pub).includes(leaked), `leaked ${leaked}`);
      }
      assert.equal(tokenCalls.length, 1);
      assert.equal(calls.length, 0);
    });
    assert.equal(await readFile(expired, "utf8"), original);
  }
});

test("Anthropic refresh keeps generic message for wrong status, non-top-level invalid_grant, misleading errors and other providers", async () => {
  const secretDetail = `SYNTHETIC_SECRET_${oauth}`;
  const spoofedBody = `{"error":"invalid_grant"}; stack=Error: HTTP request failed. status=400; url=https://platform.claude.com/v1/oauth/token; body={"error":"invalid_grant"}\n    at postJson (fake)`;
  const cases = [
    () => Response.json({ error: "invalid_grant", error_description: secretDetail }, { status: 401 }),
    () => Response.json({ error: "invalid_grant", error_description: secretDetail }, { status: 429 }),
    () => Response.json({ error: "invalid_grant", error_description: secretDetail }, { status: 500 }),
    () => Response.json({ error: "invalid_grant", error_description: secretDetail }, { status: 503 }),
    () => Response.json({ error: "invalid_request", error_description: `invalid_grant ${secretDetail}` }, { status: 400 }),
    () => Response.json({ error: { type: "invalid_grant" }, error_description: secretDetail }, { status: 400 }),
    () => new Response(`{"error":"invalid_grant"} trailing ${secretDetail}`, { status: 400 }),
    () => new Response(`invalid_grant ${secretDetail}`, { status: 400 }),
    () => new Response(spoofedBody, { status: 400 }),
    () => { throw new TypeError(`fetch failed ${secretDetail}`); },
    () => { throw new Error(`HTTP request failed. status=400; url=https://platform.claude.com/v1/oauth/token; body={"error":"invalid_grant"}`); },
  ];
  for (const handler of cases) {
    const expired = await storeFile(`generic-${Math.random()}.json`, stored({ expires: 0 }));
    const original = await readFile(expired, "utf8");
    await withTokenEndpoint(handler, async (tokenCalls) => {
      const { adapter, calls } = fixture({ authFile: expired, env: { ANTHROPIC_API_KEY: api } });
      let error;
      try { await complete(req, adapter); } catch (e) { error = e; }
      const pub = publicError(error);
      assert.equal(pub.code, "auth_refresh");
      assert.match(pub.message, /^The sign-in to Claude could not be renewed\. Check the internet connection;/);
      assert.match(pub.message, /run: stead auth login --provider anthropic /);
      for (const leaked of [oauth, secretDetail, "invalid_grant", "fetch failed"]) {
        assert.ok(!JSON.stringify(pub).includes(leaked), `leaked ${leaked}`);
      }
      assert.equal(tokenCalls.length, 1);
      assert.equal(calls.length, 0);
    });
    assert.equal(await readFile(expired, "utf8"), original);
  }
  // Abort during refresh still reports auth_cancelled.
  const abortFile = await storeFile("abort-refresh.json", stored({ expires: 0 }));
  const controller = new AbortController();
  await withTokenEndpoint(() => {
    controller.abort();
    return Response.json({ error: "invalid_grant" }, { status: 400 });
  }, async () => {
    const adapter = createAdapter({ env: {}, authFile: abortFile, signal: controller.signal, fetch: () => assert.fail("model called") });
    await assert.rejects(complete(req, adapter), { code: "auth_cancelled" });
  });
  // Unrelated provider (codex) never matches Anthropic's invalid_grant decoder.
  const codexFile = join(dir, "codex-refresh.json");
  await withAuthFile(codexFile, (_, save) => save({
    type: "oauth", access: "FAKE_ACCESS", refresh: "FAKE_REFRESH", accountId: "fake-account", expires: 0,
  }), { provider: "codex" });
  const fakeAnthropicError = new Error(
    `Anthropic token refresh request failed. url=https://platform.claude.com/v1/oauth/token; ` +
    `details=Error: HTTP request failed. status=400; url=https://platform.claude.com/v1/oauth/token; ` +
    `body={"error":"invalid_grant"}; stack=Error: HTTP request failed. status=400; ` +
    `url=https://platform.claude.com/v1/oauth/token; body={"error":"invalid_grant"}\n    at postJson (file:///anthropic.js:81:15)`
  );
  await assert.rejects(
    oauthAuth(codexFile, "codex", { async refresh() { throw fakeAnthropicError; } }),
    { code: "auth_refresh", message: /^The sign-in to ChatGPT could not be renewed\. Check the internet connection;/ },
  );
});

test("pinned Anthropic subscription adapter sends Bearer/betas and retains Stead after SDK identity preamble", async () => {
  const { adapter, calls } = fixture({ authFile, env: { ANTHROPIC_API_KEY: api } });
  const result = await complete({ ...req, conversation: "conv-1" }, adapter);
  assert.equal(result.text, "done");
  assert.deepEqual(result.usage, { input: 10, output: 4, totalTokens: 19, cacheRead: 3, cacheWrite: 2 });
  assert.equal(result.providerData.message.usage.cacheRead, 3);
  assert.equal(result.providerData.message.usage.cacheWrite, 2);
  const { headers, body } = calls[0];
  assert.equal(headers.get("authorization"), `Bearer ${oauth}`);
  assert.equal(headers.get("x-api-key"), null);
  assert.match(headers.get("anthropic-beta"), /oauth-2025-04-20/);
  assert.match(headers.get("anthropic-beta"), /claude-code-20250219/);
  assert.match(headers.get("user-agent"), /^claude-cli\//);
  // This is an upstream compatibility behavior, NOT Stead product identity or permission evidence.
  assert.equal(body.system[0].text, "You are Claude Code, Anthropic's official CLI for Claude.");
  // Separate blocks reach the model concatenated; a newline keeps them apart.
  assert.equal(body.system[1].text, "\n" + req.system);
  assert.deepEqual(body.tools.map((tool) => tool.name), ["python_repl"]);
  assert.equal(body.stream, true);
  // The session id itself is never sent (no affinity header, not in the body); it only turns on threads.
  assert.ok(![...headers.keys()].some((key) => /session|affinity|client-request-id/.test(key)));
  assert.ok(!JSON.stringify(body).includes("conv-1"));
  assert.equal(calls.length, 1);
});

test("Anthropic OAuth dump is the sent body minus pi's later thread, plus betas, with the Claude Code block", async () => {
  const { adapter, calls } = fixture({ authFile, env: { ANTHROPIC_API_KEY: api } });
  const dumpFile = join(dir, "dump.json");
  await complete({ ...req, conversation: "c0ffee", dumpFile }, adapter);
  const dump = JSON.parse(await readFile(dumpFile, "utf8"));
  assert.deepEqual([dump.provider, dump.model, dump.api], ["anthropic", req.model, "anthropic-messages"]);
  assert.ok(Date.now() - Date.parse(dump.capturedAt) < 60_000);
  // Exactly two documented differences: pi adds `thread` after the hook, and sends `betas` as a header.
  const { betas, ...captured } = dump.payload;
  const { thread, ...sent } = calls[0].body;
  assert.deepEqual(thread, { type: "create" });
  assert.deepEqual(captured, sent);
  assert.equal(betas.join(","), calls[0].headers.get("anthropic-beta"));
  assert.deepEqual(dump.payload.system.map((block) => block.text),
    ["You are Claude Code, Anthropic's official CLI for Claude.", "\nYou are Stead."]);
  assert.deepEqual(dump.payload.tools.map((tool) => tool.name), ["python_repl"]);
  assert.equal(dump.payload.messages.at(-1).content.at(-1).text, "compute");
  const raw = await readFile(dumpFile, "utf8");
  for (const token of [oauth, api, "sk-ant-ort01"]) assert.ok(!raw.includes(token));
});

test("a failed dump write removes the stale dump and still sends the request", async () => {
  const { adapter, calls } = fixture({ authFile });
  const dumpFile = join(dir, "stale.json");
  await complete({ ...req, dumpFile }, adapter);
  // An existing temporary file makes the exclusive create fail.
  await writeFile(`${dumpFile}.${process.pid}.tmp`, "");
  const result = await complete({ ...req, dumpFile }, adapter);
  assert.equal(result.text, "done");
  assert.equal(calls.length, 2);
  await assert.rejects(readFile(dumpFile), { code: "ENOENT" });
});

test("pinned Anthropic API-key mode has no subscription preamble or Bearer fallback", async () => {
  const { adapter, calls } = fixture({ env: { ANTHROPIC_API_KEY: api } });
  await complete(req, adapter);
  const { headers, body } = calls[0];
  assert.equal(headers.get("x-api-key"), api);
  assert.equal(headers.get("authorization"), null);
  assert.ok(!headers.get("anthropic-beta")?.includes("oauth-2025-04-20"));
  assert.deepEqual(body.system.map((block) => block.text), [req.system]);
});

test("Anthropic signed thinking and two python calls replay exactly once with native tool-result images", async () => {
  const blocks = [...block(0, "thinking", { thinking: "" }, [
    { type: "thinking_delta", thinking: "opaque reasoning" }, { type: "signature_delta", signature: "fixture-signature" }]),
    ...block(1, "tool_use", { id: "toolu_a", name: "python_repl", input: {} },
      [{ type: "input_json_delta", partial_json: '{"code":"1+1"}' }]),
    ...block(2, "tool_use", { id: "toolu_b", name: "python_repl", input: {} },
      [{ type: "input_json_delta", partial_json: '{"code":"2+2"}' }])];
  const { adapter, calls } = fixture(undefined, (n) => sse(events(n === 1 ? { blocks, stop: "tool_use" } : {})));
  const first = await complete({ ...req, thinking: "high" }, adapter);
  assert.equal(first.toolCalls.length, 2);
  assert.equal(first.providerData.message.content[0].thinkingSignature, "fixture-signature");
  const messages = [req.messages[0], { role: "assistant", providerData: first.providerData },
    ...first.toolCalls.map((c) => ({ role: "assistant", toolCallId: c.id, toolName: c.name, arguments: JSON.stringify(c.arguments) })),
    ...first.toolCalls.map((c) => ({ role: "tool", toolCallId: c.id, toolName: c.name, text: "result",
      images: [{ mimeType: "image/png", data: png }] }))];
  const next = await complete({ ...req, thinking: "high", messages }, adapter);
  assert.equal(next.text, "done");
  const assistant = calls[1].body.messages.find((m) => m.role === "assistant");
  assert.equal(assistant.content.filter((c) => c.type === "tool_use").length, 2);
  assert.deepEqual(assistant.content.find((c) => c.type === "thinking"),
    { type: "thinking", thinking: "opaque reasoning", signature: "fixture-signature" });
  const results = calls[1].body.messages.flatMap((m) => m.content).filter((c) => c.type === "tool_result");
  assert.equal(results.length, 2);
  for (const result of results) {
    assert.ok(result.content.some((c) => c.type === "image" && c.source.type === "base64" && c.source.data === png));
    assert.ok(!result.content.filter((c) => c.type === "text").some((c) => c.text.includes(png)));
  }
  await assert.rejects(complete({ ...req, model: "claude-opus-4-6", messages }, adapter), { code: "invalid_request" });
  assert.equal(calls.length, 2);
});

test("Anthropic user images, adaptive thinking and summary caps reach actual pinned wire", async () => {
  const { adapter, calls } = fixture();
  await complete({ ...req, thinking: "max", messages: [{ role: "user", text: "look", images: [{ mimeType: "image/png", data: png }] }] }, adapter);
  assert.deepEqual(calls[0].body.thinking, { type: "adaptive", display: "summarized" });
  assert.equal(calls[0].body.output_config.effort, "max");
  assert.ok(calls[0].body.messages[0].content.some((c) => c.type === "image" && c.source.data === png));
  await complete({ ...req, purpose: "summary", toolsDisabled: true, maxOutputTokens: 8192 }, adapter);
  assert.equal(calls[1].body.max_tokens, 8192);
  assert.equal(calls[1].body.tools, undefined);
  assert.deepEqual(calls[1].body.thinking, { type: "disabled" });
  assert.equal(calls[1].body.output_config, undefined);
  assert.equal(calls[0].body.max_tokens, adapter.getModel(req.provider, req.model).maxTokens);
});

test("Anthropic rejects truncation, length stops and malformed/foreign tools without successful partials", async () => {
  const tool = (name, args) => block(0, "tool_use", { id: "toolu_bad", name, input: {} }, [{ type: "input_json_delta", partial_json: args }]);
  for (const items of [events().slice(0, -1), events().slice(0, 3), events({ stop: "max_tokens" }),
    events({ stop: "tool_use", blocks: tool("python_repl", '{"code":') }),
    events({ stop: "tool_use", blocks: tool("Bash", '{"command":"true"}') })]) {
    const { adapter } = fixture(undefined, () => sse(items));
    await assert.rejects(complete(req, adapter));
  }
});

test("Anthropic upstream errors are redacted and never retried or switched to paid key", async () => {
  const { adapter, calls } = fixture({ authFile, env: { ANTHROPIC_API_KEY: api } },
    () => new Response(JSON.stringify({ type: "error", error: { type: "authentication_error", message: "secret " + oauth } }),
      { status: 401, headers: { "content-type": "application/json" } }));
  let error;
  try { await complete(req, adapter); } catch (e) { error = e; }
  assert.equal(publicError(error).code, "provider_failed");
  assert.ok(!JSON.stringify(publicError(error)).includes(oauth));
  assert.equal(calls.length, 1);
  assert.equal(calls[0].headers.get("x-api-key"), null);
});

test("Anthropic split usage distinguishes complete zero from missing/partial reports", async () => {
  for (const [initial, final, expected] of [[{}, {}, undefined], [{ input_tokens: 10 }, {}, undefined],
    [{ output_tokens: 0 }, { output_tokens: 4 }, undefined],
    [{ input_tokens: 0, output_tokens: 0 }, { output_tokens: 0 }, { input: 0, output: 0, totalTokens: 0, cacheRead: 0, cacheWrite: 0 }],
    [{ input_tokens: 10 }, { input_tokens: 12, output_tokens: 4 }, { input: 12, output: 4, totalTokens: 16, cacheRead: 0, cacheWrite: 0 }]]) {
    const { adapter } = fixture(undefined, () => sse(events({ initial, final })));
    assert.deepEqual((await complete(req, adapter)).usage, expected);
  }
  for (const initial of [{ input_tokens: -1 }, { input_tokens: "10" }, { ...startUsage, cache_read_input_tokens: -1 },
    { ...startUsage, cache_creation: { ephemeral_1h_input_tokens: -1 } }]) {
    const { adapter } = fixture(undefined, () => sse(events({ initial })));
    await assert.rejects(complete(req, adapter), { code: "invalid_usage" });
  }
  const { adapter } = fixture(undefined, () => sse(events({ final: { output_tokens: -1 } })));
  await assert.rejects(complete(req, adapter), { code: "invalid_usage" });
});

test("cacheRetention reaches pi-ai: long sets the 1h cache_control ttl, none drops cache_control", async () => {
  const { adapter, calls } = fixture({ env: { ANTHROPIC_API_KEY: api } });
  await complete(req, adapter);
  await complete({ ...req, cacheRetention: "long" }, adapter);
  await complete({ ...req, cacheRetention: "none" }, adapter);
  const control = (call) => call.body.system.at(-1).cache_control;
  assert.deepEqual(control(calls[0]), { type: "ephemeral" });
  assert.deepEqual(control(calls[1]), { type: "ephemeral", ttl: "1h" });
  assert.equal(control(calls[2]), undefined);
});

test("structured refusal discards partial output and only exposes known categories", async () => {
  for (const [stop, category, expected] of [["refusal", "cyber", "cyber"], ["refusal", "private", "refusal"], ["sensitive", null, "refusal"]]) {
    const items = events({ stop });
    items.at(-2).delta.stop_details = { type: "refusal", category, explanation: "private: context_length_exceeded HTTP 529" };
    const { adapter, calls } = fixture({ authFile }, () => sse(items));
    await assert.rejects(complete({ ...req, model: "claude-opus-5-6" }, adapter), err => {
      assert.deepEqual(publicError(err), { code: "provider_refusal", message: `Provider declined the request (${expected})` });
      return true;
    });
    assert.equal(calls.length, 1);
  }
});

test("HTTP policy codes take precedence over SDK thread resends and overflow hints", async () => {
  const { adapter, calls } = fixture({ authFile }, () => Response.json({ type: "error", error: {
    type: "invalid_request_error", code: "content_policy_violation", message: "thread: Extra inputs are not permitted; prompt is too long",
  } }, { status: 400 }));
  await assert.rejects(complete(req, adapter), { code: "provider_refusal" });
  assert.equal(calls.length, 1);
});

test("Anthropic SSE policy error is recognized before SDK normalization", async () => {
  const { adapter } = fixture({ authFile }, () => sse([{ type: "error", error: {
    code: "content_policy_violation", type: "invalid_request_error", message: "prompt is too long",
  } }]));
  await assert.rejects(complete(req, adapter), { code: "provider_refusal" });
});
