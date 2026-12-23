import { lstat } from "node:fs/promises";
import { BridgeError } from "./core.mjs";
import { signInNeeded, withAuthFile } from "./auth.mjs";

const TIMEOUT_MS = 15_000;
const MAX_RESPONSE_BYTES = 8 * 1024 * 1024; // observed: 1 MB, mostly prompts Stead does not read
// The service requires a Codex client version, and every listed model names the lowest one it is meant
// for (minimal_client_version). A version above every Codex release keeps new models in the list;
// Stead reads two fields per model, so no list format is too new for it.
const CLIENT_VERSION = "99.0.0";
const failure = (detail) => new BridgeError("context_sizes_failed", `Context sizes are not available (${detail})`);

async function readBounded(response) {
  const chunks = [];
  let total = 0;
  for await (const chunk of response.body ?? []) {
    total += chunk.length;
    if (total > MAX_RESPONSE_BYTES) throw failure("response too large");
    chunks.push(chunk);
  }
  return Buffer.concat(chunks).toString("utf8");
}

// The largest context window of each model as the ChatGPT Codex service lists it: one GET, no model
// request. The service is not an official API: its form is known from the public Codex source and may
// change or end without notice. A failure here only takes the choice of a size away; models keep their
// standard, chosen or hand-made size and no run depends on it. It only reads the stored login: an aborted refresh could lose it, and the next model
// request renews it anyway.
export async function codexContextSizes({ authFile, baseUrl, fetch = globalThis.fetch, signal }) {
  const stored = authFile && await lstat(authFile).then(() => true, (error) => error.code !== "ENOENT");
  const credential = stored && await withAuthFile(authFile, async (c) => c, { signal, provider: "codex" });
  if (!credential) throw signInNeeded("codex");
  if (credential.expires <= Date.now() + 60_000) throw failure("sign-in expired");
  let models;
  try {
    const response = await fetch(`${baseUrl}/codex/models?client_version=${CLIENT_VERSION}`, {
      headers: { authorization: `Bearer ${credential.access}`, "chatgpt-account-id": credential.accountId, accept: "application/json" },
      redirect: "error", signal: AbortSignal.any([signal, AbortSignal.timeout(TIMEOUT_MS)]),
    });
    if (!response.ok) {
      await response.body?.cancel();
      throw failure(`HTTP ${response.status}`);
    }
    models = JSON.parse(await readBounded(response))?.models;
  } catch (error) {
    if (error instanceof BridgeError) throw error;
    throw failure(error?.name === "TimeoutError" ? "timed out" : error instanceof SyntaxError ? "invalid response" : "network error");
  }
  const sizes = (Array.isArray(models) ? models : [])
    .filter((m) => typeof m?.slug === "string" && m.slug && Number.isSafeInteger(m.max_context_window) && m.max_context_window > 0)
    .map((m) => ({ provider: "openai-codex", id: m.slug, maximum: m.max_context_window }));
  if (!sizes.length) throw failure("invalid response");
  return sizes;
}
