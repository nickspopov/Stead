// Scenarios selected by ?scenario=: each builds the fixture daemon, the
// conversation to open and an optional stream of appends.

import type { Attention, Conversation, Goal, Job, KnownHome, MemoryEntry, Profile, Shell, WorkTree } from "../src/bridge/types";
import { liveSpecs, longContent, longRun, repo, steps, subagentDone, subagentNotices, subagentUpdate, hostBashDone } from "./content";
import { bt, Daemon, profileId, type Spec } from "./fixture";
import type { Phase } from "./host";
import type { QueueItem } from "../src/work/api";
import type { Board, BoardData } from "../src/board/api";
import { boardScenarios } from "./boards";
import { readmeScenarios } from "./readme";
import { residentScenarios, type ResidentFixture } from "./resident";

export interface Scenario {
  daemon: Daemon;
  /** The conversation opened at start; "" opens none (rest state). */
  selected: string;
  /** Default append interval in ms; 0 streams nothing unless ?stream= asks. */
  interval: number;
  /** tick appends the i-th live change to the selected conversation. */
  tick(i: number): void;
  work: WorkTree[];
  shells?: Shell[];
  jobs?: Job[];
  memory?: { entries: MemoryEntry[]; files: Record<string, string> };
  /** Defaults for ?section=, ?panel= and ?resources=. */
  section?: string;
  panel?: string;
  resources?: Phase;
  /** Boards by scope ("global", "global:<slug>" or a conversation id), for the board bindings. */
  boards?: Record<string, Board>;
  /** boardData answers BoardData for a board scope; absent = no data beyond the board's own. */
  boardData?(scope: string): BoardData | undefined;
  /** Profiles of a host root; absent = a single home serving "default". */
  profiles?: Profile[];
  /** No home attached yet: the launcher lists these roots and homes (KnownHomes). */
  known?: KnownHome[];
  /** Default for ?open=. */
  open?: string;
  /** What the owner has not seen, by profile and conversation (Conversation.attention); Seen clears it. */
  attention?: Record<string, Record<string, Attention>>;
  /** Capabilities added to the ordinary list. */
  capabilities?: string[];
  /** The Resident behind the Resident bindings; absent = the bindings are not installed. */
  resident?: ResidentFixture;
  /** Providers with a stored sign-in; absent = both. */
  signedIn?: string[];
  /** The agent's default model; absent = claude-opus-5-5. */
  defaultModel?: Conversation["model"];
  /** Default for ?memory=. */
  memoryFile?: string;
  /** Estimated input tokens of every conversation, for the context gauge; absent = 121,400. */
  contextTokens?: number;
  /** after runs once the preview is ready (e.g. drop the connection). */
  after?(): void;
}

/** queued is one pending owner input of a conversation's queue (Snapshot queue.items). */
const queued = (text: string, ageSeconds: number): QueueItem => ({ work_id: `w-${ageSeconds}`, mode: "queue", preview: bt(text), created_at: new Date(Date.now() - ageSeconds * 1000).toISOString(), owner: true });

const model = { provider: "anthropic", model: "claude-opus-5-5", thinking: "high" };
const minutes = (n: number) => new Date(Date.now() - n * 60_000).toISOString();

function conversation(id: string, title: string, over: Partial<Conversation> = {}): Conversation {
  const c: Conversation = { id, title, origin: "local", writable: true, model, active: false, last_activity_at: minutes(30), ...over };
  // A local root lives in the session catalog, whose name is its title.
  return c.origin === "local" ? { name: title, ...c } : c;
}

/** sidebar is the everyday list around the conversation on screen. */
function sidebar(d: Daemon): void {
  const rows: Conversation[] = [
    conversation("c-release", "Release 2.4: database migration, backup and integrity checks", { last_activity_at: minutes(55), cwd: repo }),
    conversation("c-tui", "Snapshot tests drift after the UI library upgrade", { last_activity_at: minutes(140), last_run: { id: "r-t", status: "failed" } }),
    conversation("c-research", "Research: how chat apps draw threads and tool steps", { last_activity_at: minutes(60 * 26) }),
    conversation("c-yesterday", "Payment provider: retry on 529 overloaded", { last_activity_at: minutes(60 * 30), last_run: { id: "r-y", status: "cancelled" } }),
    conversation("c-slack-dm", "DM · Sam Rivera", { origin: "slack", writable: false, last_activity_at: minutes(12) }),
    conversation("c-slack-ch", "#shop-dev · nightly end-to-end run failed on a race in the order queue", { origin: "slack", writable: false, last_activity_at: minutes(60 * 5) }),
  ];
  rows.forEach((c) => d.addConversation(c, [{ id: `run-${c.id}`, status: "completed", rows: [{ t: "owner", text: c.title }, { t: "assistant", text: "Done." }] }]));
}

