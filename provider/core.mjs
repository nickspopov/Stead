import { isAbsolute } from "node:path";
import { getSupportedThinkingLevels } from "@earendil-works/pi-ai/models";

// Requests carry whole conversations; responses only one turn. Lengths exclude the newline.
export const MAX_REQUEST_FRAME_BYTES = 64 * 1024 * 1024;
export const MAX_RESPONSE_FRAME_BYTES = 16 * 1024 * 1024;
export const MAX_IMAGE_BYTES = 5 * 1024 * 1024;
export const MAX_IMAGES_BYTES = 10 * 1024 * 1024;
// Images per history row: owner input (user) up to 10, a tool result up to 2.
export const MAX_ROW_IMAGES = { user: 10, tool: 2 };
// Only this model reads tool-result audio and video pages: up to 10 frames, all media of the row together
// within MAX_IMAGE_BYTES.
export const MAX_VIDEO_FRAMES = 10;
export const mediaModel = (model) => model.provider === "openai-codex" && model.id === "gpt-6.3-astra";
export const PROVIDERS = new Set(["openai-codex", "kimi-coding", "anthropic"]);
const THINKING_LEVELS = new Set(["minimal", "low", "medium", "high", "xhigh", "max"]);
export class BridgeError extends Error {
  constructor(code, message, upstream) { super(message); this.code = code; if (upstream) this.upstream = upstream; }
}
const invalid = () => { throw new BridgeError("invalid_request", "Invalid completion request or history"); };
const object = (x) => x !== null && typeof x === "object" && !Array.isArray(x);
const nonempty = (x) => typeof x === "string" && x.length > 0;
export function checkCall(call) {
  if (!object(call) || !nonempty(call.id) || call.name !== "python_repl" ||
      !object(call.arguments) || typeof call.arguments.code !== "string" ||
      Object.keys(call.arguments).some((k) => k !== "code") || call.argumentsError) {
    throw new BridgeError("invalid_tool_call", "Provider returned an invalid python_repl call");
  }
  return { id: call.id, name: call.name, arguments: call.arguments };
}
export const TOOL = {
  name: "python_repl",
  description: "Execute Python code in the persistent Python REPL on the owner's local host; top-level await works. Preloaded names:\n- bash(command) starts a fresh bash process per call and returns a handle immediately. Use bash(\"\"\"...\"\"\") with f-strings, not subprocess/os.system: those block the kernel and hide processes from the host. os.chdir and os.environ changes in the kernel apply to later calls. bash(..., persistent=True) only for jobs that must survive restart.\n- await of a handle waits at most 10 seconds by default (yield_after= up to 15) and returns running/exit_code/output/handle; a command still running keeps running.\n- A later [bash-done] host event carries status and exit_code, not output: read that with the handle or stead.call(\"shell.output\", id=...). It does not come when your cell already saw the command finish, or after kill or Stop.\n- edit(path=..., old_str=..., new_str=...) synchronously replaces one exact, unique match in a file; read the file first.\n- attach_image(*paths) shows local images to you.\n- stead.artifacts.publish(path=path) shows a local image or video to the owner next to this step in Desktop, not a chat message.\n- With openai-codex/gpt-6.3-astra, stead.video.view(path=..., upload=True) shows frames and audio of an MP4 and uploads it to OpenAI, so use it only for a video the owner selected; stead.audio.attach(path=...) attaches a WAV.\n- stead: stead.discover(query), stead.describe(method), stead.call(method, **args). await stead.acall(method, **args) or stead.a.<namespace>.<method>(...) run independent calls with asyncio.gather, never dependent mutations. help(stead) lists the namespace shortcuts and positional arguments.",
  parameters: { type: "object", properties: { code: { type: "string" } }, required: ["code"], additionalProperties: false },
};
const emptyUsage = () => ({ input: 0, output: 0, cacheRead: 0, cacheWrite: 0, totalTokens: 0,
  cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 } });
