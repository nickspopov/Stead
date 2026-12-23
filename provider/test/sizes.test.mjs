import test from "node:test";
import assert from "node:assert/strict";
import { chmod, mkdtemp, readFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { withAuthFile } from "../auth.mjs";
import { contextSizes, listModels, publicError } from "../core.mjs";
import { createAdapter } from "../pi.mjs";

const request = { id: "sizes", method: "contextSizes" };

async function home(t, expires = Date.now() + 3_600_000) {
  const dir = await mkdtemp(join(tmpdir(), "stead-sizes-")); await chmod(dir, 0o700);
  t.after(() => rm(dir, { recursive: true, force: true }));
  const authFile = join(dir, "auth.json");
  if (expires) await withAuthFile(authFile, async (_, save) => save({ type: "oauth", access: "test-access", refresh: "test-refresh", accountId: "test-account", expires }));
  return authFile;
}
const answering = (respond, calls = []) => async (url, init) => { calls.push({ url: String(url), init }); return respond(); };
const json = (body) => () => new Response(JSON.stringify(body));

test("one GET with the stored login returns each model's maximum; unusable entries are skipped", async (t) => {
  const calls = [];
  const adapter = createAdapter({ authFile: await home(t), fetch: answering(json({ models: [
    { slug: "gpt-a", context_window: 272000, max_context_window: 872000, base_instructions: "x" },
    { slug: "gpt-text", max_context_window: "872000" }, { slug: "gpt-none", context_window: 272000 },
    { slug: "gpt-negative", max_context_window: -1 }, { max_context_window: 5 }, null ] }), calls) });
  assert.deepEqual(await contextSizes(request, adapter), [{ provider: "openai-codex", id: "gpt-a", maximum: 872000 }]);
  assert.equal(calls.length, 1);
  assert.match(calls[0].url, /^https:\/\/chatgpt\.com\/backend-api\/codex\/models\?client_version=\d+\.\d+\.\d+$/);
  assert.equal(calls[0].init.method ?? "GET", "GET");
  assert.equal(calls[0].init.redirect, "error");
  assert.deepEqual(calls[0].init.headers, { authorization: "Bearer test-access", "chatgpt-account-id": "test-account", accept: "application/json" });
});

test("without a usable login nothing is sent and the login stays as it is", async (t) => {
  const calls = [];
  const fetch = answering(json({}), calls);
  await assert.rejects(contextSizes(request, createAdapter({ authFile: await home(t, 0), fetch })), { code: "auth_required" });
  await assert.rejects(contextSizes(request, createAdapter({ fetch })), { code: "auth_required" });
  const authFile = await home(t, Date.now() - 1000);
  const before = await readFile(authFile, "utf8");
  await assert.rejects(contextSizes(request, createAdapter({ authFile, fetch })), { code: "context_sizes_failed" });
  assert.equal(await readFile(authFile, "utf8"), before);
  assert.equal(calls.length, 0);
});

test("a lookup neither waits for the login lock nor takes it", async (t) => {
  const authFile = await home(t);
  const adapter = createAdapter({ authFile, fetch: answering(json({ models: [{ slug: "gpt-a", max_context_window: 872000 }] })) });
  await withAuthFile(authFile, async () => {
    assert.equal((await contextSizes(request, adapter)).length, 1);
  });
  await rm(`${authFile}.lock`);
  await contextSizes(request, adapter);
  await assert.rejects(readFile(`${authFile}.lock`), { code: "ENOENT" });
  await chmod(authFile, 0o644);
  await assert.rejects(contextSizes(request, adapter), { code: "context_sizes_failed", message: "Context sizes are not available (sign-in not readable)" });
});

test("a refused, changed or broken answer is one bounded error without upstream text", async (t) => {
  const authFile = await home(t);
  for (const [respond, detail] of [
    [() => new Response("secret", { status: 503 }), "HTTP 503"], [() => new Response("<html>secret"), "invalid response"],
    [json({ models: "secret" }), "invalid response"], [json({ models: [] }), "invalid response"], [json(null), "invalid response"],
    [json({ models: [{ slug: "secret", max_window: 1 }] }), "invalid response"],
    [() => new Response(new Uint8Array(8 * 1024 * 1024 + 1)), "response too large"],
    [() => { throw new TypeError("secret"); }, "network error"], [() => { throw new DOMException("secret", "TimeoutError"); }, "timed out"],
  ]) {
    const error = await contextSizes(request, createAdapter({ authFile, fetch: answering(respond) })).then(() => assert.fail(detail), (e) => e);
    assert.deepEqual(publicError(error), { code: "context_sizes_failed", message: `Context sizes are not available (${detail})` });
  }
});

test("the catalog reports price tiers as factors of the base price", () => {
  const model = (id, cost) => ({ provider: "openai-codex", id, name: id, contextWindow: 1, input: ["text"], reasoning: false, cost });
  const listed = listModels({ id: "m", method: "models" }, { getModels: () => [
    model("tiered", { input: 8, output: 40, tiers: [{ inputTokensAbove: 272000, input: 16, output: 60 }] }),
    model("flat", { input: 8, output: 40 }), model("free", { input: 0, output: 0, tiers: [{ inputTokensAbove: 1, input: 1, output: 1 }] }) ] });
  assert.deepEqual(listed.map((m) => m.priceTiers), [[{ above: 272000, input: 2, output: 1.5 }], undefined, undefined]);
});
