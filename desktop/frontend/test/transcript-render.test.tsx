// Transcript rendering on the local API fixtures (internal/localapi/fixtures),
// A treatment per message kind, run rails with headers and
// end alerts (§5.2), step rows and cards with the truncation contract and the
// content route, Copy of original bytes, the compaction marker at
// summary_through, attachment slots, and the 400-row render time.
import { signal } from "@preact/signals";
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { adopt } from "../src/bridge/events";
import type { Conversation, Info, RunState } from "../src/bridge/types";
import { panelStack } from "../src/panel/state";
import { info } from "../src/shell/data";
import { profiles, profileStore } from "../src/state/profile";
import { configureTranscriptAPI, loadEarlier, transcript, type TranscriptStore } from "../src/state/transcript";
import { bashDone, noticeText } from "../src/transcript/body";
import type { Item, TranscriptPage, TranscriptRow, TranscriptSnapshot } from "../src/transcript/completeness";
import { runOpen, setRunsOpen } from "../src/transcript/ledger";
import { maxMounted, Transcript, TranscriptView } from "../src/transcript/rows";
import { media, StepRow } from "../src/transcript/step";

// The module name is a variable because the project carries no Node type declarations.
const fsModule = "node:fs";
const { readFileSync } = (await import(fsModule)) as { readFileSync(path: string, encoding: "utf8"): string };
const fixture = (name: string) => JSON.parse(readFileSync(`../../internal/localapi/fixtures/${name}.json`, "utf8")); // npm test runs in desktop/frontend

const convId = "c0ffee00000000000000000000000001";
const conv: Conversation = { id: convId, title: "inbox", origin: "local", writable: true, model: { provider: "codex", model: "gpt-5.5" }, active: false };

type Handler = (...args: unknown[]) => Promise<unknown>;
let app: Record<string, ReturnType<typeof vi.fn<Handler>>>;
let clipboard: string[];
let root: HTMLElement;
let gen = 1;

const reply = (data: unknown, profile = "default") => Promise.resolve({ generation: gen, profile_id: profile, data: structuredClone(data) });

beforeEach(() => {
  gen++;
  adopt(gen);
  app = {
    Context: vi.fn<Handler>(() => reply(fixture("context"))),
    Content: vi.fn<Handler>(() => reply(fixture("content"))),
    OpenURL: vi.fn<Handler>(() => Promise.resolve(true)),
  };
  window.runtime = { EventsOn: () => () => {} };
  window.go = { main: { App: app as unknown as Record<string, Handler> } };
  info.value = fixture("info") as Info;
  profiles.value = [{ id: "default", name: "Stead" }];
  clipboard = [];
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText: (t: string) => (clipboard.push(t), Promise.resolve()) } });
  configureTranscriptAPI(() => ({
    snapshot: () => Promise.resolve(fixture("snapshot") as TranscriptSnapshot),
    before: () => Promise.resolve(fixture("history") as TranscriptPage),
    after: () => Promise.resolve({ conversation_id: convId, rows: [], has_more: false, runs: [] } as TranscriptPage),
  }));
  root = document.createElement("div");
  document.body.appendChild(root);
});

afterEach(() => {
  render(null, root);
  runOpen.value = new Map();
  panelStack.value = [];
  root.remove();
  delete media.Attachment;
});

async function flush() {
  for (let round = 0; round < 5; round++) {
    await act(async () => {
      for (let i = 0; i < 10; i++) {
        await Promise.resolve();
      }
    });
  }
}

async function mount(node: preact.ComponentChild) {
  await act(() => {
    render(node, root);
  });
  await flush();
}

async function click(el: Element | null) {
  await act(() => {
    (el as HTMLElement).click();
  });
  await flush();
}

/** The full fixture transcript: snapshot rows, then the history page through Load earlier. */
async function mountFixtures(): Promise<TranscriptStore> {
  const store = transcript("default", convId);
  await mount(
    <div class="transcript-scroll">
      <Transcript store={profileStore("default")} conversation={conv} />
    </div>,
  );
  await act(() => loadEarlier(store));
  await flush();
  return store;
}

