// Runs before the app module: preferences from the query and the fixture App.

import type { Board } from "../src/board/api";
import type { BoundedText, CatalogModel, ContextSize, Profile } from "../src/bridge/types";
import { repo } from "./content";
import { bt, generation, install, profileId } from "./fixture";
import { hostResources, phases, type Phase } from "./host";
import { mcpBindings } from "./mcp";
import { memoryHistory, memoryVersion } from "./memory-history";
import { residentBindings } from "./resident";
import { jobs, scenarios } from "./scenarios";
import { signInFixture } from "./signin";

export const params = new URLSearchParams(location.search);
const name = params.get("scenario") ?? "long-run";
if (!scenarios[name]) {
  throw new Error(`unknown scenario ${name}; known: ${Object.keys(scenarios).join(", ")}`);
}
export const scenario = scenarios[name]();
export const daemon = scenario.daemon;

export const resources = hostResources(profileId);
const phase = (params.get("resources") ?? scenario.resources ?? "ok") as Phase;
if (phase !== "sequence" && !phases.includes(phase)) {
  throw new Error(`unknown resources phase ${phase}; known: sequence, ${phases.join(", ")}`);
}
resources.state.phase = phase;

const capabilities = [
  "conversation.create", "input.submit", "input.reply_to", "conversation.stop", "model.set", "conversations", "conversations.archive", "snapshot", "history", "commands.receipt", "work", "jobs",
  "shells", "shell.tail", "kernel", "timings", "memory", "model", "models", "events.snapshot_resync", "profiles", "context.compact", "content", "runtime",
  "skills", "mcp", "mcp.switch", "context", "usage", "history.after", "attachments.read", "agent.cancel", "queue.cancel", "queue.items", "profile.work", "profile.shells",
  "attachments", "job.pause", "job.resume", "job.cancel", "conversation.rename", "conversation.background", "conversation.pin", "reminders", "goal", "jobs.occurrences", "search", "memory.search", "artifacts", "host.resources", "board", "board.pin", "owner.instructions",
  ...(scenario.capabilities ?? []),
];

// ?native=cli puts every conversation on the claude CLI, ?native=child only the subagents; ,late has the connectors
// arrive after 1.5 s, ,failed fails them and ,unknown loses the answer to every change.
const native = (params.get("native") ?? "").split(",");
if (params.has("native")) {
  capabilities.push("native_tools.set");
  const cli = { provider: "claude-cli", model: "opus", thinking: "high" };
  if (native.includes("cli")) scenario.defaultModel = cli;
  daemon.conversations.forEach((c) => {
    if (native.includes("cli")) Object.assign(c.meta, { model: cli, native_tools: ["WebSearch"] });
    if (native.includes("child") && c.meta.origin === "child") Object.assign(c.meta, { model: { ...cli, model: "sonnet" }, native_tools: ["Artifact", "Read"] });
  });
}

const models: CatalogModel[] = [
  ...(params.has("native") ? [{ provider: "claude-cli", id: "opus", name: "Claude Opus (claude CLI alias)", context_window: 200_000, input: ["text", "image"], reasoning: true, thinking_levels: ["low", "medium", "high", "xhigh", "max"] }] : []),
  { provider: "anthropic", id: "claude-opus-5-5", name: "Claude Opus 5.5", context_window: 200_000, input: ["text", "image"], reasoning: true, thinking_levels: ["low", "medium", "high"] },
  { provider: "openai-codex", id: "gpt-6-astra", name: "Astra 6", context_window: 272_000, input: ["text", "image"], reasoning: true, thinking_levels: ["minimal", "low", "medium", "high", "xhigh", "max"] },
];
const size: ContextSize = {
  provider: "openai-codex", model: "gpt-6-astra", current: 272_000, standard: 272_000, maximum: 872_000, price_above: 272_000,
  price_note: "Above 272k input tokens, API prices are 2× for input and 1.5× for output.",
};

const sampleInstructions = `Always answer in plain English.
Never push, publish, delete files outside the working tree, or send messages to other people without asking me first.
When a command fails, show the exact command and exit code.
When you are unsure between two approaches, state the trade-off in two lines and ask.`;
const instParam = params.get("instructions") ?? "filled";
let ownerInstructionsDamaged = instParam === "damaged";
let ownerInstructions = {
  text: instParam === "empty" ? "" : sampleInstructions,
  revision: instParam === "empty" ? 0 : 1,
  max_chars: 8000,
};