function longRunScenario(): Scenario {
  const d = new Daemon();
  const id = "c-memory";
  d.addConversation(
    conversation(id, "Order totals off by a cent — one pricing function for the cart and the checkout API", { cwd: repo, last_activity_at: minutes(2), last_run: { id: "run-05", status: "completed" } }),
    longRun,
    Date.now() - 95 * 60_000,
    80_000,
  );
  sidebar(d);
  return { daemon: d, selected: id, interval: 0, tick: (i) => void d.append(id, liveSpecs[i % liveSpecs.length]), work: [] };
}

function runningScenario(): Scenario {
  const d = new Daemon();
  const id = "c-live";
  const started = Date.now() - 185_000;
  const data = d.addConversation(
    conversation(id, "Order page: preview on fixtures and headless screenshots", {
      cwd: `${repo}/web`,
      active: true,
      last_activity_at: minutes(0),
      last_run: { id: "run-live", status: "running", started_at: new Date(started).toISOString() },
    }),
    [
      { id: "run-prev", status: "completed", rows: [{ t: "owner", text: "Build a preview of the order page on fixtures so designers can take screenshots without a running backend." }, { t: "assistant", text: "Got it. I will start with how the tests stub `window.api`, then build a separate vite config." }] },
      { id: "run-live", status: "running", rows: [{ t: "owner", text: "go ahead, and capture the long run in the dark theme right away" }, ...steps(12, 1)] },
    ],
    started - 120_000,
    20_000,
  );
  data.queue = { pending: 1, steer_pending: 0, items: [queued("after the preview also capture the light theme at 1000 px", 40)] };
  data.meta.queued = 1;
  // One source of truth for the run start: the conversation reports the generated run's start, as the daemon does.
  data.meta.last_run = { ...data.meta.last_run!, started_at: data.runs.find((r) => r.id === "run-live")!.started_at };
  sidebar(d);
  const extras: Spec[] = [hostBashDone, subagentUpdate, { t: "assistant", text: "Interim: the preview build passed, `dist/` is unchanged. Taking screenshots." }];
  let open: { row: ReturnType<Daemon["append"]>; spec: Extract<Spec, { t: "step" }> } | null = null;
  const tick = (i: number) => {
    if (open) {
      d.complete(id, open.row, open.spec);
      open = null;
      return;
    }
    if (i % 7 === 6) {
      d.append(id, extras[Math.floor(i / 7) % extras.length]);
      return;
    }
    const spec = steps(1, i)[0] as Extract<Spec, { t: "step" }>;
    open = { row: d.append(id, { ...spec, running: true }), spec };
  };
  const work: WorkTree[] = [
    {
      root_id: id,
      agents: [
        { id: "c-child-designer", parent_id: id, depth: 1, name: "designer", status: "running", model: "anthropic/claude-fable-5-2", thinking: "medium", progress: "bash  node scripts/preview.mjs shot --page orders --theme dark", activity: "Design tokens, logo mark, side panel", tool_count: 18, last_tool: "python_repl", elapsed_seconds: 124 },
        { id: "c-child-w-tests", parent_id: id, depth: 1, name: "w-tests", status: "running", model: "anthropic/claude-opus-5-5", thinking: "high", progress: "running python -m pytest -q tests/pricing", tool_count: 14, last_tool: "python_repl", elapsed_seconds: 212 },
        { id: "c-child-reviewer", parent_id: id, depth: 1, name: "reviewer-with-a-rather-long-name", status: "completed", model: "openai-codex/gpt-6-astra", tool_count: 31, elapsed_seconds: 640, result: bt("NONBLOCKING; 3 findings") },
      ],
    },
  ];
  childConversation(d, work[0].agents[0]);
  return { daemon: d, selected: id, interval: 700, tick, work, shells: [liveShell(id)] };
}

/** childConversation adds a subagent's own transcript (read-only, not in the list). */
function childConversation(d: Daemon, agent: WorkTree["agents"][number]): void {
  d.addConversation(
    conversation(agent.id, agent.name, { origin: "child", writable: false, parent_id: agent.parent_id, active: agent.status === "running", last_activity_at: minutes(0), last_run: { id: `run-${agent.id}`, status: "running" } }),
    [{ id: `run-${agent.id}`, status: "running", rows: [{ t: "owner", text: "Design tokens, logo mark and side panel for the order page. Report to notes/design.md." }, { t: "assistant", text: "Starting with the token table, then the side panel frame." }, ...steps(4, 2)] }],
    Date.now() - 124_000,
    15_000,
  );
}