const item = (id: number) => root.querySelector(`.item[data-id="${id}"]`)!;
const text = (el: Element | null) => el!.textContent!.replace(/\s+/g, " ").trim();
const run = (id: string) => root.querySelector(`.run-h[data-run="a11ce0000000000000000000000000${id}"]`)!;

test("each message kind gets its treatment; legacy rows say Earlier message", async () => {
  await mountFixtures();
  // Level 1: owner bubble without a label, agent prose with the mark head once per run.
  expect(item(101).querySelector(".owner .bubble")).not.toBeNull();
  expect(item(101).textContent).not.toContain("You");
  expect(text(item(106).querySelector(".msg-head"))).toMatch(/^Stead\d\d:\d\d$/);
  expect(item(106).querySelector(".msg-head .mk")).not.toBeNull();
  expect(item(95).querySelector(".msg-head")).not.toBeNull();
  // A later owner input of the same run is a steer.
  expect(text(item(107).querySelector(".cap"))).toMatch(/^Steered · \d\d:\d\d$/);
  // Level 2: the subagent report is a card; the agent message is a rail row.
  expect(text(item(96).querySelector(".notice .who"))).toMatch(/^criticfinished · \d\d:\d\d$/);
  expect(item(97).closest(".rg")).not.toBeNull();
  expect(text(item(97).querySelector(".step .verb"))).toBe("message");
  // Level 3: run triggers between runs are events.
  expect(text(item(98).querySelector(".event .t1"))).toBe("bash-done · go test ./... · exit 1");
  expect(text(item(94).querySelector(".event .t1"))).toBe('Heartbeat "inbox-pulse" woke Stead');
  // Steps carry verb labels.
  expect(text(item(102).querySelector(".step .verb"))).toBe("python");
  expect(text(item(99).querySelector(".step .verb"))).toBe("call");
  expect(text(item(90).querySelector(".cap"))).toBe("Earlier message");
  // Legacy rows have no time and never borrow one; sourced rows show HH:MM with the full time on hover.
  expect(item(90).querySelector("time")).toBeNull();
  expect(item(101).querySelector("time")!.getAttribute("title")).toMatch(/^2026-11-26 \d\d:00:00 .*\(UTC[+-]\d\d:\d\d\)$/);
  // Raw HTML in an assistant message stays text.
  expect(item(106).querySelector(".md b")).toBeNull();
  expect(item(106).textContent).toContain("<b>not HTML</b>");
  // No transcript element uses the primitive class "row" (W1 guard) and nothing is purple or underlined.
  expect(root.querySelector(".transcript .row, .identity, [class*='row-']")).toBeNull();
  // Items are in id order: history first, then the snapshot.
  const ids = [...root.querySelectorAll(".item[data-id]")].map((n) => Number((n as HTMLElement).dataset.id));
  expect(ids).toEqual([...ids].sort((a, b) => a - b));
});

test("a report card shows the result as markdown without the host preamble, clamped until Show more; Open opens the subagent", async () => {
  // jsdom has no layout: the result box reports 200 px of content in 60 px.
  const proto = HTMLElement.prototype;
  Object.defineProperty(proto, "scrollHeight", { configurable: true, get() { return this.classList.contains("md") ? 200 : 0; } });
  Object.defineProperty(proto, "clientHeight", { configurable: true, get() { return this.classList.contains("md") ? 60 : 0; } });
  try {
    await mountFixtures();
    const box = item(96).querySelector(".excerpt-full")!;
    expect(box.querySelector(".md")!.textContent!.trim()).toBe("Verdict: NONBLOCKING.");
    const more = box.querySelector<HTMLButtonElement>("button.excerpt-more")!;
    expect([box.className, more.textContent, more.getAttribute("aria-expanded")]).toEqual(["excerpt-full clamp faded", "Show more", "false"]);
    await click(more);
    expect([box.className, more.textContent, more.getAttribute("aria-expanded")]).toEqual(["excerpt-full", "Show less", "true"]);
    await click(more);
    expect([box.className, more.textContent]).toEqual(["excerpt-full clamp faded", "Show more"]);
    await click([...item(96).querySelectorAll("button")].find((b) => b.textContent === "Open")!);
    expect(panelStack.value).toEqual([{ kind: "subagent", conversationId: convId, childId: "c4110000000000000000000000000004" }]);
  } finally {
    delete (proto as { scrollHeight?: number }).scrollHeight;
    delete (proto as { clientHeight?: number }).clientHeight;
  }
});

