import test from "node:test";
import assert from "node:assert/strict";
import { PassThrough } from "node:stream";
import { mkdtemp, chmod, rm, writeFile, symlink } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { withAuthFile, oauthAuth } from "../auth.mjs";
import { serve } from "../bridge.mjs";
import { createAdapter } from "../pi.mjs";

const TOKEN = "test-access-token";
const STORAGE = "https://files.oaiusercontent.com/blob/file_abc?sig=secret-signature";
const MP4 = Buffer.concat([Buffer.from([0, 0, 0, 0x18]), Buffer.from("ftypisom"), Buffer.alloc(32)]);
const PNG = Buffer.concat([Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]), Buffer.alloc(16)]).toString("base64");
const WAV = Buffer.concat([Buffer.from("RIFF"), Buffer.alloc(4), Buffer.from("WAVE"), Buffer.alloc(16)]).toString("base64");
const metadata = { duration_seconds: 5, has_audio: true, window_seconds: [0, 2], frame_count: 2, next_cursor: null };
const content = (frames = [0, 1], audio = true) => [{ type: "text", text: JSON.stringify(metadata) },
  ...frames.flatMap((t) => [{ type: "text", text: `Frame at ${t.toFixed(9)} seconds.` }, { type: "image", mimeType: "image/png", data: PNG }]),
  ...(audio ? [{ type: "text", text: "Audio samples [0, 48000) at 24000 Hz." }, { type: "audio", mimeType: "audio/wav", data: WAV }] : [])];
const rpc = (result) => ({ jsonrpc: "2.0", id: 1, result });

async function setup(t) {
  const dir = await mkdtemp(join(tmpdir(), "stead-video-")); await chmod(dir, 0o700);
  t.after(() => rm(dir, { recursive: true, force: true }));
  const authFile = join(dir, "auth.json");
  await withAuthFile(authFile, async (_, save) => save({ type: "oauth", access: TOKEN, refresh: "test-refresh", accountId: "test-account", expires: Date.now() + 3_600_000 }));
  const video = join(dir, "clip.mp4");
  await writeFile(video, MP4);
  return { dir, authFile, video };
}
// Scripted fetch: each call takes the next handler; the log records what left the process.
function scripted(handlers) {
  const calls = [];
  const fetch = async (url, init) => {
    calls.push({ url: String(url), method: init.method, headers: new Headers(init.headers), body: init.body, redirect: init.redirect });
    const handler = handlers.shift();
    if (!handler) throw new Error("unexpected request");
    return handler(String(url), init);
  };
  return { fetch, calls };
}
const ok = (body, type = "application/json") => () => new Response(typeof body === "string" ? body : JSON.stringify(body), { headers: { "content-type": type } });
const uploadSteps = () => [ok({ status: "success", file_id: "file_abc", upload_url: STORAGE }), () => new Response(null, { status: 201 }), ok({ status: "success" })];

test("upload then view: fixed endpoints, auth only to chatgpt.com, validated frames and audio", async (t) => {
  const { authFile, video } = await setup(t);
  const sse = `event: message\ndata: ${JSON.stringify({ jsonrpc: "2.0", method: "notifications/progress" })}\n\ndata: ${JSON.stringify(rpc({ content: content(), isError: false }))}\n\n`;
  const { fetch, calls } = scripted([...uploadSteps(), ok(sse, "text/event-stream")]);
  const result = await createAdapter({ authFile, fetch }).videoView({ path: video, end: 2 });
  assert.deepEqual(calls.map((c) => [c.method, c.url]), [
    ["POST", "https://chatgpt.com/backend-api/files"], ["PUT", STORAGE],
    ["POST", "https://chatgpt.com/backend-api/files/file_abc/uploaded"], ["POST", "https://chatgpt.com/backend-api/wham/apps"]]);
  assert.ok(calls.every((c) => c.redirect === "error"));
  for (const c of [calls[0], calls[2], calls[3]]) {
    assert.equal(c.headers.get("authorization"), `Bearer ${TOKEN}`);
    assert.equal(c.headers.get("chatgpt-account-id"), "test-account");
  }
  assert.equal(calls[1].headers.get("authorization"), null);
  assert.equal(calls[1].headers.get("chatgpt-account-id"), null);
  assert.deepEqual(Buffer.from(calls[1].body), MP4);
  assert.deepEqual(JSON.parse(calls[0].body), { file_name: "video.mp4", file_size: MP4.length, use_case: "multimodal" });
  const view = JSON.parse(calls[3].body);
  assert.equal(view.params.name, "video understanding_video_view");
  assert.deepEqual(view.params.arguments, { source_ref: "sediment://file_abc", start: 0, end: 2, fps: 1, resolution: 360, modalities: ["frames", "audio"] });
  assert.deepEqual(result, { source_ref: "sediment://file_abc", metadata, timestamps: [0, 1],
    images: [{ mimeType: "image/png", data: PNG }, { mimeType: "image/png", data: PNG }], audio: { mimeType: "audio/wav", data: WAV } });
});

