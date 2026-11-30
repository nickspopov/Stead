// W7: host resources block (spec §6.3). Done checks: polling stops when hidden
// and while disconnected, elevated after 3 samples and clears after 3, the
// popover groups and footnote, row clicks navigate, the state table.
import { h, render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import type { HostProcess, HostResources as Sample, Info } from "../src/bridge/types";
import { panelStack } from "../src/panel/state";
import { HostResources } from "../src/resources";
import { adopt, generation } from "../src/bridge/events";
import { calm, elevation, groups, history, nextElevation, resetResources, startPolling, view, type Elevation, type Links } from "../src/resources/state";
import { info } from "../src/shell/data";
import { activeProfileId, connection, profileStore } from "../src/state/profile";

const MB = 2 ** 20;
const at = (t: number) => new Date(t).toISOString();
const proc = (p: Partial<HostProcess> & Pick<HostProcess, "pid" | "role" | "name">): HostProcess => ({ ppid: 1, cpu_percent: 1, rss_bytes: 10 * MB, started_at: at(0), ...p });
const sample = (cpu: number | null, rss = 600 * MB, t = Date.now(), rows: HostProcess[] = []): Sample => ({
  sampled_at: at(t),
  status: "ok",
  cpu_percent: cpu,
  rss_bytes: rss,
  processes: rows.length || 9,
  kernels: rows.filter((r) => r.role === "kernel").length,
  rows,
});

let visibility: DocumentVisibilityState = "visible";
let root: HTMLElement;

beforeEach(() => {
  visibility = "visible";
  Object.defineProperty(document, "visibilityState", { configurable: true, get: () => visibility });
  connection.value = "connected";
  info.value = { capabilities: ["host.resources"] } as unknown as Info;
  resetResources();
  root = document.createElement("div");
  document.body.appendChild(root);
});

afterEach(() => {
  act(() => render(null, root)); // flushes the block's effect cleanup, which stops its poller
  root.remove();
  vi.useRealTimers();
});

const flush = () => act(async () => {
  for (let i = 0; i < 5; i++) await Promise.resolve();
});

test("polls every 5 s only while visible and connected, and samples at once on becoming visible", async () => {
  vi.useFakeTimers();
  const fetch = vi.fn(async () => sample(10));
  const stop = startPolling(fetch);
  expect(fetch).toHaveBeenCalledTimes(1);
  await vi.advanceTimersByTimeAsync(10_000);
  expect(fetch).toHaveBeenCalledTimes(3);
  visibility = "hidden";
  document.dispatchEvent(new Event("visibilitychange"));
  await vi.advanceTimersByTimeAsync(30_000);
  expect(fetch).toHaveBeenCalledTimes(3);
  visibility = "visible";
  document.dispatchEvent(new Event("visibilitychange"));
  expect(fetch).toHaveBeenCalledTimes(4);
  connection.value = "reconnecting";
  await vi.advanceTimersByTimeAsync(30_000);
  expect(fetch).toHaveBeenCalledTimes(4);
  connection.value = "connected";
  expect(fetch).toHaveBeenCalledTimes(5);
  stop();
  await vi.advanceTimersByTimeAsync(30_000);
  expect(fetch).toHaveBeenCalledTimes(5);
});

test("no polling without the host.resources capability", async () => {
  vi.useFakeTimers();
  info.value = { capabilities: [] } as unknown as Info;
  const fetch = vi.fn(async () => sample(10));
  const stop = startPolling(fetch);
  await vi.advanceTimersByTimeAsync(20_000);
  expect(fetch).not.toHaveBeenCalled();
  stop();
});

test("CPU is elevated after 3 samples at 200% and clears after 3 below; memory at once", () => {
  const run = (cpus: (number | null)[], e: Elevation = calm) => cpus.map((c) => (e = nextElevation(e, sample(c)))).map((x) => x.cpu);
  expect(run([250, 250, 250, 100, 100, 100])).toEqual([false, false, true, true, true, false]);
  expect(run([250, 250, 100, 250, 250, 250])).toEqual([false, false, false, false, false, true]);
  expect(run([250, null, 250, 250])).toEqual([false, false, false, true]);
  let e = nextElevation(calm, sample(10, 2.5 * 2 ** 30));
  expect(e.mem).toBe(true);
  e = nextElevation(nextElevation(e, sample(10)), sample(10));
  expect(e.mem).toBe(true);
  expect(nextElevation(e, sample(10)).mem).toBe(false);
});

test("state table: measuring, ok, elevated, stale, offline, unavailable", () => {
  const t = Date.parse("2026-11-27T14:02:00Z");
  const base = { capable: true, connection: "connected", failed: false, latest: null, history: [] as Sample[], elevation: calm, now: t };
  const one = (s: Sample) => ({ ...base, latest: s, history: [s] });
  expect(view(base)).toMatchObject({ phase: "measuring", cpu: "—", foot: "Measuring…" });
  expect(view(one(sample(null, 612 * MB, t)))).toMatchObject({ phase: "measuring", cpu: "—", mem: "612 MB", foot: "Measuring…", spark: [] });
  expect(view(one(sample(38.4, 612 * MB, t)))).toMatchObject({ phase: "ok", cpu: "38%", mem: "612 MB", foot: "Host · 9 processes", dot: "ok" });
  expect(view({ ...one(sample(240, 12.4 * 2 ** 30, t)), elevation: { ...calm, cpu: true, mem: true } })).toMatchObject({ phase: "elevated", cpu: "240%", mem: "12.4 GB", cpuWarn: true, memWarn: true });
  expect(view(one(sample(38, 612 * MB, t - 18_000)))).toMatchObject({ phase: "stale", dim: true, foot: "Last sampled 18 s ago" });
  const off = view({ ...one(sample(38, 612 * MB, t)), connection: "reconnecting" });
  expect(off).toMatchObject({ phase: "offline", cpu: "—", mem: "—", dot: "warn" });
  expect(off.foot).toMatch(/^Reconnecting… last seen \d\d:\d\d$/);
  expect(view({ ...base, failed: true }).phase).toBe("offline");
  expect(view({ ...base, latest: { ...sample(null), status: "unavailable", reason: "ps exited 1" } })).toMatchObject({ phase: "unavailable", foot: "Host · unavailable", reason: "ps exited 1" });
  expect(view({ ...base, capable: false }).phase).toBe("unavailable");
});

const rows = [
  proc({ pid: 1, role: "daemon", name: "stead", rss_bytes: 90 * MB }),
  proc({ pid: 2, role: "kernel", name: "python3.13", profile_id: "default", conversation_id: "c-a", conversation_title: "UI v2 — design round", rss_bytes: 200 * MB }),
  proc({ pid: 3, role: "kernel", name: "python3.13", profile_id: "default", conversation_id: "c-gone" }),
  proc({ pid: 4, role: "provider", name: "node" }),
  proc({ pid: 5, role: "shell", name: "bash", profile_id: "default", conversation_id: "c-a", conversation_title: "UI v2 — design round", shell_id: "s1", command: "go test", cpu_percent: 2, rss_bytes: 30 * MB }),
  proc({ pid: 6, role: "shell", name: "go", profile_id: "default", conversation_id: "c-a", conversation_title: "UI v2 — design round", shell_id: "s1", command: "go test", cpu_percent: 3, rss_bytes: 12 * MB }),
  proc({ pid: 9, role: "shell", name: "node", profile_id: "default", conversation_id: "c-w", conversation_title: "w-tests", shell_id: "s2", command: "npx vitest", rss_bytes: 50 * MB }),
  proc({ pid: 7, role: "mcp", name: "linear-mcp" }),
  proc({ pid: 8, role: "weird" as HostProcess["role"], name: "git" }),
];

test("groups: Stead's own processes, then agent shells summed per shell under their owner", () => {
  const opened: string[] = [];
  const links: Links = {
    title: (_p, c) => (c === "c-a" ? "UI v2 — design round" : undefined),
    openConversation: (p, c) => opened.push(`conv ${p} ${c}`),
    openShell: (p, c, s) => opened.push(`shell ${p} ${c} ${s}`),
  };
  const g = groups(sample(20, 400 * MB, Date.now(), rows), links);
  expect(g.map((x) => [x.label, !!x.sub])).toEqual([
    ["Stead", false],
    ["Agent work · 2 shells", false],
    ["UI v2 — design round", true],
    ["w-tests", true],
  ]);
  expect(g[0].rows.map((r) => r.label)).toEqual(["stead · daemon", "node · provider bridge", "linear-mcp · MCP", "Kernel · UI v2 — design round", "python3.13 · kernel", "git"]);
  expect(g[0].rows[4].open).toBeUndefined();
  expect(g[2].rows).toMatchObject([{ label: "go test", cpu: 5, rss: 42 * MB }]);
  expect(g[3].rows.map((r) => r.label)).toEqual(["npx vitest"]);
  g[0].rows[3].open!();
  g[2].rows[0].open!();
  expect(opened).toEqual(["conv default c-a", "shell default c-a s1"]);

  // Two owners with one title stay separate, told apart by their id.
  const twins = [proc({ pid: 20, role: "shell", name: "go", profile_id: "default", conversation_id: "c-111111x", conversation_title: "worker", shell_id: "a" }), proc({ pid: 21, role: "shell", name: "go", profile_id: "default", conversation_id: "c-222222y", conversation_title: "worker", shell_id: "b" })];
  expect(groups(sample(1, MB, Date.now(), twins), links).map((x) => x.label)).toEqual(["Agent work · 2 shells", "worker · c-1111", "worker · c-2222"]);
});

test("block renders the sample, opens the popover with footnote, and a row click navigates", async () => {
  const store = profileStore("default");
  activeProfileId.value = "default";
  store.conversations.value = [{ id: "c-a", title: "UI v2 — design round", origin: "local", writable: true, model: { provider: "p", model: "m" }, active: true }];
  window.go = { main: { App: { HostResources: async () => ({ generation: 0, profile_id: "", data: sample(38, 612 * MB, Date.now(), rows) }) } } } as never;
  await act(() => render(h(HostResources, {}), root));
  await flush();
  const block = root.querySelector<HTMLButtonElement>("button.res")!;
  expect(block.dataset.phase).toBe("ok");
  expect(block.textContent).toContain("38%");
  expect(block.textContent).toContain("612 MB");
  expect(block.textContent).toContain("Host · 9 processes");
  await act(() => block.click());
  const pop = document.querySelector(".hostpop")!;
  expect(Array.from(pop.querySelectorAll(".pg")).map((e) => e.textContent)).toEqual(["Stead", "Agent work · 2 shells", "UI v2 — design round", "w-tests"]);
  expect(pop.textContent).toContain("CPU 100% = one core");
  expect(pop.textContent).toContain("The app window (WebKit) is not measured.");
  const kernel = Array.from(pop.querySelectorAll<HTMLButtonElement>("button.ptab")).find((b) => b.textContent?.startsWith("Kernel · UI v2"))!;
  store.selected.value = null;
  await act(() => kernel.click());
  expect(store.selected.value).toBe("c-a");
  expect(document.querySelector(".hostpop")).toBeNull();
  await act(() => block.click());
  const shell = Array.from(document.querySelectorAll<HTMLButtonElement>(".hostpop button.ptab")).find((b) => b.textContent?.startsWith("go test"))!;
  await act(() => shell.click());
  expect(panelStack.value).toEqual([{ kind: "shell", conversationId: "c-a", shellId: "s1" }]);
});

test("one request at a time: a slow sample is never overtaken, none is recorded after stop, a new attach starts a new history", async () => {
  vi.useFakeTimers();
  const pending: ((s: Sample) => void)[] = [];
  const fetch = vi.fn(() => new Promise<Sample>((ok) => pending.push(ok)));
  const stop = startPolling(fetch);
  visibility = "hidden";
  document.dispatchEvent(new Event("visibilitychange"));
  visibility = "visible";
  document.dispatchEvent(new Event("visibilitychange"));
  await vi.advanceTimersByTimeAsync(10_000);
  expect(fetch).toHaveBeenCalledTimes(1); // still in flight: no overlapping request
  pending[0](sample(300, 600 * MB, 1000));
  await flush();
  await vi.advanceTimersByTimeAsync(5_000);
  pending[1](sample(300, 600 * MB, 6000));
  await flush();
  expect(history.value.map((s) => s.sampled_at)).toEqual([at(1000), at(6000)]);

  adopt(generation.value + 1);
  await flush();
  expect(history.value).toEqual([]);
  expect(elevation.value).toEqual(calm);

  await vi.advanceTimersByTimeAsync(5_000);
  stop();
  pending.at(-1)!(sample(10, 600 * MB, 20_000));
  await flush();
  expect(history.value).toEqual([]);
});
