// Preview of the web page (web.html): the fixture App installed by ./setup
// becomes the backend of an in-page HTTP API, and the real web host
// (src/web/host.ts) replaces window.go on top of it. Every page call so goes
// through the web host's URL, query, body and Reply handling, then this router
// maps the request back to the fixture method. Real HTTP and auth are covered
// by internal/webgateway tests.

import { createWebHost, webDeps } from "../src/web/host";
import { daemon } from "./setup";

const fixture = window.go.main.App;
type Args = (m: string[], q: URLSearchParams, body: any) => unknown[];
const n = (v: string | null) => Number(v ?? 0);
const s = (v: string | null) => v ?? "";

/** routes: "METHOD path" with :params after /v1/profiles/:p, or a daemon-wide /v1 path. */
const routes: [string, string, Args][] = [
  ["GET /v1/info", "Info", () => []],
  ["GET /v1/profiles", "Profiles", () => []],
  ["GET /v1/models", "Models", () => []],
  ["GET /v1/host/resources", "HostResources", () => []],
  ["GET /conversations", "Conversations", ([p], q) => [p, s(q.get("origin")), n(q.get("limit")), s(q.get("cursor"))]],
  ["GET /conversations/:c/snapshot", "Snapshot", ([p, c], q) => [p, c, n(q.get("limit"))]],
  ["GET /conversations/:c/history", "History", ([p, c], q) => [p, c, n(q.get("before") ?? q.get("after")), n(q.get("limit"))]],
  ["GET /conversations/:c/work", "Work", ([p, c]) => [p, c]],
  ["GET /conversations/:c/shells", "Shells", ([p, c]) => [p, c]],
  ["GET /conversations/:c/shells/:s/tail", "ShellTail", ([p, c, sh], q) => [p, c, sh, n(q.get("lines"))]],
  ["GET /conversations/:c/kernel", "Kernel", ([p, c]) => [p, c]],
  ["GET /conversations/:c/timings", "Timings", ([p, c], q) => [p, c, n(q.get("last"))]],
  ["GET /conversations/:c/timings/:r/events", "RunEvents", ([p, c, r]) => [p, c, r]],
  ["GET /conversations/:c/model", "Model", ([p, c]) => [p, c]],
  ["GET /conversations/:c/runtime", "Runtime", ([p, c]) => [p, c]],
  ["GET /conversations/:c/context", "Context", ([p, c]) => [p, c]],
  ["GET /conversations/:c/messages/:m/content", "Content", ([p, c, m], q) => [p, c, Number(m), s(q.get("field")), n(q.get("offset")), n(q.get("limit"))]],
  ["POST /pins/import", "ImportPins", ([p], _q, body) => [p, JSON.parse(body).conversation_ids]],
  ["POST /conversations/:c/seen", "Seen", ([p, c], _q, body) => [p, c, JSON.parse(body)]],
  ["POST /conversations/:c/attachments", "StageClipboardFile", ([p, c], _q, body) => [p, c, "file", "image/png", body]],
  ["GET /instructions", "OwnerInstructions", ([p]) => [p]],
  ["POST /instructions", "SaveOwnerInstructions", ([p], _q, body) => [p, JSON.parse(body)]],
  ["GET /models/context", "ContextSizes", ([p], q) => [p, q.get("refresh") === "true"]],
  ["POST /models/context", "SetContextSize", ([p], _q, body) => [p, ...((j) => [j.provider, j.model, j.size])(JSON.parse(body))]],
  ["GET /native-tools", "NativeTools", ([p]) => [p]],
  ["GET /native-tools/connectors", "NativeConnectors", ([p]) => [p]],
  ["GET /jobs", "Jobs", ([p]) => [p]],
  ["GET /jobs/:j/occurrences", "Occurrences", ([p, j]) => [p, j]],
  ["GET /work", "ProfileWork", ([p]) => [p]],
  ["GET /shells", "ProfileShells", ([p]) => [p]],
  ["GET /memory/stats", "MemoryStats", ([p], q) => [p, s(q.get("revision"))]],
  ["GET /memory/tree", "MemoryTree", ([p], q) => [p, s(q.get("revision")), s(q.get("dir"))]],
  ["GET /memory/file", "MemoryFile", ([p], q) => [p, s(q.get("revision")), s(q.get("path"))]],
  ["GET /memory/history", "MemoryHistory", ([p], q) => [p, s(q.get("revision")), s(q.get("path")), s(q.get("cursor")), n(q.get("limit"))]],
  ["GET /memory/version", "MemoryVersion", ([p], q) => [p, s(q.get("revision")), s(q.get("commit")), s(q.get("path"))]],
  ["GET /memory/search", "MemorySearch", ([p], q) => [p, s(q.get("q")), s(q.get("revision"))]],
  ["GET /search", "Search", ([p], q) => [p, s(q.get("q")), n(q.get("limit"))]],
  ["GET /skills", "Skills", ([p], q) => [p, s(q.get("conversation_id"))]],
  ["GET /skills/:n", "Skill", ([p, name], q) => [p, s(q.get("conversation_id")), name]],
  ["GET /mcp/connections", "MCPConnections", ([p]) => [p]],
  ["POST /mcp/switch", "SwitchMCP", ([p], _q, body) => [p, JSON.parse(body)]],
  ["GET /mcp/connections/:id/tools", "MCPTools", ([p, id]) => [p, id]],
  ["GET /commands/:r", "Receipt", ([p, r]) => [p, r]],
  ["GET /boards", "Boards", ([p]) => [p]],
  ["GET /boards/:b", "Board", ([p, b]) => [p, b]],
  ["GET /boards/:b/data", "BoardData", ([p, b], q) => [p, b, n(q.get("revision")), q.get("force") === "true"]],
  ["POST /boards/:b/pin", "PinBoard", ([p, b], _q, body) => [p, b, JSON.parse(body).pinned]],
  ["POST /boards/:b/state", "SetBoardState", ([p, b], _q, body) => [p, b, JSON.parse(body).revision, JSON.parse(body).state]],
  ["POST /boards/:b/access", "AnswerBoardAccess", ([p, b], _q, body) => [p, b, JSON.parse(body).id, JSON.parse(body).action]],
  ["POST /boards/:b/files", "BoardFiles", ([p, b], _q, body) => [p, b, ...((j) => [j.revision, j.grant, j.op, j.args])(JSON.parse(body))]],
  ["POST /boards/:b/action", "BoardAction", ([p, b], _q, body) => [p, b, ...((j) => [j.request_id, j.revision, j.label, j.payload])(JSON.parse(body))]],
];

