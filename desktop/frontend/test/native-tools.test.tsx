// The claude CLI's own tools: only the newest read is shown, one change at a
// time, an unknown outcome is never shown as done and repeats one request; the
// menu keeps its rows in place while the connectors arrive.
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { adopt } from "../src/bridge/events";
import type { Conversation, Envelope, Info, ModelSelection, NativeTool } from "../src/bridge/types";
import { NativeTools, StartTools } from "../src/picker/native-tools";
import { answerMs } from "../src/picker/state";
import { lookForConnectors, lookMs, offersOf, toolsOf } from "../src/picker/tools";
import { home, connection, profileStore } from "../src/state/profile";
import { info } from "../src/shell/data";

const cli: ModelSelection = { provider: "claude-cli", model: "opus" };
let generation = 100;
const reply = (data: unknown) => ({ generation, profile_id: "default", data });
const snapshot = vi.fn();
const set = vi.fn();
const builtins = vi.fn();
const accounts = vi.fn();
const handlers: ((e: Envelope) => void)[] = [];
let root: HTMLElement;
/** The list the daemon has. */
let stored: string[];
const apply = (tool: string, on: boolean) => (stored = on ? [...stored.filter((n) => n !== tool), tool] : stored.filter((n) => n !== tool));

const conversation = (over: Partial<Conversation> = {}): Conversation => ({ id: "c1", title: "c1", origin: "local", writable: true, model: cli, active: false, ...over });
const store = () => profileStore("default");
const offered = (...tools: (string | NativeTool)[]) => reply({ tools: tools.map((t) => (typeof t === "string" ? { name: t } : t)) });
const list = (tools: string[]) => reply({ conversation: conversation({ native_tools: tools }), rows: [], runs: [] });
const receipt = (rid: string, over = {}) => reply({ request_id: rid, command_id: "c", type: "native_tools.set", conversation_id: "c1", status: "settled", ...over });
/** The bridge passes an error as JSON. */
const failure = (code: string, message: string, retryable: boolean) => JSON.stringify({ code, message, retryable });
const lost = failure("unavailable", "Connection lost.", true);
function later<T>() {
  let resolve!: (v: T) => void;
  let reject!: (e: unknown) => void;
  const promise = new Promise<T>((a, b) => ((resolve = a), (reject = b)));
  return { promise, resolve, reject };
}

beforeEach(() => {
  adopt(++generation);
  handlers.length = 0;
  stored = [];
  for (const f of [snapshot, set, builtins, accounts]) f.mockReset();
  snapshot.mockImplementation(async () => list(stored));
  set.mockImplementation(async (_p, rid: string, _c, tool: string, on: boolean) => (apply(tool, on), receipt(rid)));
  builtins.mockImplementation(async () => offered("Artifact", "Bash", "Read", "WebSearch"));
  accounts.mockImplementation(async () => offered("claude.ai Gmail", { name: "claude.ai Slack", sign_in: true }, { name: "claude.ai Down", unavailable: true }));
  window.runtime = { EventsOn: (_name, fn) => (handlers.push(fn), () => handlers.splice(handlers.indexOf(fn), 1)) };
  window.go = { main: { App: { Snapshot: snapshot, SetNativeTool: set, NativeTools: builtins, NativeConnectors: accounts } } };
  info.value = { capabilities: ["native_tools.set"] } as unknown as Info;
  home.value = { home: "/tmp/home", generation } as typeof home.value;
  connection.value = "connected";
  root = document.body.appendChild(document.createElement("div"));
});
afterEach(() => {
  render(null, root);
  root.remove();
  vi.useRealTimers();
});