test("source_ref reuse skips upload; audio false asks for frames only and rejects returned audio", async (t) => {
  const { authFile } = await setup(t);
  const source_ref = "sediment://file_abc";
  let s = scripted([ok(rpc({ content: content([2, 3], false) }))]);
  const result = await createAdapter({ authFile, fetch: s.fetch }).videoView({ source_ref, start: 2, end: 4, audio: false, cursor: "c1" });
  assert.equal(s.calls.length, 1);
  assert.deepEqual(JSON.parse(s.calls[0].body).params.arguments, { source_ref, start: 2, end: 4, fps: 1, resolution: 360, modalities: ["frames"], cursor: "c1" });
  assert.deepEqual(result.timestamps, [2, 3]);
  assert.equal(Object.hasOwn(result, "audio"), false);
  s = scripted([ok(rpc({ content: content([2], true) }))]);
  await assert.rejects(createAdapter({ authFile, fetch: s.fetch }).videoView({ source_ref, start: 2, end: 4, audio: false }), { code: "video_failed" });
});

test("invalid requests and files are refused before any network request", async (t) => {
  const { dir, authFile, video } = await setup(t);
  const link = join(dir, "link.mp4"); await symlink(video, link);
  const text = join(dir, "notes.mp4"); await writeFile(text, "not a video at all");
  const { fetch, calls } = scripted([]);
  const a = createAdapter({ authFile, fetch });
  for (const [request, code] of [
    [{ path: "clip.mp4" }, "invalid_video_request"], [{ path: "https://example.com/clip.mp4" }, "invalid_video_request"],
    [{ path: video, source_ref: "sediment://file_abc" }, "invalid_video_request"], [{}, "invalid_video_request"],
    [{ source_ref: "file_abc" }, "invalid_video_request"], [{ path: video, upload: true }, "invalid_video_request"],
    [{ path: video, end: 31 }, "invalid_video_request"], [{ path: video, end: 6, fps: 2 }, "invalid_video_request"],
    [{ path: video, start: 3, end: 2 }, "invalid_video_request"], [{ path: video, resolution: 8 }, "invalid_video_request"],
    [{ path: video, audio: "yes" }, "invalid_video_request"], [{ path: video, cursor: "" }, "invalid_video_request"],
    [{ path: link }, "video_file"], [{ path: dir }, "video_file"], [{ path: text }, "video_file"],
    [{ path: join(dir, "missing.mp4") }, "video_file"],
  ]) await assert.rejects(a.videoView(request), { code }, JSON.stringify(request));
  for (const [brand, size] of [["heic", 24], ["avif", 24], ["M4A ", 24], ["qt  ", 24], ["isom", 12], ["mp42", 17], ["isom", 1024]]) {
    const bytes = Buffer.from(MP4);
    bytes.writeUInt32BE(size);
    bytes.write(brand, 8);
    await writeFile(video, bytes);
    await assert.rejects(a.videoView({ path: video }), { code: "video_file" });
  }
  assert.equal(calls.length, 0);
});

test("untrusted storage destinations are refused without sending the file", async (t) => {
  const { authFile, video } = await setup(t);
  for (const url of ["http://files.oaiusercontent.com/x", "https://oaiusercontent.com.example.com/x",
    "https://files.oaiusercontent.com:8443/x", "https://user@files.oaiusercontent.com/x", "https://example.blob.core.windows.net/x"]) {
    const { fetch, calls } = scripted([ok({ status: "success", file_id: "file_abc", upload_url: url })]);
    await assert.rejects(createAdapter({ authFile, fetch }).videoView({ path: video }),
      (e) => e.code === "video_failed" && e.message === "Video upload failed (untrusted storage host)");
    assert.equal(calls.length, 1);
  }
});