const liveShell = (id: string, over: Partial<Shell> = {}): Shell => ({
  id: "08597cf0", conversation_id: id, command: `cd ${repo} && python -m pytest -q`, pid: 31694, status: "running", running: true, exit_code: null, persistent: false, cwd: repo, generation: 1, created_at: new Date(Date.now() - 48_000).toISOString(), ...over,
});

function panelScenario(): Scenario {
  return { ...runningScenario(), interval: 0, panel: "subagent:c-child-designer" };
}

/** nowScenario: two running conversations, a running subagent with its shell, a root shell, one queued input, two jobs and two subagents finished within 24 h (§3.3). */
function nowScenario(): Scenario {
  const d = new Daemon();
  const started = (s: number) => new Date(Date.now() - s * 1000).toISOString();
  d.addConversation(conversation("c-ui", "UI v2 — design round", { cwd: repo, active: true, last_activity_at: minutes(1), last_run: { id: "run-ui", status: "running", started_at: started(73) } }), [
    { id: "run-ui", status: "running", rows: [{ t: "owner", text: "Do the second design round based on the two review reports." }, ...steps(5, 3)] },
  ]);
  d.addConversation(conversation("c-core", "core", { cwd: repo, active: true, last_activity_at: minutes(4), last_run: { id: "run-core", status: "running", started_at: started(242) } }), [
    { id: "run-core", status: "running", rows: [{ t: "owner", text: "Check the gate before the release." }, ...steps(3, 6), subagentDone] },
  ]);
  d.addConversation(conversation("c-cutover", "Release 2.5 cutover", { cwd: repo, queued: 1, last_activity_at: minutes(20), last_run: { id: "run-cut", status: "completed" } }), [
    { id: "run-cut", status: "completed", rows: [{ t: "owner", text: "Prepare the cutover." }, { t: "assistant", text: "Done, waiting for confirmation." }] },
  ]).queue = { pending: 1, steer_pending: 0, items: [queued("after the release, check Slack images", 300)] };
  sidebar(d);
  const work: WorkTree[] = [
    {
      root_id: "c-ui",
      agents: [
        { id: "c-child-designer", parent_id: "c-ui", depth: 1, name: "designer", status: "running", model: "anthropic/claude-fable-5-2", thinking: "medium", progress: "bash  node scripts/preview.mjs shot", tool_count: 18, last_tool: "python_repl", elapsed_seconds: 124 },
        { id: "c-child-product-review", parent_id: "c-ui", depth: 1, name: "product-review", status: "completed", model: "openai-codex/gpt-6-astra", tool_count: 38, elapsed_seconds: 341, result: bt("Report ready: notes/product-review.md"), finished_at: minutes(35) },
      ],
    },
    { root_id: "c-core", agents: [{ id: "c-child-a-refinement", parent_id: "c-core", depth: 1, name: "a-refinement", status: "completed", model: "anthropic/claude-opus-5-5", tool_count: 22, elapsed_seconds: 480, result: bt("Refinement notes in notes/ui-bugs.md"), finished_at: minutes(9 * 60) }] },
  ];
  childConversation(d, work[0].agents[0]);
  const shells = [
    liveShell("c-ui"),
    // A subagent's own shell: the daemon lists it under the child, Now shows it under c-ui.
    liveShell("c-child-designer", { id: "5be1c41d", command: "npm run build", pid: 31702 }),
  ];
  const jobs: Job[] = [
    { id: "j-heartbeat", name: "heartbeat", kind: "heartbeat", conversation_id: "c-core", interval_seconds: 1800, timezone: "Europe/Berlin", next_at: minutes(-25), enabled: true, cancelled: false, delivery_mode: "conversation", source: "owner" },
    { id: "j-morning", name: "morning-check", kind: "job", conversation_id: "c-core", cron: "0 9 * * *", timezone: "Europe/Berlin", next_at: minutes(-11 * 60), enabled: true, cancelled: false, delivery_mode: "conversation", source: "owner" },
  ];
  return { daemon: d, selected: "c-ui", interval: 0, tick: () => {}, work, shells, jobs, section: "now" };
}

