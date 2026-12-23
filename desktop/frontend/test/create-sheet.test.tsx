// New conversation: the name is optional; a blank name becomes a readable name tied to the request id.
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { adopt } from "../src/bridge/events";
import type { Conversation, Envelope } from "../src/bridge/types";
import { CreateSheet, createName, defaultName } from "../src/shell/sheets";
import { onEnvelope, refreshList, shownConversation } from "../src/shell/data";
import { createOpen, running } from "../src/shell/state";
import { connection, home, profileStore } from "../src/state/profile";

type Handler = (...args: unknown[]) => Promise<unknown>;
const reply = (data: unknown, profile = "default") => Promise.resolve({ generation: 1, profile_id: profile, data: structuredClone(data) });
const conv: Conversation = { id: "c1", title: "stead-dev", origin: "local", writable: true, cwd: "/home/owner/projects/stead", model: { provider: "fake", model: "echo" }, active: false };
let create: ReturnType<typeof vi.fn<Handler>>;
let list: ReturnType<typeof vi.fn<Handler>>;
let snapshot: ReturnType<typeof vi.fn<Handler>>;
let root: HTMLElement;

beforeEach(() => {
  create = vi.fn<Handler>(() => reply({ request_id: "r", status: "applied", conversation_id: "c2" }));
  window.runtime = { EventsOn: () => () => {} };
  list = vi.fn<Handler>(() => reply({ conversations: [conv, { ...conv, id: "c2" }] }));
  snapshot = vi.fn<Handler>((_p, id) => reply({ conversation: { ...conv, id, title: "New project" }, rows: [] }));
  window.go = { main: { App: { CreateConversation: create, Conversations: list, Snapshot: snapshot } } };
  adopt(1);
  home.value = { home: "/tmp/home", generation: 1, connection: "connected" };
  connection.value = "connected";
  const store = profileStore("default");
  store.conversations.value = [conv];
  store.selected.value = conv.id;
  createOpen.value = true;
  root = document.body.appendChild(document.createElement("div"));
});

afterEach(() => {
  render(null, root);
  root.remove();
});

