import { afterEach, describe, expect, test, vi } from "vitest";
import { toError } from "../src/bridge/wails";
import { createWebHost, loginURL, webGeneration, type WebDeps } from "../src/web/host";

type Call = { url: string; method: string; body: unknown; headers: Record<string, string> };

function setup(answer: (call: Call) => Response | Promise<Response> = () => new Response("{}")) {
  const calls: Call[] = [];
  const sources: FakeSource[] = [];
  class FakeSource {
    static readonly CLOSED = 2;
    readonly CLOSED = 2;
    readyState = 0;
    onopen: (() => void) | null = null;
    onmessage: ((m: { data: string }) => void) | null = null;
    onerror: (() => void) | null = null;
    closed = false;
    constructor(public url: string) {
      sources.push(this);
    }
    close() {
      this.closed = true;
    }
  }
  const deps: WebDeps = {
    fetch: vi.fn(async (url: RequestInfo | URL, init: RequestInit = {}) => {
      const call = { url: String(url), method: init.method ?? "GET", body: init.body, headers: (init.headers ?? {}) as Record<string, string> };
      calls.push(call);
      return answer(call);
    }) as unknown as typeof fetch,
    EventSource: FakeSource as unknown as typeof EventSource,
    login: vi.fn(),
    open: vi.fn(),
    download: vi.fn(),
    pickFiles: vi.fn(async () => [new File(["abc"], "notes.txt", { type: "text/plain" })]),
    prompt: vi.fn(() => " /tmp/work "),
  };
  const host = createWebHost(deps);
  return { host, deps, calls, sources, App: host.App };
}

const json = (data: unknown, status = 200) => new Response(JSON.stringify(data), { status });

afterEach(() => vi.useRealTimers());