test("noticeText drops the host label and the subagent preamble, keeps everything else", () => {
  expect(noticeText('[subagent-done p1]\n\nSubagent "p1" (93457ab) completed.\nResult:\n## Outcome\n- a')).toBe("## Outcome\n- a");
  expect(noticeText('[subagent-update r]\n\nSubagent "r \\"x\\"" (c1) update: running.\nResult:\nProgress 3/5')).toBe("Progress 3/5");
  expect(noticeText('[subagent-done f]\n\nSubagent "f" (c2) failed.\nResult:\n\nError: boom')).toBe("Error: boom");
  expect(noticeText("[heartbeat inbox-check]\nCheck DMs")).toBe("Check DMs");
  expect(noticeText("[goal continuation 1/3] Host message, keep me")).toBe("[goal continuation 1/3] Host message, keep me");
  expect(noticeText("plain [x] text")).toBe("plain [x] text");
});

test("noticeText and bashDone skip the reply/note lines under the label, in old and new history", () => {
  const route = "reply: Slack thread - final text is not posted; send a result, blocker or decision the owner must see with stead.slack.reply(text)";
  const json = '{"id":"h1","command":"go test ./...","exit_code":0}';
  expect(bashDone("[bash-done]\n" + json)).toBe("go test ./... · exit 0");
  expect(bashDone("[bash-done]\n" + route + '\nnote: output is not included; read it with the handle or stead.call("shell.output", id="h1")\n' + json)).toBe("go test ./... · exit 0");
  expect(noticeText('[subagent-done worker]\n' + route + '\n\nSubagent "worker" (abc) completed.\nResult:\nDone; report in /tmp/r.md')).toBe("Done; report in /tmp/r.md");
  expect(noticeText("[job nightly]\n" + route + "\n\ncheck the build")).toBe("check the build");
  expect(noticeText("[agent-message from sibling:helper]\nreply: none - x\nnote: y\n\nhi")).toBe("hi");
  expect(noticeText("[subagent-done w]\n\nSubagent \"w\" (c) completed.\nResult:\nreply: kept as data")).toBe("reply: kept as data");
});

test("run headers, end alerts, and the run panel", async () => {
  await mountFixtures();
  // The heartbeat run has no work rows: no header. The failed and interrupted runs end with an alert.
  expect(root.querySelector('.run-h[data-run="a11ce000000000000000000000000007"]')).toBeNull();
  expect(text(run("08").querySelector(".run-toggle"))).toBe("Worked for 9.0 s·1 subagent");
  expect(text(root.querySelector('.errc[data-run="a11ce000000000000000000000000008"] b'))).toBe("Run failed");
  expect(text(root.querySelector('.errc[data-run="a11ce000000000000000000000000009"] b'))).toBe("Interrupted by daemon restart");
  expect(root.querySelector('.errc[data-run="a11ce000000000000000000000000010"]')).toBeNull();
  // The running run: Working, step count, failures in red, Collapse.
  expect(text(run("10").querySelector(".run-toggle"))).toMatch(/^Working[\d.]+ ?\w+( \d+\w)?·3 steps·1 failed$/);
  expect(run("10").querySelector(".bad")).not.toBeNull();
  // Collapse hides its successful steps; the failed one stays; a header click opens it again.
  await click([...run("10").querySelectorAll("button")].find((b) => b.textContent === "Collapse")!);
  expect(root.querySelector('.item[data-id="102"]')).toBeNull();
  expect(root.querySelector('.item[data-id="104"]')).not.toBeNull();
  await click(run("10").querySelector(".run-toggle"));
  expect(root.querySelector('.item[data-id="102"]')).not.toBeNull();
  // ⌘-click opens the run in the side panel.
  await act(() => {
    run("10").querySelector(".run-toggle")!.dispatchEvent(new MouseEvent("click", { bubbles: true, metaKey: true }));
  });
  expect(panelStack.value).toEqual([{ kind: "run", conversationId: convId, runId: "a11ce000000000000000000000000010" }]);
});

