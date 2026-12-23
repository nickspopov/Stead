// README scenarios: one invented week of a neutral owner, for docs/screenshots/. All of them share world(),
// so the sidebar, the projects and the numbers agree between the pictures. From desktop/frontend:
//   node scripts/preview.mjs shots --outdir /tmp/shots --sizes 1280x880 --wait 6000 --scenarios readme-conversation,readme-goal,readme-resident,readme-board,readme-now,readme-memory,readme-start
//   node scripts/preview.mjs shots --outdir /tmp/shots --sizes 390x844 --wait 6000 --scenarios readme-goal,readme-resident,readme-board
//   cd /tmp/shots && for f in readme-*-1280.png; do n=${f#readme-}; cp "$f" "$REPO/docs/screenshots/${n%-dark-1280.png}.png"; done
//   cd /tmp/shots && for f in readme-*-390.png; do n=${f#readme-}; cp "$f" "$REPO/docs/screenshots/phone-${n%-dark-390.png}.png"; done
import type { Board } from "../src/board/api";
import { excerpt } from "../src/composer/reply";
import type { ChatItem, Conversation, Job, MemoryEntry, Shell, WorkTree } from "../src/bridge/types";
import { bt, Daemon, profileId, type Run, type Spec } from "./fixture";
import { residentScenarios, type ResidentFixture } from "./resident";
import type { Scenario } from "./scenarios";

const payments = "/home/owner/projects/payments";
const shop = "/home/owner/projects/shop";
const search = "/home/owner/projects/search";
const opus = "anthropic/claude-opus-5-6";
const astra = "openai-codex/gpt-6.3-astra";
const model = { provider: "anthropic", model: "claude-opus-5-6", thinking: "high" };
const minutes = (n: number) => new Date(Date.now() - n * 60_000).toISOString();

/** clock is hour:minute of the last day on which 15:05 has passed, so the Resident's day reads in order. */
const clock = (hour: number, minute: number) => {
  const t = new Date();
  if (t.getHours() * 60 + t.getMinutes() < 15 * 60 + 5) {
    t.setDate(t.getDate() - 1);
  }
  t.setHours(hour, minute, 0, 0);
  return t.toISOString();
};

/** next is the coming local hour:00 on one of the weekdays (0 = Sunday). */
const next = (hour: number, weekdays = [0, 1, 2, 3, 4, 5, 6]) => {
  const t = new Date();
  t.setHours(hour, 0, 0, 0);
  while (t.getTime() <= Date.now() || !weekdays.includes(t.getDay())) {
    t.setDate(t.getDate() + 1);
  }
  return t.toISOString();
};

function conversation(id: string, title: string, over: Partial<Conversation> = {}): Conversation {
  return { id, name: title, title, origin: "local", writable: true, model, active: false, last_activity_at: minutes(30), ...over };
}