const flush = () => act(async () => {
  for (let i = 0; i < 6; i++) await new Promise((r) => setTimeout(r, 0));
});
async function show(over: Partial<Conversation> = {}) {
  await act(() => render(<div class="composer"><textarea /><NativeTools store={store()} conversation={conversation(over)} /></div>, root));
  await flush();
}
const chip = () => root.querySelector<HTMLButtonElement>(".chip-native")!;
const pop = () => root.querySelector<HTMLElement>(".native-pop");
const row = (name: string) => root.querySelector<HTMLButtonElement>(`[data-tool="${name}"]`)!;
const rows = () => [...root.querySelectorAll<HTMLElement>(".native-list button, .native-wait")].map((r) => r.dataset.tool ?? r.textContent!.trim());
const checked = () => [...root.querySelectorAll<HTMLElement>("[data-tool][aria-checked=true]")].map((r) => r.dataset.tool);
const click = async (el: HTMLElement) => {
  await act(() => el.click());
  await flush();
};
const button = (text: string) => [...root.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === text)!;
const event = (kind: string, payload: unknown = {}, id = "c1") =>
  act(() => handlers.forEach((h) => h({ generation, profile_id: "default", event: { seq: 1, cursor: "1", profile_id: "default", conversation_id: id, kind, payload } } as Envelope)));
const key = (k: string, init: KeyboardEventInit = {}) => act(() => void document.activeElement!.dispatchEvent(new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true, ...init })));

test("the chip is there only on the claude CLI and only when the daemon has the command", async () => {
  stored = ["WebSearch"];
  await show({ model: { provider: "anthropic", model: "opus" }, native_tools: undefined });
  expect(chip()).toBeNull();
  expect(snapshot).not.toHaveBeenCalled();
  await show();
  expect(chip().textContent).toBe("Tools · 1");
  // To an API model and back: hidden, not forgotten.
  await show({ model: { provider: "anthropic", model: "opus" } });
  expect(chip()).toBeNull();
  await show();
  expect(chip().textContent).toBe("Tools · 1");
  expect(set).not.toHaveBeenCalled();
  info.value = { capabilities: [] } as unknown as Info;
  await show();
  expect(chip()).toBeNull();
});

test("tools show at once; connectors come later below them, and nothing moves", async () => {
  const slow = later<unknown>();
  const tools = later<unknown>();
  accounts.mockImplementationOnce(() => slow.promise);
  builtins.mockImplementationOnce(() => tools.promise);
  stored = ["claude.ai Slack"];
  await show();
  await click(chip());
  expect(rows()).toEqual(["Artifact", "WebSearch", "Looking for other tools…", "claude.ai Slack", "Looking for connectors…"]);
  const height = pop()!.style.height;
  tools.resolve(offered("Artifact", "Bash", "Read"));
  await flush();
  expect(rows()).toEqual(["Artifact", "WebSearch", "2 more", "claude.ai Slack", "Looking for connectors…"]);
  expect(row("WebSearch").textContent).toContain("Not offered now");
  slow.resolve(offered("claude.ai Down", { name: "claude.ai Slack", sign_in: true }, "claude.ai Gmail"));
  await flush();
  expect(rows()).toEqual(["Artifact", "WebSearch", "2 more", "claude.ai Slack", "claude.ai Down", "claude.ai Gmail"]);
  expect(height).not.toBe("");
  expect(pop()!.style.height).toBe(height);
  // The next opening shows them at once and looks again.
  await click(chip());
  const again = later<unknown>();
  accounts.mockImplementationOnce(() => again.promise);
  await click(chip());
  expect(rows()).toEqual(["Artifact", "WebSearch", "2 more", "claude.ai Slack", "claude.ai Down", "claude.ai Gmail", "Looking for changes…"]);
  expect(root.querySelector("[role=status]")!.textContent).toBe("Looking for connectors");
  again.resolve(offered("claude.ai Down", "claude.ai Slack", "claude.ai Gmail"));
  await flush();
  expect(root.querySelector("[role=status]")!.textContent).toBe("3 connectors found");
  expect(row("claude.ai Slack").textContent).toBe("Slack");
  expect(accounts).toHaveBeenCalledTimes(2);
  expect(builtins).toHaveBeenCalledTimes(1);
});

