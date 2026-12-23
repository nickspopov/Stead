// New conversation: the name is optional; a blank name becomes a readable name tied to the request id.
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { adopt } from "../src/bridge/events";
import type { Conversation } from "../src/bridge/types";
import { CreateSheet, createName, defaultName } from "../src/shell/sheets";
import { refreshList, shownConversation } from "../src/shell/data";
import { createOpen } from "../src/shell/state";
import { connection, home, profileStore } from "../src/state/profile";

type Handler = (...args: unknown[]) => Promise<unknown>;
const reply = (data: unknown, profile = "default") => Promise.resolve({ generation: 1, profile_id: profile, data: structuredClone(data) });
const conv: Conversation = { id: "c1", title: "stead-dev", origin: "local", writable: true, cwd: "/home/owner/projects/stead", model: { provider: "fake", model: "echo" }, active: false };
let create: ReturnType<typeof vi.fn<Handler>>;
let list: ReturnType<typeof vi.fn<Handler>>;
let root: HTMLElement;

beforeEach(() => {
  create = vi.fn<Handler>(() => reply({ request_id: "r", status: "applied", conversation_id: "c2" }));
  window.runtime = { EventsOn: () => () => {} };
  list = vi.fn<Handler>(() => reply({ conversations: [conv, { ...conv, id: "c2" }] }));
  window.go = { main: { App: { CreateConversation: create, Conversations: list } } };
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
  const first = Array.from({ length: 50 }, (_, i) => ({ ...conv, id: `old-${i}` }));
  list.mockImplementation((_p, _origin, _limit, cursor) =>
    reply(cursor === "next" ? { conversations: [{ ...conv, id: "c2", title: "New project" }] } : { conversations: first, next_cursor: "next" }),
  );
  await submit("New project");
  expect(shownConversation(profileStore("default"))?.title).toBe("New project");
  expect(createOpen.value).toBe(false);
  expect(list).toHaveBeenCalledTimes(2);
});

test("a failed later page keeps the old list and retries opening without creating twice", async () => {
  list.mockResolvedValueOnce(await reply({ conversations: [], next_cursor: "p2" })).mockRejectedValueOnce(new Error("offline"));
  await submit("New project");
  const store = profileStore("default");
  expect(store.conversations.value).toEqual([conv]);
  expect(createOpen.value).toBe(true);
  expect(root.querySelector(".error")?.textContent).toContain("Retry to open");
  await act(async () => {
    root.querySelector<HTMLButtonElement>("button[type=submit]")!.click();
    await new Promise((r) => setTimeout(r, 0));
  });
  expect(create).toHaveBeenCalledTimes(1);
  expect(shownConversation(store)?.id).toBe("c2");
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

test("a delayed page after Cancel cannot close the next sheet or change selection", async () => {
  let release!: () => void;
  const held = new Promise<void>((done) => (release = done));
  list.mockResolvedValueOnce(await reply({ conversations: [conv], next_cursor: "older" }))
    .mockImplementationOnce(async () => { await held; return reply({ conversations: [{ ...conv, id: "c2" }] }); });
  await submit("First");
  expect(list).toHaveBeenCalledTimes(2);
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
