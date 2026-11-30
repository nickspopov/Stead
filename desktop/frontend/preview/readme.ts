// README scenarios: neutral demo content for docs/screenshots/. From desktop/frontend:
//   node scripts/preview.mjs shot --out conversation.png --scenario readme-conversation --eval 'document.querySelector(".run-toggle").click()'
//   node scripts/preview.mjs shot --out phone.png --scenario readme-conversation --width 390 --height 844 --eval 'document.querySelector(".run-toggle").click()'
//   node scripts/preview.mjs shot --out now.png --scenario readme-now
//   node scripts/preview.mjs shot --out board.png --scenario readme-board --wait 1200
//   node scripts/preview.mjs shot --out memory.png --scenario readme-memory --memory projects/payments.md \
//     --eval "[...document.querySelectorAll('button,[role=treeitem],li,div')].find(e=>e.children.length<4&&e.textContent.trim()==='projects/')?.click()"
import type { Board } from "../src/board/api";
import type { Conversation, Job, MemoryEntry, Profile, Shell, WorkTree } from "../src/bridge/types";
import { bt, Daemon, type Spec } from "./fixture";
import type { Scenario } from "./scenarios";

const repo = "/home/owner/projects/payments";
const model = { provider: "anthropic", model: "claude-opus-5-5", thinking: "high" };
const minutes = (n: number) => new Date(Date.now() - n * 60_000).toISOString();
/** next is the coming local hour:00, days ahead (0 = today if still ahead, else tomorrow). */
const next = (hour: number, days = 0) => {
  const t = new Date();
  t.setHours(hour, 0, 0, 0);
  t.setDate(t.getDate() + (days || (t.getTime() <= Date.now() ? 1 : 0)));
  return t.toISOString();
};

function conversation(id: string, title: string, over: Partial<Conversation> = {}): Conversation {
  return { id, title, origin: "local", writable: true, model, active: false, last_activity_at: minutes(30), ...over };
}

function sidebar(d: Daemon, skip: string[] = []): void {
  const rows: Conversation[] = [
    conversation("c-index", "Research: vector index options for 10M documents", { last_activity_at: minutes(48) }),
    conversation("c-deps", "Weekly dependency review", { last_activity_at: minutes(60 * 3) }),
    conversation("c-note", "Draft the Q3 architecture note", { last_activity_at: minutes(60 * 27) }),
    conversation("c-oncall", "On-call handover summary", { last_activity_at: minutes(60 * 30) }),
    conversation("c-dm", "DM · Sam Lee", { origin: "slack", writable: false, last_activity_at: minutes(15) }),
    conversation("c-platform", "#platform · deploy freeze question", { origin: "slack", writable: false, last_activity_at: minutes(60 * 4) }),
  ];
  rows.filter((c) => !skip.includes(c.id)).forEach((c) => d.addConversation(c, [{ id: `run-${c.id}`, status: "completed", rows: [{ t: "owner", text: c.title }, { t: "assistant", text: "Done." }] }]));
}