const conv = (id: string) => daemon.conversations.get(id)!;
const dropReminder = (id: string, reminder: string) => (conv(id).meta.reminders = conv(id).meta.reminders?.filter((r) => r.id !== reminder));
/** summaryThrough puts the compaction marker at row 15 of long histories only (long-run), not inside a short live run. */
const summaryThrough = (id: string) => (conv(id).rows.length > 30 ? conv(id).rows[14].id : 0);
const memory = scenario.memory ?? {
  entries: [{ path: "owner.md", directory: false, description: "Who the owner is and how they work" }, { path: "projects", directory: true }, { path: "projects/shop.md", directory: false, description: "Shop project notes" }],
  files: { "owner.md": "---\ndescription: Who the owner is\n---\n# Owner\n", "projects/shop.md": "# Shop\n\nOrder page redesign.\n" },
};
const shellOutput = Array.from({ length: 60 }, (_, i) => `ok  \tgithub.com/nickspopov/stead/internal/pkg${i}\t${(0.2 + i / 10).toFixed(2)}s`).join("\n");
/** search finds rows of every conversation whose text contains the query, newest first. */
const search = (query: string) =>
  [...daemon.conversations.values()]
    .flatMap((c) => c.rows.filter((r) => r.text?.text.toLowerCase().includes(query.toLowerCase())).map((r) => ({ conversation_id: c.meta.id, message_id: r.id, role: r.kind === "assistant" ? "assistant" : "user", snippet: bt(r.text!.text.slice(0, 160)) })))
    .reverse();
const now = Date.now() * 1e6;
const receipt = (requestID: string, conversationID: string, type: string) => ({ request_id: requestID, command_id: "cmd-" + requestID.slice(-6), type, conversation_id: conversationID, status: "accepted" as const });

/** agents is the profile list: a host root's (scenario.profiles) or the single home's default. */
const agents: Profile[] = scenario.profiles ?? [{ id: profileId, name: "Stead", model: scenario.defaultModel ? `${scenario.defaultModel.provider}/${scenario.defaultModel.model}` : "anthropic/claude-opus-5-5" }];
/** attached is the home of the window; "" while a no-home scenario waits for a pick from scenario.known. */
let attached = scenario.known ? "" : "/home/owner/.stead";
const homeState = () =>
  !attached
    ? { home: "", generation, error: "no Stead root or agent home directory selected" }
    : scenario.profiles
      ? { home: attached, root: true, generation, connection: "connected" }
      : { home: attached, generation, connection: "connected" };
const agent = (id: string) => {
  const found = agents.find((a) => a.id === id);
  if (!found) {
    throw JSON.stringify({ code: "not_found", message: `unknown profile ${id}`, retryable: false });
  }
  return found;
};
/** available answers like the host for a profile that is not running. */
const available = (id: string) => {
  const a = agents.find((x) => x.id === id);
  if (a?.state === "stopped" || a?.state === "failed") {
    throw JSON.stringify({ code: "profile_unavailable", message: `profile ${id} is ${a.state}`, retryable: false });
  }
};

/** ?signin=anthropic|openai-codex starts that login at once. */
export const signIn = signInFixture(scenario.signedIn ?? ["anthropic", "openai-codex"], (id, model) => (agent(id).model = model));
const begun = params.get("signin");
if (begun) {
  signIn.start(begun);
}