function memoryScenario(): Scenario {
  const s = longRunScenario();
  const edited = (m: number) => Math.floor(Date.now() / 1000) - m * 60;
  const files: Record<string, string> = {
    "MEMORY.md": "# Memory index\n\n- owner.md — who the owner is\n- shop-project.md — shop project handover\n- deferred/ — parked ideas\n",
    "owner.md": "---\ndescription: Who the owner is and how they work\n---\n# Owner\n\nSam. Wants reports in short sentences.\n",
    "shop-project.md": `---\ndescription: Shop project handover: architecture, release, open items\n---\n# Shop: handover\n\n${"Prices are integer cents; one pricing function serves the cart page and the checkout API. ".repeat(6)}\n\n## Open items\n\n1. Order page redesign.\n2. Faster product search.\n`,
    "deferred/MEMORY.md": "# Deferred\n\n- search.md — product search notes\n",
    "deferred/search.md": "---\ndescription: Product search design notes\n---\n# Search\n\nDeferred to next quarter.\n",
  };
  const entries: MemoryEntry[] = [
    { path: "MEMORY.md", directory: false, description: "Memory index", last_edited: edited(600) },
    { path: "owner.md", directory: false, description: "Who the owner is and how they work", last_edited: edited(3000) },
    { path: "shop-project.md", directory: false, description: "Shop project handover: architecture, release, open items", last_edited: edited(5) },
    { path: "deferred", directory: true, description: "Parked ideas" },
    { path: "deferred/MEMORY.md", directory: false, description: "Index of parked ideas", last_edited: edited(900) },
    { path: "deferred/search.md", directory: false, description: "Product search design notes", last_edited: edited(1500) },
  ];
  return { ...s, memory: { entries, files }, section: "memory" };
}

function reconnectScenario(): Scenario {
  const s = longRunScenario();
  return { ...s, resources: "offline", after: () => s.daemon.connection("reconnecting") };
}

function firstRunScenario(): Scenario {
  return { daemon: new Daemon(), selected: "", interval: 0, tick: () => {}, work: [], capabilities: ["resident.manage"] };
}

/** signin: a new agent whose model has no sign-in yet. */
function signInScenario(): Scenario {
  return { ...firstRunScenario(), signedIn: [] };
}

/** signin-failed: the last run failed because the stored sign-in expired. */
function signInFailedScenario(): Scenario {
  const d = new Daemon();
  const id = "c-expired";
  const data = d.addConversation(conversation(id, "Tidy the Downloads folder", { last_activity_at: minutes(1), last_run: { id: "r-expired", status: "failed" } }), [
    { id: "r-first", status: "completed", rows: [{ t: "owner", text: "Look through my Downloads folder and suggest how to tidy it. Do not move anything yet." }, { t: "assistant", text: "Most of it is old installers and screenshots. I would sort it into three folders and delete nothing." }] },
    { id: "r-expired", status: "failed", rows: [{ t: "owner", text: "Good, do that." }] },
  ], Date.now() - 120_000);
  Object.assign(data.runs[1], { failure: "model/sign-in", failed_model: "anthropic/claude-opus-5-5", finished_at: minutes(0) });
  sidebar(d);
  return { daemon: d, selected: id, interval: 0, tick: () => {}, work: [] };
}

/** no-home: first launch, nothing remembered; the launcher offers the homes it found. */
function noHomeScenario(): Scenario {
  const known: KnownHome[] = [
    { path: "/home/owner/.stead/agents/default" },
    { path: "/home/owner/.stead/agents/research" },
  ];
  return { daemon: new Daemon(), selected: "", interval: 0, tick: () => {}, work: [], known };
}

function longContentScenario(): Scenario {
  const d = new Daemon();
  const id = "c-long";
  d.addConversation(
    conversation(id, `A very long conversation title about ${repo}/web/templates/orders and path wrapping in the browser`, { cwd: `${repo}/web/templates/orders/very-long-directory-name`, last_activity_at: minutes(1), last_run: { id: "run-lc-1", status: "completed" } }),
    longContent,
  );
  sidebar(d);
  return { daemon: d, selected: id, interval: 0, tick: (i) => void d.append(id, liveSpecs[i % liveSpecs.length]), work: [] };
}

function resourcesScenario(): Scenario {
  return { ...runningScenario(), interval: 0, resources: "sequence" };
}

function emptyScenario(): Scenario {
  const d = new Daemon();
  const id = "c-new";
  d.addConversation(conversation(id, "release notes", { cwd: repo, last_activity_at: minutes(0) }));
  sidebar(d);
  return { daemon: d, selected: id, interval: 0, tick: () => {}, work: [] };
}