async function submit(name: string) {
  await act(() => render(<CreateSheet />, root));
  const input = root.querySelector<HTMLInputElement>(".create input:not(#create-cwd)")!;
  await act(() => {
    input.value = name;
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  const button = root.querySelector<HTMLButtonElement>("button[type=submit]")!;
  expect(button.disabled).toBe(false);
  await act(async () => {
    button.click();
    await new Promise((r) => setTimeout(r, 0));
  });
  return input;
}

test("defaultName is adjective-animal-shortid and depends only on the request id", () => {
  const id = "desktop-00000000000000000000000000a3c0ffee";
  expect(defaultName(id)).toBe("rapid-fox-c0ffee");
});

test.each(["", "   "])("a blank name %j creates the conversation under the placeholder name", async (typed) => {
  const input = await submit(typed);
  expect(create).toHaveBeenCalledTimes(1);
  const [profile, requestID, payload] = create.mock.calls[0] as [string, string, { name: string; cwd?: string }];
  expect(profile).toBe("default");
  expect(payload).toEqual({ name: defaultName(requestID), cwd: conv.cwd });
  expect(payload.name).toMatch(/^[a-z]+-[a-z]+-[0-9a-f]{6}$/);
  expect(input.placeholder).toBe(payload.name);
});

test("creating the 51st conversation opens it even before its first run", async () => {
  const first = [conv, ...Array.from({ length: 49 }, (_, i) => ({ ...conv, id: `old-${i}` }))];
  list.mockImplementation((_p, _origin, _limit, cursor) =>
    reply(cursor === "next" ? { conversations: [{ ...conv, id: "c2", title: "New project" }] } : { conversations: first, next_cursor: "next" }),
  );
  await submit("New project");
  expect(shownConversation(profileStore("default"))?.title).toBe("New project");
  expect(createOpen.value).toBe(false);
  expect(list).toHaveBeenCalledTimes(2);
});

test("a list that cannot be read does not keep a new conversation from opening", async () => {
  list.mockRejectedValue(new Error("offline"));
  await submit("New project");
  expect(shownConversation(profileStore("default"))?.id).toBe("c2");
  expect(profileStore("default").conversations.value.map((c) => c.id)).toEqual(["c2", "c1"]);
});

test("a new conversation that cannot be shown is opened by a retry, not created twice", async () => {
  snapshot.mockRejectedValueOnce(new Error("offline"));
  await submit("New project");
  expect(profileStore("default").conversations.value).toEqual([conv]);
  expect(createOpen.value).toBe(true);
  expect(root.querySelector(".error")?.textContent).toContain("could not be opened: ");
  await act(async () => {
    root.querySelector<HTMLButtonElement>("button[type=submit]")!.click();
    await new Promise((r) => setTimeout(r, 0));
  });
  expect(create).toHaveBeenCalledTimes(1);
  expect(shownConversation(profileStore("default"))?.id).toBe("c2");
});

test("a refused creation is retried under its id, and under a new one after an edit", async () => {
  create.mockRejectedValue(JSON.stringify({ code: "invalid_request", message: "Not signed in to Claude.", retryable: false }));
  const input = await submit("");
  expect(root.querySelector(".error")?.textContent).toBe("Not signed in to Claude.");
  const again = () =>
    act(async () => {
      root.querySelector<HTMLButtonElement>("button[type=submit]")!.click();
      await new Promise((r) => setTimeout(r, 0));
    });
  await again();
  const offered = input.placeholder;
  await act(() => {
    input.value = "First steps";
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await again();
  await act(() => {
    input.value = "";
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await again();
  const ids = create.mock.calls.map((c) => c[1]);
  expect(ids[3]).toBe(ids[0]);
  expect(ids[1]).toBe(ids[0]);
  expect(ids[2]).not.toBe(ids[0]);
  expect(input.placeholder).toBe(offered);
});

test("the sheet takes the focus back when a disabled control dropped it, so Esc still closes", async () => {
  create.mockRejectedValue(JSON.stringify({ code: "invalid_request", message: "no", retryable: false }));
  await act(() => render(<CreateSheet />, root));
  const button = root.querySelector<HTMLButtonElement>("button[type=submit]")!;
  button.focus();
  await act(async () => {
    button.click();
    button.blur(); // what a browser does when the focused button becomes disabled
    await new Promise((r) => setTimeout(r, 0));
  });
  expect(document.activeElement).toBe(root.querySelector("[role=dialog]"));
  document.activeElement!.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
  expect(createOpen.value).toBe(false);
});

test("the composer has the focus after a creation", async () => {
  const composer = document.body.appendChild(document.createElement("div"));
  composer.className = "composer";
  const field = composer.appendChild(document.createElement("textarea"));
  const opener = composer.appendChild(document.createElement("button"));
  opener.focus();
  const Shell = () => (createOpen.value ? <CreateSheet /> : null);
  await act(() => render(<Shell />, root));
  await act(async () => {
    root.querySelector<HTMLButtonElement>("button[type=submit]")!.click();
    await new Promise((r) => setTimeout(r, 0));
  });
  expect(root.querySelector("[role=dialog]")).toBeNull();
  await new Promise((r) => setTimeout(r, 100)); // past a frame: passive cleanups have run
  expect(document.activeElement).toBe(field);
  composer.remove();
});

test("events during a paged refresh share a single trailing pass", async () => {
  const store = profileStore("default");
  list.mockResolvedValueOnce(await reply({ conversations: [conv], next_cursor: "older" }))
    .mockResolvedValueOnce(await reply({ conversations: [conv] }));
  const selected = { ...conv, id: "c2" };
  store.selected.value = selected.id;
  store.conversations.value = [conv, selected];
  list.mockImplementationOnce(() => {
    expect(shownConversation(store)?.id).toBe(selected.id);
    return reply({ conversations: [selected, conv] });
  });
  const first = refreshList(store);
  await Promise.all([first, refreshList(store), refreshList(store)]);
  expect(list.mock.calls.map((args) => args[3])).toEqual(["", "older", ""]);
  expect(store.conversations.value.map((c) => c.id)).toEqual(["c2", "c1"]);
});

test("a delayed answer after Cancel cannot close the next sheet or change selection", async () => {
  let release!: () => void;
  const held = new Promise<void>((done) => (release = done));
  snapshot.mockImplementationOnce(async () => { await held; return reply({ conversation: { ...conv, id: "c2" }, rows: [] }); });
  await submit("First");
  expect(snapshot).toHaveBeenCalledTimes(1);
  await act(() => root.querySelector<HTMLButtonElement>(".sheet-actions button")!.click());
  await act(() => render(null, root));
  createName.value = "Second draft";
  createOpen.value = true;
  await act(() => render(<CreateSheet />, root));
  await act(async () => {
    release();
    await new Promise((resolve) => setTimeout(resolve, 0));
  });
  expect(createOpen.value).toBe(true);
  expect(root.querySelector<HTMLInputElement>(".create input")!.value).toBe("Second draft");
  expect(profileStore("default").selected.value).toBe("c1");
  expect(profileStore("default").conversations.value).toHaveLength(2);
});

test("an explicit name is kept, trimmed", async () => {
  createName.value = "  release notes ";
  await submit("  release notes ");
  expect((create.mock.calls[0][2] as { name: string }).name).toBe("release notes");
});

test("a retry after a failure reuses the request id and the generated name", async () => {
  create.mockImplementationOnce(() => Promise.reject(new Error("connection lost")));
  await submit("");
  expect(root.querySelector(".error")?.textContent).toContain("connection lost");
  await act(async () => {
    root.querySelector<HTMLButtonElement>("button[type=submit]")!.click();
    await new Promise((r) => setTimeout(r, 0));
  });
  expect(create).toHaveBeenCalledTimes(2);
  expect(create.mock.calls[1]).toEqual(create.mock.calls[0]);
});

const event = (kind: string, conversation_id: string, payload: unknown = {}) =>
  onEnvelope({ generation: 1, profile_id: "default", event: { seq: 1, cursor: "1", profile_id: "default", conversation_id, kind, payload } } as Envelope);
/** paged answers the list in two pages; the new conversation has not run yet, so the host lists it last. during runs before the second page answers. */
const paged = (during: () => void) =>
  list.mockImplementation((_p, _origin, _limit, cursor) => {
    if (cursor !== "older") return reply({ conversations: [conv], next_cursor: "older" });
    during();
    return reply({ conversations: [{ ...conv, id: "c2", title: "New project" }] });
  });

test.each([
  ["the event of the creation itself", () => event("snapshot.invalidate", "c2", { reason: "x", sections: ["conversations"] })],
  ["a run of another conversation", () => event("run.started", "c1")],
])("a creation opens at once when the list is read during %s, also on an agent that is never quiet", async (_name, during) => {
  let passes = 0;
  paged(() => ++passes < 20 && during());
  await submit("New project");
  expect(root.querySelector(".error")?.textContent).toBeUndefined();
  expect(shownConversation(profileStore("default"))?.id).toBe("c2");
  expect(createOpen.value).toBe(false);
});

const ids = () => profileStore("default").conversations.value.map((c) => c.id);

test("a list read before the creation does not take the new conversation out again", async () => {
  let release!: () => void;
  list.mockImplementationOnce(() => new Promise((r) => (release = () => r(reply({ conversations: [conv] })))));
  void refreshList(profileStore("default"));
  await submit("New project");
  await act(async () => {
    release();
    await Promise.resolve();
  });
  expect(ids()).toContain("c2");
  await act(() => new Promise((r) => setTimeout(r, 5)));
  expect(ids()).toEqual(["c1", "c2"]);
});

test("an event during a read keeps the row it concerns, publishes the others and brings its row with one more pass", async () => {
  const store = profileStore("default");
  const other = { ...conv, id: "c3", title: "before" };
  const unread = { reply: { message_id: 7, action_seq: 0 } };
  store.conversations.value = [{ ...conv, attention: unread }, other];
  const seen: unknown[] = [];
  list.mockImplementationOnce(async () => {
    await Promise.resolve();
    event("run.started", "c1");
    return reply({ conversations: [conv, { ...other, title: "after" }] });
  }).mockImplementationOnce(() => {
    seen.push(store.conversations.value.map((c) => [c.title, c.attention]), running.value.default);
    return reply({ conversations: [{ ...conv, title: "fresh", active: true }, other] });
  });
  expect(await refreshList(store)).toBe(true);
  expect(seen).toEqual([[["stead-dev", unread], ["after", undefined]], ["c1"]]);
  expect(store.conversations.value[0].title).toBe("fresh");
});

test("a refresh ends on an agent that is never quiet, and tells an incomplete or failed one", async () => {
  const store = profileStore("default");
  list.mockImplementation(async () => {
    await Promise.resolve();
    if (list.mock.calls.length < 50) event("run.started", "c1");
    return reply({ conversations: [conv] });
  });
  expect(await refreshList(store)).toBe(false);
  expect(list.mock.calls.length).toBeLessThan(5);
  await act(() => new Promise((r) => setTimeout(r, 20)));
  list.mockReset().mockRejectedValue(JSON.stringify({ code: "invalid_request", message: "no", retryable: false }));
  expect(await refreshList(store)).toBe(false);
});

const row = (id: string, over: Partial<Conversation> = {}): Conversation => ({ ...conv, id, title: id, ...over });
/** reads answers each read with its pages; a function among them runs before the page after it is answered. */
const reads = (...passes: (Conversation[] | (() => void))[][]) => {
  let pages = passes[0];
  let last = 0;
  list.mockImplementation(async (_p, _origin, _limit, cursor) => {
    if (!cursor) pages = passes[Math.min(last++, passes.length - 1)];
    let at = cursor ? Number(cursor) : 0;
    await Promise.resolve();
    while (typeof pages[at] === "function") (pages[at++] as () => void)();
    return reply({ conversations: pages[at], ...(at + 1 < pages.length ? { next_cursor: String(at + 1) } : {}) });
  });
};
const settle = () => act(() => new Promise((r) => setTimeout(r, 10)));

test("events of a run during a read win over the read, for listed, moved and new rows", async () => {
  const store = profileStore("default");
  store.conversations.value = [row("a"), row("b", { active: true })];
  running.value = { default: ["b"] };
  const seen: unknown[] = [];
  reads(
    [[row("a")], () => (event("run.started", "moved"), event("run.finished", "new"), event("run.finished", "b")), [row("b", { active: true }), row("new", { active: true })]],
    [() => void seen.push([...running.value.default], store.conversations.value.filter((c) => c.active).map((c) => c.id)), [row("moved", { active: true }), row("a"), row("b"), row("new")]],
  );
  await refreshList(store);
  expect(seen).toEqual([["moved"], []]);
  expect(running.value.default).toEqual(["moved"]);
});

test("a listed row that a paged read missed stays for one more read; a deleted one goes also on a busy agent", async () => {
  const store = profileStore("default");
  store.conversations.value = [row("a"), row("open"), row("z")];
  const during: string[][] = [];
  // The deletion of a moves open onto the page that has been read already.
  reads([[row("a")], [row("z")]], [() => void during.push(ids()), [row("open")], [row("z")]]);
  await refreshList(store);
  await settle();
  expect(during[0]).toContain("open");
  expect(ids()).toEqual(["open", "z"]);

  store.conversations.value = [row("deleted"), row("a"), row("z")];
  let left = 6;
  reads([[row("a")], () => void (left-- > 0 && event("run.started", "z")), [row("z")]]);
  await refreshList(store);
  expect(left).toBeGreaterThan(0);
  expect(ids()).toEqual(["a", "z"]);
  await settle();
});

test("a conversation that is gone does not go on running", async () => {
  const store = profileStore("default");
  store.conversations.value = [row("a"), row("gone", { active: true })];
  running.value = { default: ["gone"] };
  let left = 6;
  reads([[row("a")], () => void (left-- > 0 && event("run.started", "a")), [row("z")]]);
  await refreshList(store);
  await refreshList(store);
  expect(left).toBeGreaterThan(0);
  expect(running.value.default).toEqual(["a"]);
  await settle();
});