const fixRun: Spec[] = [
  { t: "owner", text: "`TestRetryBackoff` in the payments service fails about once in twenty CI runs. Find the cause and fix it; keep the change small." },
  { t: "step", ms: 4100,
    code: `r = await bash(f"""cd {REPO} && go test -run TestRetryBackoff -count=50 ./internal/retry/ 2>&1 | tail -n 8"""); print(r.exit_code); print(r.output)`,
    stdout: "1\n--- FAIL: TestRetryBackoff (0.21s)\n    backoff_test.go:41: attempt 3 waited 370ms, want >= 400ms\nFAIL\nFAIL\tpayments/internal/retry\t3.912s" },
  { t: "step", ms: 620,
    code: `print(stead.call("memory.search", query="payments retry"))`,
    stdout: "projects/payments.md: Retry policy: exponential backoff, base 50 ms. Jitter must never shorten the minimum delay (incident review, March)." },
  { t: "step", ms: 90,
    code: `src = Path("${payments}/internal/retry/backoff.go").read_text(); print(src[src.index("func (b Backoff) Delay"):][:900])`,
    stdout: "func (b Backoff) Delay(attempt int) time.Duration {\n\td := b.Base << attempt\n\treturn d + time.Duration(rand.Int63n(int64(d/5))) - d/10\n}" },
  { t: "step", ms: 40,
    code: `edit(path="${payments}/internal/retry/backoff.go", old_str="return d + time.Duration(rand.Int63n(int64(d/5))) - d/10", new_str="return d + time.Duration(rand.Int63n(int64(d/5)))")`,
    stdout: "edited internal/retry/backoff.go (1 replacement)" },
  { t: "step", ms: 1300,
    code: `stead.agents.spawn(name="reviewer", prompt=brief, model="${astra}", thinking="medium", memory="none")`,
    stdout: "{'admission': 'accepted', 'name': 'reviewer'}" },
  { t: "step", ms: 21800,
    code: `r = await bash(f"""cd {REPO} && go test -race -run TestRetryBackoff -count=500 ./internal/retry/ && go test -race ./..."""); print(r.exit_code); print(r.output[-600:])`,
    stdout: "0\nok  \tpayments/internal/retry\t9.214s\nok  \tpayments/internal/ledger\t2.031s\nok  \tpayments/internal/api\t4.778s" },
  { t: "subagent", name: "reviewer", id: "c-child-reviewer", status: "completed",
    text: "No blocking findings. The delay can no longer drop below `Base << attempt`, and the upper bound stays under the 2 s client timeout." },
  { t: "assistant", text: `Fixed, and the test was right: **in March you decided that jitter must never shorten the minimum delay** (\`projects/payments.md\`). The code did, by up to 10%, so attempt 3 sometimes waited less than 400 ms.

| | Before | After |
|---|---|---|
| Delay, attempt 3 | 360–440 ms | 400–480 ms |
| Failures in 500 runs | 26 | 0 |

I changed one line in \`backoff.go\` and left the test as it is. The reviewer found nothing blocking. Ready to commit when you say so.` },
];

const goalRuns: Run[] = [
  { id: "run-goal-1", status: "completed", rows: [
    { t: "owner", goal: true, text: "Checkout answers in under 200 ms at p95 on the recorded traffic, and every test passes" },
    { t: "step", ms: 18_000, code: `r = await bash(f"cd {REPO} && python tools/replay.py --trace peak --profile"); print(r.output[-900:])`, stdout: "p50 212 ms  p95 640 ms  p99 1180 ms\ntop: tax lookup 210 ms, cart queries 170 ms, session writes 90 ms" },
    { t: "step", ms: 1200, code: `for name, brief in briefs.items(): stead.agents.spawn(name=name, prompt=brief, model="${opus}", thinking="medium")`, stdout: "tax-cache accepted\ncart-queries accepted" },
    { t: "assistant", text: `p95 started at 640 ms. Three things cost most of it, and two of them are done:

| Cause | Before | Now | |
|---|---|---|---|
| Tax rates fetched for every line item | 210 ms | 6 ms | done |
| One query per cart row | 170 ms | 22 ms | done |
| Session written on every request | 90 ms | 90 ms | next |

**p95 is now 276 ms**, and all 312 tests pass. I continue with the session writes.` },
  ] },
  { id: "run-goal-2", status: "running", rows: [
    { t: "owner", text: "Great. Leave the public API as it is." },
    { t: "step", ms: 700, code: `print(stead.call("memory.search", query="shop sessions"))`, stdout: "projects/shop.md: Sessions live in Redis; a lost session means a lost cart." },
    { t: "step", ms: 350, code: `edit(path="${shop}/shop/sessions.py", old_str=old, new_str=new)`, stdout: "edited shop/sessions.py (1 replacement)" },
    { t: "step", ms: 31_000, code: `r = await bash(f"cd {REPO} && python -m pytest -q"); print(r.output[-300:])`, stdout: "318 passed in 29.84s" },
    { t: "step", running: true, code: `r = await bash(f"cd {REPO} && python tools/replay.py --trace peak"); print(r.output[-300:])` },
  ] },
];