const titles = [
  "Fix: the cart button overlaps the last order row when the list is empty",
  "Payment log review: why a 529 overloaded turns into a failed order instead of a retry",
  "Weekly review",
  "Database migration: backup of the production snapshot with integrity checks before the schema flip",
  "Charts in the admin report",
  "UI research: design systems, tokens, row density, how order steps are drawn",
  "pytest flake in tests/orders/test_queue.py:214 (test_coalesce_missed_retries)",
  "Slack alerts for failed payments",
  "Admin: server resources in the bottom-left corner (CPU, memory of web + workers + database)",
  "Python 3.13",
  "Search hit rate dropped after the catalog reshuffle — measure and restore",
  "Moving product notes from a wiki into the knowledge base, without duplicates and with a short description",
];


function manyScenario(): Scenario {
  const d = new Daemon();
  const statuses = ["completed", "failed", "cancelled", "interrupted", "completed", "completed"] as const;
  for (let i = 0; i < 64; i++) {
    const slack = i % 6 === 5;
    const title = slack ? `#shop-dev · ${titles[i % titles.length]}` : `${titles[i % titles.length]}${i >= titles.length ? ` (${Math.floor(i / titles.length) + 1})` : ""}`;
    const status = statuses[i % statuses.length];
    d.addConversation(
      conversation(`c-${String(i).padStart(2, "0")}`, title, {
        origin: slack ? "slack" : "local",
        writable: !slack,
        active: i === 1 || i === 7,
        last_activity_at: minutes(i < 12 ? i * 17 : i * 60 * 9),
        last_run: { id: `r-${i}`, status: i === 1 || i === 7 ? "running" : status },
        cwd: repo,
      }),
      [{ id: `run-${i}`, status: "completed", rows: [{ t: "owner", text: title }, ...steps(2, i), { t: "assistant", text: "Done, details above." }] }],
    );
  }
  return { daemon: d, selected: "c-02", interval: 0, tick: () => {}, work: [] };
}

/** history records the before= cursors the app asked for (probes of B2/B4: requests must settle). */
function counted(d: Daemon): Daemon {
  const before = d.before.bind(d);
  const seen: number[] = ((window as unknown as { __history: number[] }).__history = []);
  d.before = (id, beforeId, limit) => {
    if (seen.push(beforeId) > 60) {
      throw new Error("preview: more than 60 history pages; the requests do not settle");
    }
    return before(id, beforeId, limit);
  };
  return d;
}

/** Search for "ultramarine" to jump behind the newest page of a runless archive. */
function importedScenario(): Scenario {
  const d = new Daemon();
  sidebar(d);
  const titles = ["Choosing the chart colors", "Export settings", "Restoring the old map"];
  titles.forEach((title, index) => {
    const id = `archive-${String(index).padStart(32, "0")}`;
    const start = Date.UTC(2025, 8, 22 + index, 10);
    const count = index ? 2 : 620;
    const last = new Date(start + (count - 1) * 60000).toISOString();
    const data = d.addConversation(conversation(id, title, { origin: "archive", writable: false, last_activity_at: last, model: { provider: "", model: "" } }));
    for (let i = 0; i < count; i++) {
      const text = i === 17 ? "We settled on ultramarine for the depth contours." : i % 2 ? `Map revision ${i} is ready.` : `Can you check layer ${i + 1}?`;
      data.rows.push({ id: 2000 + index * 1000 + i, kind: i % 2 ? "assistant" : "user", created_at: new Date(start + i * 60000).toISOString(), text: bt(text), source: { kind: "import", via: "local-code", name: title } });
    }
  });
  return { daemon: d, selected: "c-release", interval: 0, tick: () => {}, work: [] };
}

/** deep-anchor: 320 short rows, and a saved READING anchor (m:1060) six pages behind the snapshot: a cold reload. */
function deepAnchorScenario(): Scenario {
  const d = counted(new Daemon());
  const id = "c-deep";
  const rows: Spec[] = Array.from({ length: 320 }, (_, i) => (i % 2 ? { t: "assistant", text: `Answer ${i}.` } : { t: "owner", text: `Question ${i}?` }));
  d.addConversation(conversation(id, "Deep history", { cwd: repo, last_run: { id: "run-deep", status: "completed" } }), [{ id: "run-deep", status: "completed", rows }]);
  sidebar(d);
  localStorage.setItem("stead.reading.v1", JSON.stringify([[`/home/owner/.stead/default/${id}`, { state: "reading", anchorKey: "m:1060", offset: 40, anchorId: 1060, newest: 1319 }]]));
  return { daemon: d, selected: id, interval: 0, tick: () => {}, work: [] };
}

