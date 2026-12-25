// Board scenarios: one conversation with a board in the side panel, or the
// Board page with two global boards, one of them live. Board fixtures are what Stead would pass to board.write.
import type { Board } from "../src/board/api";
import { repo } from "./content";
import { Daemon } from "./fixture";
import type { Scenario } from "./scenarios";

const model = { provider: "anthropic", model: "claude-opus-5-5", thinking: "high" };
const at = new Date(Date.now() - 4 * 60_000).toISOString();

const questionnaire: Board = {
  scope: "conversation", title: "Open questions after the research round", revision: 3, updated_at: at, template: "questionnaire",
  data: {
    submit_label: "Submit answers",
    topics: [
      { title: "Storage and history", questions: [
        { id: "store", prompt: "Where should boards live?", context: "SQLite state rows keep one source of truth; files would be easier to diff by hand.", options: ["SQLite state", "Files under the home"], recommended: "SQLite state" },
        { id: "history", prompt: "Keep old revisions?", options: ["Only the latest", "Last 10", "All"], recommended: "Only the latest" },
      ] },
      { title: "Desktop", questions: [
        { id: "nav", prompt: "Where does the global board go?", context: "Next to Now and Memory, or inside the Agent sheet.", options: ["Top nav item", "Agent sheet tab"], recommended: "Top nav item" },
        { id: "notes", prompt: "Anything else before the release?", free_text: true },
      ] },
    ],
  },
  state: { answers: { history: { choice: "Last 10" } } },
};

const kanban: Board = {
  scope: "conversation", title: "Research directions", revision: 5, updated_at: at, template: "kanban",
  data: { columns: [
    { id: "ideas", title: "Ideas", cards: [{ id: "k1", title: "Ask tool vs board", text: "Compare Claude Code's blocking ask with a board action" }, { id: "k2", title: "Mobile layout" }] },
    { id: "doing", title: "In progress", cards: [{ id: "k3", title: "Questionnaire template", text: "Topics, recommended defaults, one Submit" }] },
    { id: "done", title: "Done", cards: [{ id: "k4", title: "Board storage" }] },
  ] },
  state: { columns: { k2: "doing" }, collapsed: { done: true } },
};

const todo: Board = {
  scope: "conversation", title: "Release checklist v0.0.24", revision: 2, updated_at: at, template: "todo",
  data: { groups: [
    { title: "Gate", items: [{ id: "t1", text: "go test -race ./...", done: true }, { id: "t2", text: "desktop vitest + build" }, { id: "t3", text: "acceptance with the fake provider", note: "~4 min" }] },
    { title: "Release", items: [{ id: "t4", text: "Backup the live home" }, { id: "t5", text: "stead-service switch" }, { id: "t6", text: "Write the receipt" }] },
  ] },
  state: { done: { t2: true } },
};

const actions: Board = {
  scope: "conversation", title: "Release v0.0.25", revision: 4, updated_at: at, template: "actions",
  data: {
    prompt: "Deploy v0.0.25 to the live home?",
    context: "All gates passed: go test -race, vitest, acceptance.\nThe switch backs up the home and restarts the service (about 20 s).",
    buttons: [{ id: "deploy", label: "Deploy", style: "primary" }, { id: "wait", label: "Not now", style: "secondary" }, { id: "abort", label: "Drop release", style: "danger" }],
  },
};

const options: Board = {
  scope: "conversation", title: "Next direction", revision: 2, updated_at: at, template: "options",
  data: {
    prompt: "Which direction for the web gateway?",
    context: "Three ways to reach Stead from the phone.",
    items: [
      { id: "tunnel", title: "Tailscale tunnel", text: "No public endpoint; works today with the local API." },
      { id: "relay", title: "Hosted relay", text: "Public HTTPS relay with device pairing. Two weeks of work.", recommended: true },
      { id: "slack", title: "Slack only", text: "Keep Slack as the only remote surface." },
    ],
  },
};