describe("web host requests", () => {
  test("scoped reads build the local API URL and answer a Reply", async () => {
    const { App, calls } = setup(() => json({ conversations: [] }));
    const reply = await App.Conversations("default", "", 50, "");
    expect(calls[0]).toMatchObject({ url: "/v1/profiles/default/conversations?limit=50", method: "GET" });
    await App.Conversations("default", "", 0, "");
    expect(calls.pop()!.url).toBe("/v1/profiles/default/conversations");
    expect(reply).toEqual({ generation: webGeneration, profile_id: "default", data: { conversations: [] } });
    await App.Content("default", "c/1", 7, "output", 0, 100);
    expect(calls[1].url).toBe("/v1/profiles/default/conversations/c%2F1/messages/7/content?field=output&offset=0&limit=100");
    await App.HistoryAfter("default", "c1", 12, 30);
    expect(calls[2].url).toBe("/v1/profiles/default/conversations/c1/history?after=12&limit=30");
    expect(await App.Info()).toMatchObject({ generation: webGeneration, profile_id: "" });
    expect(calls[3].url).toBe("/v1/info");
    await App.MemoryStats("default", "");
    expect(calls[4].url).toBe("/v1/profiles/default/memory/stats");
    await App.MemoryStats("default", "abc");
    expect(calls[5].url).toBe("/v1/profiles/default/memory/stats?revision=abc");
  });

  test("commands post one JSON Command with the request id", async () => {
    const { App, calls } = setup(() => json({ request_id: "r1", status: "accepted" }, 202));
    await App.Submit("default", "r1", "c1", "hi", "follow_up", ["a1"]);
    await App.JobControl("default", "r2", "job-1", "pause");
    await App.Stop("default", "r3", "c1", "run-9");
    await App.RenameConversation("default", "r4", "c1", "Release notes");
    await App.Submit("default", "r5", "c1", "why?", "steer", [], "m:12");
    await App.ReminderDone("default", "r6", "c1", "rem", 2);
    await App.ReminderKickOff("default", "r8", "c1", "rem", 2, "steer", 3);
    await App.ReminderSnooze("default", "r7", "c1", "rem", 2, "2026-12-22T08:00:00.000Z");
    await App.SubmitGoal("default", "g1", "c1", "ship it", "steer", ["a1"], 3, "m:1", "old");
    await App.SubmitGoal("default", "g2", "c1", "ship it", "follow_up", [], 0, "", "");
    await App.GoalCommand("default", "g3", "c1", "goal.pause", "g");
    await App.GoalEdit("default", "g4", "c1", "g", "rev", "new text");
    expect(calls.splice(-4).map((c) => JSON.parse(String(c.body)))).toEqual([
      { request_id: "g1", type: "input.submit", conversation_id: "c1", payload: { text: "ship it", mode: "steer", attachment_ids: ["a1"], resident_epoch: 3, reply_to: "m:1", goal: { replaces: "old" } } },
      { request_id: "g2", type: "input.submit", conversation_id: "c1", payload: { text: "ship it", mode: "follow_up", goal: {} } },
      { request_id: "g3", type: "goal.pause", conversation_id: "c1", payload: { goal_id: "g" } },
      { request_id: "g4", type: "goal.edit", conversation_id: "c1", payload: { goal_id: "g", revision: "rev", text: "new text" } },
    ]);
    expect(calls.map((c) => [c.method, c.url, c.headers["Content-Type"]])).toEqual([
      ["POST", "/v1/profiles/default/commands", "application/json"],
      ["POST", "/v1/profiles/default/commands", "application/json"],
      ["POST", "/v1/profiles/default/commands", "application/json"],
      ["POST", "/v1/profiles/default/commands", "application/json"],
      ["POST", "/v1/profiles/default/commands", "application/json"],
      ["POST", "/v1/profiles/default/commands", "application/json"],
      ["POST", "/v1/profiles/default/commands", "application/json"],
      ["POST", "/v1/profiles/default/commands", "application/json"],
    ]);
    expect(calls.map((c) => JSON.parse(String(c.body)))).toEqual([
      { request_id: "r1", type: "input.submit", conversation_id: "c1", payload: { text: "hi", mode: "follow_up", attachment_ids: ["a1"] } },
      { request_id: "r2", type: "job.pause", payload: { job_id: "job-1" } },
      { request_id: "r3", type: "conversation.stop", conversation_id: "c1", payload: { expected_run_id: "run-9", scope: "conversation" } },
      { request_id: "r4", type: "conversation.rename", conversation_id: "c1", payload: { name: "Release notes" } },
      { request_id: "r5", type: "input.submit", conversation_id: "c1", payload: { text: "why?", mode: "steer", reply_to: "m:12" } },
      { request_id: "r6", type: "reminder.done", conversation_id: "c1", payload: { reminder_id: "rem", revision: 2 } },
      { request_id: "r8", type: "reminder.kick_off", conversation_id: "c1", payload: { reminder_id: "rem", revision: 2, mode: "steer", resident_epoch: 3 } },
      { request_id: "r7", type: "reminder.snooze", conversation_id: "c1", payload: { reminder_id: "rem", revision: 2, until: "2026-12-22T08:00:00.000Z" } },
    ]);
  });

  test("board reads, state saves and actions use the board routes", async () => {
    const { App, calls } = setup((c) => (c.method === "GET" ? json({ scope: "global", title: "Plan", revision: 3 }) : c.url.endsWith("/state") ? new Response(null, { status: 204 }) : json({ request_id: "r9", status: "accepted" }, 202)));
    const board = await App.Board("kira", "global");
    expect(board).toEqual({ generation: webGeneration, profile_id: "kira", data: { scope: "global", title: "Plan", revision: 3 } });
    await App.Boards("kira");
    await App.BoardData("kira", "global:ops", 3, true);
    await App.BoardData("kira", "global:ops", 3, false);
    await App.SetBoardState("kira", "c/1", 3, { tick: true });
    const receipt = await App.BoardAction("kira", "c/1", "r9", 3, "Approve", { choice: "a" });
    await App.PinBoard("kira", "global:ops", true);
    await App.AnswerBoardAccess("kira", "c/1", "q1", "allow");
    await App.BoardFiles("kira", "c/1", 3, "q1", "read", { path: "a.md" });
    expect(calls.splice(-3).map((c) => [c.method, c.url, JSON.parse(String(c.body))])).toEqual([
      ["POST", "/v1/profiles/kira/boards/global%3Aops/pin", { pinned: true }],
      ["POST", "/v1/profiles/kira/boards/c%2F1/access", { id: "q1", action: "allow" }],
      ["POST", "/v1/profiles/kira/boards/c%2F1/files", { revision: 3, grant: "q1", op: "read", args: { path: "a.md" } }],
    ]);
    expect((receipt as any).data).toEqual({ request_id: "r9", status: "accepted" });
    expect(calls.map((c) => [c.method, c.url, c.headers["Content-Type"]])).toEqual([
      ["GET", "/v1/profiles/kira/boards/global", undefined],
      ["GET", "/v1/profiles/kira/boards", undefined],
      ["GET", "/v1/profiles/kira/boards/global%3Aops/data?revision=3&force=true", undefined],
      ["GET", "/v1/profiles/kira/boards/global%3Aops/data?revision=3", undefined],
      ["POST", "/v1/profiles/kira/boards/c%2F1/state", "application/json"],
      ["POST", "/v1/profiles/kira/boards/c%2F1/action", "application/json"],
    ]);
    expect(calls.slice(4).map((c) => JSON.parse(String(c.body)))).toEqual([
      { revision: 3, state: { tick: true } },
      { request_id: "r9", revision: 3, label: "Approve", payload: { choice: "a" } },
    ]);
  });

  test("API errors keep their code; 401 sends the page to sign in; transport failures are retryable", async () => {
    const error = { code: "read_only", message: "slack conversation", retryable: false };
    let next: () => Response | Promise<Response> = () => json(error, 403);
    const { App, deps } = setup(() => next());
    await expect(App.Snapshot("default", "c1", 40).catch((e) => toError(e))).resolves.toEqual(error);
    next = () => json({ code: "unauthorized", message: "no", retryable: false }, 401);
    await expect(App.Jobs("default").catch((e) => toError(e).code)).resolves.toBe("unauthorized");
    expect(deps.login).toHaveBeenCalledOnce();
    expect(loginURL({ pathname: "/", search: "" })).toBe("/login");
    expect(loginURL({ pathname: "/", search: "?board=global%3Aops&profile=default" })).toBe(
      "/login?next=%2F%3Fboard%3Dglobal%253Aops%26profile%3Ddefault",
    );
    next = () => Promise.reject(new TypeError("Failed to fetch"));
    await expect(App.Info().catch((e) => toError(e))).resolves.toMatchObject({ code: "unavailable", retryable: true });
    await expect(App.ChooseHome().then((h: any) => h.error)).resolves.toMatch(/unreachable/);
    await expect(App.NoSuchMethod().catch((e) => toError(e).code)).resolves.toBe("unsupported");
  });
});

