import { openaiCodexProvider } from "@earendil-works/pi-ai/providers/openai-codex";
import { kimiCodingProvider } from "@earendil-works/pi-ai/providers/kimi-coding";
import { anthropicProvider } from "@earendil-works/pi-ai/providers/anthropic";
import { lstat } from "node:fs/promises";
import { createHash, timingSafeEqual } from "node:crypto";
import { renameSync, rmSync, writeFileSync } from "node:fs";
import { BridgeError, mediaModel, providerFailure } from "./core.mjs";
import { oauthKey, signInNeeded, withAuthFile } from "./auth.mjs";
import { codexContextSizes } from "./sizes.mjs";
import { viewVideo } from "./video.mjs";
// Inspect protocol fields before the SDK turns refusals into text, length stops or generic errors.
// Only fixed labels may reach diagnostics, never the explanation or arbitrary category strings.
const refusalCategories = new Set(["cyber", "cryptanalysis", "bio", "frontier_llm", "general_harms", "reasoning_extraction"]);
const filterCodes = new Set(["content_filter", "content_policy_violation", "safety_violation", "content_filter_error"]);
function refusal(category) {
  return new BridgeError("provider_refusal", `Provider declined the request (${category})`);
}
function policyError(error) {
  if (filterCodes.has(error?.code) || filterCodes.has(error?.type)) return refusal("content_filter");
}
async function httpRefusal(response) {
  const body = await response.clone().json().catch(() => null);
  return policyError(body?.error);
}
// The Anthropic and chat-completions SDKs consume SSE error frames before
// onProviderStreamEvent. Observe those envelopes without buffering the reply
// or changing the bytes passed to the SDK.
function observeErrors(response, provider, onRefusal) {
  if (!response.body || provider === "openai-codex") return response;
  const decoder = new TextDecoder();
  let pending = "", ended = false;
  function inspect(frame) {
    const lines = frame.split(/\r\n|[\r\n]/);
    const name = lines.findLast(line => line.startsWith("event:"))?.slice(6).trim();
    if (provider === "anthropic" && name !== "error") return;
    const data = lines.filter(line => line.startsWith("data:")).map(line => line.slice(5)).join("\n");
    if (data.trim() === "[DONE]") { ended = true; return; }
    let payload;
    try { payload = JSON.parse(data); } catch { return; }
    const error = policyError(payload?.error ?? (name === "error" ? payload : null));
    if (error) { onRefusal(error); ended = true; }
  }
  const body = response.body.pipeThrough(new TransformStream({
    transform(chunk, controller) {
      if (!ended) {
        const frames = (pending + decoder.decode(chunk, { stream: true })).split(/\r?\n[\r\n]|\r\r/);
        pending = frames.pop();
        for (const frame of frames) {
          inspect(frame);
          if (ended) break;
        }
      }
      controller.enqueue(chunk);
    },
    flush() {
      if (!ended) inspect(pending + decoder.decode());
    },
  }));
  return new Response(body, response);
}
function anthropicRefusal(message) {
  if (message?.stop_reason === "sensitive") return refusal("refusal");
  if (message?.stop_reason === "refusal") {
    const category = message.stop_details?.category;
    return refusal(refusalCategories.has(category) ? category : "refusal");
  }
}
function refusedItem(item) {
  return item?.type === "message" && Array.isArray(item.content) && item.content.some(part => part?.type === "refusal");
}
function streamRefusal(provider, event) {
  if (event?.type === "error") return policyError(event.error) ?? policyError(event);
  if (provider === "anthropic") {
    if (event?.type === "message_delta") return anthropicRefusal(event.delta);
    if (event?.type === "message_start") return anthropicRefusal(event.message);
  } else if (provider === "kimi-coding") {
    const choice = event?.choices?.[0];
    if (choice?.finish_reason === "content_filter") return refusal("content_filter");
    if (typeof choice?.delta?.refusal === "string" && choice.delta.refusal) return refusal("refusal");
    return policyError(event?.error);
  } else if (provider === "openai-codex") {
    switch (event?.type) {
      case "response.refusal.delta": case "response.refusal.done": return refusal("refusal");
      case "response.content_part.added": case "response.content_part.done":
        if (event.part?.type === "refusal") return refusal("refusal");
        break;
      case "response.output_item.added": case "response.output_item.done":
        if (refusedItem(event.item)) return refusal("refusal");
        break;
      case "response.completed": case "response.done": case "response.incomplete": case "response.failed": {
        const response = event.response;
        if (response?.incomplete_details?.reason === "content_filter") return refusal("content_filter");
        if (Array.isArray(response?.output) && response.output.some(refusedItem)) return refusal("refusal");
        return policyError(response?.error);
      }
    }
  }
}
function rawUsageKnown(usage, provider) {
  if (usage === undefined || usage === null) return false;
  if (typeof usage !== "object" || Array.isArray(usage)) throw new BridgeError("invalid_usage", "Provider returned invalid token usage");
  const required = provider === "openai-codex" ? ["input_tokens", "output_tokens", "total_tokens"] : ["prompt_tokens", "completion_tokens", "total_tokens"];
  const counts = [...required.map((key) => usage[key]), usage.total_tokens, usage.cached_tokens, usage.prompt_cache_hit_tokens,
    usage.input_tokens_details?.cached_tokens, usage.input_tokens_details?.cache_write_tokens,
    usage.output_tokens_details?.reasoning_tokens, usage.prompt_tokens_details?.cached_tokens,
    usage.prompt_tokens_details?.cache_write_tokens, usage.completion_tokens_details?.reasoning_tokens];
  if (counts.some((value) => value !== undefined && (!Number.isSafeInteger(value) || value < 0))) {
    throw new BridgeError("invalid_usage", "Provider returned invalid token usage");
  }
  return required.every((key) => Object.hasOwn(usage, key) && usage[key] !== undefined);
}
// Ties a prewarm to the subscription token, conversation and model of the foreground turn that
// wrote the cache, without revealing them; a refreshed/replaced login or another model yields another binding.
export const prewarmBinding = (accessToken, sessionId, modelId) =>
  createHash("sha256").update(`stead-prewarm-binding-v2\0${accessToken}\0${sessionId}\0${modelId}`).digest("hex");