/** folded-history: 550 successful steps and one final answer: a short rendered transcript backed by > 400 rows. */
function foldedHistoryScenario(): Scenario {
  const d = counted(new Daemon());
  const id = "c-folded";
  const work: Spec[] = Array.from({ length: 550 }, (_, i) => ({ t: "step", code: `print(${i})`, stdout: `${i}`, ms: 120 }));
  d.addConversation(conversation(id, "Folded history", { cwd: repo, last_run: { id: "run-folded", status: "completed" } }), [
    { id: "run-folded", status: "completed", rows: [{ t: "owner", text: "Run the batch." }, ...work, { t: "assistant", text: "Batch done." }] },
  ]);
  sidebar(d);
  return { daemon: d, selected: id, interval: 0, tick: () => {}, work: [] };
}

/** report-card: raw subagent notices (done with a long markdown result, a short one, a failure) in a finished conversation. */
function reportCardScenario(): Scenario {
  const d = new Daemon();
  const id = "c-reports";
  const filler: Spec[] = Array.from({ length: 12 }, (_, i) => (i % 2 ? { t: "assistant", text: `Answer ${i}.` } : { t: "owner", text: `Question ${i}?` }));
  d.addConversation(conversation(id, "Subagent reports", { cwd: repo, last_run: { id: "run-r2", status: "completed" } }), [
    { id: "run-r1", status: "completed", rows: filler },
    { id: "run-r2", status: "completed", rows: [{ t: "owner", text: "Fix both issues." }, ...steps(3), ...subagentNotices, { t: "assistant", text: "All three reports are in." }] },
  ]);
  sidebar(d);
  return { daemon: d, selected: id, interval: 0, tick: () => {}, work: [] };
}

/** agents: a host root with two running agents (Research's Slack failing) and a failed one. */
function agentsScenario(): Scenario {
  const d = new Daemon();
  sidebar(d);
  const profiles: Profile[] = [
    { id: "default", name: "Stead", mode: "harness", state: "running", model: "anthropic/claude-opus-5-5", slack: { configured: true, connected: true, bot_user_id: "U00000001" } },
    { id: "research", name: "Research", mode: "harness", state: "running", model: "openai-codex/gpt-6-astra", slack: { configured: true, connected: false, error: "invalid_auth" } },
    { id: "ops", name: "Ops", mode: "harness", state: "failed", error: "compose: provider bridge did not start: node exited 1" },
  ];
  return { daemon: d, selected: "c-release", interval: 0, tick: () => {}, work: [], profiles };
}

/** navigation: the Resident first under its agent's name, two pinned rows in pin order, two agents (⌥⌘1, ⌥⌘2). */
function navigationScenario(): Scenario {
  const s = residentScenarios(sidebar)["resident-on"]();
  const profiles: Profile[] = [
    { id: profileId, name: "Atlas", mode: "harness", state: "running", model: "anthropic/claude-opus-5-5" },
    { id: "juniper", name: "Juniper", mode: "harness", state: "running", model: "openai-codex/gpt-6-astra" },
  ];
  ["c-yesterday", "c-slack-dm"].forEach((id, i) => (s.daemon.conversations.get(id)!.meta.pinned = i + 1));
  return {
    ...s,
    selected: "c-release",
    open: "",
    profiles,
  };
}

/**
 * attention: two conversations here need the owner (a reply, a failed run) and three of Juniper, the other agent
 * (two replies, a failed run); the rest is neutral, an old failure included. The agents share one conversation list.
 */
function attentionScenario(): Scenario {
  const reply = { reply: { message_id: 1, action_seq: 0 } };
  return {
    ...navigationScenario(),
    attention: {
      [profileId]: { "c-research": reply, "c-slack-dm": { failed_run: "r-s" } },
      juniper: { "c-release": reply, "c-yesterday": reply, "c-research": { failed_run: "r-j" } },
    },
  };
}