function nativeState(state, model) {
  const m = state?.message;
  if (state?.version !== 1 || !object(m) || m.role !== "assistant" ||
      state.provider !== model.provider || state.model !== model.id ||
      m.provider !== model.provider || m.model !== model.id || m.api !== model.api ||
      !Array.isArray(m.content) || !["stop", "toolUse"].includes(m.stopReason)) invalid();
  for (const c of m.content) {
    if (c.type === "toolCall") checkCall(c);
    else if (c.type === "text" && typeof c.text === "string") continue;
    else if (c.type === "thinking" && typeof c.thinking === "string") continue;
    else invalid();
  }
  return m;
}
export function toContext(request, model) {
  if (!object(request) || !nonempty(request.id) || request.id.length > 256 || request.method !== "complete" ||
      !PROVIDERS.has(request.provider) || !nonempty(request.model) ||
      typeof request.system !== "string" || !Array.isArray(request.messages) ||
      (request.toolsDisabled !== undefined && typeof request.toolsDisabled !== "boolean") ||
      (request.purpose !== undefined && (request.purpose !== "summary" || request.toolsDisabled !== true)) ||
      (request.maxOutputTokens !== undefined && (!Number.isSafeInteger(request.maxOutputTokens) || request.maxOutputTokens <= 0)) ||
      (request.conversation !== undefined && !nonempty(request.conversation)) ||
      (request.cacheRetention !== undefined && !["none", "short", "long"].includes(request.cacheRetention)) ||
      (request.contextWindow !== undefined && (!Number.isSafeInteger(request.contextWindow) || request.contextWindow <= 0)) ||
      (request.dumpFile !== undefined && (!nonempty(request.dumpFile) || !isAbsolute(request.dumpFile)))) invalid();
  const context = { messages: [{ role: "system", content: request.system, toolsAdded: request.toolsDisabled ? [] : [TOOL], timestamp: 0 }] };
  const nativeByIndex = new Map();
  const representedCalls = new Map();
  for (const [i, row] of request.messages.entries()) {
    if (!object(row) || !["user", "assistant", "tool"].includes(row.role) ||
        (row.text !== undefined && typeof row.text !== "string")) invalid();
    if (row.providerData !== undefined && row.providerData !== null) {
      if (row.role !== "assistant" || !object(row.providerData)) invalid();
      const native = nativeState(row.providerData, model);
      nativeByIndex.set(i, native);
      for (const c of native.content.filter((c) => c.type === "toolCall")) {
        if (representedCalls.has(c.id)) invalid();
        representedCalls.set(c.id, c);
      }
    }
  }
  let imageBytes = 0;
  const media = (data, limit) => {
    if (!nonempty(data) || data.length > Math.ceil(limit / 3) * 4) invalid();
    const bytes = Buffer.from(data, "base64");
    imageBytes += bytes.length;
    if (bytes.length === 0 || bytes.length > limit || imageBytes > MAX_IMAGES_BYTES || bytes.toString("base64") !== data) invalid();
    return bytes.length;
  };
  const imageContent = (row, text) => {
    // An image-only input has no text block: providers reject empty text.
    const content = text.trim() || !row.images?.length ? [{ type: "text", text }] : [];
    if (row.images?.length && !model.input?.includes("image")) {
      throw new BridgeError("unsupported_image", "Selected model does not accept images");
    }
    let rowBytes = 0;
    for (const image of row.images ?? []) {
      if (!object(image) || !["image/jpeg", "image/png", "image/gif", "image/webp"].includes(image.mimeType)) invalid();
      rowBytes += media(image.data, MAX_IMAGE_BYTES);
      content.push({ type: "image", mimeType: image.mimeType, data: image.data });
    }
    if (row.audio !== undefined && row.audio !== null) {
      if (!mediaModel(model)) throw new BridgeError("unsupported_audio", "Selected model does not accept audio");
      if (!object(row.audio) || row.audio.mimeType !== "audio/wav") invalid();
      rowBytes += media(row.audio.data, MAX_IMAGE_BYTES);
    }
    if (row.role === "tool" && (row.audio || row.images?.length > MAX_ROW_IMAGES.tool) && rowBytes > MAX_IMAGE_BYTES) invalid();
    return content;
  };
  const pending = new Map();
  const allCalls = new Set();
  // Canonical call IDs recorded under another provider (for example Codex
  // "call_x|fc_y") may violate the selected provider's ID grammar. Anthropic
  // requires ^[A-Za-z0-9_-]+$; identical mapping on call and result keeps pairs.
  const wireCallId = (id) => model.provider === "anthropic" ? id.replace(/[^A-Za-z0-9_-]/g, "_") : id;
  let canonicalAssistant;
  const appendCalls = (message) => {
    for (const c of message.content.filter((c) => c.type === "toolCall")) {
      if (allCalls.has(c.id)) invalid();
      allCalls.add(c.id); pending.set(c.id, c.name);
    }
  };
  for (const [i, row] of request.messages.entries()) {
    const text = row.text ?? "";
    const maxImages = row.role === "tool" && mediaModel(model) ? MAX_VIDEO_FRAMES : MAX_ROW_IMAGES[row.role];
    if (row.images !== undefined && row.images !== null &&
        (!["user", "tool"].includes(row.role) || !Array.isArray(row.images) || row.images.length > maxImages)) invalid();
    if (row.audio !== undefined && row.audio !== null && row.role !== "tool") invalid();
    if (nativeByIndex.has(i)) {
      if (pending.size) invalid();
      canonicalAssistant = undefined;
      const native = nativeByIndex.get(i);
      context.messages.push(native); appendCalls(native);
      continue;
    }
    if (row.role === "assistant" && row.toolCallId && representedCalls.has(row.toolCallId)) {
      let args;
      try { args = JSON.parse(row.arguments); } catch { invalid(); }
      const original = representedCalls.get(row.toolCallId);
      if (row.toolName !== original.name || args?.code !== original.arguments.code) invalid();
      continue;
    }
    if (row.role === "user") {
      if (pending.size) invalid();
      canonicalAssistant = undefined;
      const content = row.images?.length ? imageContent(row, text) : text;
      context.messages.push({ role: "user", content, timestamp: 0 });
    } else if (row.role === "tool") {
      canonicalAssistant = undefined;
      if (!nonempty(row.toolCallId) || pending.get(row.toolCallId) !== row.toolName) invalid();
      pending.delete(row.toolCallId);
      // Pi has no audio content block; the adapter adds audio to the matching tool output on the wire.
      context.messages.push({ role: "toolResult", toolCallId: wireCallId(row.toolCallId), toolName: row.toolName,
        content: imageContent(row, text), ...(row.audio ? { audio: { mimeType: row.audio.mimeType, data: row.audio.data } } : {}),
        isError: false, timestamp: 0 });
    } else {
      if (!canonicalAssistant) {
        if (pending.size) invalid();
        canonicalAssistant = { role: "assistant", content: [], api: model.api, provider: model.provider,
          model: model.id, usage: emptyUsage(), stopReason: "stop", timestamp: 0 };
        context.messages.push(canonicalAssistant);
      }
      if (text) canonicalAssistant.content.push({ type: "text", text });
      if (row.toolCallId) {
        let args;
        try { args = JSON.parse(row.arguments); } catch { invalid(); }
        const c = { type: "toolCall", ...checkCall({ id: row.toolCallId, name: row.toolName, arguments: args }) };
        if (allCalls.has(c.id)) invalid();
        allCalls.add(c.id); pending.set(c.id, c.name);
        c.id = wireCallId(c.id);
        canonicalAssistant.content.push(c); canonicalAssistant.stopReason = "toolUse";
      } else if (row.toolName || row.arguments) invalid();
    }
  }
  if (pending.size) invalid();
  return context;
}
// thinkingLevels are the thinking values resolveModel accepts for model, lowest first; none for a model without them.
export function thinkingLevels(model) {
  return getSupportedThinkingLevels(model).filter((level) => THINKING_LEVELS.has(level));
}
export function listModels(request, adapter) {
  if (!object(request) || !nonempty(request.id) || request.id.length > 256 || request.method !== "models") invalid();
  return adapter.getModels().filter((model) => PROVIDERS.has(model.provider)).map((model) => {
    const levels = thinkingLevels(model);
    return { provider: model.provider, id: model.id, name: model.name, contextWindow: model.contextWindow,
      input: model.input, reasoning: model.reasoning, ...(levels.length ? { thinkingLevels: levels } : {}), ...priceTiers(model.cost) };
  });
}
// Prices of a request above a tier's input size, as factors of the base price.
function priceTiers(cost) {
  if (!(cost?.input > 0) || !(cost.output > 0) || !cost.tiers?.length) return {};
  return { priceTiers: cost.tiers.map((t) => ({ above: t.inputTokensAbove, input: t.input / cost.input, output: t.output / cost.output })) };
}
export function contextSizes(request, adapter) {
  if (!object(request) || !nonempty(request.id) || request.id.length > 256 || request.method !== "contextSizes") invalid();
  return adapter.contextSizes();
}
function resolveModel(request, adapter) {
  if (!object(request) || !PROVIDERS.has(request.provider) || !nonempty(request.model)) invalid();
  const model = adapter.getModel(request.provider, request.model);
  if (!model) throw new BridgeError("unknown_model", "Model is not in the pinned provider catalog");
  if (request.thinking !== undefined &&
      !thinkingLevels(model).includes(request.thinking)) {
    throw new BridgeError("unsupported_thinking", "Thinking level is not supported by the selected model");
  }
  return model;
}
export function validateModel(request, adapter) {
  if (!object(request) || !nonempty(request.id) || request.id.length > 256 || request.method !== "validateModel") invalid();
  resolveModel(request, adapter);
  return {};
}
export async function validateAuthorization(request, adapter) {
  if (!object(request) || !nonempty(request.id) || request.id.length > 256 || request.method !== "validateAuthorization") invalid();
  const model = resolveModel(request, adapter);
  await adapter.checkAuthorization(model);
  return {};
}
export function normalizeUsage(usage) {
  if (usage === undefined || usage === null) return undefined;
  if (!object(usage)) throw new BridgeError("invalid_usage", "Provider returned invalid token usage");
  for (const key of ["input", "output", "totalTokens", "cacheRead", "cacheWrite", "reasoning"]) {
    if (Object.hasOwn(usage, key) && (!Number.isSafeInteger(usage[key]) || usage[key] < 0)) {
      throw new BridgeError("invalid_usage", "Provider returned invalid token usage");
    }
  }
  if (!["input", "output", "totalTokens"].every((key) => Object.hasOwn(usage, key))) return undefined;
  return { input: usage.input, output: usage.output, totalTokens: usage.totalTokens,
    ...(Object.hasOwn(usage, "cacheRead") ? { cacheRead: usage.cacheRead } : {}),
    ...(Object.hasOwn(usage, "cacheWrite") ? { cacheWrite: usage.cacheWrite } : {}) };
}
export async function complete(request, adapter, progress) {
  const model = resolveModel(request, adapter);
  const context = toContext(request, model);
  let terminal;
  let usageReported;
  let binding;
  let progressed = false;
  const reasoning = request.purpose === "summary" ? getSupportedThinkingLevels(model)[0] : request.thinking;
  const options = { reasoning,
    // A request above the model's own output limit gets that limit instead of a provider error.
    ...(request.maxOutputTokens !== undefined ?
      { maxTokens: Number.isSafeInteger(model.maxTokens) && model.maxTokens > 0 ? Math.min(request.maxOutputTokens, model.maxTokens) : request.maxOutputTokens } : {}),
    ...(request.conversation !== undefined ? { sessionId: request.conversation } : {}),
    ...(request.cacheRetention !== undefined ? { cacheRetention: request.cacheRetention } : {}),
    ...(request.dumpFile !== undefined ? { dumpFile: request.dumpFile } : {}) };
  // pi clamps maxTokens against model.contextWindow, so an owner override must reach the stream model.
  const streamModel = request.contextWindow !== undefined ? { ...model, contextWindow: request.contextWindow } : model;
  for await (const event of adapter.stream(streamModel, context, options)) {
    if (terminal) throw new BridgeError("invalid_completion", "Provider emitted events after terminal completion");
    if (event.type === "error") throw providerFailure(event);
    if (event.type === "done") {
      if (event.reason === "length") throw new BridgeError("output_limit", "Provider stopped at the output token limit");
      if (!["stop", "toolUse"].includes(event.reason) || event.message?.stopReason !== event.reason) {
        throw new BridgeError("incomplete_completion", "Provider did not complete the response");
      }
      terminal = event.message;
      usageReported = event.usageReported;
      binding = event.prewarmBinding;
    } else if (!progressed && (event.type === "thinking_start" || event.type === "toolcall_start" ||
      (event.type === "text_start" && event.partial?.content[event.contentIndex]?.text?.length) ||
      (["text_delta", "thinking_delta", "toolcall_delta"].includes(event.type) && event.delta?.length))) {
      // Reasoning may be hidden. Headers and an empty text block alone are not progress.
      progressed = true;
      await progress?.();
    }
  }
  if (!terminal || terminal.role !== "assistant" || !Array.isArray(terminal.content) ||
      terminal.provider !== model.provider || terminal.model !== model.id || terminal.api !== model.api) {
    throw new BridgeError("incomplete_completion", "Provider did not complete the response");
  }
  const toolCalls = terminal.content.filter((c) => c.type === "toolCall").map(checkCall);
  if (new Set(toolCalls.map((c) => c.id)).size !== toolCalls.length ||
      (toolCalls.length > 0) !== (terminal.stopReason === "toolUse")) {
    throw new BridgeError("invalid_completion", "Provider returned inconsistent tool completion");
  }
  if (request.toolsDisabled && toolCalls.length) {
    throw new BridgeError("invalid_tool_call", "Provider returned a tool call when tools were disabled");
  }
  for (const c of terminal.content) {
    if (c.type === "text" && typeof c.text === "string") continue;
    if (c.type === "thinking" && typeof c.thinking === "string") continue;
    if (c.type === "toolCall") continue;
    throw new BridgeError("invalid_completion", "Provider returned invalid content");
  }
  const text = terminal.content.filter((c) => c.type === "text").map((c) => c.text).join("");
  if (typeof text !== "string") throw new BridgeError("invalid_completion", "Provider returned invalid text");
  const usage = normalizeUsage(terminal.usage);
  // pi keeps terminal.model as requested and reports a different answering model in responseModel.
  const served = terminal.responseModel;
  return { text, toolCalls, ...(usage && usageReported !== false ? { usage } : {}),
    ...(typeof served === "string" && served !== model.id ? { servedModel: served } : {}),
    ...(binding && foregroundOpus(request) && served === undefined ? { prewarmBinding: binding } : {}),
    providerData: { version: 1, provider: model.provider, model: model.id, message: terminal } };
}
const PREWARM_OPUS_MODELS = new Set(["claude-opus-5-5", "claude-opus-5-6"]);
// The Resident foreground request whose cache a prewarm may refresh: Opus 5.5 or 5.6 on long
// retention, with no summary, tool or output limit settings.
const foregroundOpus = (request) => request.provider === "anthropic" && PREWARM_OPUS_MODELS.has(request.model) &&
  request.cacheRetention === "long" && nonempty(request.conversation) &&
  [request.purpose, request.toolsDisabled, request.maxOutputTokens].every((x) => x === undefined);