const commands: Record<string, [string, (p: string, c: any) => unknown[]]> = {
  "conversation.create": ["CreateConversation", (p, c) => [p, c.request_id, c.payload]],
  "conversation.rename": ["RenameConversation", (p, c) => [p, c.request_id, c.conversation_id, c.payload.name]],
  "conversation.background": ["SetConversationBackground", (p, c) => [p, c.request_id, c.conversation_id, c.payload.background]],
  "conversation.pin": ["PinConversation", (p, c) => [p, c.request_id, c.conversation_id, c.payload.pinned]],
  "reminder.done": ["ReminderDone", (p, c) => [p, c.request_id, c.conversation_id, c.payload.reminder_id, c.payload.revision]],
  "reminder.kick_off": ["ReminderKickOff", (p, c) => [p, c.request_id, c.conversation_id, c.payload.reminder_id, c.payload.revision, c.payload.mode, c.payload.resident_epoch ?? 0]],
  "reminder.snooze": ["ReminderSnooze", (p, c) => [p, c.request_id, c.conversation_id, c.payload.reminder_id, c.payload.revision, c.payload.until]],
  "goal.edit": ["GoalEdit", (p, c) => [p, c.request_id, c.conversation_id, c.payload.goal_id, c.payload.revision, c.payload.text]],
  "goal.pause": ["GoalCommand", (p, c) => [p, c.request_id, c.conversation_id, c.type, c.payload.goal_id]],
  "goal.resume": ["GoalCommand", (p, c) => [p, c.request_id, c.conversation_id, c.type, c.payload.goal_id]],
  "goal.clear": ["GoalCommand", (p, c) => [p, c.request_id, c.conversation_id, c.type, c.payload.goal_id]],
  "goal.close": ["GoalCommand", (p, c) => [p, c.request_id, c.conversation_id, c.type, c.payload.goal_id]],
  "input.submit": ["Submit", (p, c) => [p, c.request_id, c.conversation_id, c.payload.text, c.payload.mode, c.payload.attachment_ids ?? [], c.payload.reply_to ?? ""]],
  "conversation.stop": ["Stop", (p, c) => [p, c.request_id, c.conversation_id, c.payload.expected_run_id]],
  "native_tools.set": ["SetNativeTool", (p, c) => [p, c.request_id, c.conversation_id, c.payload.tool, c.payload.on]],
  "model.set": ["SetModel", (p, c) => [p, c.request_id, c.conversation_id, c.payload.provider, c.payload.model, c.payload.thinking]],
  "context.compact": ["RequestCompaction", (p, c) => [p, c.request_id, c.conversation_id, c.payload.instructions]],
  "agent.cancel": ["CancelAgent", (p, c) => [p, c.request_id, c.conversation_id, c.payload.child_id]],
  "queue.cancel": ["CancelQueued", (p, c) => [p, c.request_id, c.conversation_id, c.payload.work_ids]],
};