let notify = false;
let previews = true;
install(daemon, {
  ...signIn.bindings,
  VoiceSettings: () => ({ configured: false, voices: [], voice: "" }),
  NotificationStatus: () => ({ enabled: notify, status: notify ? "authorized" : "off", previews }),
  SetNotifications: (enabled: boolean) => ({ enabled: (notify = enabled), status: enabled ? "authorized" : "off", previews }),
  SetNotificationPreviews: (on: boolean) => ({ enabled: notify, status: notify ? "authorized" : "off", previews: (previews = on) }),
  Home: homeState,
  ChooseHome: homeState,
  KnownHomes: () => scenario.known ?? [],
  AttachHome: (path: string) => ((attached = path), homeState()),
  CreateProfile: (id: string, name: string, _role: string, model: string) => {
    const created: Profile = { id: id || name.toLowerCase(), name, mode: "harness", state: "starting", model: model || "anthropic/claude-opus-5-5" };
    agents.push(created);
    return created;
  },
  RenameProfile: (id: string, name: string) => Object.assign(agent(id), { name }),
  ProfileLifecycle: (id: string, action: string) => Object.assign(agent(id), { state: action === "stop" ? "stopped" : "running", error: undefined }),
  ArchiveProfile: (id: string) => (agents.splice(agents.indexOf(agent(id)), 1), { id, archive: `${id}-20261129T224600Z` }),
  Profiles: () => ({ profiles: agents }),
  Info: () => ({
    protocol_version: 2, daemon_instance: "preview", pid: 4242, state: "running", home: "/home/owner/.stead", product: "Stead",
    default_model: scenario.defaultModel ?? { provider: "anthropic", model: "claude-opus-5-5", thinking: "high" }, slack_enabled: true, memory_revision: "1bd7cdf", capabilities,
    limits: { max_body_bytes: 1 << 20, max_input_bytes: 256 << 10, max_page_rows: 50, max_text_bytes: 64 << 10, max_code_bytes: 16 << 10, max_timing_runs: 50, max_shell_tail_lines: 400, max_shell_tail_bytes: 64 << 10, max_memory_bytes: 256 << 10, max_work_agents: 200, max_event_bytes: 64 << 10 },
  }),
  Models: () => ({ models }),
  ContextSizes: () => ({ models: [size] }),
  SetContextSize: (_p, _provider: string, _model: string, choice: string) => ((size.current = choice === "maximum" ? size.maximum! : size.standard), { models: [size] }),
  Conversations: (p: string, origin: string, _limit: number, cursor: string) => {
    available(p);
    const conversations = [...daemon.conversations.values()].map((c) => ({ ...c.meta, attention: scenario.attention?.[p]?.[c.meta.id] ?? {} }))
      .filter((c) => origin ? c.origin === origin : c.origin !== "child" && c.origin !== "archive")
      .sort((a, b) => (b.last_activity_at ?? "").localeCompare(a.last_activity_at ?? ""));
    const start = Number(cursor);
    const end = start + (origin === "archive" ? 2 : 50);
    return { conversations: conversations.slice(start, end), next_cursor: end < conversations.length ? String(end) : undefined };
  },
  Snapshot: (_p, id: string, limit: number) => daemon.snapshot(id, limit),
  History: (_p, id: string, before: number, limit: number) => daemon.before(id, before, limit),
  HistoryAfter: (_p, id: string, after: number, limit: number) => daemon.after(id, after, limit),
  Model: (_p, id: string) => ({ conversation_id: id, effective: conv(id).meta.model, default: conv(id).meta.model, applies: "next_run" }),
  Context: (_p, id: string) => ({
    conversation_id: id,
    budget: { context_tokens: 200_000, reserved_output_tokens: 32_000, safety_tokens: 8_000, input_limit: 160_000, estimated_input_tokens: scenario.contextTokens ?? 121_400, estimate_basis: "usage", image_tokens_per_image: 1600, image_bytes: 0, image_bytes_limit: 20 << 20 },
    current_manifest: { memory_sha: "1bd7cdfaf830e2", prompt_version: "14", history_count: conv(id).rows.length, summary_through: summaryThrough(id) },
    pending: false,
    status: "idle",
    last_attempt: conv(id).rows.length === 0 ? null : { status: "completed", kind: "auto", attempts: 1, through: summaryThrough(id), completed_at: new Date(Date.now() - 50 * 60_000).toISOString() },
  }),
  Runtime: (_p, id: string) => ({
    conversation_id: id, applies: "would_load_now", product: "Stead", provider: "anthropic", model: "claude-opus-5-5", thinking: "high", os: "darwin", architecture: "arm64",
    working_directory: conv(id).meta.cwd ?? repo, python: "/usr/local/bin/python3.13", execution: "local host process",
    project_instructions: [`${repo}/AGENTS.md`, `${repo}/desktop/AGENTS.md`],
  }),
  Skills: () => ({
    skills: [
      { name: "exa-search", description: "Search the web with Exa.", origin: "shared", type: "python", path: "~/.stead/agents/default/skills/exa-search/SKILL.md" },
      { name: "stead-dev-test", description: "Run Stead tests.", origin: "project", type: "markdown", path: `${repo}/.agents/skills/stead-dev-test/SKILL.md` },
      { name: "stead-release", description: "Release Stead.", origin: "project", type: "markdown", path: `${repo}/.agents/skills/stead-release/SKILL.md` },
      { name: "stead-review", description: "Review Stead changes.", origin: "project", type: "markdown", path: `${repo}/.agents/skills/stead-review/SKILL.md` },
    ],
    warnings: [],
  }),
  OwnerInstructions: () => {
    if (ownerInstructionsDamaged) {
      return Promise.reject(JSON.stringify({ code: "internal", message: "owner instructions are unreadable", retryable: false, details: { reason: "damaged" } }));
    }
    return { ...ownerInstructions };
  },
  SaveOwnerInstructions: (_p: string, req: { text: string; revision: number; replace_damaged?: boolean }) => {
    if (req.replace_damaged) {
      if (!ownerInstructionsDamaged) {
        return Promise.reject(JSON.stringify({ code: "conflict", message: "owner instructions changed elsewhere", retryable: false }));
      }
      ownerInstructionsDamaged = false;
      ownerInstructions = { text: req.text, revision: 1, max_chars: 8000 };
      return { ...ownerInstructions };
    }
    if (ownerInstructionsDamaged) {
      return Promise.reject(JSON.stringify({ code: "internal", message: "owner instructions are unreadable", retryable: false, details: { reason: "damaged" } }));
    }
    if (instParam === "refused" || req.revision !== ownerInstructions.revision) {
      ownerInstructions = {
        text: "Always answer in plain English.\nCheck exit codes before claiming a command succeeded.",
        revision: ownerInstructions.revision + 1,
        max_chars: 8000,
      };
      return Promise.reject(JSON.stringify({ code: "conflict", message: "owner instructions changed elsewhere", retryable: false }));
    }
    if (Array.from(req.text).length > ownerInstructions.max_chars) {
      return Promise.reject(JSON.stringify({ code: "invalid_request", message: "owner instructions must be at most 8000 characters", retryable: false }));
    }
    ownerInstructions = { text: req.text, revision: ownerInstructions.revision + 1, max_chars: 8000 };
    return { ...ownerInstructions };
  },
  ...mcpBindings,
  Timings: (_p, id: string) => ({
    conversation_id: id,
    runs: conv(id).runs.map((r, i) => ({ run_id: r.id, status: r.status, started_ns: now - (i + 1) * 9e11, finished_ns: now - i * 9e11, model_calls: 6 + i, model_ns: 4.1e10, tool_calls: 12, tool_ns: 2.3e10, failed_calls: i % 3 === 2 ? 1 : 0, wall_ns: 7.2e10, idle_ns: 8e9, usage: { input: 118_000, output: 4_200, cache_read: 96_000, reported_calls: 6, cache_reported_calls: 6 } })),
  }),
  RunEvents: (_p, _c, runID: string) => ({ run_id: runID, events: [{ kind: "model", status: "ok", started_ns: now - 6e10, finished_ns: now - 5.2e10, detail: "anthropic/claude-opus-5-5", usage: { input: 118_000, output: 900, cache_read: 96_000 } }] }),
  Kernel: (_p, id: string) => ({
    conversation_id: id, has_checkpoint: true, checkpoint_version: 3, generation: 2, live: "unknown", omitted: ["stead", "bash"],
    variables: [{ name: "REPO", type: "str", bytes: 49 }, { name: "hits", type: "list", bytes: 4096 }, { name: "rows", type: "list", bytes: 18_432 }],
  }),
  Work: (_p, id: string) => scenario.work.find((t) => t.root_id === id) ?? { root_id: id, agents: [] },
  ProfileWork: () => ({ trees: scenario.work }),
  Shells: (_p, id: string) => ({ shells: (scenario.shells ?? []).filter((s) => s.conversation_id === id) }),
  ProfileShells: () => ({ shells: scenario.shells ?? [] }),
  Jobs: () => ({ jobs: scenario.jobs ?? jobs }),
  Occurrences: (_p, jobID: string) => ({ job_id: jobID, occurrences: [] }),
  Search: (_p, query: string, limit: number) => ({ query, hits: search(query).slice(0, limit) }),
  MemoryStats: (_p, revision: string) => {
    const today = Math.floor(Date.now() / 1000);
    const days = Array.from({ length: 30 }, (_, i) => ({
      date: new Date((today - (29 - i) * 86400) * 1000).toISOString().slice(0, 10),
      reads: (i * 3) % 7,
    }));
    const total = (n: number) => days.slice(-n).reduce((sum, d) => sum + d.reads, 0);
    const entries = Object.keys(memory.files).map((path) => {
      const active = path === "deferred/search.md" || path === "projects/shop.md" || path === "projects/payments.md";
      return { path, always_loaded: !path.includes("/"), reads: active ? total(30) + 10 : 0,
        reads_7d: active ? total(7) : 0, reads_30d: active ? total(30) : 0,
        last_read: active ? today : undefined, last_edited: today - 86400 };
    });
    return { revision: revision || "d9c60b2", tracking_since: today - 50 * 86400, entries, total: entries.length, days };
  },
  MemoryTree: (_p, _revision: string, dir: string) => {
    const entries = memory.entries.filter((e) => e.path.split("/").slice(0, -1).join("/") === dir);
    return { revision: "d9c60b2", dir, entries, total: entries.length };
  },
  MemoryFile: (_p, revision: string, path: string) => ({ revision, path, content: bt(memory.files[path] ?? `# ${path}\n`) }),
  MemoryHistory: (_p, revision: string, path: string, cursor: string, limit: number) => memoryHistory(memory, revision, path, cursor, limit),
  MemoryVersion: (_p, revision: string, commit: string, path: string) => memoryVersion(memory, revision, commit, path),
  MemorySearch: (_p, query: string) => ({
    revision: "d9c60b2",
    query,
    matches: Object.entries(memory.files)
      .filter(([, text]) => text.toLowerCase().includes(query.toLowerCase()))
      .map(([path, text]) => ({ path, snippet: bt(text.split("\n").find((l) => l.toLowerCase().includes(query.toLowerCase())) ?? "") })),
  }),
  Content: (_p, id: string, messageID: number, field: string, offset: number, limit: number) => {
    const row = conv(id).rows.find((r) => r.id === messageID || r.step?.result_message_id === messageID);
    const full = ((row?.step as unknown as Record<string, BoundedText | undefined>)?.[field] ?? row?.text)?.text ?? "";
    const text = full.slice(offset, offset + limit);
    return { field, offset, text, bytes: new TextEncoder().encode(text).length, ...(offset + limit < full.length ? { next_offset: offset + limit } : {}) };
  },
  ShellTail: (_p, _c, shellID: string, lines: number) => ({
    shell: (scenario.shells ?? []).find((s) => s.id === shellID),
    lines,
    output: bt(shellOutput.split("\n").slice(-lines).join("\n")),
  }),
  Skill: (_p, _c, name: string) => ({ name, content: bt(`---\nname: ${name}\ndescription: Preview skill.\n---\n# ${name}\n\nSteps of the skill.\n`) }),
  RequestCompaction: (_p, requestID: string, id: string) => ({ ...receipt(requestID, id, "context.compact"), status: "settled" }),
  CancelAgent: (_p, requestID: string, id: string) => receipt(requestID, id, "agent.cancel"),
  CancelQueued: (_p, requestID: string, id: string, workIDs: string[]) => ({ ...receipt(requestID, id, "queue.cancel"), status: "settled", detail: JSON.stringify(Object.fromEntries(workIDs.map((w) => [w, "cancelled"]))) }),
  JobControl: (_p, requestID: string, jobID: string, action: string) => ({ ...receipt(requestID, "", `job.${action}`), status: "settled", detail: jobID }),
  ChooseAttachments: () => [],
  ChooseFiles: () => ["/home/owner/Documents/invoice-december.pdf"],
  StageDropped: () => [],
  StageClipboardFile: (_p, _c, name: string, mime: string, base64: string) => ({ id: "att-1", name: name || "clipboard.png", mime, bytes: Math.floor((base64.length * 3) / 4), inline: mime.startsWith("image/") }),
  RevealArtifact: () => null,
  HostResources: () => resources.sample(),
  Submit: (_p, requestID: string, id: string, text: string) => (daemon.append(id, { t: "owner", text }), receipt(requestID, id, "input.submit")),
  SubmitGoal: (_p, requestID: string, id: string, text: string, _mode: string, _files: string[], _epoch: number, _replyTo: string, replaces: string) => {
    const old = conv(id).meta.goal;
    if (old && old.state !== "reached" && old.id !== replaces) {
      throw JSON.stringify({ code: "conflict", message: "this conversation already has a goal that is not reached", retryable: false, details: { reason: "goal_active", goal_id: old.id } });
    }
    const at = new Date().toISOString();
    conv(id).meta.goal = { id: `goal-${requestID}`, text, revision: text, state: "active", set_by: "owner", set_at: at, as_of: at, elapsed_ms: 0, turns: 1, tokens: 0 };
    daemon.append(id, { t: "owner", text, goal: true });
    return receipt(requestID, id, "input.submit");
  },
  GoalCommand: (_p, requestID: string, id: string, type: string, goalID: string) => {
    const goal = conv(id).meta.goal;
    if (goal?.id !== goalID) {
      throw JSON.stringify({ code: "conflict", message: "the goal has changed meanwhile", retryable: false, details: { reason: "goal_changed" } });
    }
    const states = { "goal.pause": { state: "paused", reason: "owner" }, "goal.resume": { state: "active", reason: undefined } } as const;
    conv(id).meta.goal = type in states ? { ...goal, ...states[type as keyof typeof states] } : undefined;
    return { ...receipt(requestID, id, type), status: "settled" };
  },
  GoalEdit: (_p, requestID: string, id: string, _goalID: string, _revision: string, text: string) => ((conv(id).meta.goal = { ...conv(id).meta.goal!, text, revision: text }), { ...receipt(requestID, id, "goal.edit"), status: "settled" }),
  Stop: (_p, requestID: string, id: string) => receipt(requestID, id, "conversation.stop"),
  Receipt: (_p, requestID: string) => receipt(requestID, scenario.selected, "input.submit"),
  SetModel: (_p, requestID: string, id: string) => ({ ...receipt(requestID, id, "model.set"), status: "settled" }),
  NativeTools: () => ({ tools: ["Artifact", "ArtifactComments", "ArtifactData", "AskUserQuestion", "Bash", "CronDelete", "CronList", "Edit", "NotebookEdit", "PushNotification", "Read", "WebFetch", "WebSearch", "Write"].map((name) => ({ name })) }),
  NativeConnectors: async () => {
    if (native.includes("late")) await new Promise((r) => setTimeout(r, 1500));
    if (native.includes("failed")) throw JSON.stringify({ code: "internal", message: "the claude CLI did not answer within 1m0s", retryable: true });
    return { tools: [{ name: "claude.ai Canva", sign_in: true }, { name: "claude.ai Claude Docs" }, { name: "claude.ai Gmail" }, { name: "claude.ai Google Calendar" }, { name: "claude.ai Google Drive" }, { name: "claude.ai Linear", unavailable: true }, { name: "claude.ai Slack", sign_in: true }] };
  },
  SetNativeTool: (_p, requestID: string, id: string, tool: string, on: boolean) => {
    if (native.includes("unknown")) throw JSON.stringify({ code: "unavailable", message: "The connection was lost.", retryable: true });
    const others = (conv(id).meta.native_tools ?? []).filter((n) => n !== tool);
    conv(id).meta.native_tools = on ? [...others, tool] : others;
    daemon.emit(id, "snapshot.invalidate", { sections: ["model"] });
    return { ...receipt(requestID, id, "native_tools.set"), status: "settled" };
  },
  // top=0|1: the pin of a native board window (macOS), off or on.
  ...(new URLSearchParams(location.search).has("top") ? { WindowAlwaysOnTop: (on?: boolean) => on ?? new URLSearchParams(location.search).get("top") === "1" } : {}),
  Boards: () =>
    Object.values(scenario.boards ?? {})
      .filter((b) => b.scope.startsWith("global"))
      .map((b) => ({
        scope: b.scope,
        name: b.name ?? "",
        title: b.title,
        conversation_id: b.conversation_id ?? "",
        revision: b.revision,
        updated_at: b.updated_at,
        pinned: (b as Board & { pinned?: number }).pinned,
      })),
  PinBoard: (_p, scope: string, pinned: boolean) => {
    const b = scenario.boards?.[scope] as (Board & { pinned?: number }) | undefined;
    if (b) {
      b.pinned = pinned ? Date.now() : undefined;
      daemon.emit("", "snapshot.invalidate", { sections: ["boards"] });
    }
    return {};
  },
  Board: (_p, scope: string) => scenario.boards?.[scope] ?? { scope: scope.startsWith("global") ? scope : "conversation", title: "", revision: 0 },
  BoardData: (_p, scope: string) => scenario.boardData?.(scope) ?? { version: "", sources: {} },
  SetBoardState: (_p, scope: string, _revision: number, state: Record<string, unknown>) => (scenario.boards?.[scope] && (scenario.boards[scope].state = state), {}),
  AnswerBoardAccess: (_p, scope: string, _id: string, action: string) => {
    const b = scenario.boards![scope];
    const { request, grant } = b.files ?? {};
    scenario.boards![scope] = { ...b, files: action.startsWith("allow") ? { grant: request } : action === "refuse" ? { grant, request: { ...request!, refused: true } } : { request } };
    return {};
  },
  BoardFiles: (_p, _scope: string, _revision: number, _grant: string, op: string) => (op === "list" ? { entries: [{ path: "v1.md", type: "file", size: 120, modified: new Date().toISOString() }, { path: "v2.md", type: "file", size: 80, modified: new Date().toISOString() }], truncated: false } : {}),
  BoardAction: (_p, scope: string, requestID: string, _revision: number, label: string, payload: unknown) => {
    const b = scenario.boards?.[scope];
    const target = b?.conversation_id ?? scope;
    daemon.append(target, { t: "owner", text: `[board action: ${label}] (${b?.scope} board ${JSON.stringify(b?.title)}, revision ${b?.revision})\n${JSON.stringify(payload)}` });
    return receipt(requestID, target, "input.submit");
  },
  RenameConversation: (_p, requestID: string, id: string, name: string) => (Object.assign(conv(id).meta, { name, title: name }), { ...receipt(requestID, id, "conversation.rename"), status: "settled" }),
  SetConversationBackground: (_p, requestID: string, id: string, background: boolean) => (Object.assign(conv(id).meta, { background, background_since: background ? new Date().toISOString() : undefined }), { ...receipt(requestID, id, "conversation.background"), status: "settled" }),
  PinConversation: (_p, requestID: string, id: string, pinned: boolean) => (Object.assign(conv(id).meta, { pinned: pinned ? Date.now() : undefined }), { ...receipt(requestID, id, "conversation.pin"), status: "settled" }),
  ImportPins: () => ({}),
  Seen: (p: string, id: string) => {
    if (scenario.attention?.[p]) {
      delete scenario.attention[p][id];
      daemon.emit(id, "snapshot.invalidate", { sections: ["conversations"] }, p);
    }
    return {};
  },
  ReminderDone: (_p, requestID: string, id: string, reminder: string) => (dropReminder(id, reminder), { ...receipt(requestID, id, "reminder.done"), status: "settled" }),
  ReminderKickOff: (_p, requestID: string, id: string, reminder: string) => {
    daemon.append(id, { t: "owner", text: `Let's do this: ${conv(id).meta.reminders?.find((r) => r.id === reminder)?.text}` });
    dropReminder(id, reminder);
    return receipt(requestID, id, "reminder.kick_off");
  },
  ReminderSnooze: (_p, requestID: string, id: string, reminder: string) => (dropReminder(id, reminder), { ...receipt(requestID, id, "reminder.snooze"), status: "settled" }),
  CreateConversation: (_p, requestID: string, { name, cwd, native_tools }: { name: string; cwd?: string; native_tools?: string[] }) => {
    const id = `new-${requestID}`;
    daemon.addConversation({ id, name, title: name, cwd, origin: "local", writable: true, active: false, model: { provider: models[0].provider, model: models[0].id }, native_tools });
    return { ...receipt(requestID, id, "conversation.create"), status: "settled" };
  },
  ...(scenario.resident ? residentBindings({ daemon, fixture: scenario.resident, jobs: scenario.jobs ?? jobs, receipt, models }) : {}),
});