/** The Resident's day. slack marks a message from Slack; seen is the reaction the agent left on it. */
const day: { at: [number, number]; ask: string; say: string; slack?: boolean; seen?: string }[] = [
  { at: [8, 42], ask: "Morning. What needs me today?",
    say: "Two things:\n\n1. **Offsite.** The lakeside house holds our dates until 17:00 today.\n2. **Release notes.** The draft is ready and waits for your word.\n\nEverything else can wait until tomorrow." },
  { at: [11, 17], slack: true, seen: "👍", ask: "In meetings until 3. Can you put both venues side by side for me?",
    say: "Done, on the *Offsite* board. In short: the lakeside house is 40 minutes further, but it costs 900 less and everyone gets a room." },
  { at: [11, 21], ask: "Perfect. Remind me at 3 to decide.", say: "Will do, at 15:00." },
];

const residentId = "c-resident";

/** residentChat adds the Resident with its day and returns it as Chat shows it. */
function residentChat(d: Daemon): ChatItem[] {
  const meta = conversation(residentId, "Resident", { last_activity_at: clock(11, 21), last_run: { id: "run-day-2", status: "completed" }, resident: { mode: "on", epoch: 1, local_reply: { message_id: 0, action_seq: 0 } },
    reminders: [{ id: "rem-venue", text: "Pick the offsite venue: the hold on the lakeside house ends at 17:00", due_at: clock(15, 0), shown_at: clock(15, 0), revision: 1 }] });
  const data = d.addConversation(meta, day.map((e, i) => ({ id: `run-day-${i}`, status: "completed", rows: [{ t: "owner", text: e.ask, ...(e.slack ? { via: "slack" as const } : {}) }, { t: "assistant", text: e.say }] })));
  return day.flatMap((e, i): ChatItem[] => {
    const [ask, say] = data.rows.slice(2 * i, 2 * i + 2);
    ask.created_at = say.created_at = clock(...e.at);
    const shared = { audience: e.slack ? "slack" as const : "local" as const, run_id: `run-day-${i}`, created_at: ask.created_at };
    const quote = { key: `m:${ask.id}`, author: "owner" as const, text: excerpt(e.ask) };
    return [
      { ...shared, key: `m:${ask.id}`, kind: "input", message_id: ask.id, text: ask.text, source: ask.source, outcome: "replied" },
      ...(e.seen ? [{ ...shared, key: `a:${i}`, kind: "reaction" as const, action_seq: i, action_id: `act-${i}`, target_message_id: ask.id, text: bt("+1"), emoji: e.seen, delivery: "delivered" }] : []),
      { ...shared, key: `f:${say.id}`, kind: "final", message_id: say.id, target_message_id: ask.id, quote, text: say.text, ...(e.slack ? { delivery: "delivered" } : {}) },
    ];
  });
}

const page = `<style>
.cards{display:grid;grid-template-columns:repeat(4,1fr);gap:12px;margin:0 0 18px}.card{background:var(--raised);border:1px solid var(--line);border-radius:10px;padding:12px 14px}
.card span{color:var(--text-2);font-size:12px}.card b{display:block;font:600 26px/34px var(--font);font-variant-numeric:tabular-nums}.card i{font-style:normal;font-size:12px;color:var(--ok)}
.cols{display:grid;grid-template-columns:3fr 2fr;gap:24px}.next{display:flex;gap:16px;align-items:center;border:1px solid var(--line);background:var(--fill-accent);border-radius:10px;padding:12px 14px;margin-top:8px}.next p{margin:0;flex:1}
#table th:not(:first-child){text-align:right}
@media (max-width:599px){.cards{grid-template-columns:1fr 1fr}.cols{grid-template-columns:1fr;gap:4px}.next{display:block}.next p{margin:0 0 10px}}
</style>`;