function match(method: string, path: string): [string, string[], Args] | undefined {
  const scoped = path.match(/^\/v1\/profiles\/([^/]+)(\/.*)$/);
  const [profile, rest] = scoped ? [decodeURIComponent(scoped[1]), scoped[2]] : ["", path];
  for (const [pattern, name, args] of routes) {
    const [m, p] = pattern.split(" ");
    const want = p.split("/");
    const got = rest.split("/");
    if (m !== method || want.length !== got.length || p.startsWith("/v1/") === !!scoped) {
      continue;
    }
    const params: string[] = scoped ? [profile] : [];
    if (want.every((w, i) => (w.startsWith(":") ? (params.push(decodeURIComponent(got[i])), true) : w === got[i]))) {
      return [name, params, args];
    }
  }
  return undefined;
}

const toBase64 = async (blob: Blob) => btoa(Array.from(new Uint8Array(await blob.arrayBuffer()), (b) => String.fromCharCode(b)).join(""));

async function fixtureFetch(input: RequestInfo | URL, init: RequestInit = {}): Promise<Response> {
  const url = new URL(String(input), location.href);
  const method = init.method ?? "GET";
  const json = (data: unknown, status = 200) => new Response(data === undefined ? "" : JSON.stringify(data), { status });
  if (method === "DELETE") {
    return json(undefined, 204);
  }
  try {
    let reply: any;
    if (method === "POST" && url.pathname.endsWith("/commands")) {
      const body = JSON.parse(String(init.body));
      const profile = decodeURIComponent(url.pathname.split("/")[3]);
      const [name, args] = body.type.startsWith("job.")
        ? ["JobControl", (p: string, c: any) => [p, c.request_id, c.payload.job_id, c.type.slice(4)]]
        : body.payload.goal
          ? ["SubmitGoal", (p: string, c: any) => [p, c.request_id, c.conversation_id, c.payload.text, c.payload.mode, c.payload.attachment_ids ?? [], c.payload.resident_epoch ?? 0, c.payload.reply_to ?? "", c.payload.goal.replaces ?? ""]]
          : commands[body.type];
      reply = await fixture[name](...args(profile, body));
    } else {
      const route = match(method, url.pathname);
      if (!route) {
        return json({ code: "not_found", message: `preview: no route ${method} ${url.pathname}`, retryable: false }, 404);
      }
      const [routeName, params, args] = route;
      const name = routeName === "History" && url.searchParams.has("after") ? "HistoryAfter" : routeName;
      const body = init.body instanceof Blob ? await toBase64(init.body) : init.body;
      reply = await fixture[name](...args(params, url.searchParams, body));
    }
    return json(reply.data);
  } catch (err) {
    return json(JSON.parse(String(err)), 400);
  }
}

/** FixtureEvents is the event stream: fixture envelopes as SSE messages. */
class FixtureEvents {
  static readonly CLOSED = 2;
  readonly CLOSED = 2;
  readyState = 1;
  onopen: (() => void) | null = null;
  onmessage: ((m: { data: string }) => void) | null = null;
  onerror: (() => void) | null = null;
  constructor(_url: string) {
    setTimeout(() => this.onopen?.(), 0);
    daemon.on((envelope) => {
      if (envelope.event) {
        this.onmessage?.({ data: JSON.stringify(envelope.event) });
      } else if (envelope.state === "reconnecting") {
        this.onerror?.();
      } else if (envelope.state === "connected") {
        this.onopen?.();
      }
    });
  }
  close() {}
}

const host = createWebHost({ ...webDeps(), fetch: fixtureFetch as typeof fetch, EventSource: FixtureEvents as unknown as typeof EventSource });
window.go = { main: { App: host.App } };
window.runtime = host.runtime;
host.connect();
