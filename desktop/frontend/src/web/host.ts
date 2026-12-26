// The web page's App: the bound methods of desktop/bindings.go answered over
// the daemon's HTTP gateway instead of Wails. The page
// code is unchanged; this module installs window.go and window.runtime.
// Native-only methods degrade: file dialogs and drops upload through the
// attachment route, Open/Reveal become a new tab or a download.

import type { ApiError, Envelope, HomeState } from "../bridge/types";

type Bound = (...args: any[]) => Promise<unknown>;

/** The web page has one connection for its lifetime. */
export const webGeneration = 1;
const loginPath = "/login";
const updateEvent = "stead:update";
const dropEvent = "stead:drop";

const enc = encodeURIComponent;
const P = (p: string) => `/v1/profiles/${enc(p)}`;
const C = (p: string, c: string) => `${P(p)}/conversations/${enc(c)}`;

/** opt is localclient's itoa: 0 means "server default" and is left out. */
const opt = (n: number) => (n ? n : "");

/** query keeps the non-empty values, like localclient's values(). */
function query(params: Record<string, string | number>): string {
  const q = new URLSearchParams();
  for (const [k, v] of Object.entries(params)) {
    if (v !== "") {
      q.set(k, String(v));
    }
  }
  const s = q.toString();
  return s ? `?${s}` : "";
}

/** failure is thrown as the JSON string the page's toError parses. */
const failure = (e: ApiError) => JSON.stringify(e);

export interface WebDeps {
  fetch: typeof fetch;
  EventSource: typeof EventSource;
  /** login leaves the page for the sign-in form. */
  login: () => void;
  open: (url: string) => void;
  download: (url: string) => void;
  pickFiles: () => Promise<File[]>;
  prompt: (message: string) => string | null;
}

export function loginURL(loc: Pick<Location, "pathname" | "search"> = window.location): string {
  const next = `${loc.pathname}${loc.search}`;
  return next && next !== "/" ? `${loginPath}?next=${encodeURIComponent(next)}` : loginPath;
}

export function webDeps(): WebDeps {
  return {
    fetch: window.fetch.bind(window),
    EventSource: window.EventSource,
    login: () => location.assign(loginURL()),
    open: (url) => void window.open(url, "_blank", "noopener,noreferrer"),
    download: (url) => {
      const a = document.createElement("a");
      a.href = url;
      a.download = "";
      a.click();
    },
    pickFiles: () =>
      new Promise((resolve) => {
        const input = document.createElement("input");
        input.type = "file";
        input.multiple = true;
        input.addEventListener("change", () => resolve([...(input.files ?? [])]));
        input.addEventListener("cancel", () => resolve([]));
        input.click();
      }),
    prompt: (message) => window.prompt(message),
  };
}

