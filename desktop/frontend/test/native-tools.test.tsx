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
import { toolsOf } from "../src/picker/tools";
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
  set.mockImplementation(async (_p, rid: string, _c, tools: string[]) => ((stored = tools), receipt(rid)));
  builtins.mockImplementation(async () => offered("Artifact", "Bash", "Read", "WebSearch"));
  accounts.mockImplementation(async () => offered("claude.ai Gmail", { name: "claude.ai Slack", sign_in: true }, { name: "claude.ai Down", unavailable: true }));
  window.runtime = { EventsOn: (_name, fn) => (handlers.push(fn), () => handlers.splice(handlers.indexOf(fn), 1)) };
  window.go = { main: { App: { Snapshot: snapshot, SetNativeTools: set, NativeTools: builtins, NativeConnectors: accounts } } };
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
  await click(chip());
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
  expect(set.mock.calls[0][3]).toEqual([]);
});

test("a look that failed says so and is repeated", async () => {
  accounts.mockImplementationOnce(() => Promise.reject(failure("internal", "no answer in 1m0s", true)));
  await show();
  await click(chip());
  const failed = root.querySelector<HTMLButtonElement>(".native-failed")!;
  expect(failed.textContent).toContain("Connectors not read: no answer in 1m0s");
  await click(failed);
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
  expect(set.mock.calls[1][3]).toEqual(["Artifact", "WebSearch"]);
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
  answer.resolve(receipt("x"));
  await flush();
  during.resolve(list(["Read"]));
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
  set.mockImplementationOnce(async (_p, _rid, _c, tools: string[]) => ((stored = tools), Promise.reject(lost)));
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
  await click(row("Artifact"));
  expect(set.mock.calls[0][3]).toEqual(["Read", "Artifact"]);
  await act(() => void (connection.value = "reconnecting" as typeof connection.value));
  expect(root.querySelector(".native-note")!.textContent).toContain("paused");
  await click(row("WebSearch"));
  expect(set).toHaveBeenCalledTimes(1);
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
