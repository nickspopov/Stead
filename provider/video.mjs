import { constants } from "node:fs";
import { open } from "node:fs/promises";
import { isAbsolute } from "node:path";
import { BridgeError, publicError, MAX_IMAGE_BYTES as MAX_MEDIA_BYTES, MAX_VIDEO_FRAMES as MAX_FRAMES } from "./core.mjs";
import { oauthAuth } from "./auth.mjs";

const API = "https://chatgpt.com/backend-api";
const STORAGE_DOMAIN = ".oaiusercontent.com";
const TOOL_NAME = "video understanding_video_view";
const TOOL_URI = "/connector_openai_video_tool/implicit_link::connector_openai_video_tool/video_view";
export const MAX_VIDEO_BYTES = 100 * 1024 * 1024;
// A file-type box alone also matches HEIC, AVIF, QuickTime and audio-only M4A.
const MP4_BRANDS = new Set(["isom", "iso2", "iso3", "iso4", "iso5", "iso6", "mp41", "mp42", "avc1", "M4V "]);
const MAX_WINDOW_SECONDS = 30;
const MAX_API_RESPONSE_BYTES = 64 * 1024;
const MAX_VIEW_RESPONSE_BYTES = 8 * 1024 * 1024;
const MAX_METADATA_CHARS = 4096;
const API_TIMEOUT_MS = 60_000;
const VIEW_TIMEOUT_MS = 120_000;
const UPLOAD_TIMEOUT_MS = 300_000;
const FILE_ID = /^file_[A-Za-z0-9_-]{1,1000}$/;
const SOURCE_REF = /^sediment:\/\/file_[A-Za-z0-9_-]{1,1000}$/;
const FRAME_LABEL = /^Frame at (\d+(?:\.\d+)?) seconds\.$/;
const AUDIO_LABEL = /^Audio samples \[\d+, \d+\) at \d+ Hz\.$/;
const BASE64 = /^[A-Za-z0-9+/]*={0,2}$/;
const KEYS = new Set(["path", "source_ref", "start", "end", "fps", "resolution", "audio", "cursor"]);
const SIGNATURES = {
  "image/png": (b) => b.subarray(0, 8).equals(Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a])),
  "image/jpeg": (b) => b.subarray(0, 3).equals(Buffer.from([0xff, 0xd8, 0xff])),
  "audio/wav": (b) => b.toString("latin1", 0, 4) === "RIFF" && b.toString("latin1", 8, 12) === "WAVE",
};
const object = (x) => x !== null && typeof x === "object" && !Array.isArray(x);
const finite = (x) => typeof x === "number" && Number.isFinite(x);
const invalid = (message) => new BridgeError("invalid_video_request", message);
const failure = (step, detail) => new BridgeError("video_failed", `Video ${step} failed (${detail})`);

export function videoRequest(request, adapter) {
  if (!object(request) || typeof request.id !== "string" || !request.id || request.id.length > 256 || request.method !== "videoView") {
    throw new BridgeError("invalid_request", "Invalid video request");
  }
  return adapter.videoView(request.video);
}

function parseVideo(video) {
  if (!object(video) || Object.keys(video).some((key) => !KEYS.has(key))) throw invalid("Invalid video request");
  const { path, source_ref: ref, start = 0, fps = 1, resolution = 360, audio = true, cursor } = video;
  const end = video.end ?? start + 5;
  if ((path === undefined) === (ref === undefined)) throw invalid("Give exactly one of path or source_ref");
  if (path !== undefined && (typeof path !== "string" || !isAbsolute(path))) throw invalid("Video path must be an absolute local path");
  if (ref !== undefined && (typeof ref !== "string" || !SOURCE_REF.test(ref))) throw invalid("Invalid source_ref");
  if (!finite(start) || start < 0 || !finite(end) || end <= start || end - start > MAX_WINDOW_SECONDS) {
    throw invalid(`Video window must satisfy 0 <= start < end <= start + ${MAX_WINDOW_SECONDS} seconds`);
  }
  if (!finite(fps) || fps <= 0 || fps > 60) throw invalid("Video fps must be above 0 and at most 60");
  if (Math.ceil((end - start) * fps) > MAX_FRAMES) throw invalid(`A video window holds at most ${MAX_FRAMES} frames; lower fps or shorten the window`);
  if (!Number.isSafeInteger(resolution) || resolution < 16 || resolution > 2048) throw invalid("Video resolution must be an integer from 16 to 2048");
  if (typeof audio !== "boolean") throw invalid("Video audio must be a boolean");
  if (cursor !== undefined && (typeof cursor !== "string" || cursor.length < 1 || cursor.length > 96)) throw invalid("Invalid video cursor");
  return { path, ref, args: { start, end, fps, resolution, modalities: audio ? ["frames", "audio"] : ["frames"],
    ...(cursor !== undefined ? { cursor } : {}) } };
}