test("a sign-in is asked for only where it is missing; the real name stands only beside the CLI's own tools", async () => {
  await show();
  await click(chip());
  expect(row("claude.ai Slack").textContent).toBe("SlackSign in on claude.ai");
  expect(row("claude.ai Down").textContent).toBe("DownNot available now");
  expect(row("claude.ai Gmail").textContent).toBe("Gmail");
  expect(row("Artifact").textContent).toBe("Artifacts and Claude DesignArtifact");
  expect(row("claude.ai Slack").getAttribute("aria-disabled")).toBe("true");
  await click(row("claude.ai Slack"));
  await click(row("claude.ai Down"));
  expect(set).not.toHaveBeenCalled();
  // One that is on can still be turned off.
  stored = ["claude.ai Slack"];
  await event("snapshot.invalidate", { sections: ["model"] });
  await flush();
  await click(row("claude.ai Slack"));
  expect(set.mock.calls[0].slice(2)).toEqual(["c1", "claude.ai Slack", false]);
});

test("a look that failed says so and is repeated", async () => {
  accounts.mockImplementationOnce(() => Promise.reject(failure("internal", "no answer in 1m0s", true)));
  await show();
  await click(chip());
  const failed = root.querySelector<HTMLButtonElement>(".native-failed")!;
  expect(failed.textContent).toContain("Connectors not read: no answer in 1m0s");
  // The row goes away while it looks; the keyboard stays in the menu.
  failed.focus();
  await click(failed);
  expect(document.activeElement).toBe(pop());
  await key("ArrowDown");
  expect((document.activeElement as HTMLElement).dataset.tool).toBe("Artifact");
  expect(root.querySelector(".native-failed")).toBeNull();
  expect(row("claude.ai Gmail")).not.toBeNull();
});

test("a tool shows as on only once it is read, and others wait for it", async () => {
  const answer = later<unknown>();
  set.mockImplementationOnce(() => answer.promise);
  await show({ active: true });
  await click(chip());
  expect(root.querySelector(".native-f")!.textContent).toBe("Applies from the next run; this one keeps its tools");
  await click(row("Artifact"));
  expect(row("Artifact").getAttribute("aria-busy")).toBe("true");
  expect(row("WebSearch").getAttribute("aria-disabled")).toBe("true");
  expect(checked()).toEqual([]);
  await click(row("WebSearch"));
  expect(set).toHaveBeenCalledTimes(1);
  stored = ["Artifact"];
  answer.resolve(receipt(set.mock.calls[0][1]));
  await flush();
  expect(checked()).toEqual(["Artifact"]);
  expect(pop()).not.toBeNull();
  expect(chip().classList).toContain("pending");
  await click(row("WebSearch"));
  expect(set.mock.calls[1].slice(3)).toEqual(["WebSearch", true]);
  expect(set.mock.calls[1][1]).not.toBe(set.mock.calls[0][1]);
  await event("run.started");
  expect(chip().classList).not.toContain("pending");
});

test("an older read never replaces a newer one, nor what a change left", async () => {
  const old = later<unknown>();
  const during = later<unknown>();
  snapshot.mockImplementationOnce(() => old.promise);
  stored = ["Read"];
  await show();
  await event("snapshot.invalidate", { sections: ["model"] });
  await flush();
  expect(chip().textContent).toBe("Tools · 1");
  old.resolve(list(["Bash", "Write"]));
  await flush();
  expect(chip().textContent).toBe("Tools · 1");
  // A read of another client's event that began before the change ended.
  await click(chip());
  snapshot.mockImplementationOnce(() => during.promise);
  const answer = later<unknown>();
  set.mockImplementationOnce(() => answer.promise);
  await click(row("Artifact"));
  await event("snapshot.invalidate", { sections: ["model"] });
  stored = ["Read", "Artifact"];
  const after = later<unknown>();
  snapshot.mockImplementationOnce(() => after.promise);
  answer.resolve(receipt("x"));
  await flush();
  during.resolve(list(["Bash"]));
  await flush();
  expect(chip().textContent).toBe("Tools · 1");
  expect(toolsOf(store(), "c1").tools.value).toEqual(["Read"]);
  after.resolve(list(stored));
  await flush();
  expect(checked()).toEqual(["Artifact", "Read"]);
  // Another device; other conversations and sections do not matter.
  const reads = snapshot.mock.calls.length;
  await event("snapshot.invalidate", { sections: ["model"] }, "c2");
  await event("snapshot.invalidate", { sections: ["conversations"] });
  expect(snapshot).toHaveBeenCalledTimes(reads);
  stored = [];
  await event("resync");
  await flush();
  expect(checked()).toEqual([]);
  stored = ["WebSearch"];
  await act(() => handlers.forEach((h) => h({ generation, profile_id: "", state: "connected" } as Envelope)));
  await flush();
  expect(checked()).toEqual(["WebSearch"]);
  // An old read that fails says nothing while a newer one is on its way.
  const bad = later<unknown>();
  const good = later<unknown>();
  snapshot.mockImplementationOnce(() => bad.promise).mockImplementationOnce(() => good.promise);
  await event("resync");
  await event("resync");
  bad.reject(lost);
  await flush();
  expect(root.querySelector(".native-note")).toBeNull();
  good.resolve(list([]));
  await flush();
  expect(checked()).toEqual([]);
});