export function createWebHost(deps: WebDeps) {
  const handlers = new Map<string, ((data: any) => void)[]>();
  const emit = (name: string, data: unknown) => (handlers.get(name) ?? []).forEach((h) => h(data));
  let connection: "connected" | "reconnecting" | "" = "";
  const drops = new Map<string, File>();
  let dropSeq = 0;
  /** keep returns the key that StageDropped resolves to the file; like a path it ends with the name. */
  const keep = (file: File): string => {
    const key = `web-drop-${++dropSeq}/${file.name}`;
    drops.set(key, file);
    return key;
  };

  async function request(method: string, path: string, body?: BodyInit, headers?: Record<string, string>): Promise<any> {
    let response: Response;
    try {
      response = await deps.fetch(path, { method, body, headers, credentials: "same-origin" });
    } catch (err) {
      throw failure({ code: "unavailable", message: `The gateway is unreachable: ${String(err)}`, retryable: true });
    }
    if (response.status === 401) {
      deps.login();
      throw failure({ code: "unauthorized", message: "Sign in again with a device token.", retryable: false });
    }
    const text = await response.text();
    if (!response.ok) {
      let parsed: ApiError | undefined;
      try {
        parsed = JSON.parse(text);
      } catch {
        // a proxy or the browser answered, not the daemon
      }
      throw failure(parsed?.code ? parsed : { code: "unavailable", message: `HTTP ${response.status}`, retryable: response.status >= 500 });
    }
    return text ? JSON.parse(text) : null;
  }
  const get = (path: string, params: Record<string, string | number> = {}) => request("GET", path + query(params));
  const json = (path: string, body: unknown) => request("POST", path, JSON.stringify(body), { "Content-Type": "application/json" });
  const command = (p: string, requestID: string, type: string, conversationID: string, payload: unknown) =>
    json(`${P(p)}/commands`, { request_id: requestID, type, ...(conversationID ? { conversation_id: conversationID } : {}), payload });
  let attachmentLimit: Promise<number> | undefined;
  /** upload stages one file; the name travels in the query because a header cannot carry UTF-8. */
  const upload = async (p: string, c: string, file: Blob, name: string) => {
    attachmentLimit ??= get("/v1/info").then((info) => info.limits.max_attachment_bytes as number);
    const limit = await attachmentLimit.catch((err) => {
      attachmentLimit = undefined;
      throw err;
    });
    if (file.size > limit) {
      throw failure({ code: "too_large", message: `${name} is larger than the ${Math.floor(limit / (1 << 20))} MiB upload limit.`, retryable: false });
    }
    return request("POST", `${C(p, c)}/attachments${query({ name })}`, file, { "Content-Type": file.type || "application/octet-stream" });
  };
  const uploadAll = async (p: string, c: string, files: File[]) => {
    const staged = [];
    for (const f of files) {
      staged.push(await upload(p, c, f, f.name));
    }
    return staged;
  };
  const fileURL = (p: string, c: string, stagedID: string, messageID: number, index: number) =>
    stagedID ? `${C(p, c)}/attachments/${enc(stagedID)}` : `${C(p, c)}/messages/${messageID}/attachments/${index}`;

  async function home(): Promise<HomeState> {
    try {
      const info = await get("/v1/info");
      return { home: info.home, generation: webGeneration, connection: connection || undefined } as HomeState;
    } catch (err) {
      return { home: location.host, generation: webGeneration, error: JSON.parse(String(err)).message } as HomeState;
    }
  }

  /** Methods that answer a Reply envelope; daemon-wide ones carry profile_id "". */
  const daemonWide: Record<string, () => Promise<unknown>> = {
    Profiles: () => get("/v1/profiles"),
    Info: () => get("/v1/info"),
    Models: () => get("/v1/models"),
    HostResources: () => get("/v1/host/resources"),
  };
  const scoped: Record<string, (p: string, ...a: any[]) => Promise<unknown>> = {
    VoiceSettings: p => get(`${P(p)}/voice/settings`),
    SetVoice: (p, voice: string) => json(`${P(p)}/voice/settings`, { voice }),
    PreviewVoice: async (p, voice: string, sdp: string) => (await json(`${P(p)}/voice/preview`, { voice, sdp })).sdp,
    VoiceSession: async (p, c: string, sdp: string, epoch: number) => (await json(`${C(p, c)}/voice/session`, { sdp, ...(epoch ? { epoch } : {}) })).sdp,
    ResidentVoicePreview: (p, c: string) => get(`${C(p, c)}/voice/preview`),
    VoiceHistory: (p, c: string, before: number) => get(`${C(p, c)}/voice`, { before }),
    AppendVoice: async (p, c: string, call_id: string, seq: number, frames: unknown[], epoch: number) =>
      (await json(`${C(p, c)}/voice`, { call_id, seq, frames, ...(epoch ? { epoch } : {}) })).appended,
    SubmitVoice: (p, rid: string, c: string, text: string, context: string, epoch: number) =>
      command(p, rid, "input.submit", c, { text, mode: "follow_up", voice: { context }, ...(epoch ? { resident_epoch: epoch } : {}) }),
    Conversations: (p, origin: string, limit: number, cursor: string) => get(`${P(p)}/conversations`, { origin, limit: opt(limit), cursor }),
    Snapshot: (p, c: string, limit: number) => get(`${C(p, c)}/snapshot`, { limit: opt(limit) }),
    History: (p, c: string, before: number, limit: number) => get(`${C(p, c)}/history`, { before, limit: opt(limit) }),
    HistoryAfter: (p, c: string, after: number, limit: number) => get(`${C(p, c)}/history`, { after, limit: opt(limit) }),
    Chat: (p, c: string, before: string, limit: number) => get(`${C(p, c)}/chat`, { before, limit: opt(limit) }),
    ChatAround: (p, c: string, around: string, limit: number) => get(`${C(p, c)}/chat`, { around, limit: opt(limit) }),
    ChatAfter: (p, c: string, after: string, limit: number) => get(`${C(p, c)}/chat`, { after, limit: opt(limit) }),
    Resident: (p) =>
      get(`${P(p)}/resident`).catch((err) => {
        if (typeof err !== "string") throw err;
        let error: ApiError;
        try {
          error = JSON.parse(err);
        } catch {
          throw err;
        }
        if (error?.code === "not_found" && error.details?.reason === "no_resident") return null;
        throw err;
      }),
    ResidentCreate: (p, rid: string, payload: unknown) => command(p, rid, "resident.create", "", payload),
    ResidentMode: (p, payload: unknown) => json(`${P(p)}/resident/mode`, payload),
    OwnerInstructions: (p) => get(`${P(p)}/instructions`),
    SaveOwnerInstructions: (p, payload: unknown) => json(`${P(p)}/instructions`, payload),
    ResidentSettings: (p) => get(`${P(p)}/resident/settings`),
    ResidentDefaults: (p, provider: string, model: string) => get(`${P(p)}/resident/settings`, { provider, model }),
    ResidentSave: (p, payload: unknown) => json(`${P(p)}/resident/settings`, payload),
    ResidentHeartbeat: (p, payload: unknown) => json(`${P(p)}/resident/heartbeat`, payload),
    ResidentInspection: (p, runsBefore: number, foldsBefore: number) =>
      get(`${P(p)}/resident/inspection`, { runs_before: opt(runsBefore), folds_before: opt(foldsBefore) }),
    SubmitResident: (p, rid: string, c: string, text: string, mode: string, ids: string[], epoch: number, replyTo: string) =>
      command(p, rid, "input.submit", c, { text, mode, ...(ids.length ? { attachment_ids: ids } : {}), resident_epoch: epoch, ...(replyTo ? { reply_to: replyTo } : {}) }),
    Work: (p, root: string) => get(`${C(p, root)}/work`),
    Jobs: (p) => get(`${P(p)}/jobs`),
    Shells: (p, c: string) => get(`${C(p, c)}/shells`),
    ShellTail: (p, c: string, shell: string, lines: number) => get(`${C(p, c)}/shells/${enc(shell)}/tail`, { lines: opt(lines) }),
    Kernel: (p, c: string) => get(`${C(p, c)}/kernel`),
    Timings: (p, c: string, last: number) => get(`${C(p, c)}/timings`, { last: opt(last) }),
    RunEvents: (p, c: string, run: string) => get(`${C(p, c)}/timings/${enc(run)}/events`),
    MemoryTree: (p, revision: string, dir: string) => get(`${P(p)}/memory/tree`, { revision, dir }),
    MemoryStats: (p, revision: string) => get(`${P(p)}/memory/stats`, { revision }),
    MemoryFile: (p, revision: string, path: string) => get(`${P(p)}/memory/file`, { revision, path }),
    MemoryHistory: (p, revision: string, path: string, cursor: string, limit: number) => get(`${P(p)}/memory/history`, { revision, path, cursor, limit: opt(limit) }),
    MemoryVersion: (p, revision: string, commit: string, path: string) => get(`${P(p)}/memory/version`, { revision, commit, path }),
    MemorySearch: (p, q: string, revision: string) => get(`${P(p)}/memory/search`, { q, revision }),
    Search: (p, q: string, limit: number) => get(`${P(p)}/search`, { q, limit: opt(limit) }),
    Model: (p, c: string) => get(`${C(p, c)}/model`),
    Runtime: (p, c: string) => get(`${C(p, c)}/runtime`),
    Context: (p, c: string) => get(`${C(p, c)}/context`),
    Content: (p, c: string, mid: number, field: string, offset: number, limit: number) => get(`${C(p, c)}/messages/${mid}/content`, { field, offset, limit: opt(limit) }),
    Skills: (p, c: string) => get(`${P(p)}/skills`, { conversation_id: c }),
    Skill: (p, c: string, name: string) => get(`${P(p)}/skills/${enc(name)}`, { conversation_id: c }),
    MCPConnections: (p) => get(`${P(p)}/mcp/connections`),
    SwitchMCP: (p, change: unknown) => json(`${P(p)}/mcp/switch`, change),
    MCPTools: (p, id: string) => get(`${P(p)}/mcp/connections/${enc(id)}/tools`),
    Occurrences: (p, job: string) => get(`${P(p)}/jobs/${enc(job)}/occurrences`),
    ProfileWork: (p) => get(`${P(p)}/work`),
    ProfileShells: (p) => get(`${P(p)}/shells`),
    Receipt: (p, rid: string) => get(`${P(p)}/commands/${enc(rid)}`),
    CreateConversation: (p, rid: string, conversation: unknown) => command(p, rid, "conversation.create", "", conversation),
    RenameConversation: (p, rid: string, c: string, name: string) => command(p, rid, "conversation.rename", c, { name }),
    SetConversationBackground: (p, rid: string, c: string, background: boolean) => command(p, rid, "conversation.background", c, { background }),
    PinConversation: (p, rid: string, c: string, pinned: boolean) => command(p, rid, "conversation.pin", c, { pinned }),
    ImportPins: (p, ids: string[]) => json(`${P(p)}/pins/import`, { conversation_ids: ids }),
    Seen: (p, c: string, report: unknown) => json(`${C(p, c)}/seen`, report),
    ReminderDone: (p, rid: string, c: string, id: string, revision: number) => command(p, rid, "reminder.done", c, { reminder_id: id, revision }),
    ReminderKickOff: (p, rid: string, c: string, id: string, revision: number, mode: string, epoch: number) => command(p, rid, "reminder.kick_off", c, { reminder_id: id, revision, mode, ...(epoch ? { resident_epoch: epoch } : {}) }),
    ReminderSnooze: (p, rid: string, c: string, id: string, revision: number, until: string) => command(p, rid, "reminder.snooze", c, { reminder_id: id, revision, until }),
    Submit: (p, rid: string, c: string, text: string, mode: string, ids: string[] = [], replyTo = "") =>
      command(p, rid, "input.submit", c, { text, mode, ...(ids.length ? { attachment_ids: ids } : {}), ...(replyTo ? { reply_to: replyTo } : {}) }),
    SubmitGoal: (p, rid: string, c: string, text: string, mode: string, ids: string[], epoch: number, replyTo: string, replaces: string) =>
      command(p, rid, "input.submit", c, { text, mode, ...(ids.length ? { attachment_ids: ids } : {}), ...(epoch ? { resident_epoch: epoch } : {}), ...(replyTo ? { reply_to: replyTo } : {}), goal: replaces ? { replaces } : {} }),
    GoalCommand: (p, rid: string, c: string, type: string, goal: string) => command(p, rid, type, c, { goal_id: goal }),
    GoalEdit: (p, rid: string, c: string, goal: string, revision: string, text: string) => command(p, rid, "goal.edit", c, { goal_id: goal, revision, text }),
    Stop: (p, rid: string, c: string, run: string) => command(p, rid, "conversation.stop", c, { expected_run_id: run, scope: "conversation" }),
    SetModel: (p, rid: string, c: string, provider: string, model: string, thinking: string) => command(p, rid, "model.set", c, { provider, model, thinking }),
    ContextSizes: (p, refresh: boolean) => get(`${P(p)}/models/context`, refresh ? { refresh: "true" } : {}),
    SetContextSize: (p, provider: string, model: string, size: string) => json(`${P(p)}/models/context`, { provider, model, size }),
    NativeTools: (p) => get(`${P(p)}/native-tools`),
    NativeConnectors: (p) => get(`${P(p)}/native-tools/connectors`),
    SetNativeTool: (p, rid: string, c: string, tool: string, on: boolean) => command(p, rid, "native_tools.set", c, { tool, on }),
    RequestCompaction: (p, rid: string, c: string, focus: string) => command(p, rid, "context.compact", c, { instructions: focus }),
    JobControl: (p, rid: string, job: string, action: string) => command(p, rid, `job.${action}`, "", { job_id: job }),
    CancelAgent: (p, rid: string, c: string, child: string) => command(p, rid, "agent.cancel", c, { child_id: child }),
    CancelQueued: (p, rid: string, c: string, ids: string[]) => command(p, rid, "queue.cancel", c, { work_ids: ids }),
    ChooseAttachments: async (p, c: string) => uploadAll(p, c, await deps.pickFiles()),
    StageDropped: async (p, c: string, keys: string[]) => {
      const files = keys.map((k) => drops.get(k)).filter((f): f is File => !!f);
      const staged = await uploadAll(p, c, files);
      keys.forEach((k) => drops.delete(k)); // a failed upload can be tried again
      return staged;
    },
    Boards: (p) => get(`${P(p)}/boards`),
    Board: (p, scope: string) => get(`${P(p)}/boards/${enc(scope)}`),
    BoardData: (p, scope: string, revision: number, force: boolean) => get(`${P(p)}/boards/${enc(scope)}/data${query({ revision, force: force ? "true" : "" })}`),
    PinBoard: (p, scope: string, pinned: boolean) => json(`${P(p)}/boards/${enc(scope)}/pin`, { pinned }),
    SetBoardState: (p, scope: string, revision: number, state: unknown) => json(`${P(p)}/boards/${enc(scope)}/state`, { revision, state }),
    AnswerBoardAccess: (p, scope: string, id: string, action: string) => json(`${P(p)}/boards/${enc(scope)}/access`, { id, action }),
    BoardFiles: (p, scope: string, revision: number, grant: string, op: string, args: unknown) => json(`${P(p)}/boards/${enc(scope)}/files`, { revision, grant, op, args }),
    BoardAction: (p, scope: string, rid: string, revision: number, label: string, payload: unknown) =>
      json(`${P(p)}/boards/${enc(scope)}/action`, { request_id: rid, revision, label, payload }),
    StageClipboardFile: (p, c: string, name: string, mime: string, base64: string) =>
      upload(p, c, new Blob([Uint8Array.from(atob(base64), (ch) => ch.charCodeAt(0))], { type: mime }), name || "clipboard"),
  };
  /** Methods that answer their value directly, as the Go bindings do. */
  const raw: Record<string, Bound> = {
    Home: home,
    ChooseHome: home,
    KnownHomes: async () => [],
    AttachHome: home,
    ChooseDirectory: async () => deps.prompt("Working directory on the agent's host (absolute path):")?.trim() ?? "",
    ChooseFiles: async () => (await deps.pickFiles()).map(keep),
    OpenURL: async (url: string) => (deps.open(url), true),
    OpenFile: async (p: string, c: string, s: string, m: number, i: number) => deps.open(fileURL(p, c, s, m, i)),
    RevealFile: async (p: string, c: string, s: string, m: number, i: number) => deps.download(fileURL(p, c, s, m, i)),
    RevealArtifact: async (p: string, aid: number) => deps.download(`${P(p)}/artifacts/${aid}`),
    RemoveAttachment: async (p: string, c: string, s: string) => void (await request("DELETE", `${C(p, c)}/attachments/${enc(s)}`)),
  };

  const App = new Proxy({} as Record<string, Bound>, {
    get(_target, name: string): Bound {
      return async (...args: any[]) => {
        if (raw[name]) {
          return raw[name](...args);
        }
        if (daemonWide[name]) {
          return { generation: webGeneration, profile_id: "", data: await daemonWide[name]() };
        }
        if (scoped[name]) {
          return { generation: webGeneration, profile_id: String(args[0]), data: await scoped[name](...(args as [string])) };
        }
        throw failure({ code: "unsupported", message: `${name} is not available in the web version.`, retryable: false });
      };
    },
  });

  const runtime = {
    EventsOn(name: string, callback: (data: any) => void): () => void {
      const list = handlers.get(name) ?? [];
      list.push(callback);
      handlers.set(name, list);
      return () => list.splice(list.indexOf(callback), 1);
    },
  };

  const setState = (state: "connected" | "reconnecting") => {
    if (connection !== state) {
      connection = state;
      emit(updateEvent, { generation: webGeneration, state } satisfies Envelope);
    }
  };

  /**
   * connect opens the event stream. Like the desktop's localclient, every
   * connection starts fresh and the page refetches on "connected". The browser
   * retries a dropped stream itself; a refused one (401, 5xx) closes it.
   */
  function connect(backoff = 250): void {
    const source = new deps.EventSource("/v1/events");
    source.onopen = () => {
      backoff = 250;
      setState("connected");
    };
    source.onmessage = (message) => {
      const event = JSON.parse(message.data);
      emit(updateEvent, { generation: webGeneration, profile_id: event.profile_id, event } satisfies Envelope);
    };
    source.onerror = () => {
      setState("reconnecting");
      if (source.readyState !== source.CLOSED) {
        return;
      }
      source.close();
      setTimeout(() => {
        void deps
          .fetch("/v1/info", { credentials: "same-origin" })
          .then((r) => (r.status === 401 ? deps.login() : connect(Math.min(backoff * 2, 5000))))
          .catch(() => connect(Math.min(backoff * 2, 5000)));
      }, backoff);
    };
  }

  /** drop hands browser-dropped files to the page as keys StageDropped resolves. */
  function drop(files: File[]): void {
    const keys = files.map((f) => {
      return keep(f);
    });
    if (keys.length) {
      emit(dropEvent, keys);
    }
  }

  return { App, runtime, connect, drop };
}

/** installWeb puts the web App on window, opens the event stream and takes file drops. */
export function installWeb(deps: WebDeps = webDeps()): void {
  const host = createWebHost(deps);
  window.go = { main: { App: host.App } };
  window.runtime = host.runtime;
  window.addEventListener("dragover", (e) => {
    if (e.dataTransfer?.types.includes("Files")) {
      e.preventDefault();
    }
  });
  window.addEventListener("drop", (e) => {
    if (e.dataTransfer?.files.length) {
      e.preventDefault();
      host.drop([...e.dataTransfer.files]);
    }
  });
  host.connect();
}