test("failures before a ref throw safe errors; after upload they return the ref, never retrying", async (t) => {
  const { authFile, video } = await setup(t);
  let s = scripted([ok({ status: "success", file_id: "file_abc", upload_url: STORAGE }),
    () => new Response(`denied ${STORAGE} ${TOKEN}`, { status: 403 })]);
  await assert.rejects(createAdapter({ authFile, fetch: s.fetch }).videoView({ path: video }),
    (e) => e.message === "Video upload failed (HTTP 403)");
  assert.equal(s.calls.length, 2);
  s = scripted([() => { throw new Error(`connect failed ${TOKEN}`); }]);
  await assert.rejects(createAdapter({ authFile, fetch: s.fetch }).videoView({ path: video }),
    (e) => e.message === "Video upload failed (network error)");
  for (const [step, message] of [
    [() => new Response(`boom ${TOKEN}`, { status: 502 }), "Video inspection failed (HTTP 502)"],
    [ok({ jsonrpc: "2.0", id: 1, error: { code: -32000, message: TOKEN } }), "Video inspection failed (JSON-RPC -32000)"],
    [ok(rpc({ content: [{ type: "text", text: TOKEN }], isError: true })), "Video inspection failed (tool reported an error)"],
    [ok("x".repeat(8 * 1024 * 1024 + 1), "text/plain"), "Video inspection failed (response too large)"],
  ]) {
    s = scripted([...uploadSteps(), step]);
    assert.deepEqual(await createAdapter({ authFile, fetch: s.fetch }).videoView({ path: video }), { source_ref: "sediment://file_abc", error: message });
    assert.equal(s.calls.length, 4);
  }
});

test("view responses with bad metadata, timestamps, order or media are rejected", async (t) => {
  const { authFile } = await setup(t);
  const frame = (time, data = PNG, mimeType = "image/png") => [{ type: "text", text: `Frame at ${time} seconds.` }, { type: "image", mimeType, data }];
  const head = { type: "text", text: JSON.stringify(metadata) };
  const audio = content([], true).slice(1);
  for (const items of [
    [{ type: "text", text: "not json" }], [{ type: "text", text: JSON.stringify({ next_cursor: 5 }) }], [],
    [head, ...frame(1), ...frame(0)], [head, ...frame(0), ...frame(0)], [head, ...frame(5)],
    [head, ...audio, ...frame(0)], [head, ...frame(0, "not base64!")], [head, ...frame(0, WAV)],
    [head, ...frame(0, PNG, "image/gif")], [head, frame(0)[1]], [head, ...frame(0), ...audio, ...audio],
    [head, ...Array.from({ length: 11 }, (_, i) => frame(i / 4)).flat()],
    [head, ...frame(0, Buffer.concat([Buffer.from(PNG, "base64"), Buffer.alloc(5 * 1024 * 1024)]).toString("base64"))],
  ]) {
    const { fetch } = scripted([ok(rpc({ content: items }))]);
    await assert.rejects(createAdapter({ authFile, fetch }).videoView({ source_ref: "sediment://file_abc", fps: 2 }), { code: "video_failed" }, JSON.stringify(items).slice(0, 200));
  }
});

test("oauthAuth refreshes once under the lock and returns key and account together", async (t) => {
  const { authFile } = await setup(t);
  await withAuthFile(authFile, async (c, save) => save({ ...c, expires: Date.now() - 1 }));
  let refreshes = 0;
  const oauth = { refresh: async (c) => { refreshes++; return { ...c, access: "fresh-token", expires: Date.now() + 3_600_000 }; },
    toAuth: async (c) => ({ apiKey: c.access }) };
  assert.deepEqual(await oauthAuth(authFile, "codex", oauth), { apiKey: "fresh-token", accountId: "test-account" });
  assert.deepEqual(await oauthAuth(authFile, "codex", oauth), { apiKey: "fresh-token", accountId: "test-account" });
  assert.equal(refreshes, 1);
});

test("bridge routes videoView frames to the adapter and validates the envelope", async () => {
  const input = new PassThrough(); const output = new PassThrough(); let text = "";
  output.on("data", (chunk) => { text += chunk.toString(); });
  const seen = [];
  const running = serve(input, output, { videoView: async (video) => { seen.push(video); return { source_ref: "sediment://file_abc", metadata: {}, timestamps: [], images: [] }; } });
  input.write(JSON.stringify({ id: "v1", method: "videoView", video: { source_ref: "sediment://file_abc" } }) + "\n");
  await new Promise((resolve) => setImmediate(resolve));
  input.end(JSON.stringify({ id: "", method: "videoView", video: {} }) + "\n");
  await running;
  const frames = text.trim().split("\n").map(JSON.parse);
  assert.deepEqual(seen, [{ source_ref: "sediment://file_abc" }]);
  assert.deepEqual(frames[0], { id: "v1", ok: true, result: { source_ref: "sediment://file_abc", metadata: {}, timestamps: [], images: [] } });
  assert.equal(frames[1].ok, false);
  assert.equal(frames[1].error.code, "invalid_request");
});