async function readVideo(path) {
  let file;
  try {
    file = await open(path, constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK);
    const st = await file.stat();
    if (!st.isFile() || st.size < 12 || st.size > MAX_VIDEO_BYTES) throw new BridgeError("video_file", "Video must be a regular MP4 file of at most 100 MiB");
    const bytes = Buffer.alloc(st.size);
    for (let offset = 0; offset < bytes.length;) {
      const { bytesRead } = await file.read(bytes, offset, bytes.length - offset, offset);
      if (bytesRead === 0) throw new BridgeError("video_file", "Video file changed while reading");
      offset += bytesRead;
    }
    const size = bytes.readUInt32BE(0);
    if (size < 16 || size > bytes.length || size % 4 !== 0 || bytes.toString("latin1", 4, 8) !== "ftyp" ||
        !MP4_BRANDS.has(bytes.toString("latin1", 8, 12))) {
      throw new BridgeError("video_file", "Expected an MP4 file with a supported major brand");
    }
    return bytes;
  } catch (error) {
    if (error instanceof BridgeError) throw error;
    throw new BridgeError("video_file", "Video must be a readable regular file, not a symlink");
  } finally { await file?.close(); }
}

async function readBounded(response, limit, step) {
  const chunks = [];
  let total = 0;
  for await (const chunk of response.body ?? []) {
    total += chunk.length;
    if (total > limit) throw failure(step, "response too large");
    chunks.push(chunk);
  }
  return Buffer.concat(chunks).toString("utf8");
}

// One attempt per request: no retry, no redirect, bounded time and body.
async function send(context, step, url, init, timeoutMs, limit) {
  const { fetch, signal } = context;
  let response;
  try {
    response = await fetch(url, { ...init, redirect: "error", signal: AbortSignal.any([signal, AbortSignal.timeout(timeoutMs)]) });
    if (!response.ok) throw failure(step, `HTTP ${response.status}`);
    return await readBounded(response, limit, step);
  } catch (error) {
    await response?.body?.cancel().catch(() => {});
    if (signal.aborted) throw new BridgeError("video_cancelled", "Video request cancelled");
    if (error instanceof BridgeError) throw error;
    throw failure(step, error?.name === "TimeoutError" ? "timed out" : "network error");
  }
}

function json(text, step) {
  try { return JSON.parse(text); } catch { throw failure(step, "invalid response"); }
}

async function upload(context, bytes) {
  const post = async (path, body) => json(await send(context, "upload", API + path,
    { method: "POST", headers: context.headers, body: JSON.stringify(body) }, API_TIMEOUT_MS, MAX_API_RESPONSE_BYTES), "upload");
  // A fixed name keeps local file names out of the upload.
  const created = await post("/files", { file_name: "video.mp4", file_size: bytes.length, use_case: "multimodal" });
  if (created?.status !== "success" || typeof created.file_id !== "string" || !FILE_ID.test(created.file_id) ||
      typeof created.upload_url !== "string") throw failure("upload", "invalid response");
  let url;
  try { url = new URL(created.upload_url); } catch { throw failure("upload", "invalid response"); }
  if (url.protocol !== "https:" || url.port || url.username || url.password || !url.hostname.endsWith(STORAGE_DOMAIN)) {
    throw failure("upload", "untrusted storage host");
  }
  await send(context, "upload", url, { method: "PUT", headers: { "x-ms-blob-type": "BlockBlob", "content-type": "video/mp4" }, body: bytes },
    UPLOAD_TIMEOUT_MS, MAX_API_RESPONSE_BYTES);
  const done = await post(`/files/${created.file_id}/uploaded`, {});
  if (done?.status !== "success") throw failure("upload", "not finalized");
  return `sediment://${created.file_id}`;
}

function rpcMessage(text) {
  if (text.startsWith("{")) return json(text, "inspection");
  for (const line of text.split("\n")) {
    if (!line.startsWith("data:")) continue;
    const message = json(line.slice(5), "inspection");
    if (message?.id === 1) return message;
  }
  throw failure("inspection", "invalid response");
}

