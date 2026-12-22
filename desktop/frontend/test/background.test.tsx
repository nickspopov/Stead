import { render } from "preact";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Conversation } from "../src/bridge/types";
import { BACKGROUND_WINDOW_MS, ConversationList, groupConversations, inBackgroundSection } from "../src/shell/sidebar";
import { info, invalidateList, listKey, listsLoaded, refreshList } from "../src/shell/data";
import { attention } from "../src/state/attention";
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

  it("keeps a Background conversation there past 24h while its subagents or shells run", () => {
    const now = Date.parse("2026-12-21T12:00:00Z");
    const at = new Date(now - 25 * 60 * 60 * 1000).toISOString();
    const c = conv({ id: "c-bg-shell", name: "Left a shell", background: true, background_since: at, last_activity_at: at });
    expect(groupConversations("default", [c], null, now, new Set([c.id])).map((g) => g.label)).toEqual(["Background"]);
    expect(groupConversations("default", [c], null, now).map((g) => g.label)).toEqual(["Earlier"]);
  });

  it("lets Background take precedence over Pin while background=true and restores Pin on move out", () => {
    const fixedNow = Date.parse("2026-12-21T12:00:00Z");
    const c = conv({ id: "c-pin-bg", name: "Pinned worker", pinned: 1, background: true, background_since: new Date(fixedNow).toISOString(), active: true, last_activity_at: new Date(fixedNow).toISOString() });

    const groupsBg = groupConversations("default", [c], null, fixedNow);
    expect(groupsBg.map((g) => g.label)).toEqual(["Background"]);
    expect(groupsBg[0].rows.map((r) => r.id)).toEqual(["c-pin-bg"]);

    // Move out of Background -> returns to Pinned automatically.
    const groupsOut = groupConversations("default", [{ ...c, background: false, background_since: undefined }], null, fixedNow);
    expect(groupsOut.map((g) => g.label)).toEqual(["Pinned"]);
    expect(groupsOut[0].rows.map((r) => r.id)).toEqual(["c-pin-bg"]);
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

  it("discards a list read that a later run event superseded", async () => {
    const store = profileStore("default");
    const bgRunning = conv({ id: "c-same", name: "Same run", active: true, background: true, last_run: { id: "r1", status: "running" } });
    const fgCompleted = conv({ id: "c-same", name: "Same run", active: false, background: false, attention: { reply: { message_id: 4, action_seq: 0 } }, last_run: { id: "r1", status: "completed" } });
    store.conversations.value = [bgRunning];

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
    invalidateList(store);
    resolveFirst({ generation: 0, profile_id: "default", data: { conversations: [bgRunning] } });
    await p1;
    // Wait for the queued fresh pass to settle.
    await refreshList(store);

    expect(calls).toBeGreaterThanOrEqual(2);
    expect(attention("default", "c-same")).toBe("unread");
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