const fixRun: Spec[] = [
  { t: "owner", text: "`TestRetryBackoff` in the payments service fails about once in twenty CI runs. Find the cause and fix it; keep the change small." },
  { t: "step", ms: 4100,
    code: `r = await bash(f"""cd {REPO} && go test -run TestRetryBackoff -count=50 ./internal/retry/ 2>&1 | tail -n 8"""); print(r.exit_code); print(r.output)`,
    stdout: "1\n--- FAIL: TestRetryBackoff (0.21s)\n    backoff_test.go:41: attempt 3 waited 180ms, want >= 200ms\nFAIL\nFAIL\tpayments/internal/retry\t3.912s" },
  { t: "step", ms: 620,
    code: `print(stead.call("memory.search", query="payments retry"))`,
    stdout: "projects/payments.md: Retry policy: exponential backoff, base 50 ms, jitter must never shorten the minimum delay (incident review, March)." },
  { t: "step", ms: 90,
    code: `src = Path("${repo}/internal/retry/backoff.go").read_text(); print(src[src.index("func (b Backoff) Delay"):][:900])`,
    stdout: "func (b Backoff) Delay(attempt int) time.Duration {\n\td := b.Base << attempt\n\treturn d + time.Duration(rand.Int63n(int64(d/5))) - d/10\n}" },
  { t: "step", ms: 40,
    code: `edit(path="${repo}/internal/retry/backoff.go", old_str="return d + time.Duration(rand.Int63n(int64(d/5))) - d/10", new_str="return d + time.Duration(rand.Int63n(int64(d/5)))")`,
    stdout: "edited internal/retry/backoff.go (1 replacement)" },
  { t: "step", ms: 1300,
    code: `stead.agents.spawn(name="reviewer", prompt=open(f"{REPO}/.stead/review-brief.md").read(), model="anthropic/claude-opus-5-5", thinking="medium", memory="none")`,
    stdout: "{'admission': 'accepted', 'name': 'reviewer'}" },
  { t: "step", ms: 21800,
    code: `r = await bash(f"""cd {REPO} && go test -race -run TestRetryBackoff -count=500 ./internal/retry/ && go test -race ./..."""); print(r.exit_code); print(r.output[-600:])`,
    stdout: "0\nok  \tpayments/internal/retry\t9.214s\nok  \tpayments/internal/ledger\t2.031s\nok  \tpayments/internal/api\t4.778s" },
  { t: "subagent", name: "reviewer", id: "c-child-reviewer", status: "completed",
    text: "Outcome: no blocking findings.\n\n- The jitter is now always added, so the delay never drops below `Base << attempt`.\n- The upper bound grows by 10%; still under the 2 s client timeout for attempt 5.\n- Suggest a test for the minimum delay; added as `TestDelayNeverBelowMinimum`." },
  { t: "assistant", text: `Fixed. The jitter could shorten a delay by up to 10%, so attempt 3 sometimes waited 180 ms while the test asks for at least 200 ms.

| | Before | After |
|---|---|---|
| Delay range, attempt 3 | 180–220 ms | 200–240 ms |
| Failures in 500 runs | 26 | 0 |
| Files changed | — | \`backoff.go\`, \`backoff_test.go\` |

The reviewer found nothing blocking and added \`TestDelayNeverBelowMinimum\`. The rule "jitter never shortens the minimum delay" was already in memory (\`projects/payments.md\`); no new memory needed. Ready to commit when you say so.` },
];

function fixConversation(d: Daemon): string {
  const id = "c-fix";
  d.addConversation(conversation(id, "Fix the flaky retry test in the payments service", { cwd: repo, last_activity_at: minutes(2), last_run: { id: "run-fix", status: "completed" } }), [
    { id: "run-fix", status: "completed", rows: fixRun },
  ], Date.now() - 9 * 60_000, 30_000);
  return id;
}

const profiles: Profile[] = [
  { id: "default", name: "Stead", mode: "harness", state: "running", model: "anthropic/claude-opus-5-5", slack: { configured: true, connected: true, bot_user_id: "U00000001" } },
  { id: "research", name: "Research", mode: "harness", state: "running", model: "openai-codex/gpt-6-astra", slack: { configured: false, connected: false } },
  { id: "ops", name: "Ops", mode: "harness", state: "stopped", model: "anthropic/claude-opus-5-5" },
];

function conversationScenario(): Scenario {
  const d = new Daemon();
  const id = fixConversation(d);
  sidebar(d);
  return { daemon: d, selected: id, interval: 0, tick: () => {}, work: [], profiles };
}

