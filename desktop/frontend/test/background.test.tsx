import { render } from "preact";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Conversation } from "../src/bridge/types";
import { BACKGROUND_WINDOW_MS, ConversationList, groupConversations, inBackgroundSection } from "../src/shell/sidebar";
import { info, invalidateList, listKey, listsLoaded, refreshList } from "../src/shell/data";
import { attention, attentionRows, attentionState, ingest, observe, profileAttention, setBackgroundLocal } from "../src/state/attention";
import { togglePin } from "../src/state/pins";
import { defaults, prefs, setPref } from "../src/state/prefs";
import { activeProfileId, profileStore, profiles } from "../src/state/profile";

const model = { provider: "anthropic", model: "claude-opus-4-6" };

function conv(overrides: Partial<Conversation> & { id: string }): Conversation {
  return {
    title: overrides.name ?? overrides.id,
    origin: "local",
    writable: true,
    active: false,
    model,
    ...overrides,
  };
}

let host: HTMLDivElement;

describe("Background conversations", () => {
  beforeEach(() => {
    localStorage.clear();
    host = document.createElement("div");
    document.body.appendChild(host);
    attentionState.value = {};
    prefs.value = { ...defaults };
    activeProfileId.value = "default";
    profiles.value = [{ id: "default", name: "Stead", state: "running" }];
    info.value = {
      protocol_version: 2,
      daemon_instance: "inst",
      pid: 1,
      state: "running",
      home: "/tmp/h",
      product: "Stead",
      default_model: model,
      slack_enabled: false,
      limits: { max_input_bytes: 1024, max_page_rows: 100, max_text_bytes: 1024, max_event_bytes: 1024 } as never,
      capabilities: ["conversation.rename", "conversation.background"],
    };
    const store = profileStore("default");
    store.conversations.value = [];
    store.selected.value = null;
    listsLoaded.value = [listKey(store)];
  });

  afterEach(() => {
    render(null, host);
    host.remove();
    vi.useRealTimers();
  });

  it("groups Background immediately before Earlier with rolling 24h max(background_since, last_activity_at) aging and no duplicates", () => {
    const fixedNow = Date.parse("2026-12-21T12:00:00Z");
    const iso = (msAgo: number) => new Date(fixedNow - msAgo).toISOString();
    const hour = 60 * 60 * 1000;

    const list: Conversation[] = [
      conv({ id: "c-active", name: "Foreground active", active: true, last_activity_at: iso(60_000) }),
      conv({ id: "c-today", name: "Foreground today", last_activity_at: iso(2 * hour) }),
      conv({ id: "c-bg-run-old", name: "BG still running >24h", active: true, background: true, background_since: iso(40 * hour), last_activity_at: iso(30 * hour) }),
      conv({ id: "c-bg-fresh", name: "BG idle 23h59m", background: true, background_since: iso(40 * hour), last_activity_at: iso(BACKGROUND_WINDOW_MS - 60_000) }),
      conv({ id: "c-bg-moved-old", name: "Old chat manually moved now", background: true, background_since: iso(5 * 60_000), last_activity_at: iso(72 * hour) }),
      conv({ id: "c-bg-new", name: "BG never ran (fresh)", background: true, background_since: iso(2 * hour) }),
      conv({ id: "c-bg-new-aged", name: "BG never ran (>24h)", background: true, background_since: iso(25 * hour) }),
      conv({ id: "c-bg-exact24", name: "BG idle exact 24h", background: true, background_since: iso(48 * hour), last_activity_at: iso(BACKGROUND_WINDOW_MS) }),
      conv({ id: "c-earlier", name: "Foreground earlier", last_activity_at: iso(48 * hour) }),
      conv({ id: "c-slack", name: "Slack thread", origin: "slack", last_activity_at: iso(60_000) }),
    ];

    const groups = groupConversations("default", list, null, fixedNow);
    expect(groups.map((g) => g.label)).toEqual(["Active", "Today", "Background", "Earlier", "Slack"]);

    const bgIds = groups.find((g) => g.label === "Background")!.rows.map((c) => c.id);
    expect(bgIds).toEqual(["c-bg-run-old", "c-bg-fresh", "c-bg-moved-old", "c-bg-new"]);

    const earlierIds = groups.find((g) => g.label === "Earlier")!.rows.map((c) => c.id);
    expect(earlierIds).toEqual(["c-bg-new-aged", "c-bg-exact24", "c-earlier"]);

    // No duplicates across any groups.
    const allIds = groups.flatMap((g) => g.rows.map((c) => c.id));
    expect(new Set(allIds).size).toBe(allIds.length);

    // Aged-out conversation retains background=true; resuming returns it to Background.
    const aged = list.find((c) => c.id === "c-bg-exact24")!;
    expect(inBackgroundSection(aged, fixedNow)).toBe(false);
    expect(inBackgroundSection({ ...aged, active: true }, fixedNow)).toBe(true);
    expect(inBackgroundSection({ ...aged, active: false, last_activity_at: iso(1000) }, fixedNow)).toBe(true);
  });

  it("lets Background take precedence over Pin while background=true and restores Pin on move out", () => {
    const fixedNow = Date.parse("2026-12-21T12:00:00Z");
    const c = conv({ id: "c-pin-bg", name: "Pinned worker", background: true, background_since: new Date(fixedNow).toISOString(), active: true, last_activity_at: new Date(fixedNow).toISOString() });
    togglePin("default", c.id);

    const groupsBg = groupConversations("default", [c], null, fixedNow);
    expect(groupsBg.map((g) => g.label)).toEqual(["Background"]);
    expect(groupsBg[0].rows.map((r) => r.id)).toEqual(["c-pin-bg"]);

    // Move out of Background -> returns to Pinned automatically.
    const groupsOut = groupConversations("default", [{ ...c, background: false, background_since: undefined }], null, fixedNow);
    expect(groupsOut.map((g) => g.label)).toEqual(["Pinned"]);
    expect(groupsOut[0].rows.map((r) => r.id)).toEqual(["c-pin-bg"]);
  });

  it("suppresses attention (including failures and jobs), prevents resurrection on opt-out, and preserves genuine post-unmute reply across refresh", () => {
    const store = profileStore("default");
    // 1. SSE race: run.finished (failed) and job.occurred (failed) arrive BEFORE list observe.
    ingest({ seq: 1, cursor: "1", profile_id: "default", conversation_id: "c-bg", kind: "run.started", payload: { run_id: "r1", background: true } }, null);
    ingest({ seq: 2, cursor: "2", profile_id: "default", conversation_id: "c-bg", kind: "run.finished", payload: { run_id: "r1", status: "failed", background: true } }, null);
    ingest({ seq: 3, cursor: "3", profile_id: "default", conversation_id: "c-bg", kind: "job.occurred", payload: { job_id: "j1", occurrence_id: "o1", status: "failed", background: true } }, null);
    expect(attention("default", "c-bg")).toBeNull();

    const bgConv = conv({ id: "c-bg", name: "BG worker", background: true, last_run: { id: "r1", status: "failed" } });
    store.conversations.value = [bgConv];
    observe("default", store.conversations.value);
    expect(attention("default", "c-bg")).toBeNull();
    expect(attentionRows("default")).toEqual([]);
    expect(profileAttention("default")).toBe(0);

    // 2. Cross-window unmute + genuine reply arriving via SSE BEFORE refreshList observe:
    // ingest must clear background state before recording r2, and the subsequent observe must NOT wipe r2!
    ingest({ seq: 4, cursor: "4", profile_id: "default", conversation_id: "c-bg", kind: "run.started", payload: { run_id: "r2" } }, null);
    ingest({ seq: 5, cursor: "5", profile_id: "default", conversation_id: "c-bg", kind: "run.finished", payload: { run_id: "r2", status: "completed", notice: "reply" } }, null);
    store.conversations.value = [{ ...bgConv, background: false, last_run: { id: "r2", status: "completed" } }];
    observe("default", store.conversations.value);
    expect(attention("default", "c-bg")).toBe("unread");
    expect(profileAttention("default")).toBe(1);

    // 3. Moving to Background clears existing attention; moving back out via observe does NOT resurrect it.
    setBackgroundLocal("default", "c-bg", true);
    store.conversations.value = [{ ...bgConv, background: true, last_run: { id: "r2", status: "completed" } }];
    observe("default", store.conversations.value);
    expect(attention("default", "c-bg")).toBeNull();
    store.conversations.value = [{ ...bgConv, background: false, last_run: { id: "r2", status: "completed" } }];
    observe("default", store.conversations.value);
    expect(attention("default", "c-bg")).toBeNull();
  });

  it("renders Background collapsed initially, remembers expansion, shows muted active count only when >0, and refreshes at 24h boundary while idle", async () => {
    vi.useFakeTimers();
    const start = Date.parse("2026-12-21T12:00:00Z");
    vi.setSystemTime(start);

    const store = profileStore("default");
    const expiresIn5s = new Date(start - BACKGROUND_WINDOW_MS + 5000).toISOString();
    store.conversations.value = [
      conv({ id: "c-bg-a", name: "Worker A", active: true, background: true, background_since: new Date(start).toISOString(), last_activity_at: new Date(start).toISOString() }),
      conv({ id: "c-bg-b", name: "Worker B", active: false, background: true, background_since: expiresIn5s, last_activity_at: new Date(start - 48 * 3600_000).toISOString() }),
    ];

    render(<ConversationList store={store} />, host);
    await Promise.resolve();

    const bgGroup = () => host.querySelector('[role="group"][aria-label="Background"]') as HTMLElement | null;
    const header = () => bgGroup()?.querySelector("button.sect.fold") as HTMLButtonElement | null;
    expect(header()?.getAttribute("aria-expanded")).toBe("false");
    expect(header()?.textContent).toContain("1 active");
    expect(host.textContent).not.toContain("Worker A");

    header()!.click();
    await Promise.resolve();
    expect(header()?.getAttribute("aria-expanded")).toBe("true");
    expect(prefs.value.backgroundOpen).toBe(true);
    expect(JSON.parse(localStorage.getItem("stead.prefs.v1")!).backgroundOpen).toBe(true);
    expect(bgGroup()?.textContent).toContain("Worker A");
    expect(bgGroup()?.textContent).toContain("Worker B");

    // Advance clock past 24h from background_since while idle: Worker B moves to Earlier automatically!
    vi.advanceTimersByTime(6000);
    await Promise.resolve();
    const earlier = host.querySelector('[role="group"][aria-label="Earlier"]') as HTMLElement | null;
    expect(earlier?.textContent).toContain("Worker B");
    expect(bgGroup()?.textContent).not.toContain("Worker B");

    // When active count drops to 0, "N active" is omitted.
    store.conversations.value = [
      conv({ id: "c-bg-a", name: "Worker A", active: false, background: true, background_since: new Date(start).toISOString(), last_activity_at: new Date(start).toISOString() }),
    ];
    await Promise.resolve();
    expect(header()?.textContent).not.toContain("active");

    // When empty, group is hidden.
    store.conversations.value = [];
    await Promise.resolve();
    expect(bgGroup()).toBeNull();

    setPref("backgroundOpen", true);
    expect(JSON.parse(localStorage.getItem("stead.prefs.v1")!).backgroundOpen).toBe(true);
  });

  it("discards superseded in-flight Background list when same active run finishes after unmute, and preserves reply on late setBackgroundLocal(false)", async () => {
    const store = profileStore("default");
    const clearedAt = "2026-12-21T11:00:00Z";
    const finishedAt = "2026-12-21T12:00:00Z";
    const bgRunning = conv({ id: "c-same", name: "Same run", active: true, background: true, last_run: { id: "r1", status: "running" } });
    const fgCompleted = conv({ id: "c-same", name: "Same run", active: false, background: false, background_cleared_at: clearedAt, last_run: { id: "r1", status: "completed", finished_at: finishedAt } });
    store.conversations.value = [bgRunning];
    observe("default", store.conversations.value);

    // Mock bridge.Conversations so the first call returns a stale Background list while a second returns fresh foreground state.
    let resolveFirst!: (v: unknown) => void;
    let calls = 0;
    (window as unknown as { go?: { main?: { App?: Record<string, unknown> } } }).go = {
      main: {
        App: {
          Conversations: () => {
            calls++;
            if (calls === 1) {
              return new Promise((r) => {
                resolveFirst = r;
              });
            }
            return Promise.resolve({ generation: 0, profile_id: "default", data: { conversations: [fgCompleted] } });
          },
        },
      },
    };

    const p1 = refreshList(store);
    // Live foreground finish of the SAME run r1 arrives while p1 is still in flight.
    ingest({ seq: 10, cursor: "10", profile_id: "default", conversation_id: "c-same", kind: "run.finished", at: finishedAt, payload: { run_id: "r1", status: "completed", notice: "reply" } }, null);
    invalidateList(store);
    // Late local unmute acknowledgement must not erase the reply.
    setBackgroundLocal("default", "c-same", false);
    resolveFirst({ generation: 0, profile_id: "default", data: { conversations: [bgRunning] } });
    await p1;
    // Wait for the queued fresh pass to settle.
    await refreshList(store);

    expect(calls).toBeGreaterThanOrEqual(2);
    expect(attention("default", "c-same")).toBe("unread");
  });

  it("handles offline reconnects in both directions and never lets persisted state override an authoritative Background list", () => {
    const store = profileStore("default");
    const t1 = "2026-12-21T10:00:00Z";
    const t2 = "2026-12-21T11:00:00Z";
    const clearedAt = "2026-12-21T11:30:00Z";
    const t3 = "2026-12-21T12:00:00Z";

    // Direction 1: foreground -> offline mute + r2 fails + unmute -> reconnect must not resurrect r2.
    store.conversations.value = [conv({ id: "c-off1", name: "Offline 1", last_run: { id: "r1", status: "completed", finished_at: t1 } })];
    observe("default", store.conversations.value);
    store.conversations.value = [conv({ id: "c-off1", name: "Offline 1", background: false, background_cleared_at: clearedAt, last_run: { id: "r2", status: "failed", finished_at: t2 } })];
    observe("default", store.conversations.value);
    expect(attention("default", "c-off1")).toBeNull();
    // Subsequent foreground failure after cutoff raises failed.
    store.conversations.value = [conv({ id: "c-off1", name: "Offline 1", background: false, background_cleared_at: clearedAt, last_run: { id: "r3", status: "failed", finished_at: t3 } })];
    observe("default", store.conversations.value);
    expect(attention("default", "c-off1")).toBe("failed");

    // Direction 2: Background r1 -> offline unmute at 11:30 + r2 fails at 12:00 -> direct reconnect raises failed.
    store.conversations.value = [conv({ id: "c-off2", name: "Offline 2", background: true, last_run: { id: "r1", status: "completed", finished_at: t1 } })];
    observe("default", store.conversations.value);
    store.conversations.value = [conv({ id: "c-off2", name: "Offline 2", background: false, background_cleared_at: clearedAt, last_run: { id: "r2", status: "failed", finished_at: t3 } })];
    observe("default", store.conversations.value);
    expect(attention("default", "c-off2")).toBe("failed");

    // Authoritative Background list after reload clears a persisted foreground failed-job mark.
    store.conversations.value = [conv({ id: "c-off3", name: "Offline 3" })];
    observe("default", store.conversations.value);
    ingest({ seq: 20, cursor: "20", profile_id: "default", conversation_id: "c-off3", kind: "job.occurred", payload: { job_id: "j1", occurrence_id: "o1", status: "failed" } }, null);
    expect(attention("default", "c-off3")).toBe("failed");
    // Simulate reload via JSON roundtrip, then observe authoritative Background list.
    attentionState.value = JSON.parse(JSON.stringify(attentionState.value));
    store.conversations.value = [conv({ id: "c-off3", name: "Offline 3", background: true })];
    observe("default", store.conversations.value);
    expect(attention("default", "c-off3")).toBeNull();

    // Post-unmute failed job (with event.at > background_cleared_at) survives first fresh opt-out list (even with no last_run).
    store.conversations.value = [conv({ id: "c-job", name: "Job chat", background: true })];
    observe("default", store.conversations.value);
    setBackgroundLocal("default", "c-job", false);
    ingest({ seq: 21, cursor: "21", profile_id: "default", conversation_id: "c-job", kind: "job.occurred", at: t3, payload: { job_id: "j2", occurrence_id: "o2", status: "failed" } }, null);
    expect(attention("default", "c-job")).toBe("failed");
    observe("default", [conv({ id: "c-job", name: "Job chat", background: false, background_cleared_at: clearedAt })]);
    expect(attention("default", "c-job")).toBe("failed");

    // Post-unmute reply followed immediately by a new running run survives first fresh opt-out list.
    store.conversations.value = [conv({ id: "c-rep", name: "Reply chat", background: true })];
    observe("default", store.conversations.value);
    setBackgroundLocal("default", "c-rep", false);
    ingest({ seq: 22, cursor: "22", profile_id: "default", conversation_id: "c-rep", kind: "run.finished", at: t3, payload: { run_id: "r-post", status: "completed", notice: "reply" } }, null);
    ingest({ seq: 23, cursor: "23", profile_id: "default", conversation_id: "c-rep", kind: "run.started", at: t3, payload: { run_id: "r-next" } }, null);
    observe("default", [conv({ id: "c-rep", name: "Reply chat", active: true, background: false, background_cleared_at: clearedAt, last_run: { id: "r-next", status: "running" } })]);
    expect(attention("default", "c-rep")).toBe("unread");

    // Old pre-cutoff mark across offline mute/unmute is dropped.
    store.conversations.value = [conv({ id: "c-oldmark", name: "Old mark" })];
    observe("default", store.conversations.value);
    ingest({ seq: 24, cursor: "24", profile_id: "default", conversation_id: "c-oldmark", kind: "job.occurred", at: t1, payload: { job_id: "j-old", occurrence_id: "o-old", status: "failed" } }, null);
    expect(attention("default", "c-oldmark")).toBe("failed");
    observe("default", [conv({ id: "c-oldmark", name: "Old mark", background: false, background_cleared_at: clearedAt })]);
    expect(attention("default", "c-oldmark")).toBeNull();
  });

  it("re-evaluates Today and Earlier across midnight on new list without visibility changes or Background rows", async () => {
    vi.useFakeTimers();
    const monday = new Date(2026, 11, 21, 23, 50, 0).getTime();
    vi.setSystemTime(monday);

    const store = profileStore("default");
    const monConv = conv({ id: "c-mon", name: "Monday chat", last_activity_at: new Date(monday - 60_000).toISOString() });
    store.conversations.value = [monConv];
    render(<ConversationList store={store} />, host);
    await Promise.resolve();
    expect(host.querySelector('[role="group"][aria-label="Today"]')?.textContent).toContain("Monday chat");

    // Advance past midnight into Tuesday without visibilitychange or Background rows.
    const tuesday = new Date(2026, 11, 22, 0, 10, 0).getTime();
    vi.setSystemTime(tuesday);
    const tueConv = conv({ id: "c-tue", name: "Tuesday chat", last_activity_at: new Date(tuesday - 60_000).toISOString() });
    store.conversations.value = [tueConv, monConv];
    await Promise.resolve();
    expect(host.querySelector('[role="group"][aria-label="Today"]')?.textContent).toContain("Tuesday chat");
    expect(host.querySelector('[role="group"][aria-label="Earlier"]')?.textContent).toContain("Monday chat");
  });
});