const checkout: Board = {
  scope: "global:checkout", name: "checkout", conversation_id: "c-goal", title: "Checkout", revision: 9, updated_at: minutes(1), live: true, data: {},
  html: `${page}<div class="cards">
<div class="card"><span>p95 latency</span><b>{{ p95 }} ms</b><i>was 640 ms</i></div><div class="card"><span>Orders today</span><b>{{ orders }}</b><i>+8% on last week</i></div>
<div class="card"><span>Failed payments</span><b>{{ failed }}</b><i>-0.3 points</i></div><div class="card"><span>Tests</span><b>{{ tests }}</b><i>all pass</i></div></div>
<div class="cols"><div id="line"></div><div id="bars"></div></div><h2>Slowest endpoints</h2><div id="table"></div>
<div class="next"><p><b>The new tax cache runs for 10% of orders.</b><br>No errors in 24 hours. Turn it on for everyone?</p><button class="stead-primary" id="all">Turn on for all</button> <button id="wait">Wait a day</button></div>
<script>
const at=(id)=>document.getElementById(id),t=SteadBoard.templates;
t.chart(at("line"),{kind:"line",title:"Checkout latency, ms",labels:["Thu","Fri","Sat","Sun","Mon","Tue","Wed"],series:[{name:"p95",values:[652,640,646,631,455,318,276]},{name:"p50",values:[214,212,215,210,168,121,96]}]});
t.chart(at("bars"),{kind:"bar",title:"Where the time goes, ms",labels:["Session","Payment","Cart","Tax"],series:[{name:"ms",values:[90,71,22,6]}]});
t.table(at("table"),{columns:["Endpoint","Calls today","p50 ms","p95 ms"],rows:[["POST /checkout",4180,96,276],["GET /cart",18240,31,88],["POST /cart/items",9310,28,74]]});
at("all").onclick=()=>SteadBoard.send({rollout:"all"},{label:"Turn on for all"});at("wait").onclick=()=>SteadBoard.send({rollout:"wait"},{label:"Wait a day"});
</script>`,
};
const other = (name: string, title: string): Board => ({ scope: `global:${name}`, name, conversation_id: residentId, title, revision: 1, updated_at: minutes(90), html: `<h1>${title}</h1>` });

const boards: Record<string, Board> = Object.fromEntries([checkout, other("offsite", "Offsite"), other("week", "This week")].map((b) => [b.scope, b]));
const boardData = (scope: string) =>
  scope === checkout.scope ? { version: "1", data: { p95: 276, orders: "4,180", failed: "0.4%", tests: 318 }, sources: { $: { updated_at: new Date().toISOString() } } } : undefined;

const work: WorkTree[] = [
  { root_id: "c-goal", agents: [
    { id: "c-child-replay", parent_id: "c-goal", depth: 1, name: "replay-checks", status: "running", model: opus, thinking: "medium", progress: "bash  python tools/replay.py --trace sale-day", tool_count: 14, last_tool: "python_repl", elapsed_seconds: 212 },
  ] },
  { root_id: "c-research", agents: [
    { id: "c-child-papers", parent_id: "c-research", depth: 1, name: "reader-papers", status: "running", model: opus, thinking: "medium", progress: "reading the DiskANN paper, section 4", tool_count: 23, last_tool: "python_repl", elapsed_seconds: 280 },
    { id: "c-child-bench", parent_id: "c-research", depth: 1, name: "bench-hnsw", status: "running", model: astra, thinking: "high", progress: "bash  python bench.py --index hnsw --n 10000000", tool_count: 11, last_tool: "python_repl", elapsed_seconds: 190 },
  ] },
];

