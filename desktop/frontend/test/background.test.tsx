import { render } from "preact";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Conversation } from "../src/bridge/types";
import { BACKGROUND_WINDOW_MS, ConversationList, groupConversations, inBackgroundSection } from "../src/shell/sidebar";
import { info, listKey, listsLoaded } from "../src/shell/data";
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

  it("preserves genuine post-unmute reply and failed job across stale Background list and late setBackgroundLocal(false)", () => {
    const store = profileStore("default");
    const bgConv = conv({ id: "c-race", name: "Race worker", background: true, last_run: { id: "r1", status: "failed" } });
    store.conversations.value = [bgConv];
    observe("default", store.conversations.value);

    // Foreground reply arrives via SSE after unmute.
    ingest({ seq: 10, cursor: "10", profile_id: "default", conversation_id: "c-race", kind: "run.started", payload: { run_id: "r2" } }, null);
    ingest({ seq: 11, cursor: "11", profile_id: "default", conversation_id: "c-race", kind: "run.finished", payload: { run_id: "r2", status: "completed", notice: "reply" } }, null);

    // Stale in-flight list (still showing Background + r1) and late local unmute receipt arrive before current list.
    observe("default", [bgConv]);
    setBackgroundLocal("default", "c-race", false);
    store.conversations.value = [{ ...bgConv, background: false, last_run: { id: "r2", status: "completed" } }];
    observe("default", store.conversations.value);
    expect(attention("default", "c-race")).toBe("unread");

    // Same ordering for a post-unmute failed job.
    setBackgroundLocal("default", "c-race", true);
    observe("default", [bgConv]);
    ingest({ seq: 12, cursor: "12", profile_id: "default", conversation_id: "c-race", kind: "job.occurred", payload: { job_id: "j1", occurrence_id: "o1", status: "failed" } }, null);
    observe("default", [bgConv]);
    setBackgroundLocal("default", "c-race", false);
    observe("default", [{ ...bgConv, background: false }]);
    expect(attention("default", "c-race")).toBe("failed");
  });

  it("uses background_cleared_at to prevent offline Background failure resurrection while allowing later foreground failures", () => {
    const store = profileStore("default");
    const t1 = "2026-12-21T10:00:00Z";
    const t2 = "2026-12-21T11:00:00Z";
    const clearedAt = "2026-12-21T11:30:00Z";
    const t3 = "2026-12-21T12:00:00Z";

    // Client saw foreground r1, then closed while another client muted, r2 failed, and unmuted.
    store.conversations.value = [conv({ id: "c-off", name: "Offline", last_run: { id: "r1", status: "completed", finished_at: t1 } })];
    observe("default", store.conversations.value);
    expect(attention("default", "c-off")).toBeNull();

    // Client reopens after opt-out: r2 finished before background_cleared_at -> must not resurrect.
    store.conversations.value = [conv({ id: "c-off", name: "Offline", background: false, background_cleared_at: clearedAt, last_run: { id: "r2", status: "failed", finished_at: t2 } })];
    observe("default", store.conversations.value);
    expect(attention("default", "c-off")).toBeNull();

    // Later genuine foreground failure after background_cleared_at raises failed normally.
    store.conversations.value = [conv({ id: "c-off", name: "Offline", background: false, background_cleared_at: clearedAt, last_run: { id: "r3", status: "failed", finished_at: t3 } })];
    observe("default", store.conversations.value);
    expect(attention("default", "c-off")).toBe("failed");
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
