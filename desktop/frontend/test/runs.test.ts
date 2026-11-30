// Run ledger layout (spec §5.2): folding rules, roles, header facts.
import { expect, test } from "vitest";
import type { RunState } from "../src/bridge/types";
import type { Item, TranscriptRow } from "../src/transcript/completeness";
import { layout, ledgerSizes, liveRows, role, type Block } from "../src/transcript/runs";

let id = 0;
const at = (s: number) => new Date(Date.UTC(2026, 10, 27, 18, 0, s)).toISOString();
const step = (run: string, status: "ok" | "error" | "running" = "ok", ms = 100): TranscriptRow => {
  id += 2;
  return { id, kind: "step", run_id: run, created_at: at(id), step: { call_id: "c" + id, tool_name: "python_repl", code: { text: "x = f()", bytes: 7 }, status, result_message_id: id + 1, duration_ms: ms } };
};
const owner = (run: string): TranscriptRow => ({ id: (id += 2), kind: "user", run_id: run, created_at: at(id), source: { kind: "owner", via: "local" }, text: { text: "go", bytes: 2 } });
const words = (run: string): TranscriptRow => ({ id: (id += 2), kind: "assistant", run_id: run, created_at: at(id), text: { text: "done", bytes: 4 } });
const report = (run: string): TranscriptRow => ({ id: (id += 2), kind: "user", run_id: run, created_at: at(id), source: { kind: "subagent", id: "c-w", name: "w-tests", status: "completed" }, text: { text: "Outcome", bytes: 7 } });
const host = (run: string): TranscriptRow => ({ id: (id += 2), kind: "user", run_id: run, created_at: at(id), source: { kind: "host", event: "bash-done" }, text: { text: "[bash-done]", bytes: 11 } });
const items = (rows: TranscriptRow[]): Item[] => rows.map((row) => ({ kind: "row", key: row.step ? "s:" + row.step.call_id : "m:" + row.id, order: row.id, row }));
const run = (rid: string, status: RunState["status"]): [string, RunState] => [rid, { id: rid, status, started_at: at(0), finished_at: status === "running" ? undefined : at(252) }];

function lay(rows: TranscriptRow[], runs: [string, RunState][], open = new Map<string, boolean>()) {
  return layout({ items: items(rows), runs: new Map(runs), previews: [], summaryThrough: 0, open });
}
const rails = (b: Block[]) => b.filter((x): x is Extract<Block, { t: "rail" }> => x.t === "rail");

test("a finished 30-step run is one header line plus its failed steps; words and reports stay", () => {
  const rows = [owner("r1"), ...Array.from({ length: 12 }, () => step("r1")), step("r1", "error"), host("r1"), ...Array.from({ length: 16 }, () => step("r1")), report("r1"), step("r1"), words("r1")];
  const blocks = lay(rows, [run("r1", "completed")]);
  expect(blocks.map((b) => (b.t === "flow" ? b.kind : b.t))).toEqual(["owner", "rail", "report", "assistant"]);
  const [r] = rails(blocks);
  expect(r.header).toMatchObject({ collapsed: true, running: false, steps: 30, failed: 1, subagents: 1, ms: 252_000 });
  expect(r.entries.map((e) => e.t === "row" && e.item.row.step?.status)).toEqual(["error"]);
});

test("a running run shows the last 5 rows and folds older successful steps; failures stay in place", () => {
  const rows = [owner("r2"), ...Array.from({ length: 10 }, () => step("r2", "ok", 1000)), step("r2", "error"), ...Array.from({ length: 10 }, () => step("r2")), step("r2", "running")];
  const [r] = rails(lay(rows, [run("r2", "running")]));
  expect(r.header).toMatchObject({ running: true, collapsed: false, steps: 22 });
  const kinds = r.entries.map((e) => (e.t === "fold" ? `fold ${e.count} ${e.failed}` : e.t === "row" ? e.item.row.step!.status : e.t));
  expect(kinds).toEqual(["fold 10 0", "error", "fold 6 1", "ok", "ok", "ok", "ok", "running"]);
  expect(r.entries.filter((e) => e.t === "row").length).toBeLessThanOrEqual(liveRows + 1);
  expect(r.entries[0]).toMatchObject({ t: "fold", ms: 10_000 });
});

