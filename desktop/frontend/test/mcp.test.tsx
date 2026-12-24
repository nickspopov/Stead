// The switches of the MCP tab: only what was read is shown, one change at a time,
// a repeated change keeps its revision, and one server that does not answer
// holds nothing else.
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { MCPView } from "../src/agent/mcp";
import { adopt } from "../src/bridge/events";
import type { MCPConnection, MCPTarget, MCPTool } from "../src/bridge/capabilities";
import type { Envelope, Info } from "../src/bridge/types";
import { answerMs } from "../src/picker/state";
import { info } from "../src/shell/data";
import { connection, home, profileStore } from "../src/state/profile";

interface FakeServer {
  tools: MCPTool[];
  off?: boolean;
  /** Its answer to a look: an error, or a promise to wait for first. */
  error?: string;
  wait?: Promise<unknown>;
}
let servers: Record<string, FakeServer>;
/** Counts the switches per server; both revisions name it, that of the tools also their names. */
let writes: Record<string, number>;
let generation = 200;
let root: HTMLElement;
const handlers: ((e: Envelope) => void)[] = [];
const connections = vi.fn();
const tools = vi.fn();
const change = vi.fn();

const reply = (data: unknown) => ({ generation, profile_id: "default", data: structuredClone(data) });
const failure = (code: string, message: string) => JSON.stringify({ code, message, retryable: false });
const lost = failure("unavailable", "Connection lost.");
const revision = (id: string) => `${id}${writes[id] ?? 0}`;
const listRevision = (id: string) => `${revision(id)}:${servers[id].tools.map((t) => t.name)}`;
const tool = (name: string, over: Partial<MCPTool> = {}): MCPTool => ({ name, input_schema: {}, on: true, ...(name.includes(".") ? { group: name.split(".")[0] } : {}), ...over });
const row = (id: string): MCPConnection => ({ id, name: id, status: servers[id].off ? "disabled" : "pending", tool_count: 0, revision: revision(id) });
/** apply is what the daemon does with a change. */
function apply({ connection: id, tool: name, group, on, revision: seen }: MCPTarget & { on: boolean; revision: string }) {
  if (seen !== (name || group ? listRevision(id) : revision(id))) {
    throw failure("conflict", "The choices or the tools have changed meanwhile.");
  }
  writes[id] = (writes[id] ?? 0) + 1;
  if (!name && !group) {
    servers[id].off = !on;
  }
  for (const t of servers[id].tools) {
    if (name ? t.name === name : group && t.group === group) t.on = on;
    if (name || group) delete t.new;
  }
}
function later<T>() {
  let resolve!: (v: T) => void;
  const promise = new Promise<T>((r) => (resolve = r));
  return { promise, resolve };
}

beforeEach(() => {
  adopt(++generation);
  handlers.length = 0;
  writes = {};
  servers = { apps: { tools: [tool("a.one", { effect: "reads" }), tool("a.two", { effect: "changes", on: false }), tool("b.one"), tool("plain")] }, wiki: { tools: [tool("find")] } };
  for (const f of [connections, tools, change]) f.mockReset();
  connections.mockImplementation(async () => reply({ connections: Object.keys(servers).map(row) }));
  tools.mockImplementation(async (_p, id: string) => {
    const s = servers[id];
    const answer = reply({ connection_id: id, tools: s.tools, revision: listRevision(id) });
    await s.wait;
    if (s.error) throw failure("unsupported", s.error);
    return answer;
  });
  change.mockImplementation(async (_p, c) => (apply(c), reply({})));
  window.runtime = { EventsOn: (_name, fn) => (handlers.push(fn), () => handlers.splice(handlers.indexOf(fn), 1)) };
  window.go = { main: { App: { MCPConnections: connections, MCPTools: tools, SwitchMCP: change } } };
  info.value = { capabilities: ["mcp", "mcp.switch"] } as unknown as Info;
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
  for (let i = 0; i < 8; i++) await new Promise((r) => setTimeout(r, 0));
});
async function show() {
  await act(() => render(<MCPView store={profileStore("default")} />, root));
  await flush();
}
const server = (id: string) => root.querySelector<HTMLElement>(`.mcp-server[aria-label="${id}"]`)!;
const sw = (label: string) => root.querySelector<HTMLButtonElement>(`.sw[aria-label="${label}"]`)!;
const state = (label: string) => sw(label)?.getAttribute("aria-checked");
const locked = () => [...root.querySelectorAll(".sw")].every((s) => s.getAttribute("aria-disabled") === "true");
const click = async (el: HTMLElement) => {
  await act(() => el.click());
  await flush();
};
const open = (label: string) => click([...root.querySelectorAll<HTMLButtonElement>(".mcp-open")].find((b) => b.textContent === label)!);
const button = (text: string) => [...root.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === text)!;
const alert = () => root.querySelector("[role=alert] p")?.textContent;
const invalidate = async () => {
  await act(() => handlers.forEach((h) => h({ generation, profile_id: "default", event: { seq: 1, cursor: "1", profile_id: "default", conversation_id: "", kind: "snapshot.invalidate", payload: { sections: ["mcp"] } } } as unknown as Envelope)));
  await flush();
};
const type = async (text: string) => {
  const field = root.querySelector<HTMLInputElement>("input[type=search]")!;
  field.value = text;
  await act(() => void field.dispatchEvent(new Event("input", { bubbles: true })));
};