const shell = (id: string, conversation_id: string, command: string, cwd: string, seconds: number): Shell => ({
  id, conversation_id, command, pid: 40100, status: "running", running: true, exit_code: null, persistent: false, cwd, generation: 1, created_at: new Date(Date.now() - seconds * 1000).toISOString(),
});
const shells = [shell("a1b2c3d4", "c-child-bench", "python bench.py --index hnsw", search, 140), shell("b2c3d4e5", "c-goal", "python tools/replay.py --trace peak", shop, 21)];

const job = (id: string, name: string, conversation_id: string, over: Partial<Job>): Job => ({
  id, name, conversation_id, kind: "job", timezone: "Europe/Berlin", next_at: next(8), enabled: true, cancelled: false, delivery_mode: "conversation", source: "owner", ...over,
});
const jobs: Job[] = [
  job("j-heartbeat", "resident-heartbeat", residentId, { kind: "heartbeat", interval_seconds: 3 * 3600, next_at: minutes(-70) }),
  job("j-digest", "morning-digest", residentId, { cron: "0 8 * * 1-5", next_at: next(8, [1, 2, 3, 4, 5]), delivery_mode: "slack" }),
  job("j-deps", "dependency-review", "c-deps", { cron: "0 10 * * 1", next_at: next(10, [1]) }),
];

const edited = (m: number) => Math.floor(Date.now() / 1000) - m * 60;
const files: [path: string, minutesAgo: number, description: string, text: string][] = [
  ["MEMORY.md", 60 * 20, "Memory index", "# Memory\n\n- owner.md: who I work for and how they like results\n- projects/: one file per project\n"],
  ["owner.md", 60 * 50, "Who the owner is and how they work", "# Owner\n\n- Backend engineer; works mostly in Go and Python.\n- Wants the outcome first, then the evidence.\n- Never commit or push without a request.\n"],
  ["projects/payments.md", 3, "Payments service: conventions, decisions, people", `# Payments service

Repository: \`~/projects/payments\`. Tests: \`go test -race ./...\`.

## Decisions

- Retries use exponential backoff, base 50 ms, at most 5 attempts.
- Jitter must **never shorten** the minimum delay. Decided in the March incident review.
- Ledger writes are idempotent by request ID. Never retry without it.

## Lessons

- A test that fails once in twenty runs needs \`-count=500\` to prove a fix; 50 runs passed twice with the bug still there.
- Ask for the outcome of a review before the summary: findings hide at the end.

## People

- Sam owns the ledger. Ask before changing its schema.
`],
  ["projects/search.md", 50, "Document search: index choice and benchmarks", "# Document search\n\nCandidate indexes and the benchmark plan.\n"],
  ["projects/shop.md", 18, "Shop: checkout, sessions, rollout rules", "# Shop\n\nSessions live in Redis; a lost session means a lost cart.\n"],
  ["people/team.md", 60 * 70, "Who does what, and how to reach them", "# Team\n"],
];
const memory: { entries: MemoryEntry[]; files: Record<string, string> } = {
  entries: [
    { path: "projects", directory: true, description: "One file per project" },
    { path: "people", directory: true, description: "Colleagues" },
    ...files.map(([path, ago, description]) => ({ path, directory: false, description, last_edited: edited(ago) })),
  ],
  files: Object.fromEntries(files.map(([path, , description, text]) => [path, `---\ndescription: ${description}\n---\n${text}`])),
};