describe("web host native degradations", () => {
  test("file dialog, clipboard and drops upload through the attachment route", async () => {
    const { host, App, calls } = setup((c) =>
      c.url === "/v1/info" ? json({ limits: { max_attachment_bytes: 8 } }) : json({ id: `att-${calls.length}`, mime: c.headers["Content-Type"], bytes: 3 }, 201),
    );
    const picked = (await App.ChooseAttachments("default", "c1")) as any;
    expect(picked.data).toHaveLength(1);
    expect(calls[1]).toMatchObject({ method: "POST", url: "/v1/profiles/default/conversations/c1/attachments?name=notes.txt", headers: { "Content-Type": "text/plain" } });
    await App.StageClipboardFile("default", "c1", "εικόνα.png", "image/png", btoa("\x89PNG"));
    expect(calls[2].url).toBe("/v1/profiles/default/conversations/c1/attachments?name=%CE%B5%CE%B9%CE%BA%CF%8C%CE%BD%CE%B1.png");
    expect(new Uint8Array(await (calls[2].body as Blob).arrayBuffer())).toEqual(new Uint8Array([0x89, 0x50, 0x4e, 0x47]));
    const big = App.StageClipboardFile("default", "c1", "big.bin", "application/octet-stream", btoa("123456789"));
    await expect(big.catch((e) => toError(e).code)).resolves.toBe("too_large");
    expect(calls).toHaveLength(3);
    const dropped: string[][] = [];
    host.runtime.EventsOn("stead:drop", (keys) => dropped.push(keys));
    host.drop([new File(["x"], "a.bin"), new File(["y"], "b.bin")]);
    expect(dropped[0]).toHaveLength(2);
    const staged = (await App.StageDropped("default", "c1", dropped[0])) as any;
    expect(staged.data).toHaveLength(2);
    expect((await App.StageDropped("default", "c1", dropped[0])) as any).toMatchObject({ data: [] });
    // Files chosen before there is a conversation carry their name in the key.
    const chosen = (await App.ChooseFiles()) as string[];
    expect(chosen.map((k) => k.split("/").pop())).toEqual(["notes.txt"]);
    expect(((await App.StageDropped("default", "c1", chosen)) as any).data).toHaveLength(1);
  });

  test("Open, Reveal and Remove map to new tab, download and DELETE", async () => {
    const { App, deps, calls } = setup(() => new Response(null, { status: 204 }));
    await App.OpenFile("default", "c1", "", 5, 1);
    expect(deps.open).toHaveBeenCalledWith("/v1/profiles/default/conversations/c1/messages/5/attachments/1");
    await App.RevealFile("default", "c1", "att 1", 0, 0);
    expect(deps.download).toHaveBeenCalledWith("/v1/profiles/default/conversations/c1/attachments/att%201");
    await App.RevealArtifact("default", 42);
    expect(deps.download).toHaveBeenLastCalledWith("/v1/profiles/default/artifacts/42");
    await App.RemoveAttachment("default", "c1", "att-1");
    expect(calls[0]).toMatchObject({ method: "DELETE", url: "/v1/profiles/default/conversations/c1/attachments/att-1" });
    expect(await App.ChooseDirectory()).toBe("/tmp/work");
    expect(await App.OpenURL("https://example.com")).toBe(true);
  });
});