function memoryScenario(): Scenario {
  const s = conversationScenario();
  const edited = (m: number) => Math.floor(Date.now() / 1000) - m * 60;
  const files: Record<string, string> = {
    "MEMORY.md": "# Memory\n\n- owner.md — who I work for and how they like results\n- projects/ — one file per project: decisions, conventions, people\n- deferred/ — parked ideas, opened on demand\n",
    "owner.md": "---\ndescription: Who the owner is and how they work\n---\n# Owner\n\n- Backend engineer; works mostly in Go and Python.\n- Wants the outcome first, then evidence: commands and exit codes.\n- Never commit or push without an explicit request.\n- Times in CET.\n",
    "projects/payments.md": "---\ndescription: Payments service: conventions, decisions, people\n---\n# Payments service\n\nRepository: `~/projects/payments`. Tests: `go test -race ./...`.\n\n## Decisions\n\n- Retry policy: exponential backoff, base 50 ms, at most 5 attempts.\n- Jitter must never shorten the minimum delay (incident review, March).\n- Ledger writes are idempotent by request ID; never retry without it.\n\n## People\n\n- Sam Lee owns the ledger; ask before changing its schema.\n",
    "projects/search.md": "---\ndescription: Document search: index choice and benchmarks\n---\n# Document search\n\nCandidate indexes and the benchmark plan.\n",
    "deferred/MEMORY.md": "# Deferred\n\n- tracing.md — tracing rollout notes\n",
    "deferred/tracing.md": "---\ndescription: Tracing rollout notes\n---\n# Tracing\n\nParked until Q3.\n",
  };
  const entries: MemoryEntry[] = [
    { path: "MEMORY.md", directory: false, description: "Memory index", last_edited: edited(60 * 20) },
    { path: "owner.md", directory: false, description: "Who the owner is and how they work", last_edited: edited(60 * 50) },
    { path: "projects", directory: true, description: "One file per project" },
    { path: "projects/payments.md", directory: false, description: "Payments service: conventions, decisions, people", last_edited: edited(3) },
    { path: "projects/search.md", directory: false, description: "Document search: index choice and benchmarks", last_edited: edited(50) },
    { path: "deferred", directory: true, description: "Parked ideas" },
    { path: "deferred/MEMORY.md", directory: false, description: "Index of parked ideas", last_edited: edited(60 * 70) },
    { path: "deferred/tracing.md", directory: false, description: "Tracing rollout notes", last_edited: edited(60 * 70) },
  ];
  return { ...s, memory: { entries, files }, section: "memory" };
}

function nowScenario(): Scenario {
  const d = new Daemon();
  const started = (s: number) => new Date(Date.now() - s * 1000).toISOString();
  d.addConversation(conversation("c-research", "Research: vector index options for 10M documents", { cwd: "/home/owner/projects/search", active: true, last_activity_at: minutes(1), last_run: { id: "run-r", status: "running", started_at: started(312) } }), [
    { id: "run-r", status: "running", rows: [{ t: "owner", text: "Compare HNSW, IVF-PQ and DiskANN for 10M documents on one machine; benchmark the two best." }] },
  ]);
  d.addConversation(conversation("c-deps", "Weekly dependency review", { active: true, last_activity_at: minutes(2), last_run: { id: "run-d", status: "running", started_at: started(95) } }), [
    { id: "run-d", status: "running", rows: [{ t: "job", job_kind: "job", name: "dependency-review", text: "[job dependency-review]\nList outdated dependencies with security advisories in the three services; open nothing, report only." }] },
  ]);
  sidebar(d, ["c-index", "c-deps"]);
  const work: WorkTree[] = [
    { root_id: "c-research", agents: [
      { id: "c-child-papers", parent_id: "c-research", depth: 1, name: "reader-papers", status: "running", model: "anthropic/claude-opus-5-5", thinking: "medium", progress: "reading the DiskANN paper, section 4", tool_count: 23, last_tool: "python_repl", elapsed_seconds: 280 },
      { id: "c-child-bench", parent_id: "c-research", depth: 1, name: "bench-hnsw", status: "running", model: "openai-codex/gpt-6-astra", thinking: "high", progress: "bash  python bench.py --index hnsw --n 10000000", tool_count: 11, last_tool: "python_repl", elapsed_seconds: 190 },
      { id: "c-child-survey", parent_id: "c-research", depth: 1, name: "survey-libraries", status: "completed", model: "anthropic/claude-opus-5-5", tool_count: 17, elapsed_seconds: 402, result: bt("Report ready: notes/libraries.md") },
    ] },
  ];
  const shell = (id: string, conversation_id: string, command: string, over: Partial<Shell> = {}): Shell => ({
    id, conversation_id, command, pid: 40100, status: "running", running: true, exit_code: null, persistent: false, cwd: "/home/owner/projects/search", generation: 1, created_at: started(140), ...over,
  });
  const shells = [
    shell("a1b2c3d4", "c-child-bench", "python bench.py --index hnsw --n 10000000"),
    shell("b2c3d4e5", "c-deps", "go list -m -u all", { cwd: repo, created_at: started(40) }),
  ];
  const jobs: Job[] = [
    { id: "j-digest", name: "morning-digest", kind: "job", conversation_id: "c-dm", cron: "0 8 * * 1-5", timezone: "Europe/Berlin", next_at: next(8), enabled: true, cancelled: false, delivery_mode: "slack", source: "owner" },
    { id: "j-deps", name: "dependency-review", kind: "job", conversation_id: "c-deps", cron: "0 10 * * 1", timezone: "Europe/Berlin", next_at: next(10, 7), enabled: true, cancelled: false, delivery_mode: "conversation", source: "owner" },
    { id: "j-inbox", name: "inbox-check", kind: "heartbeat", conversation_id: "c-dm", interval_seconds: 3600, timezone: "Europe/Berlin", next_at: minutes(-35), enabled: true, cancelled: false, delivery_mode: "conversation", source: "owner" },
  ];
  return { daemon: d, selected: "c-research", interval: 0, tick: () => {}, work, shells, jobs, section: "now" };
}