// A prewarm sends the foreground request of a conversation so the provider caches its prefix, with
// no output. Only allowlisted models whose zero-output request was checked live are accepted, bound
// to the login, conversation and model of the foreground turn and sent before an absolute wall-clock deadline.
export async function prewarm(request, adapter) {
  if (!object(request) || request.method !== "prewarm") invalid();
  if (!foregroundOpus(request) || request.dumpFile !== undefined ||
      typeof request.prewarmBinding !== "string" || !/^[0-9a-f]{64}$/.test(request.prewarmBinding) ||
      !Number.isSafeInteger(request.prewarmDeadlineMs)) {
    throw new BridgeError("unsupported_prewarm", "Prewarm takes a foreground anthropic/claude-opus-5-5 or anthropic/claude-opus-5-6 request with a conversation, long cache retention, prewarmBinding and prewarmDeadlineMs");
  }
  if (Date.now() >= request.prewarmDeadlineMs) throw new BridgeError("prewarm_expired", "Prewarm deadline passed before sending");
  const { prewarmBinding: binding, prewarmDeadlineMs: deadlineMs, ...foreground } = request;
  const model = resolveModel(foreground, adapter);
  const context = toContext({ ...foreground, method: "complete" }, model);
  const streamModel = request.contextWindow !== undefined ? { ...model, contextWindow: request.contextWindow } : model;
  return { usage: await adapter.prewarm(streamModel, context,
    { reasoning: request.thinking, sessionId: request.conversation, binding, deadlineMs }) };
}
// Upstream error text may echo credentials, so only a status code and known class names leave the
// bridge, apart from the reason of a rejected request (rejectionReason).
const FAILURE_CLASS = /\b(rate_limit_error|overloaded_error|request_too_large|invalid_request_error|api_error|authentication_error|permission_error|not_found_error|billing_error|timeout_error|usage_limit_reached|usage limit|Connection error|Request timed out|timed out|fetch failed|socket hang up|ECONNRESET|ECONNREFUSED|ETIMEDOUT|EAI_AGAIN|ENOTFOUND|terminated)\b/;
const USAGE_CLASS = new Set(["usage limit", "usage_limit_reached"]);
// Requests over the model's context window, named so the host can compact and retry.
const CONTEXT_OVERFLOW = /prompt is too long|context_length_exceeded|maximum context length|request_too_large|input is too long/i;
export function providerFailure(event) {
  const raw = typeof event.error?.errorMessage === "string" ? event.error.errorMessage : "";
  // Anthropic starts with the status ("529 {...}"); OpenAI-style providers put it in parentheses after a label.
  const named = (raw.match(/^\s*([1-5]\d\d)\b/) ?? raw.match(/^[^:]*\(([1-5]\d\d)\):/))?.[1];
  // Codex errors carry only a message. A refused sign-in is told by the response itself, and a number in the
  // text that contradicts the response is not a status.
  const real = event.httpStatus === undefined ? named : String(event.httpStatus);
  const status = real === "401" || real === named ? real : undefined;
  // An unnamed 429 becomes the class "usage limit", not "HTTP 429", which the host would retry. Text names a
  // limit only when the response status is unknown.
  const word = raw.match(FAILURE_CLASS)?.[1];
  const limit = USAGE_CLASS.has(word);
  const unnamed429 = !status && real === "429";
  const kind = limit && !status && real !== undefined && !unnamed429 ? "" : word;
  const detail = [event.reason === "aborted" ? "aborted" : "", status ? `HTTP ${status}` : "", kind, unnamed429 && !limit ? "usage limit" : "",
    CONTEXT_OVERFLOW.test(raw) ? "context_overflow" : ""].filter(Boolean).join(", ");
  return new BridgeError("provider_failed", "Provider request failed or was cancelled" + (detail ? ` (${detail})` : ""),
    status === "400" ? rejectionReason(raw) : "");
}
// A rejected request names what to fix in it (an oversized image, a malformed block), so the message
// of a structured invalid_request_error envelope is the one upstream text that leaves the bridge,
// on one line and bounded.
const MAX_UPSTREAM_CHARS = 300;
function rejectionReason(raw) {
  try {
    // Only the SDK's status prefix ("400 " or "Label (400): ") precedes the body.
    const { error } = JSON.parse(raw.replace(/^\s*400\s+|^[^:{]*\(400\):\s*/, ""));
    if (error?.type === "invalid_request_error" && typeof error.message === "string") {
      return error.message.replace(/\s+/g, " ").trim().slice(0, MAX_UPSTREAM_CHARS);
    }
  } catch {}
  return "";
}
export function publicError(error) {
  if (error instanceof BridgeError) return { code: error.code, message: error.message, ...(error.upstream ? { upstream: error.upstream } : {}) };
  return { code: "provider_failed", message: "Provider request failed; check authentication, model and network" };
}