test("a tool, a group and a server each have a switch that names only itself", async () => {
  await show();
  expect(server("apps").textContent).toContain("3 of 4 tools");
  await open("apps");
  expect([state("apps"), state("All of a"), state("All of b"), state("plain")]).toEqual(["true", "mixed", "true", "true"]);
  await open("a");
  expect([...root.querySelectorAll(".mcp-effect")].map((e) => e.textContent)).toEqual(["not stated", "reads", "changes"]);

  await click(sw("a.two"));
  expect(change).toHaveBeenLastCalledWith("default", { connection: "apps", tool: "a.two", on: true, revision: "apps0:a.one,a.two,b.one,plain" });
  expect([state("a.two"), state("All of a")]).toEqual(["true", "true"]);
  expect(server("apps").textContent).toContain("4 of 4 tools");
  await click(sw("a.two"));
  // Half on goes off first: one click never turns on what was turned off.
  await click(sw("All of a"));
  expect(change).toHaveBeenLastCalledWith("default", { connection: "apps", group: "a", on: false, revision: expect.stringMatching(/^apps2:/) });
  expect(state("All of a")).toBe("false");

  await click(sw("wiki"));
  expect(change).toHaveBeenLastCalledWith("default", { connection: "wiki", on: false, revision: "wiki0" });
  expect(state("wiki")).toBe("false");
  expect(server("wiki").textContent).toBe("wikioff");
  expect(root.querySelector("[role=alert]")).toBeNull();
});

test("a server that does not answer holds nothing else and can still be turned off", async () => {
  const wait = later<void>();
  servers = { dead: { tools: [], wait: wait.promise, error: "The server did not answer." }, ...servers };
  await show();
  expect(server("dead").textContent).toContain("looking…");
  expect(server("apps").textContent).toContain("3 of 4 tools");
  await open("apps");
  await click(sw("plain"));
  expect(state("plain")).toBe("false");
  // It is still not answering, and the next change goes out all the same.
  expect(sw("plain").getAttribute("aria-disabled")).toBe("false");
  await click(sw("wiki"));
  expect(state("wiki")).toBe("false");
  await click(sw("dead"));
  await click(sw("dead"));
  expect(state("dead")).toBe("true");
  expect(locked()).toBe(false);

  wait.resolve();
  await flush();
  expect(server("dead").textContent).toContain("The server did not answer.");
  expect(server("dead").textContent).toContain("What you chose before still holds.");
  delete servers.dead.error;
  await click(button("Retry"));
  expect(server("dead").textContent).toContain("0 of 0 tools");
  await click(sw("dead"));
  expect(state("dead")).toBe("false");
});

test("no more than three servers are asked at the same time", async () => {
  const wait = later<void>();
  servers = Object.fromEntries("abcde".split("").map((id) => [id, { tools: [tool("t")], wait: wait.promise }]));
  await show();
  expect(tools).toHaveBeenCalledTimes(3);
  wait.resolve();
  await flush();
  expect(tools).toHaveBeenCalledTimes(5);
});

test("servers that do not answer do not fill the queue for the one that was changed", async () => {
  const wait = later<void>();
  servers = { ...servers, x: { tools: [], wait: wait.promise }, y: { tools: [], wait: wait.promise }, z: { tools: [], wait: wait.promise } };
  await show();
  await open("apps");
  await click(sw("plain"));
  await click(sw("plain"));
  expect(state("plain")).toBe("true");
  expect(sw("plain").getAttribute("aria-disabled")).toBe("false");
  // Also when the event of the change is read before its own answer.
  const own = later<void>();
  connections.mockImplementationOnce(async () => (await own.promise, reply({ connections: Object.keys(servers).map(row) })));
  await click(sw("plain"));
  await invalidate();
  own.resolve();
  await flush();
  expect(state("plain")).toBe("false");
  expect(sw("plain").getAttribute("aria-disabled")).toBe("false");
  // Refresh does not ask again those that are still being asked.
  await click(root.querySelector<HTMLButtonElement>('[aria-label="Refresh MCP connections"]')!);
  expect(tools.mock.calls.filter((c) => "xyz".includes(c[1] as string)).length).toBe(3);
  wait.resolve();
  await flush();
  expect(root.textContent).not.toContain("looking…");
});