test("1–2 work rows never fold; manual open and close win over the status", () => {
  const [small] = rails(lay([owner("r3"), step("r3"), step("r3")], [run("r3", "completed")]));
  expect(small.header!.collapsed).toBe(false);
  expect(small.entries).toHaveLength(2);
  const rows = [owner("r4"), ...Array.from({ length: 8 }, () => step("r4"))];
  expect(rails(lay(rows, [run("r4", "completed")], new Map([["r4", true]])))[0].entries).toHaveLength(8);
  expect(rails(lay(rows, [run("r4", "running")], new Map([["r4", false]])))[0].header!.collapsed).toBe(true);
});

test("agent words split the rail into segments; the head shows once per run", () => {
  const rows = [owner("r5"), step("r5"), words("r5"), step("r5"), words("r5")];
  const blocks = lay(rows, [run("r5", "running")]);
  expect(blocks.map((b) => (b.t === "flow" ? `${b.kind}${b.head ? "+head" : ""}` : b.t === "rail" ? (b.header ? "rail+header" : "rail") : b.t))).toEqual(["owner", "rail+header", "assistant+head", "rail", "assistant"]);
});

test("roles: the run trigger is an event or owner bubble; later owner input is a steer", () => {
  const h = host("r6");
  expect(role(h, true)).toBe("event");
  expect(role(h, false)).toBe("ledger");
  expect(role(owner("r6"), false)).toBe("steer");
  expect(role({ ...owner("r6"), run_id: undefined }, false)).toBe("owner");
  expect(role(report("r6"), false)).toBe("report");
  expect(role({ ...report("r6"), source: { kind: "subagent", name: "x", status: "running", update: true } }, false)).toBe("ledger");
  expect(role({ id: 1, kind: "user", text: { text: "", bytes: 0 } }, false)).toBe("legacy");
});

test("failed, interrupted and cancelled runs end with an alert block", () => {
  for (const status of ["failed", "interrupted", "cancelled"] as const) {
    const blocks = lay([owner("r7" + status), step("r7" + status)], [run("r7" + status, status)]);
    expect(blocks[blocks.length - 1]).toMatchObject({ t: "end", run: { status } });
  }
  expect(lay([owner("r8"), step("r8")], [run("r8", "completed")]).some((b) => b.t === "end")).toBe(false);
});

test("freeze keeps the fold boundary of a running run while the owner reads (rule 5)", () => {
  const rows = [owner("rf"), ...Array.from({ length: 8 }, () => step("rf"))];
  const runs = new Map([run("rf", "running")]);
  const freeze = ledgerSizes(items(rows), runs, []);
  expect(freeze).toEqual(new Map([["rf", 8]]));
  const shownRows = (b: Block[]) => rails(b)[0].entries.filter((e) => e.t === "row").map((e) => e.t === "row" && e.item.key);
  const before = shownRows(layout({ items: items(rows), runs, previews: [], summaryThrough: 0, open: new Map() }));
  expect(before).toHaveLength(liveRows);
  const more = [...rows, step("rf"), step("rf"), step("rf")];
  // Unfrozen, the newest rows push older ones into the fold; frozen, every row shown before stays.
  const live = shownRows(layout({ items: items(more), runs, previews: [], summaryThrough: 0, open: new Map() }));
  expect(live).not.toEqual(expect.arrayContaining(before));
  const frozen = shownRows(layout({ items: items(more), runs, previews: [], summaryThrough: 0, open: new Map(), freeze }));
  expect(frozen).toEqual(expect.arrayContaining(before));
  expect(frozen).toHaveLength(liveRows + 3);
  // A finished run collapses at once even when frozen.
  const done = layout({ items: items(more), runs: new Map([run("rf", "completed")]), previews: [], summaryThrough: 0, open: new Map(), freeze });
  expect(rails(done)[0].header?.collapsed).toBe(true);
});