const html: Board = {
  scope: "conversation", title: "Provider latency, last 7 days", revision: 1, updated_at: at,
  html: `<h1>Provider latency</h1><p>Median first-token latency per provider, seconds.</p>
<div id="t"></div><div id="c"></div><div id="l"></div>
<p><button id="more">Ask Stead for the p95 breakdown</button></p>
<script>
const days=["Mon","Tue","Wed","Thu","Fri","Sat","Sun"];
SteadBoard.templates.table(document.getElementById("t"),{columns:["Provider","Calls","Median s","p95 s"],rows:[["anthropic",1240,1.8,4.2],["openai-codex",610,2.4,6.1],["kimi",95,3.1,7.8]]});
SteadBoard.templates.chart(document.getElementById("c"),{kind:"bar",title:"Calls per day",labels:days,series:[{name:"anthropic",values:[160,190,170,210,200,150,160]},{name:"openai-codex",values:[80,90,95,100,85,70,90]}]});
SteadBoard.templates.chart(document.getElementById("l"),{kind:"line",title:"Median latency",labels:days,series:[{name:"anthropic",values:[1.7,1.9,1.8,2.1,1.8,1.6,1.7]}]});
document.getElementById("more").onclick=()=>SteadBoard.send({want:"p95 breakdown"},{label:"p95 breakdown"});
</script>`,
};

const global: Board = {
  scope: "global", conversation_id: "c-board", title: "This week", revision: 7, updated_at: at,
  html: `<h1>This week</h1><div style="display:grid;grid-template-columns:repeat(auto-fit,minmax(280px,1fr));gap:16px"><div id="todo"></div><div id="q"></div></div>
<script>
SteadBoard.templates.todo(document.getElementById("todo"),{groups:[{title:"Owner",items:[{id:"a",text:"Review the board design"},{id:"b",text:"Approve the release",done:true}]}]});
SteadBoard.templates.questionnaire(document.getElementById("q"),{submit_label:"Send",topics:[{title:"Planning",questions:[{id:"focus",prompt:"Focus for next week?",options:["Board polish","Web gateway","Slack delivery"],recommended:"Board polish"}]}]});
</script>`,
};

/** A named live board: bindings and onData follow BoardData, which changes every second. */
const ops: Board = {
  scope: "global:ops", name: "ops", conversation_id: "c-board", title: "Build farm", revision: 3, updated_at: at, live: true,
  data: { queue: { done: 0, total: 40 }, host: "m1" },
  html: `<h1>Build farm</h1><p>{{ queue.done }} of {{ queue.total }} jobs on {{ host }}</p><progress value="{{ queue.done }}" max="{{ queue.total }}" style="width:100%"></progress>
<h2>Notes</h2><textarea placeholder="Typing here survives data updates"></textarea><ul id="log"></ul>
<script>SteadBoard.onData((d) => { const li = document.createElement("li"); li.textContent = "update: " + d.queue.done; document.getElementById("log").prepend(li); });</script>`,
};

const asked = { id: "r1", folder: "/home/sam/Documents/Team handbook/Release notes", mode: "read-write" as const, reason: "Edit the release notes from this board.", at };
const notes: Board = { scope: "conversation", title: "Release notes", revision: 2, updated_at: at, html: "<h1>Release notes</h1><p id=s></p><script>SteadBoard.files.list().then((r) => (document.getElementById('s').textContent = r.entries.map((e) => e.path).join(', ')), (e) => (document.getElementById('s').textContent = 'Waiting for a folder (' + e.code + ')'))</script>" };

const liveData = (scope: string) => {
  if (scope !== "global:ops") return undefined;
  const done = Math.floor(Date.now() / 1000) % 41;
  return { version: String(done), data: { queue: { done, total: 40 }, host: "m1" }, sources: { $: { updated_at: new Date().toISOString() } } };
};

export const boardFixtures: Record<string, Board> = { questionnaire, kanban, todo, actions, options, html, files: { ...notes, files: { request: asked } }, "files-granted": { ...notes, files: { grant: asked } }, "files-media": { ...notes, files: { request: { ...asked, media: true, reason: "Show the pictures in the release notes." }, grant: { ...asked, id: "g1" } } } };

function boardScenario(kind: string): Scenario {
  const d = new Daemon();
  const id = "c-board";
  d.addConversation({ id, title: "Board design", origin: "local", writable: true, model, active: false, cwd: repo, last_activity_at: at }, [
    { id: "run-b", status: "completed", rows: [{ t: "owner", text: "Review three directions and ask questions." }, { t: "assistant", text: "I put the open questions on the board." },
      { t: "owner", text: '[board action: Submit answers] (conversation board "Open questions after the research round", revision 3)\n{"answers":{"store":"SQLite state","history":"Last 10"}}' }] },
  ]);
  const boards: Record<string, Board> = kind === "global" ? { global, [ops.scope]: ops } : { [id]: boardFixtures[kind] };
  return { daemon: d, selected: id, interval: 0, tick: () => {}, work: [], boards, boardData: liveData, ...(kind === "global" ? { section: "board" } : { panel: "board" }) };
}