describe("web host events", () => {
  test("the SSE stream becomes stead:update envelopes and a refused stream checks the token", async () => {
    vi.useFakeTimers();
    const { host, deps, sources } = setup(() => json({ code: "unauthorized" }, 401));
    const envelopes: any[] = [];
    host.runtime.EventsOn("stead:update", (e) => envelopes.push(e));
    host.connect();
    expect(sources[0].url).toBe("/v1/events");
    sources[0].onopen!();
    const event = { seq: 3, cursor: "i:3", profile_id: "default", conversation_id: "c1", kind: "run.started", payload: { run_id: "r" } };
    sources[0].onmessage!({ data: JSON.stringify(event) });
    sources[0].readyState = 0;
    sources[0].onerror!();
    expect(sources[0].closed).toBe(false);
    sources[0].readyState = 2;
    sources[0].onerror!();
    expect(sources[0].closed).toBe(true);
    await vi.runAllTimersAsync();
    expect(envelopes).toEqual([
      { generation: webGeneration, state: "connected" },
      { generation: webGeneration, profile_id: "default", event },
      { generation: webGeneration, state: "reconnecting" },
    ]);
    expect(deps.login).toHaveBeenCalledOnce();
    expect(sources).toHaveLength(1);
  });

  test("a refused stream with a valid token reconnects", async () => {
    vi.useFakeTimers();
    const { host, sources } = setup(() => json({}));
    host.connect();
    sources[0].readyState = 2;
    sources[0].onerror!();
    await vi.runAllTimersAsync();
    expect(sources).toHaveLength(2);
  });
});

test("web voice calls are profile scoped and cannot mutate the shared key", async () => {
  const { App, calls } = setup(() => json({ sdp: "answer", appended: true }));
  expect(await App.VoiceSession("other", "chat", "offer", 0)).toMatchObject({ data: "answer" });
  await App.VoiceSettings("other");
  await App.SetVoice("other", "cedar");
  await App.PreviewVoice("other", "ash", "offer");
  await App.VoiceHistory("other", "chat", 0);
  expect(await App.AppendVoice("other", "chat", "id", 0, [], 0)).toMatchObject({ data: true });
  await App.SubmitVoice("other", "request", "chat", "Check this", "Earlier", 0);
  for (const name of ["SetVoiceKey", "RemoveVoiceKey"]) await expect(App[name]("other")).rejects.toContain("unsupported");
  expect(calls.map(c => c.url)).toEqual([
    "conversations/chat/voice/session", "voice/settings", "voice/settings", "voice/preview",
    "conversations/chat/voice?before=0", "conversations/chat/voice", "commands",
  ].map(p => `/v1/profiles/other/${p}`));
  expect(calls.map(c => JSON.parse(String(c.body ?? "null")))).toEqual([
    { sdp: "offer" }, null, { voice: "cedar" }, { voice: "ash", sdp: "offer" }, null, { call_id: "id", seq: 0, frames: [] },
    { request_id: "request", type: "input.submit", conversation_id: "chat", payload: { text: "Check this", mode: "follow_up", voice: { context: "Earlier" } } },
  ]);
});

test("web Resident voice calls carry the epoch and read the transcript preview", async () => {
  const { App, calls } = setup(() => json({ sdp: "answer", appended: true, input: [], messages: 0, bytes: 0 }));
  await App.VoiceSession("p", "res", "offer", 4);
  await App.AppendVoice("p", "res", "id", 2, [], 4);
  await App.SubmitVoice("p", "request", "res", "Check this", "", 4);
  expect(await App.ResidentVoicePreview("p", "res")).toMatchObject({ data: { input: [], messages: 0, bytes: 0 } });
  expect(calls.map(c => [c.method ?? "GET", c.url, JSON.parse(String(c.body ?? "null"))])).toEqual([
    ["POST", "/v1/profiles/p/conversations/res/voice/session", { sdp: "offer", epoch: 4 }],
    ["POST", "/v1/profiles/p/conversations/res/voice", { call_id: "id", seq: 2, frames: [], epoch: 4 }],
    ["POST", "/v1/profiles/p/commands", { request_id: "request", type: "input.submit", conversation_id: "res", payload: { text: "Check this", mode: "follow_up", voice: { context: "" }, resident_epoch: 4 } }],
    ["GET", "/v1/profiles/p/conversations/res/voice/preview", null],
  ]);
});
