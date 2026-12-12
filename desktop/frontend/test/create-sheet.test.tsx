// New conversation: the name is optional; a blank name becomes a readable name tied to the request id.
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { adopt } from "../src/bridge/events";
import type { Conversation } from "../src/bridge/types";
import { CreateSheet, createName, defaultName } from "../src/shell/sheets";
import { createOpen } from "../src/shell/state";
import { connection, home, profileStore } from "../src/state/profile";

type Handler = (...args: unknown[]) => Promise<unknown>;
const reply = (data: unknown, profile = "default") => Promise.resolve({ generation: 1, profile_id: profile, data: structuredClone(data) });
const conv: Conversation = { id: "c1", title: "stead-dev", origin: "local", writable: true, cwd: "/home/owner/projects/stead", model: { provider: "fake", model: "echo" }, active: false };
let create: ReturnType<typeof vi.fn<Handler>>;
let root: HTMLElement;

beforeEach(() => {
  create = vi.fn<Handler>(() => reply({ request_id: "r", status: "applied", conversation_id: "c2" }));
  window.runtime = { EventsOn: () => () => {} };
  window.go = { main: { App: { CreateConversation: create, Conversations: vi.fn<Handler>(() => reply({ conversations: [conv] })) } } };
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