function listBoardsScenario(): Scenario {
  const d = new Daemon();
  const id = "c-board";
  const now = Date.now();
  const ago = (mins: number) => new Date(now - mins * 60_000).toISOString();
  d.addConversation({ id, title: "Board design", origin: "local", writable: true, model, active: false, cwd: repo, last_activity_at: ago(5) }, [
    { id: "run-b", status: "completed", rows: [{ t: "owner", text: "Keep the shared boards updated." }, { t: "assistant", text: "Updated the global boards." }] },
  ]);
  const specs: Array<{ slug: string; title: string; mins: number; pinned?: number; rev?: number; html?: string }> = [
    { slug: "release-checklist", title: "Release checklist", mins: 12, pinned: 1, rev: 7, html: global.html },
    { slug: "ops", title: "Service status", mins: 45, pinned: 2, rev: 4 },
    { slug: "weekly-plan", title: "Weekly plan", mins: 180, pinned: 3, rev: 5 },
    { slug: "api-migration", title: "API migration tracker", mins: 18, rev: 3 },
    { slug: "build-metrics", title: "Build metrics", mins: 52, rev: 6 },
    { slug: "open-questions", title: "Open questions", mins: 95, rev: 2 },
    { slug: "incident-log", title: "Incident log", mins: 210, rev: 4 },
    { slug: "design-review", title: "Design review notes", mins: 420, rev: 2 },
    { slug: "test-coverage", title: "Test coverage report", mins: 840, rev: 8 },
    { slug: "dependency-audit", title: "Dependency audit", mins: 1440, rev: 1 },
    { slug: "onboarding-guide", title: "Onboarding checklist", mins: 2880, rev: 3 },
    { slug: "latency-budget", title: "Latency budget", mins: 4320, rev: 5 },
    { slug: "storage-layout", title: "Storage layout", mins: 5760, rev: 2 },
    { slug: "docs-backlog", title: "Documentation backlog", mins: 7200, rev: 4 },
    { slug: "hardware-notes", title: "Hardware benchmark notes", mins: 10080, rev: 1 },
    { slug: "archive-policy", title: "Archive policy draft", mins: 14400, rev: 2 },
    { slug: "quarterly-goals", title: "Quarterly goals", mins: 20160, rev: 3 },
  ];
  const boards: Record<string, Board & { pinned?: number }> = {};
  for (const s of specs) {
    const scope = `global:${s.slug}`;
    boards[scope] = {
      scope,
      name: s.slug,
      conversation_id: id,
      title: s.title,
      revision: s.rev ?? 1,
      updated_at: ago(s.mins),
      pinned: s.pinned,
      live: s.slug === "ops",
      html:
        s.html ??
        `<style>body{margin:0;padding:18px;font:14px/1.5 -apple-system,sans-serif;color:var(--text,#1d1d1b)}h2{margin:0 0 8px;font-size:16px}p{margin:0 0 12px;color:var(--text-2,#666)}table{width:100%;border-collapse:collapse}th,td{text-align:left;padding:8px 10px;border-bottom:1px solid var(--line,#e2e2dd)}</style><h2>${s.title}</h2><p>Shared global board for ${s.title.toLowerCase()}.</p><table><thead><tr><th>Item</th><th>Owner</th><th>Status</th></tr></thead><tbody><tr><td>Core implementation</td><td>Engineering</td><td>In progress</td></tr><tr><td>Verification pass</td><td>QA</td><td>Ready</td></tr><tr><td>Release notes</td><td>Docs</td><td>Pending</td></tr></tbody></table>`,
    };
  }
  return {
    daemon: d,
    selected: id,
    interval: 0,
    tick: () => {},
    work: [],
    boards,
    boardData: liveData,
    section: "board",
    after: () => {
      d.emit("", "board.changed", { scope: "global:api-migration" });
      d.emit("", "board.changed", { scope: "global:build-metrics" });
    },
  };
}

export const boardScenarios: Record<string, () => Scenario> = {
  ...Object.fromEntries(
    ["questionnaire", "kanban", "todo", "actions", "options", "html", "files", "files-granted", "files-media", "global"].map((k) => [`board-${k}`, () => boardScenario(k)]),
  ),
  "board-list": listBoardsScenario,
};