function fakeStore(items: Item[], runs: RunState[] = []): TranscriptStore {
  return {
    generation: gen,
    profileId: "default",
    conversationId: convId,
    items: signal(items),
    runs: signal(new Map(runs.map((r) => [r.id, r]))),
    previews: signal(new Map()),
    durations: signal(new Map()),
    olderMore: signal(false),
    loaded: signal(true),
    error: signal(""),
    newest: signal(0),
  };
}

const rowsOf = (...names: string[]) => names.flatMap((n) => (fixture(n) as { rows: TranscriptRow[] }).rows);
const runsOf = (...names: string[]) => names.flatMap((n) => (fixture(n) as { runs: RunState[] }).runs);
const items = (rows: TranscriptRow[]): Item[] => rows.map((row) => ({ kind: "row", key: row.step ? "s:" + row.step.call_id : "m:" + row.id, order: row.id, row }));

test("voice provenance adds a microphone caption outside the owner's words", async () => {
  const row: TranscriptRow = { id: 1, kind: "user", source: { kind: "owner", via: "voice" },
    created_at: "2026-01-02T03:04:05Z", text: { text: "Did it work?", bytes: 12 } };
  await mount(<TranscriptView store={fakeStore(items([row]))} agentName="Stead" summaryThrough={0} />);
  expect(item(1).querySelector(".bubble")?.textContent?.trim()).toBe("Did it work?");
  expect(item(1).querySelector(".cap svg")).not.toBeNull();
  expect(item(1).querySelector(".cap")?.textContent).toContain("Voice");
});

test("single newlines in owner messages stay visible without changing assistant Markdown", async () => {
  const body = "first\n**second**";
  const text = { text: body, bytes: body.length };
  const rows: TranscriptRow[] = [
    { id: 1, kind: "user", source: { kind: "owner" }, text },
    { id: 2, kind: "assistant", text },
  ];
  await mount(<TranscriptView store={fakeStore(items(rows))} agentName="Stead" summaryThrough={0} />);
  expect(item(1).querySelector(".bubble p > br + strong")?.textContent).toBe("second");
  expect(item(2).querySelector(".agent-msg p > br")).toBeNull();
  expect(item(2).querySelector(".agent-msg strong")?.textContent).toBe("second");
});

test("the compaction marker sits at summary_through", async () => {
  const all = items(rowsOf("history", "snapshot"));
  await mount(<TranscriptView store={fakeStore(all, runsOf("history", "snapshot"))} agentName="Stead" summaryThrough={96} />);
  const marker = root.querySelector(".compaction-marker")!;
  expect(marker.textContent).toBe("Context compacted here");
  expect((marker.previousElementSibling as HTMLElement).dataset.id).toBe("96");
  expect(marker.nextElementSibling!.querySelector('.item[data-id="97"]')).not.toBeNull();
  // The fixture context (summary_through 1832) covers every loaded row: the marker is last.
  await mount(
    <div class="transcript-scroll">
      <Transcript store={profileStore("default")} conversation={conv} />
    </div>,
  );
  const items2 = root.querySelectorAll(".transcript > *");
  expect(items2[items2.length - 1].classList.contains("compaction-marker")).toBe(true);
  expect(app.Context).toHaveBeenCalledWith("default", convId);
  // Nothing is compacted: no marker.
  await mount(<TranscriptView store={fakeStore(all)} agentName="Stead" summaryThrough={0} />);
  expect(root.querySelector(".compaction-marker")).toBeNull();
});