test("an unknown outcome is not shown as done, locks the list and repeats the same request", async () => {
  set.mockImplementationOnce(() => Promise.reject(lost));
  await show();
  await click(chip());
  await click(row("Artifact"));
  expect(checked()).toEqual([]);
  expect(root.querySelector(".native-note [role=alert]")!.textContent).toBe("Not known whether this was done: Artifacts and Claude Design on. Connection lost.");
  await click(row("WebSearch"));
  expect(set).toHaveBeenCalledTimes(1);
  await click(chip());
  expect(chip().classList).toContain("unresolved");
  expect(chip().getAttribute("aria-description")).toContain("Not known");
  await click(chip());
  await click(button("Try again"));
  expect(set.mock.calls[1]).toEqual(set.mock.calls[0]);
  expect(checked()).toEqual(["Artifact"]);
  expect(root.querySelector(".native-note")).toBeNull();

  // Only the answer was lost: the read says so.
  set.mockImplementationOnce(async (_p, _rid, _c, tool: string, on: boolean) => (apply(tool, on), Promise.reject(lost)));
  await click(row("WebSearch"));
  expect(checked()).toEqual(["Artifact", "WebSearch"]);
  expect(root.querySelector(".native-note")).toBeNull();

  // Given up: the next change is a new request.
  set.mockImplementationOnce(() => Promise.reject(lost));
  await click(row("WebSearch"));
  await click(button("Leave it"));
  await click(row("WebSearch"));
  expect(set.mock.calls.at(-1)![1]).not.toBe(set.mock.calls.at(-2)![1]);
  expect(checked()).toEqual(["Artifact"]);
});

test("no answer in time is an unknown outcome; a refusal is shown with its reason and unlocks", async () => {
  await show();
  await click(chip());
  vi.useFakeTimers();
  set.mockImplementationOnce(() => new Promise(() => {}));
  await act(() => row("Artifact").click());
  await act(async () => void (await vi.advanceTimersByTimeAsync(answerMs + 1)));
  vi.useRealTimers();
  await flush();
  expect(toolsOf(store(), "c1").change.value).toMatchObject({ status: "unknown" });
  await click(button("Leave it"));
  set.mockImplementationOnce(() => Promise.reject(failure("invalid_request", "no such tool", false)));
  await click(row("Artifact"));
  expect(root.querySelector("[role=alert]")!.textContent).toBe("Not done: Artifacts and Claude Design on. no such tool");
  await click(row("WebSearch"));
  expect(checked()).toEqual(["WebSearch"]);
  expect(root.querySelector(".native-note")).toBeNull();
  // Seen once the menu closes.
  set.mockImplementationOnce(async (_p, rid: string) => receipt(rid, { status: "rejected", detail: "busy" }));
  await click(row("Artifact"));
  expect(root.querySelector("[role=alert]")!.textContent).toBe("Not done: Artifacts and Claude Design on. busy");
  await click(chip());
  expect(chip().classList).not.toContain("unresolved");
  await click(chip());
  expect(root.querySelector(".native-note")).toBeNull();
});