/** world is everything the owner has; a scenario picks what is open. */
function world(selected: string, over: Partial<Scenario> = {}): Scenario {
  const d = new Daemon();
  const chat = residentChat(d);
  d.addConversation(conversation("c-fix", "Fix the flaky retry test", { cwd: payments, last_activity_at: minutes(6), last_run: { id: "run-fix", status: "completed" } }), [{ id: "run-fix", status: "completed", rows: fixRun }], Date.now() - 12 * 60_000, 30_000);
  const goal = d.addConversation(conversation("c-goal", "Make checkout fast", { cwd: shop, active: true, last_activity_at: minutes(0), last_run: { id: "run-goal-2", status: "running" } }), goalRuns, Date.now() - 4 * 60_000, 26_000);
  goal.meta.last_run!.started_at = goal.runs[1].started_at;
  // The first turn is an hour older than the one that still works.
  const earlier = (at?: string) => new Date(Date.parse(at!) - 68 * 60_000).toISOString();
  goal.runs[0].started_at = earlier(goal.runs[0].started_at);
  goal.rows.filter((r) => r.run_id === "run-goal-1").forEach((r) => (r.created_at = earlier(r.created_at)));
  goal.meta.goal = { id: "goal-1", text: (goalRuns[0].rows[0] as { text: string }).text, revision: "r1", state: "active", set_by: "owner", set_at: minutes(72), as_of: new Date().toISOString(), elapsed_ms: 72 * 60_000, turns: 2, tokens: 1_400_000 };
  d.addConversation(conversation("c-research", "Vector index for 10M documents", { cwd: search, active: true, last_activity_at: minutes(1), last_run: { id: "run-r", status: "running", started_at: minutes(5.2) } }), [
    { id: "run-r", status: "running", rows: [{ t: "owner", text: "Compare HNSW, IVF-PQ and DiskANN for 10M documents on one machine; benchmark the two best." }] },
  ]);
  const rest: Conversation[] = [
    conversation("c-offsite", "Offsite in May", { pinned: 1, last_activity_at: minutes(60 * 5) }),
    conversation("c-deps", "Weekly dependency review", { last_activity_at: minutes(60 * 2) }),
    conversation("c-note", "Draft the architecture note", { last_activity_at: minutes(60 * 27) }),
    conversation("c-invoices", "Sort last year's invoices", { last_activity_at: minutes(60 * 31) }),
    conversation("c-dm", "DM · Sam Lee", { origin: "slack", writable: false, last_activity_at: minutes(15) }),
    conversation("c-platform", "#platform · deploy freeze question", { origin: "slack", writable: false, last_activity_at: minutes(60 * 4) }),
  ];
  rest.forEach((c) => d.addConversation(c, [{ id: `run-${c.id}`, status: "completed", rows: [{ t: "owner", text: c.title }, { t: "assistant", text: "Done." }] }]));
  const resident: ResidentFixture = { ...residentScenarios(() => {})["resident-on"]().resident!, resident: { id: residentId, mode: "on", epoch: 1 }, chat };
  return {
    daemon: d, selected, interval: 0, tick: () => {}, work, shells, jobs, boards, boardData, memory, resident, contextTokens: 41_000, defaultModel: model,
    capabilities: ["resident.manage", "resident.inspection", "resident.chat"], attention: { [profileId]: { "c-deps": { reply: { message_id: 1, action_seq: 0 } } } }, ...over,
  };
}

const press = (selector: string) => () => document.querySelector<HTMLElement>(selector)!.click();

export const readmeScenarios: Record<string, () => Scenario> = {
  "readme-conversation": () => world("c-fix", { after: press(".run-toggle") }),
  "readme-goal": () => {
    const s = world("c-goal");
    const row = s.daemon.conversations.get("c-goal")!.rows.at(-1)!;
    return { ...s, after: () => s.daemon.emit("c-goal", "tool.started", { run_id: row.run_id, call_id: row.step!.call_id, tool_name: "python_repl" }) };
  },
  "readme-resident": () => world(residentId),
  "readme-board": () => world("c-goal", { section: "board" }),
  "readme-now": () => world("c-goal", { section: "now" }),
  "readme-memory": () => world("c-fix", { memoryFile: "projects/payments.md", after: () => [...document.querySelectorAll<HTMLElement>("button, [role=treeitem]")].find((e) => e.textContent?.trim() === "projects/")!.click() }),
  "readme-start": () => world(""),
};