function backgroundScenario(): Scenario {
  const s = navigationScenario();
  const d = s.daemon;
  const now = Date.now();
  const m = (min: number) => new Date(now - min * 60_000).toISOString();
  const h = (hr: number) => new Date(now - hr * 3600_000).toISOString();
  const model = { provider: "anthropic", model: "claude-opus-4-6" };
  d.addConversation({
    id: "c-bg-1",
    name: "Memory transition",
    title: "Memory transition",
    origin: "local",
    writable: true,
    active: true,
    background: true,
    model,
    last_run: { id: "r-bg-1", status: "running", started_at: m(2) },
    last_activity_at: m(0),
  });
  d.addConversation({
    id: "c-bg-2",
    name: "Voice compatibility",
    title: "Voice compatibility",
    origin: "local",
    writable: true,
    active: true,
    background: true,
    model,
    last_run: { id: "r-bg-2", status: "running", started_at: m(1) },
    last_activity_at: m(0),
  });
  d.addConversation({
    id: "c-bg-3",
    name: "Watch recovery",
    title: "Watch recovery",
    origin: "local",
    writable: true,
    active: false,
    background: true,
    model,
    last_run: { id: "r-bg-3", status: "failed", finished_at: m(42) },
    last_activity_at: m(42),
  });
  d.addConversation({
    id: "c-bg-4",
    name: "Sidebar layout",
    title: "Sidebar layout",
    origin: "local",
    writable: true,
    active: false,
    background: true,
    model,
    last_run: { id: "r-bg-4", status: "completed", finished_at: h(18) },
    last_activity_at: h(18),
  });
  d.addConversation({
    id: "c-bg-aged",
    name: "Nightly audit (aged)",
    title: "Nightly audit (aged)",
    origin: "local",
    writable: true,
    active: false,
    background: true,
    model,
    last_run: { id: "r-bg-aged", status: "completed", finished_at: h(30) },
    last_activity_at: h(30),
  });
  return s;
}

/** reminders: one due reminder at the end of the open conversation; three among the messages of c-launch (select it); two in the Resident. */
function remindersScenario(): Scenario {
  const s = navigationScenario();
  const d = s.daemon;
  const due = (id: string, text: string, min: number) => ({ id, text, due_at: minutes(min), shown_at: minutes(min), revision: 2 });
  d.addConversation(conversation("c-billing", "Invoice export drops the last page", { cwd: repo, last_activity_at: minutes(60 * 20), last_run: { id: "r-billing", status: "completed" },
    reminders: [due("rem-1", "Decide whether to rewrite the invoice export or patch the page counter. The patch is ready on branch fix/last-page; the rewrite also removes the temp files.", 6)] }), [
    { id: "r-billing", status: "completed", rows: [{ t: "owner", text: "Not today. Remind me tomorrow morning." }, { t: "assistant", text: "Done: I will remind you tomorrow at 9:00. The patch waits on `fix/last-page`." }] },
  ], Date.now() - 20 * 3600_000);
  const talk = [
    ["Where are we with the launch?", "The build is ready and signed. Three things need you, but none today; I set reminders for each."],
    ["Good. Start with the changelog.", "The changelog draft is in `notes/changelog.md`: 14 entries, grouped by what a reader notices first."],
    ["Drop the internal entries.", "Removed five internal entries; nine remain. The migration note moved to the top, because it is the only one that needs action."],
    ["And the screenshots?", "All eight are retaken at the new sizes. Two still show the old logo, so I regenerated those as well and compared them side by side."],
    ["Check the links on the download page.", "Checked 31 links. One pointed to the previous release; it is fixed and the page is rebuilt."],
    ["What about the status page?", "It lists the maintenance window for tonight at 22:00. Subscribers get the notice one hour before."],
  ];
  d.addConversation(conversation("c-launch", "Launch checklist", { background: true, background_since: minutes(60 * 40), last_activity_at: minutes(20), last_run: { id: "r-l5", status: "completed" },
    reminders: [due("rem-2", "Renew the signing certificate: it expires on Friday.", 109), due("rem-3", "Answer the vendor about the license", 65), due("rem-4", "Pick the launch date: Tuesday or Thursday", 4)] }),
    talk.map(([ask, say], i) => ({ id: `r-l${i}`, status: "completed" as const, rows: [{ t: "owner" as const, text: ask }, { t: "assistant" as const, text: say }] })), Date.now() - 140 * 60_000, 11 * 60_000);
  const resident = [...d.conversations.values()].find((c) => c.meta.resident)!.meta;
  resident.reminders = [due("rem-5", "Look at the two open questions in the onboarding draft", 100), due("rem-6", "Pick a date for the team offsite", 2)];
  return { ...s, selected: "c-billing" };
}

