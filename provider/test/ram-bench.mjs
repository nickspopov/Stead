// Offline peak-memory bench for the provider bridge (not part of npm test).
//   node test/ram-bench.mjs gen FRAME            write a synthetic large Anthropic request frame
//   node test/ram-bench.mjs run FRAME [SECONDS]  run serve() on it against a local fake SSE server
// Peak RSS: /usr/bin/time -l node test/ram-bench.mjs run FRAME, or the sampled peak printed to stderr.
import { createServer } from "node:http";
import { createReadStream, writeFileSync } from "node:fs";
import { randomBytes } from "node:crypto";
import { spawn } from "node:child_process";
import { fileURLToPath } from "node:url";
import { Writable } from "node:stream";
import { serve } from "../bridge.mjs";
import { createAdapter } from "../pi.mjs";

const [mode, path, seconds = "5"] = process.argv.slice(2);
const MB = 1024 * 1024;

function generate() {
  const words = "the agent ran python code and inspected files then reported results with exit codes".split(" ");
  const prose = (bytes) => { let s = ""; while (s.length < bytes) s += words[(s.length * 7) % words.length] + " "; return s; };
  const messages = [{ role: "user", text: prose(2000) }];
  // 45 screenshots under the bridge's 10 MiB decoded total; random bytes do not compress, like PNG.
  let images = 45;
  for (let i = 0; i < 240; i++) {
    const id = `toolu_${i}`;
    messages.push({ role: "assistant", text: prose(800), toolCallId: id, toolName: "python_repl",
      arguments: JSON.stringify({ code: prose(1200) }) });
    const row = { role: "tool", toolCallId: id, toolName: "python_repl", text: prose(3000) };
    if (i % 5 === 0 && images-- > 0) row.images = [{ mimeType: "image/png", data: randomBytes(230_000).toString("base64") }];
    messages.push(row);
  }
  messages.push({ role: "user", text: "continue" });
  const frame = { id: "request-1", method: "complete", provider: "anthropic", model: "claude-opus-4-8",
    system: prose(40_000), messages, thinking: "high", conversation: "bench", cacheRetention: "long" };
  const encoded = JSON.stringify(frame) + "\n";
  writeFileSync(path, encoded);
  console.error(`frame ${(encoded.length / MB).toFixed(1)} MiB, ${messages.length} messages`);
}

function fakeServer() {
  const events = [
    { type: "message_start", message: { id: "msg_bench", type: "message", role: "assistant", model: "claude-opus-4-8",
      content: [], stop_reason: null, stop_sequence: null, usage: { input_tokens: 10, output_tokens: 0 } } },
    { type: "content_block_start", index: 0, content_block: { type: "text", text: "" } },
    ...Array.from({ length: 50 }, () => ({ type: "content_block_delta", index: 0, delta: { type: "text_delta", text: "ok " } })),
    { type: "content_block_stop", index: 0 },
    { type: "message_delta", delta: { stop_reason: "end_turn", stop_sequence: null }, usage: { output_tokens: 50 } },
    { type: "message_stop" }];
  const server = createServer((req, res) => {
    let size = 0;
    req.on("data", (c) => { size += c.length; });
    req.on("end", async () => {
      process.stderr.write(`server: body ${(size / MB).toFixed(1)} MiB\n`);
      res.writeHead(200, { "content-type": "text/event-stream" });
      const pause = (Number(seconds) * 1000) / events.length;
      for (const e of events) {
        res.write(`event: ${e.type}\ndata: ${JSON.stringify(e)}\n\n`);
        await new Promise((r) => setTimeout(r, pause));
      }
      res.end();
    });
  });
  server.listen(0, "127.0.0.1", () => process.stdout.write(`${server.address().port}\n`));
}

async function run() {
  const server = spawn(process.execPath, [fileURLToPath(import.meta.url), "server", "-", seconds], { stdio: ["ignore", "pipe", "inherit"] });
  const [port] = await new Promise((resolve) => server.stdout.once("data", (d) => resolve(String(d).split("\n"))));
  let peak = 0;
  let peakAt = "";
  let phase = "read";
  const sample = () => { const m = process.memoryUsage(); if (m.rss > peak) { peak = m.rss; peakAt = phase; } };
  const timer = setInterval(sample, 20);
  const redirect = (url, init) => { phase = "http"; return fetch(String(url).replace("https://api.anthropic.com", `http://127.0.0.1:${port}`), init); };
  const adapter = createAdapter({ env: { ANTHROPIC_API_KEY: "sk-ant-api03-SYNTHETIC_NOT_A_CREDENTIAL" }, fetch: redirect });
  let reply = "";
  const output = new Writable({ write(chunk, _, done) { reply += chunk; done(); } });
  const started = Date.now();
  await serve(createReadStream(path, { highWaterMark: 64 * 1024 }), output, adapter);
  sample(); clearInterval(timer); server.kill();
  const response = JSON.parse(reply);
  if (!response.ok) throw new Error(JSON.stringify(response.error));
  console.error(`ok=${response.ok} text=${JSON.stringify(response.result.text.slice(0, 12))} ` +
    `peak_rss=${(peak / MB).toFixed(0)} MiB (phase ${peakAt}) elapsed=${Date.now() - started} ms`);
}

if (mode === "gen") generate();
else if (mode === "server") fakeServer();
else await run();