test("a refusal says so and shows what is true now", async () => {
  await show();
  await open("apps");
  // Another device was first, and its event has not arrived.
  apply({ connection: "apps", tool: "plain", on: false, revision: listRevision("apps") });
  await click(sw("All of b"));
  expect(alert()).toBe("Not done: all of b off. The choices or the tools have changed meanwhile.");
  expect([state("plain"), state("All of b")]).toEqual(["false", "true"]);
  expect(locked()).toBe(false);
  await click(button("Close"));
  expect(root.querySelector("[role=alert]")).toBeNull();

  // The server has other tools now, which the revision of the connection does not say.
  servers.apps.tools.push(tool("late", { on: false, new: true }));
  await click(sw("All of b"));
  expect(alert()).toContain("Not done");
  expect(state("late")).toBe("false");
  await click(sw("All of b"));
  expect(state("All of b")).toBe("false");
  expect(root.querySelector("[role=alert]")).toBeNull();
});

test("an unknown outcome locks the switches until it is known, repeated or left", async () => {
  await show();
  await open("apps");
  change.mockRejectedValueOnce(lost);
  await click(sw("plain"));
  expect(alert()).toBe("Not known whether this was done: plain off. Connection lost.");
  expect(state("plain")).toBe("true");
  expect(locked()).toBe(true);
  await click(sw("wiki"));
  expect(change).toHaveBeenCalledTimes(1);
  await click(button("Try again"));
  expect(change.mock.calls[1]).toEqual(change.mock.calls[0]);
  expect(state("plain")).toBe("false");
  expect(root.querySelector("[role=alert]")).toBeNull();

  // Only the answer was lost: the next read says that it is done.
  change.mockImplementationOnce(async (_p, c) => (apply(c), Promise.reject(lost)));
  await click(sw("plain"));
  expect(state("plain")).toBe("true");
  expect(root.querySelector("[role=alert]")).toBeNull();
  expect(locked()).toBe(false);

  change.mockRejectedValueOnce(lost);
  await click(sw("wiki"));
  await click(button("Leave it"));
  expect(state("wiki")).toBe("true");
  expect(locked()).toBe(false);
});

test("a repeated change that was done after all is not reported as refused", async () => {
  await show();
  await open("apps");
  // Done, but neither its answer nor the reads after it arrive.
  change.mockImplementationOnce(async (_p, c) => (apply(c), Promise.reject(lost)));
  connections.mockRejectedValueOnce(lost);
  await click(sw("All of b"));
  expect(alert()).toContain("Not known");
  await click(button("Try again"));
  expect(change).toHaveBeenCalledTimes(2);
  expect(state("All of b")).toBe("false");
  expect(root.querySelector("[role=alert]")).toBeNull();
});

test("without a new list of servers the tools of the changed one stay locked", async () => {
  await show();
  await open("apps");
  // Configured anew by hand under the same id, and the list cannot be read after the refusal.
  writes.apps = 7;
  servers.apps.tools = [tool("plain", { on: false })];
  connections.mockRejectedValueOnce(lost);
  await click(sw("plain"));
  expect(alert()).toContain("Not done");
  expect(sw("plain").getAttribute("aria-disabled")).toBe("true");
  await click(sw("plain"));
  expect(change).toHaveBeenCalledTimes(1);
  await click(root.querySelector<HTMLButtonElement>('[aria-label="Refresh MCP connections"]')!);
  expect([state("plain"), sw("plain").getAttribute("aria-disabled")]).toEqual(["false", "false"]);
});

test("a refused repeat does not say that the first request was not done", async () => {
  await show();
  await open("apps");
  // Done; its answer is lost, and the server does not answer a look.
  change.mockImplementationOnce(async (_p, c) => (apply(c), Promise.reject(lost)));
  servers.apps.error = "No answer.";
  await click(sw("plain"));
  await click(button("Try again"));
  expect(alert()).toBe("Not known whether this was done: plain off. The choices or the tools have changed meanwhile.");
  change.mockRejectedValueOnce(failure("unsupported", "cannot read MCP configuration"));
  await click(button("Try again"));
  expect(alert()).toBe("Not known whether this was done: plain off. cannot read MCP configuration");
  delete servers.apps.error;
  await click(button("Retry"));
  expect(state("plain")).toBe("false");
  expect(root.querySelector("[role=alert]")).toBeNull();
});