const board: Board = {
  scope: "conversation", title: "Vector index options, 10M documents", revision: 4, updated_at: minutes(3),
  html: `<h1>Vector index options</h1><p>10M documents, 768 dimensions, one 64 GB machine. Recall@10 measured on 10k held-out queries.</p>
<div id="t"></div><div id="c"></div>
<p><button id="go">Benchmark the top two on production queries</button></p>
<script>
SteadBoard.templates.table(document.getElementById("t"),{columns:["Index","Recall@10","p95 latency ms","Memory GB","Build time"],rows:[["HNSW",0.97,4.1,41,"2 h 10 m"],["IVF-PQ",0.91,2.6,9,"38 m"],["DiskANN",0.95,6.8,12,"1 h 25 m"]]});
SteadBoard.templates.chart(document.getElementById("c"),{kind:"bar",title:"Memory, GB",labels:["HNSW","IVF-PQ","DiskANN"],series:[{name:"Memory GB",values:[41,9,12]}]});
document.getElementById("go").onclick=()=>SteadBoard.send({next:"benchmark top two"},{label:"Benchmark top two"});
</script>`,
};

function boardScenario(): Scenario {
  const d = new Daemon();
  const id = "c-index-board";
  d.addConversation(conversation(id, "Research: vector index options for 10M documents", { cwd: "/home/owner/projects/search", last_activity_at: minutes(3), last_run: { id: "run-b", status: "completed" } }), [
    { id: "run-b", status: "completed", rows: [
      { t: "owner", text: "Compare HNSW, IVF-PQ and DiskANN for 10M documents on one machine. Put the comparison where I can see it." },
      { t: "subagent", name: "survey-libraries", id: "c-child-survey", status: "completed", text: "Outcome: three maintained libraries per index type; licences and versions in `notes/libraries.md`." },
      { t: "assistant", text: "The comparison is on the board. Short version: **HNSW** has the best recall but needs 41 GB; **DiskANN** keeps 95% recall at 12 GB and is my recommendation. The button on the board starts a benchmark of the top two on production queries." },
    ] },
  ]);
  sidebar(d, ["c-index"]);
  return { daemon: d, selected: id, interval: 0, tick: () => {}, work: [], boards: { [id]: board }, panel: "board" };
}

export const readmeScenarios: Record<string, () => Scenario> = {
  "readme-conversation": conversationScenario,
  "readme-memory": memoryScenario,
  "readme-now": nowScenario,
  "readme-board": boardScenario,
};
