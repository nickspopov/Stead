import { once } from "node:events";
import { realpathSync } from "node:fs";
import { pathToFileURL } from "node:url";
import { complete, prewarm, listModels, contextSizes, validateModel, validateAuthorization, BridgeError, MAX_REQUEST_FRAME_BYTES, MAX_RESPONSE_FRAME_BYTES, publicError } from "./core.mjs";
import { parseAuthArgs } from "./auth.mjs";
import { createAdapter } from "./pi.mjs";
import { videoRequest } from "./video.mjs";
export async function serve(input, output, adapter) {
  // Chunks of the incomplete frame; one concat per frame (a concat per chunk is quadratic garbage).
  let pending = [];
  let pendingBytes = 0;
  let active;
  const wireID = (request) => typeof request?.id === "string" && request.id.length <= 256 ? request.id : null;
  const send = async (response) => {
    let encoded = JSON.stringify(response);
    if (Buffer.byteLength(encoded) > MAX_RESPONSE_FRAME_BYTES) {
      encoded = JSON.stringify({ id: response.id, ok: false,
        error: { code: "frame_too_large", message: "Provider response exceeds frame limit" } });
    }
    if (!output.write(encoded + "\n")) await once(output, "drain");
  };
  const dispatch = async (request) => {
    try {
      let result;
      if (request?.method === "models") result = listModels(request, adapter);
      else if (request?.method === "contextSizes") result = await contextSizes(request, adapter);
      else if (request?.method === "validateModel") result = validateModel(request, adapter);
      else if (request?.method === "validateAuthorization") result = await validateAuthorization(request, adapter);
      else if (request?.method === "videoView") result = await videoRequest(request, adapter);
      else if (request?.method === "complete") result = await complete(request, adapter, () => send({ id: wireID(request), progress: true }));
      else if (request?.method === "prewarm") result = await prewarm(request, adapter);
      else throw new BridgeError("invalid_request", "Unknown bridge method");
      await send({ id: wireID(request), ok: true, result });
    }
    catch (error) { await send({ id: wireID(request), ok: false, error: publicError(error) }); }
  };
  try {
    for await (const chunk of input) {
      let rest = Buffer.isBuffer(chunk) ? chunk : Buffer.from(chunk);
      let index;
      while ((index = rest.indexOf(10)) !== -1) {
        if (pendingBytes + index > MAX_REQUEST_FRAME_BYTES) throw new BridgeError("frame_too_large", "Request exceeds frame limit");
        const frame = Buffer.concat([...pending, rest.subarray(0, index)]);
        pending = []; pendingBytes = 0; rest = rest.subarray(index + 1);
        let request;
        try { request = JSON.parse(frame.toString("utf8")); }
        catch { await send({ id: null, ok: false, error: { code: "invalid_json", message: "Invalid JSON frame" } }); continue; }
        if (active) {
          await send({ id: wireID(request), ok: false, error: { code: "busy", message: "Only one completion may be in flight" } });
        } else {
          active = dispatch(request).finally(() => { active = undefined; });
        }
      }
      if (rest.length) { pending.push(rest); pendingBytes += rest.length; }
      if (pendingBytes > MAX_REQUEST_FRAME_BYTES) throw new BridgeError("frame_too_large", "Request exceeds frame limit");
    }
    if (pendingBytes) await send({ id: null, ok: false, error: { code: "truncated_frame", message: "Input ended without newline" } });
    await active;
  } catch (error) {
    if (error instanceof BridgeError) await send({ id: null, ok: false, error: publicError(error) });
    throw error;
  }
}
// Node resolves symlinks in import.meta.url, so compare against the real path of argv[1].
if (process.argv[1] && import.meta.url === pathToFileURL(realpathSync(process.argv[1])).href) {
  const controller = new AbortController();
  process.once("SIGINT", () => controller.abort());
  process.once("SIGTERM", () => controller.abort());
  try {
    const adapter = createAdapter({ authFile: parseAuthArgs(process.argv.slice(2)), signal: controller.signal });
    await serve(process.stdin, process.stdout, adapter);
  } catch (error) {
    const safe = publicError(error);
    process.stderr.write(`${safe.code}: ${safe.message}\n`); process.exitCode = 1;
  }
}