const big = "x = 1  # " + "ü".repeat(16 * 1024) + "\n"; // 32 KiB + 9 bytes + newline

test("a > 32 KiB code cell shows the preview notice, and Load full reassembles via the content route", async () => {
  const captured = big.slice(0, 16 * 1024);
  const second = "\nline 3\n";
  app.Content = vi.fn<Handler>((_p, _c, _m, _f, offset) =>
    offset === 0 ? reply(fixture("content")) : reply({ field: "code", offset, text: second, bytes: 307200 }),
  );
  const step = { call_id: "call_big", tool_name: "python_repl", code: { text: captured, bytes: 40000, truncated: true }, status: "error" as const, result_message_id: 201 };
  await mount(<StepRow callId={200} step={step} profileId="default" conversationId={convId} />);
  expect(root.querySelector(".card")).toBeNull();
  await click(root.querySelector(".step-summary"));
  const notice = root.querySelector(".field-code .preview-notice")!;
  expect(notice.textContent).toContain("Captured preview: 32 KB of 39 KB");
  await click([...notice.querySelectorAll("button")].find((b) => b.textContent === "Load full")!);
  expect(app.Content.mock.calls).toEqual([
    ["default", convId, 200, "code", 0, 0],
    ["default", convId, 200, "code", 262140, 0],
  ]);
  expect(root.querySelector(".field-code code")!.textContent).toBe("line 1\nline 2\n" + second);
  expect(root.querySelector(".field-code .preview-notice")).toBeNull();
  // Copy now copies the full original text.
  await click(root.querySelector('.field-code [data-action="copy"]'));
  expect(clipboard).toEqual(["line 1\nline 2\n" + second]);
});

test("Copy copies the original bytes, not the highlighted DOM; long outputs clamp to 12 lines", async () => {
  const code = 'print("<b>&amp;</b>")\t# ü\n  x = {"a": 1}\n';
  const out = Array.from({ length: 30 }, (_, i) => `line ${i}`).join("\n");
  const step = { call_id: "c", tool_name: "python_repl", code: { text: code, bytes: 47 }, status: "error" as const, result_message_id: 2, stdout: { text: "a\tb  \n", bytes: 6 }, stderr: { text: out, bytes: out.length } };
  await mount(<StepRow callId={1} step={step} profileId="default" conversationId={convId} />);
  await click(root.querySelector(".step-summary"));
  expect(root.querySelector(".field-code code")!.innerHTML).toContain("hljs-");
  await click(root.querySelector('.field-code [data-action="copy"]'));
  await click(root.querySelector('.field-stdout [data-action="copy"]'));
  expect(clipboard).toEqual([code, "a\tb  \n"]);
  expect(root.querySelector(".field-stderr pre")!.textContent!.split("\n")).toHaveLength(12);
  expect(text(root.querySelector(".field-stderr .well-head"))).toBe("stderr30 linesCopy");
  await click(root.querySelector(".field-stderr .well-more"));
  expect(root.querySelector(".field-stderr pre")!.textContent).toBe(out);
  expect(app.Content).not.toHaveBeenCalled();
});

test("a truncated stdout pages its field by result_message_id; stdout and stderr stay apart", async () => {
  await mount(<TranscriptView store={fakeStore(items(rowsOf("snapshot")), runsOf("snapshot"))} agentName="Stead" summaryThrough={0} />);
  await click(item(104).querySelector(".step-summary"));
  const step = item(104);
  expect(step.querySelector(".field-stdout .preview-notice")!.textContent).toContain("Captured preview: 8 B of 98 KB");
  expect(step.querySelector(".field-error pre")!.textContent).toContain("Traceback");
  await click(step.querySelector(".field-stdout .preview-notice button"));
  expect(app.Content.mock.calls[0]).toEqual(["default", convId, 105, "stdout", 0, 0]);
});