test("a receipt that stays pending is an unknown outcome", async () => {
  await show();
  await click(chip());
  set.mockImplementation(async (_p, rid: string) => receipt(rid, { status: "pending" }));
  vi.useFakeTimers();
  await act(() => row("Artifact").click());
  await act(async () => void (await vi.advanceTimersByTimeAsync(answerMs + 1)));
  vi.useRealTimers();
  await flush();
  expect(toolsOf(store(), "c1").change.value).toMatchObject({ status: "unknown" });
});

test("a look without an end gives up, so that it can be repeated", async () => {
  vi.useFakeTimers();
  accounts.mockImplementationOnce(() => new Promise(() => {}));
  void lookForConnectors(store());
  void lookForConnectors(store());
  expect(accounts).toHaveBeenCalledTimes(1);
  await vi.advanceTimersByTimeAsync(lookMs + 1);
  expect(offersOf(store()).connectors.error.value).toContain("did not answer");
  await lookForConnectors(store());
  expect(offersOf(store()).connectors.tools.value).toHaveLength(3);
});

test("an answer that breaks off is not a refusal", async () => {
  set.mockImplementationOnce((_p, _rid, _c, tool: string, on: boolean) => (apply(tool, on), Promise.reject(new TypeError("network error"))));
  await show();
  await click(chip());
  await click(row("Artifact"));
  expect(checked()).toEqual(["Artifact"]);
  expect(root.querySelector(".native-note")).toBeNull();
  set.mockImplementationOnce(() => Promise.reject(new TypeError("network error")));
  await click(row("WebSearch"));
  expect(root.querySelector("[role=alert]")!.textContent).toContain("Not known whether this was done: Web search on.");
});

test("Try again keeps what another device has changed meanwhile", async () => {
  stored = ["WebSearch"];
  await show();
  await click(chip());
  set.mockImplementationOnce(() => Promise.reject(lost));
  await click(row("Artifact"));
  stored = ["Read"];
  await event("snapshot.invalidate", { sections: ["model"] });
  await flush();
  await click(button("Try again"));
  expect(document.activeElement).toBe(pop());
  expect(stored).toEqual(["Read", "Artifact"]);
  // Given up, and then done after all: turning another one off leaves it.
  set.mockImplementationOnce(() => Promise.reject(lost));
  await click(row("WebSearch"));
  await click(button("Leave it"));
  apply("WebSearch", true);
  await click(row("Artifact"));
  expect(stored).toEqual(["Read", "WebSearch"]);
});

test("a list that cannot be read cannot be changed, and says so", async () => {
  snapshot.mockImplementation(() => Promise.reject(lost));
  await show({ native_tools: ["Read"] });
  await click(chip());
  expect(root.querySelector("[role=alert]")!.textContent).toContain("could not be read: Connection lost.");
  await click(row("Artifact"));
  expect(set).not.toHaveBeenCalled();
  snapshot.mockImplementation(async () => list(["Read"]));
  await click(button("Retry"));
  expect(checked()).toEqual(["Read"]);
  // Neither settings that the daemon could not read nor another model are an empty list.
  for (const model of [{ provider: "", model: "" }, { provider: "anthropic", model: "opus" }]) {
    snapshot.mockImplementationOnce(async () => reply({ conversation: { ...conversation(), model } }));
    await event("resync");
    await flush();
    expect(checked()).toEqual(["Read"]);
    expect(row("Artifact").getAttribute("aria-disabled")).toBe("true");
    await click(button("Retry"));
  }
  await click(row("Artifact"));
  expect(set.mock.calls[0].slice(3)).toEqual(["Artifact", true]);
  // A refusal does not hide that the list could not be read.
  set.mockImplementationOnce(() => Promise.reject(failure("invalid_request", "no", false)));
  snapshot.mockImplementationOnce(() => Promise.reject(lost));
  await click(row("WebSearch"));
  expect(root.querySelector("[role=alert]")!.textContent).toContain("Not done: Web search on. no");
  expect(root.querySelector("[role=alert]")!.textContent).toContain("could not be read");
  await click(button("Retry"));
  await act(() => void (connection.value = "reconnecting" as typeof connection.value));
  expect(root.querySelector(".native-note")!.textContent).toContain("paused");
  await click(row("WebSearch"));
  expect(set).toHaveBeenCalledTimes(2);
});