test("a look that waited in an earlier read leaves the switches usable", async () => {
  servers = { a: { tools: [] }, b: { tools: [] }, c: { tools: [] }, ...servers };
  await show();
  await open("apps");
  const wait = later<void>();
  for (const id of ["a", "b", "c"]) servers[id].wait = wait.promise;
  await click(root.querySelector<HTMLButtonElement>('[aria-label="Refresh MCP connections"]')!);
  apply({ connection: "apps", tool: "plain", on: false, revision: listRevision("apps") });
  await invalidate();
  expect(sw("plain").getAttribute("aria-disabled")).toBe("true"); // out of date, and its look waits for its turn
  wait.resolve();
  await flush();
  expect(state("plain")).toBe("false");
  expect(sw("plain").getAttribute("aria-disabled")).toBe("false");
});

test("no answer in time is an unknown outcome", async () => {
  await show();
  vi.useFakeTimers();
  change.mockReturnValueOnce(new Promise(() => {}));
  await act(() => sw("wiki").click());
  expect(sw("wiki").getAttribute("aria-busy")).toBe("true");
  expect(locked()).toBe(true);
  await act(async () => void (await vi.advanceTimersByTimeAsync(answerMs)));
  expect(alert()).toContain("Not known whether this was done: wiki off.");
});

test("an answer from before a change is not shown", async () => {
  await show();
  await open("apps");
  const wait = later<void>();
  servers.apps.wait = wait.promise;
  await click(root.querySelector<HTMLButtonElement>('[aria-label="Refresh MCP connections"]')!);
  delete servers.apps.wait;
  await click(sw("plain"));
  expect(state("plain")).toBe("false");
  wait.resolve(); // it still says that plain is on
  await flush();
  expect(state("plain")).toBe("false");
  expect(sw("plain").getAttribute("aria-disabled")).toBe("false");
});

test("a change on another device is read, and only its server is asked again", async () => {
  await show();
  await open("apps");
  expect(tools).toHaveBeenCalledTimes(2);
  apply({ connection: "apps", tool: "plain", on: false, revision: listRevision("apps") });
  await invalidate();
  expect(state("plain")).toBe("false");
  expect(tools.mock.calls.map((c) => c[1])).toEqual(["apps", "wiki", "apps"]);
  await click(sw("plain"));
  await invalidate(); // the event of the own change
  expect(tools).toHaveBeenCalledTimes(4);
});

test("new tools are off and marked, and Show opens their groups", async () => {
  servers.apps.tools.push(tool("b.late", { on: false, new: true }), tool("c.late", { on: false, new: true }));
  await show();
  await open("apps");
  expect(root.textContent).toContain("2 new tools since your last choice. They stay off until you turn them on.");
  expect(state("All of b")).toBe("mixed");
  await click(button("Show"));
  expect([state("b.late"), state("c.late")]).toEqual(["false", "false"]);
  expect(button("Show")).toBeUndefined();
  await click(sw("c.late"));
  expect(state("c.late")).toBe("true");
  expect(root.textContent).not.toContain("since your last choice");
});

test("a long list has a search, which hides the switches of whole groups", async () => {
  servers.apps.tools = Array.from({ length: 13 }, (_, i) => tool(`g${i % 2}.tool_${i}`, i === 12 ? { description: "Deletes a page." } : {}));
  await show();
  await open("wiki");
  expect(root.querySelector("input[type=search]")).toBeNull();
  await open("apps");
  expect(sw("All of g0")).not.toBeNull();
  await type("DELETES");
  expect([...root.querySelectorAll(".mcp-server[aria-label=apps] .sw")].map((s) => s.getAttribute("aria-label"))).toEqual(["apps", "g0.tool_12"]);
  expect(server("apps").textContent).toContain("1 found");
  await type("none of them");
  expect(server("apps").textContent).toContain("No matching tools.");
  // A shorter list does not take away the field that hides everything.
  servers.apps.tools.pop();
  writes.apps = 1;
  await invalidate();
  expect(server("apps").textContent).toContain("No matching tools.");
  await type("");
  expect(sw("All of g0")).not.toBeNull();
});

test("while the connection is down nothing can be changed", async () => {
  await show();
  await act(() => void (connection.value = "reconnecting"));
  expect(locked()).toBe(true);
  expect(root.querySelector(".mcp-told[role=status]")!.textContent).not.toBe("");
  await click(sw("wiki"));
  expect(change).not.toHaveBeenCalled();
});