function media(item, step) {
  const check = SIGNATURES[item.mimeType];
  if (!check || typeof item.data !== "string" || item.data.length % 4 !== 0 || !BASE64.test(item.data)) throw failure(step, "invalid media");
  const bytes = Buffer.from(item.data, "base64");
  if (!check(bytes)) throw failure(step, "invalid media");
  return bytes.length;
}

function parseResult(result, ref, { start, end, modalities }) {
  const bad = () => failure("inspection", "invalid response");
  if (!object(result) || !Array.isArray(result.content)) throw bad();
  if (result.isError === true) throw failure("inspection", "tool reported an error");
  const [head, ...rest] = result.content;
  if (head?.type !== "text" || typeof head.text !== "string" || head.text.length > MAX_METADATA_CHARS) throw bad();
  const metadata = json(head.text, "inspection");
  if (!object(metadata) || (metadata.next_cursor !== null &&
      (typeof metadata.next_cursor !== "string" || metadata.next_cursor.length < 1 || metadata.next_cursor.length > 96))) throw bad();
  const timestamps = [];
  const images = [];
  let audio;
  let bytes = 0;
  // Content is the metadata, then label/media pairs: frames in time order, then at most one audio clip.
  for (let i = 0; i < rest.length; i += 2) {
    const [label, item] = [rest[i], rest[i + 1]];
    if (audio || label?.type !== "text" || typeof label.text !== "string" || !object(item)) throw bad();
    const frame = FRAME_LABEL.exec(label.text);
    if (frame && item.type === "image") {
      const time = Number(frame[1]);
      if (images.length === MAX_FRAMES || time < start || time >= end || time <= (timestamps.at(-1) ?? -1) ||
          !item.mimeType?.startsWith("image/")) throw bad();
      bytes += media(item, "inspection");
      timestamps.push(time);
      images.push({ mimeType: item.mimeType, data: item.data });
    } else if (modalities.includes("audio") && AUDIO_LABEL.test(label.text) && item.type === "audio" && item.mimeType === "audio/wav") {
      bytes += media(item, "inspection");
      audio = { mimeType: item.mimeType, data: item.data };
    } else throw bad();
    if (bytes > MAX_MEDIA_BYTES) throw failure("inspection", "media exceeds 5 MiB");
  }
  return { source_ref: ref, metadata, timestamps, images, ...(audio ? { audio } : {}) };
}

async function inspect(context, ref, args) {
  const body = { jsonrpc: "2.0", id: 1, method: "tools/call",
    params: { name: TOOL_NAME, arguments: { source_ref: ref, ...args }, _meta: { _codex_apps: { resource_uri: TOOL_URI } } } };
  const message = rpcMessage(await send(context, "inspection", `${API}/wham/apps`,
    { method: "POST", headers: context.headers, body: JSON.stringify(body) }, VIEW_TIMEOUT_MS, MAX_VIEW_RESPONSE_BYTES));
  if (message?.jsonrpc !== "2.0") throw failure("inspection", "invalid response");
  if (message.error !== undefined) {
    throw failure("inspection", Number.isSafeInteger(message.error?.code) ? `JSON-RPC ${message.error.code}` : "tool error");
  }
  return parseResult(message.result, ref, args);
}

// Uploads a local MP4 (consent is checked by the host) or reuses source_ref, then views one window.
export async function viewVideo(video, { authFile, oauth, fetch = globalThis.fetch, signal }) {
  const { path, ref, args } = parseVideo(video);
  const bytes = path === undefined ? undefined : await readVideo(path);
  if (!authFile) throw new BridgeError("auth_required", "Codex needs explicit login and --auth-file");
  const auth = await oauthAuth(authFile, "codex", oauth, signal);
  if (!auth) throw new BridgeError("auth_required", "Run explicit Codex login first");
  const context = { fetch, signal, headers: { authorization: `Bearer ${auth.apiKey}`, "chatgpt-account-id": auth.accountId,
    "content-type": "application/json", accept: "application/json, text/event-stream" } };
  if (bytes === undefined) return inspect(context, ref, args);
  const uploaded = await upload(context, bytes);
  // The upload is done: return its ref with the failure so the caller can retry without uploading again.
  try { return await inspect(context, uploaded, args); }
  catch (error) {
    if (signal.aborted) throw error;
    return { source_ref: uploaded, error: publicError(error).message };
  }
}