const routeChanged = () => new BridgeError("prewarm_route_changed", "Prewarm needs the unexpired subscription login of the foreground turn; it never refreshes or falls back to an API key");
// Anthropic refuses max_tokens 0 with enabled (budget) thinking; adaptive thinking stays as built. The
// prefix must be written with the explicit 1h TTL the foreground request uses.
function checkPrewarmBody(params) {
  if (params.thinking?.type === "enabled") {
    throw new BridgeError("unsupported_prewarm", "Prewarm does not support budget thinking; it would change the cached prefix");
  }
  const markers = [];
  JSON.stringify(params, (key, value) => { if (key === "cache_control") markers.push(value); return value; });
  if (!markers.length || markers.some((m) => m?.type !== "ephemeral" || m.ttl !== "1h" || Object.keys(m).length !== 2)) {
    throw new BridgeError("unsupported_prewarm", "Prewarm needs explicit 1h cache breakpoints");
  }
}
const invalidPrewarm = (message) => new BridgeError("invalid_prewarm", message);
const count = (value) => Number.isSafeInteger(value) && value >= 0;
async function prewarmUsage(response, model) {
  if (!response.ok) {
    const declined = await httpRefusal(response);
    if (declined) throw declined;
    throw providerFailure({ error: { errorMessage: `${response.status} ${await response.text()}` } });
  }
  let message;
  try { message = await response.json(); } catch { throw invalidPrewarm("Provider returned an unreadable prewarm reply"); }
  if (message?.type !== "message" || message.role !== "assistant") throw invalidPrewarm("Provider returned an unreadable prewarm reply");
  const declined = anthropicRefusal(message);
  if (declined) throw declined;
  if (message.model !== model.id) throw invalidPrewarm("Provider served another model for the prewarm");
  if (!Array.isArray(message.content) || message.content.length || message.stop_reason !== "max_tokens") {
    throw invalidPrewarm("Provider generated content during the prewarm");
  }
  const u = message.usage;
  if (![u?.input_tokens, u?.output_tokens, u?.cache_read_input_tokens, u?.cache_creation_input_tokens].every(count)) {
    throw invalidPrewarm("Provider reported no valid prewarm usage");
  }
  if (u.output_tokens !== 0) throw invalidPrewarm("Provider generated output during the prewarm");
  if (u.cache_creation?.ephemeral_5m_input_tokens > 0) throw invalidPrewarm("Provider wrote a 5 minute cache entry during the prewarm");
  const usage = { input: u.input_tokens, output: 0, cacheRead: u.cache_read_input_tokens, cacheWrite: u.cache_creation_input_tokens };
  return { ...usage, totalTokens: usage.input + usage.cacheRead + usage.cacheWrite };
}
// Pi serializes tool outputs without audio, so each audio joins its tool output by call ID
// (Codex IDs are "call|item"; the wire uses the call part).
export function injectAudio(payload, context) {
  const audio = new Map(context.messages.filter((m) => m.role === "toolResult" && m.audio)
    .map((m) => [m.toolCallId.split("|")[0], m.audio]));
  if (!audio.size) return;
  for (const item of payload.input) {
    const clip = item.type === "function_call_output" && audio.get(item.call_id);
    if (!clip) continue;
    audio.delete(item.call_id);
    if (typeof item.output === "string") item.output = [{ type: "input_text", text: item.output }];
    item.output.push({ type: "input_audio", audio_url: `data:${clip.mimeType};base64,${clip.data}` });
  }
  if (audio.size) throw new BridgeError("invalid_request", "Tool audio has no matching tool output");
}
// The dump is a diagnostic: a failed write must not fail the model request, nor leave an older file
// that would pass for this request.
function writeDump(path, dump) {
  const temporary = `${path}.${process.pid}.tmp`;
  try {
    writeFileSync(temporary, JSON.stringify(dump) + "\n", { mode: 0o600, flag: "wx" });
    renameSync(temporary, path);
  } catch (error) {
    process.stderr.write(`warning: request dump not written: ${error.code ?? "error"}\n`);
    for (const stale of [temporary, path]) {
      try { rmSync(stale, { force: true }); } catch { /* nothing more to do */ }
    }
  }
}
const withAudio = (model) => mediaModel(model) ? { ...model, input: [...model.input, "audio"] } : model;
// Temporary catalog entry until pinned @earendil-works/pi-ai publishes Claude Opus 5.6.
// Reuses verified matching Opus 5.5 metadata; native catalog wins automatically once present.
export function withTemporaryAnthropicModels(models) {
  if (models.some((m) => m.id === "claude-opus-5-6")) return models;
  const index = models.findIndex((m) => m.id === "claude-opus-5-5");
  if (index === -1) return models;
  const opus56 = { ...structuredClone(models[index]), id: "claude-opus-5-6", name: "Claude Opus 5.6" };
  return [...models.slice(0, index + 1), opus56, ...models.slice(index + 1)];
}
export function createAdapter({ authFile, env = process.env, signal = new AbortController().signal, fetch } = {}) {
  const providers = new Map([
    ["openai-codex", openaiCodexProvider()], ["kimi-coding", kimiCodingProvider()],
    ["anthropic", anthropicProvider()],
  ]);
  const modelsFor = (name) => {
    const raw = providers.get(name)?.getModels() ?? [];
    return (name === "anthropic" ? withTemporaryAnthropicModels(raw) : raw).map(withAudio);
  };
  const keyFor = async (model, refresh = true) => {
    if (model.provider === "anthropic") {
      // A stored subscription login wins; its refresh failure never falls back to a paid key.
      // No auth file (for example API-key-only homes) means no stored login.
      const hasStore = authFile && await lstat(authFile).then(() => true, (error) => error.code !== "ENOENT");
      const subscription = hasStore && await (refresh
        ? oauthKey(authFile, "anthropic", providers.get("anthropic").auth.oauth, signal)
        : withAuthFile(authFile, async (credential) => credential?.access, { signal, provider: "anthropic" }));
      if (subscription) return subscription;
      const apiKey = env.ANTHROPIC_API_KEY;
      if (typeof apiKey === "string" && apiKey.trim()) {
        if (/sk-ant-oat/.test(apiKey)) {
          throw new BridgeError("invalid_config", "ANTHROPIC_API_KEY holds a subscription token; use stead auth login --provider anthropic");
        }
        return apiKey;
      }
      throw signInNeeded("anthropic");
    }
    if (model.provider === "kimi-coding") {
      const apiKey = env.KIMI_API_KEY;
      if (typeof apiKey !== "string" || !apiKey.trim()) {
        throw new BridgeError("auth_required", "Kimi needs an API key: start Stead with KIMI_API_KEY set");
      }
      return apiKey;
    }
    if (!authFile) throw signInNeeded("codex");
    const key = await oauthKey(authFile, "codex", providers.get(model.provider).auth.oauth, signal);
    if (!key) throw signInNeeded("codex");
    return key;
  };
  return {
    // Anthropic readiness is local-only; Codex keeps its existing refresh-on-check behavior.
    async checkAuthorization(model) { await keyFor(model, model.provider !== "anthropic"); },
    getModels() { return [...providers.keys()].flatMap(modelsFor); },
    getModel(provider, id) { return modelsFor(provider).find((m) => m.id === id); },
    videoView(video) { return viewVideo(video, { authFile, oauth: providers.get("openai-codex").auth.oauth, fetch, signal }); },
    contextSizes() { return codexContextSizes({ authFile, baseUrl: providers.get("openai-codex").baseUrl, fetch, signal }); },
    // An Anthropic foreground request as pi builds it, sent once without streaming and with max_tokens 0.
    async prewarm(model, context, { reasoning, sessionId, binding, deadlineMs }) {
      // Read the stored login as is: a refresh would be a second request outside the deadline, and the
      // refreshed token no longer matches the binding anyway.
      const credential = authFile && await withAuthFile(authFile, async (c) => c, { signal, provider: "anthropic" });
      if (!credential || credential.expires <= Date.now() + 60_000) throw routeChanged();
      const expected = Buffer.from(prewarmBinding(credential.access, sessionId, model.id), "hex");
      if (!timingSafeEqual(expected, Buffer.from(binding, "hex"))) throw routeChanged();
      let sent = false;
      let failure;
      let usage;
      const transport = async (url, init) => {
        try {
          if (sent) throw invalidPrewarm("Prewarm attempted a second provider request");
          sent = true;
          // Pi always streams and clamps max_tokens to a minimum, so both are set on the body pi built.
          const params = JSON.parse(init.body);
          checkPrewarmBody(params);
          delete params.stream;
          if (Date.now() >= deadlineMs) throw new BridgeError("prewarm_expired", "Prewarm deadline passed before sending");
          const response = await (fetch ?? globalThis.fetch)(url, { ...init, body: JSON.stringify({ ...params, max_tokens: 0 }), redirect: "error" });
          if (response.redirected || (response.status >= 300 && response.status < 400)) throw invalidPrewarm("Provider redirected the prewarm request");
          usage = await prewarmUsage(response, model);
        } catch (error) {
          failure ??= error instanceof BridgeError ? error : new BridgeError("provider_failed", "Provider request failed or was cancelled");
        }
        // Pi must not parse the non-streaming reply; this ends its request.
        throw new Error("prewarm reply consumed");
      };
      for await (const _ of this.stream(model, context, { reasoning, sessionId, cacheRetention: "long" }, { transport, apiKey: credential.access })) {
        if (failure) throw failure;
      }
      if (failure) throw failure;
      if (!usage) throw invalidPrewarm("Provider returned no prewarm reply");
      return usage;
    },
    async *stream(model, context, { reasoning, maxTokens, sessionId, cacheRetention, dumpFile } = {}, { transport = fetch, apiKey } = {}) {
      const provider = providers.get(model.provider);
      apiKey ??= await keyFor(model);
      // Pi pre-fills zero counters even when the service reports no usage.
      let usageReported = false;
      let usageError;
      let payloadError;
      let anthropicInputReported = false;
      let anthropicOutputReported = false;
      let declined;
      let httpStatus;
      // Some SDKs discard the error code on HTTP rejection. Leave the original response for their parser.
      const send = async (url, init) => {
        if (declined) throw declined;
        const response = await (transport ?? globalThis.fetch)(url, init);
        httpStatus = response.ok ? undefined : response.status;
        if (response.ok) return observeErrors(response, model.provider, error => { declined = error; });
        declined = await httpRefusal(response);
        return response;
      };
      const onProviderStreamEvent = (event) => {
        declined ??= streamRefusal(model.provider, event);
        if (declined) throw declined;
        if (model.provider === "anthropic") {
          // Anthropic splits usage across message_start and message_delta;
          // it has no total_tokens. Pi sums uncached input/output/cache counts.
          const usage = event?.type === "message_start" ? event.message?.usage
            : event?.type === "message_delta" ? event.usage : undefined;
          if (usage === undefined || usage === null) return;
          const counts = [usage.input_tokens, usage.output_tokens,
            usage.cache_read_input_tokens, usage.cache_creation_input_tokens,
            usage.cache_creation?.ephemeral_5m_input_tokens, usage.cache_creation?.ephemeral_1h_input_tokens,
            usage.output_tokens_details?.thinking_tokens];
          if (typeof usage !== "object" || Array.isArray(usage) || counts.some((value) =>
            value !== undefined && value !== null && (!Number.isSafeInteger(value) || value < 0))) {
            usageError = new BridgeError("invalid_usage", "Provider returned invalid token usage");
          }
          if (usage.input_tokens != null) anthropicInputReported = true;
          if (event.type === "message_delta" && usage.output_tokens != null) anthropicOutputReported = true;
          usageReported = anthropicInputReported && anthropicOutputReported;
          return;
        }
        const rawUsage = model.provider === "openai-codex"
          ? (["response.done", "response.completed", "response.incomplete"].includes(event?.type) ? event.response?.usage : undefined)
          : (event?.usage ?? event?.choices?.[0]?.usage);
        if (rawUsage === undefined || rawUsage === null) return;
        try { usageReported = rawUsageKnown(rawUsage, model.provider); }
        catch (error) { usageError = error; }
      };
      // No upstream retries: the Go engine owns retry and interruption policy.
      for await (const event of provider.streamSimple(model, context, {
        apiKey, signal, fetch: send,
        // Internal summary minimum may be "off". Pi's Anthropic simple API
        // otherwise treats that truthy string as enabled/high thinking.
        reasoning: model.provider === "anthropic" && reasoning === "off" ? undefined : reasoning,
        onProviderStreamEvent, maxRetries: 0, transport: "sse",
        // Pi's request body after it adds its own system blocks and tools, captured just before sending.
        // It carries no auth headers or tokens. Differences from the wire (README, dumpFile): Anthropic
        // `betas` is sent as a header, and pi then adds `thread` to the Anthropic body.
        onPayload: (payload) => {
          try { injectAudio(payload, context); } catch (error) { payloadError = error; throw error; }
          // Anthropic shows the model its system blocks concatenated: start Stead's block on a new
          // line after the OAuth Claude Code identity block, which stays byte-identical.
          const [first, second] = model.provider === "anthropic" && Array.isArray(payload.system) ? payload.system : [];
          if (second && !/^\s/.test(second.text) && !/\s$/.test(first.text)) second.text = "\n" + second.text;
          if (dumpFile) writeDump(dumpFile, { provider: model.provider, model: model.id, api: model.api, capturedAt: new Date().toISOString(), payload });
          return payload;
        },
        ...(maxTokens !== undefined ? { maxTokens } : {}),
        // Codex: prompt_cache_key and session-id header. Anthropic: unless retention is none, pi sends
        // `thread: {type: "create"}` (the id itself stays local; the bridge's one process per request never
        // continues a thread). Kimi ignores it under default retention.
        ...(sessionId !== undefined ? { sessionId } : {}),
        // Long requests a 1h Anthropic TTL. Codex sends the same request for short and long.
        ...(cacheRetention !== undefined ? { cacheRetention } : {}),
      })) {
        if (payloadError) throw payloadError;
        if (declined) throw declined;
        if (usageError) throw usageError;
        // Only a stored subscription login is an OAuth token: an environment one is refused in keyFor.
        const binding = event.type === "done" && model.provider === "anthropic" && sessionId !== undefined && /sk-ant-oat/.test(apiKey)
          ? { prewarmBinding: prewarmBinding(apiKey, sessionId, model.id) } : {};
        yield event.type === "done" ? { ...event, usageReported, ...binding }
          : event.type === "error" ? { ...event, httpStatus } : event;
      }
    },
  };
}