test("step rows: status icons, verb labels, durations, ⌘-click opens the step panel", async () => {
  const store = fakeStore(items(rowsOf("history", "snapshot")), runsOf("history", "snapshot"));
  store.durations.value = new Map([["call_3", 37]]);
  await mount(<TranscriptView store={store} agentName="Stead" summaryThrough={0} />);
  const status = (id: number) => item(id).querySelector(".step .lead")!.getAttribute("aria-label");
  expect([status(102), status(104), status(91), status(108)]).toEqual(["Succeeded", "Failed", "Effects unknown", "Running"]);
  expect(root.querySelector(".transcript")!.textContent).not.toMatch(/[▸▾✓✕●◐↻⤢⏰]/);
  // Steps start collapsed.
  expect(root.querySelector(".card")).toBeNull();
  // Committed duration wins; the tool.finished duration fills in; otherwise nothing.
  expect(text(item(102).querySelector(".dur"))).toBe("412 ms");
  expect(text(item(108).querySelector(".dur"))).toBe("37 ms");
  expect(text(item(99).querySelector(".dur"))).toBe("");
  await act(() => {
    item(102).querySelector(".step-summary")!.dispatchEvent(new MouseEvent("click", { bubbles: true, metaKey: true }));
  });
  expect(panelStack.value).toEqual([{ kind: "step", conversationId: convId, messageId: 102 }]);
  expect(item(102).querySelector(".card")).toBeNull();
});

test("attachments get a slot that FE-7 can mount, addressed by result_message_id", async () => {
  await mount(<TranscriptView store={fakeStore(items(rowsOf("snapshot")), runsOf("snapshot"))} agentName="Stead" summaryThrough={0} />);
  await click(item(104).querySelector(".step-summary"));
  const slot = item(104).querySelector(".attachment-slot") as HTMLElement;
  expect(slot.textContent).toBe("Image 1");
  expect([slot.dataset.message, slot.dataset.index]).toEqual(["105", "0"]);
  media.Attachment = (p) => <span class="thumb">{`${p.messageId}/${p.attachment.index}/${p.label}`}</span>;
  // An image-only owner row stays visible.
  const owner: TranscriptRow & { attachments: unknown[] } = { id: 300, kind: "user", text: { text: "", bytes: 0 }, source: { kind: "owner" }, attachments: [{ index: 0, kind: "image", mime: "image/png", bytes: 10 }] };
  await mount(<TranscriptView store={fakeStore(items([owner]))} agentName="Stead" summaryThrough={0} />);
  expect(item(300).querySelector(".thumb")!.textContent).toBe("300/0/Image 1");
});

test("perf: 400 mounted fixture rows render in under 300 ms", async () => {
  const base = rowsOf("history", "snapshot");
  const rows: TranscriptRow[] = [];
  for (let i = 0; rows.length < maxMounted; i++) {
    const r = structuredClone(base[i % base.length]);
    const id = 1000 + i * 2;
    rows.push({ ...r, id, ...(r.step ? { step: { ...r.step, call_id: `call_p${i}`, result_message_id: r.step.result_message_id ? id + 1 : undefined } } : {}) });
  }
  const runs = runsOf("history", "snapshot");
  setRunsOpen(runs.map((r) => r.id), true);
  const store = fakeStore(items(rows), runs);
  const t0 = performance.now();
  await act(() => {
    render(<TranscriptView store={store} agentName="Stead" summaryThrough={0} />, root);
  });
  const ms = performance.now() - t0;
  console.log(`FE-3 perf: ${maxMounted} rows rendered in ${ms.toFixed(1)} ms (jsdom)`);
  expect(root.querySelectorAll(".item")).toHaveLength(maxMounted);
  expect(ms).toBeLessThan(300);
});