test("other tools unfold; one that was turned on stays when they fold, in its place", async () => {
  await show();
  await click(chip());
  await click(root.querySelector<HTMLButtonElement>(".native-more")!);
  expect(rows()).toEqual(["Artifact", "WebSearch", "Fewer", "Bash", "Read", "claude.ai Gmail", "claude.ai Slack", "claude.ai Down"]);
  await click(row("Read"));
  expect(rows().slice(2, 5)).toEqual(["Fewer", "Bash", "Read"]);
  await click(root.querySelector<HTMLButtonElement>(".native-more")!);
  expect(rows().slice(2, 5)).toEqual(["1 more", "Read", "claude.ai Gmail"]);
  await click(row("Read"));
  expect(row("Read").getAttribute("aria-checked")).toBe("false");
});

test("the keyboard walks every row, also those that say why they are off; Escape returns to the draft", async () => {
  await show();
  chip().focus();
  await click(chip());
  const at = () => (document.activeElement as HTMLElement).dataset.tool;
  expect(at()).toBe("Artifact");
  await key("ArrowDown");
  expect(at()).toBe("WebSearch");
  await key("End");
  expect(at()).toBe("claude.ai Down");
  await key("ArrowDown");
  expect(at()).toBe("Artifact");
  await key("Tab", { shiftKey: true });
  expect(at()).toBe("claude.ai Down");
  await key("Home");
  await act(() => (document.activeElement as HTMLElement).click());
  await flush();
  expect(at()).toBe("Artifact");
  expect(checked()).toEqual(["Artifact"]);
  await key("Escape");
  await flush();
  expect(pop()).toBeNull();
  expect(document.activeElement).toBe(root.querySelector("textarea"));
});

test("on the start screen the choice is local", async () => {
  const change = vi.fn();
  const start = (tools: string[], provider = "claude-cli") => act(() => render(<StartTools store={store()} provider={provider} tools={tools} disabled={false} onChange={change} />, root));
  await start(["Read"]);
  await click(chip());
  await click(row("Artifact"));
  expect(change).toHaveBeenCalledWith(["Read", "Artifact"]);
  expect(set).not.toHaveBeenCalled();
  expect(snapshot).not.toHaveBeenCalled();
  await start(["Read"], "anthropic");
  expect(chip()).toBeNull();
});

test("the menu gives up height, never the message field", async () => {
  const { innerWidth, innerHeight } = window;
  let composer = new DOMRect(12, 384, 366, 84);
  const rect = vi.spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (this: Element) {
    return (this.classList.contains("composer") ? composer : new DOMRect(120, 430, 76, 24)) as DOMRect;
  });
  const width = vi.spyOn(HTMLElement.prototype, "offsetWidth", "get").mockReturnValue(374);
  Object.assign(window, { innerWidth: 390, innerHeight: 480 });
  await show();
  await click(chip());
  // Below the window's own buttons (48 px and a margin) and above the composer.
  const box = () => [pop()!.style.top, pop()!.style.height];
  expect(box()).toEqual(["56px", "324px"]);
  // The page scrolls under the open menu; its own list does not move it.
  composer = new DOMRect(12, 116, 366, 84);
  await act(() => void root.querySelector(".native-list")!.dispatchEvent(new Event("scroll")));
  expect(box()).toEqual(["56px", "324px"]);
  await act(() => void root.dispatchEvent(new Event("scroll")));
  expect(box()).toEqual(["204px", "268px"]);
  // Opened on a page that has scrolled already.
  await click(chip());
  await click(chip());
  expect(box()).toEqual(["204px", "268px"]);
  Object.assign(window, { innerWidth, innerHeight });
  rect.mockRestore();
  width.mockRestore();
});
