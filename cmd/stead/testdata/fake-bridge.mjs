// Deterministic provider bridge for daemon tests. No network, no credentials.
// "sleep:N text" answers after N seconds; "py:CODE" runs one Python cell, also
// after a host label (a subagent's brief).
import { createInterface } from "node:readline";

const lines = createInterface({ input: process.stdin });
const reply = (id, result) => process.stdout.write(JSON.stringify({ id, ok: true, result }) + "\n");

lines.on("line", async (line) => {
  const frame = JSON.parse(line);
  if (frame.method === "models") {
    return reply(frame.id, [{ provider: "fake", id: "echo", name: "Echo", contextWindow: 100000, input: ["text"], reasoning: false }]);
  }
  if (frame.method === "contextSizes") {
    return reply(frame.id, [{ provider: "fake", id: "echo", maximum: 400000 }]);
  }
  if (frame.method === "validateAuthorization" || frame.method === "validateModel") {
    return reply(frame.id, {});
  }
  const messages = frame.messages || [];
  const last = messages[messages.length - 1] || {};
  if (last.role === "tool") {
    return reply(frame.id, { text: "cell result " + last.text, toolCalls: [] });
  }
  const text = last.text || "";
  const sleep = /^sleep:(\d+) /.exec(text);
  if (sleep) {
    await new Promise((resolve) => setTimeout(resolve, Number(sleep[1]) * 1000));
  }
  const py = /(?:^|\n)py:([\s\S]*)$/.exec(text);
  if (py) {
    return reply(frame.id, { text: "", toolCalls: [{ id: "cell-1", name: "python_repl", arguments: { code: py[1] } }] });
  }
  reply(frame.id, { text: "echo " + text, toolCalls: [] });
});