/** goals: the running conversation has a goal; the others show the goal in each other state (select g-paused, g-stopped, g-budget, g-idle, g-reached, g-long, g-none). */
function goalsScenario(): Scenario {
  const s = runningScenario();
  const text = "Migrate every screen to the new pricing function until the cart and the checkout show the same total and all tests pass";
  const goal = (over: Partial<Goal> = {}): Goal => ({
    id: "goal-1", text, revision: "r1", state: "active", set_by: "owner", set_at: minutes(72), as_of: new Date().toISOString(), elapsed_ms: 72 * 60_000, turns: 18, tokens: 1_400_000, ...over,
  });
  const long = `${text}.\n\nKeep to these rules:\n${["Change one screen at a time and run its tests before the next one.", "Do not touch the public API of the pricing package; add a function if one is missing.", "Compare the totals of the 40 recorded orders in fixtures/orders.json before and after each step.", "Where the old code rounds differently, follow the invoice, and write the case into notes/rounding.md.", "Leave the currency conversion as it is.", "When a test is wrong, say why in the commit message; do not delete it."].map((r) => `- ${r}`).join("\n")}\n\nThe goal is reached when the comparison shows no difference and the whole test suite passes three times in a row.`;
  s.daemon.conversations.get("c-live")!.meta.goal = goal();
  const add = (id: string, title: string, answer: string, g?: Goal) =>
    s.daemon.addConversation(conversation(id, title, { cwd: repo, last_activity_at: minutes(9), last_run: { id: `r-${id}`, status: "completed" }, goal: g }), [
      { id: `r-${id}`, status: "completed", rows: [{ t: "owner", text: g?.text ?? "How are the totals computed?", goal: !!g }, { t: "assistant", text: answer }] },
    ], Date.now() - 80 * 60_000);
  const middle = "The cart and the order page use the new function. Checkout is next.";
  add("g-paused", "Pricing: step limit", middle, goal({ state: "paused", reason: "step_limit" }));
  add("g-stopped", "Pricing: stopped", middle, goal({ state: "paused", reason: "stopped" }));
  add("g-budget", "Pricing: budget", middle, goal({ state: "paused", reason: "budget", set_by: "agent", token_budget: 1_400_000 }));
  add("g-idle", "Pricing: waiting", "Two recorded orders have no invoice, so I cannot tell which rounding is right. Which one should I follow?", goal({ state: "idle", reason: "waiting" }));
  add("g-scheduled", "Pricing: scheduled", "The nightly comparison runs at 02:00. I look at its result then.", goal({ state: "idle", reason: "scheduled" }));
  add("g-reached", "Pricing: reached", "Every screen uses the new function. The 40 recorded orders give the same totals, and all 312 tests pass.", goal({ state: "reached", reached_at: minutes(9), set_at: minutes(143), elapsed_ms: 134 * 60_000, turns: 31, tokens: 2_310_000 }));
  add("g-long", "Pricing: a long goal", middle, goal({ text: long }));
  add("g-none", "Pricing: a question", "In `pricing/total.py`: one function for the cart and the checkout.");
  return s;
}

export const scenarios: Record<string, () => Scenario> = {
  navigation: navigationScenario,
  attention: attentionScenario,
  background: backgroundScenario,
  reminders: remindersScenario,
  goals: goalsScenario,
  agents: agentsScenario,
  "long-run": longRunScenario,
  running: runningScenario,
  empty: emptyScenario,
  "many-convs": manyScenario,
  now: nowScenario,
  memory: memoryScenario,
  "panel-subagent": panelScenario,
  reconnect: reconnectScenario,
  "first-run": firstRunScenario,
  signin: signInScenario,
  "signin-failed": signInFailedScenario,
  "no-home": noHomeScenario,
  "long-content": longContentScenario,
  resources: resourcesScenario,
  imported: importedScenario,
  "deep-anchor": deepAnchorScenario,
  "folded-history": foldedHistoryScenario,
  "report-card": reportCardScenario,
  ...boardScenarios,
  ...readmeScenarios,
  ...residentScenarios(sidebar),
};

export const jobs: Job[] = [
  { id: "j-inbox", name: "inbox-check", kind: "heartbeat", conversation_id: "c-memory", interval_seconds: 3600, timezone: "Europe/Berlin", next_at: minutes(-40), enabled: true, cancelled: false, delivery_mode: "conversation", source: "owner" },
  { id: "j-digest", name: "morning-digest-with-calendar-and-ci-status", kind: "job", conversation_id: "c-slack-dm", cron: "0 8 * * 1-5", timezone: "Europe/Berlin", next_at: minutes(-900), enabled: true, cancelled: false, delivery_mode: "slack", source: "owner" },
];
