// The start screen: the first message creates a conversation named after it and
// is sent once, with its files; a ready phrase only fills the field.
import { afterEach, beforeEach, expect, test, vi, type Mock } from "vitest";
import type { Conversation } from "../src/bridge/types";
import { titleOf } from "../src/shell/create";

type Bound = (...args: any[]) => Promise<unknown>;
const conversation = (id: string, over: Partial<Conversation> = {}): Conversation => ({
  id, name: `My ${id}`, title: `My ${id}`, origin: "local", writable: true, model: { provider: "anthropic", model: "opus" }, active: false, last_activity_at: "2026-12-20T10:00:00Z", ...over,
});
const reply = (data: unknown, profile = "default") => Promise.resolve({ generation: 1, profile_id: profile, data: structuredClone(data) });
const refuse = (error: object) => Promise.reject(JSON.stringify({ retryable: false, ...error }));

let listed: Conversation[];
let create: Mock<Bound>;
let submit: Mock<Bound>;
let dispose: (() => void) | null = null;

beforeEach(() => {
  vi.resetModules();
  localStorage.clear();
  window.innerWidth = 1280;
  listed = [];
  create = vi.fn<Bound>((_p, rid, payload) => {
    listed.push(conversation("new", { name: payload.name, title: payload.name, cwd: payload.cwd }));
    return reply({ request_id: rid, command_id: "c", type: "conversation.create", conversation_id: "new", status: "settled" });
  });
  submit = vi.fn<Bound>((_p, rid, id) => reply({ request_id: rid, command_id: "s", type: "input.submit", conversation_id: id, status: "accepted", work_id: "w" }));
  window.runtime = { EventsOn: () => () => {} };
  window.go = {
    main: {
      App: {
        Home: () => Promise.resolve({ home: "/tmp/home", generation: 1, connection: "connected" }),
        Profiles: () => reply({ profiles: [{ id: "default", name: "Stead", model: "anthropic/opus" }] }, ""),
        Info: () => reply({ product: "Stead", protocol_version: 2, capabilities: ["conversation.create", "input.submit"], default_model: { provider: "anthropic", model: "opus" } }, ""),
        Models: () => reply({ models: [{ provider: "anthropic", id: "opus", name: "Opus", context_window: 1, input: ["text"], reasoning: false }, { provider: "openai-codex", id: "astra", name: "Astra", context_window: 1, input: ["text"], reasoning: false }] }, ""),
        Conversations: () => reply({ conversations: listed }),
        CreateConversation: create,
        Snapshot: (_p, id) => reply({ conversation: listed.find((c) => c.id === id) ?? conversation(id as string), rows: [], runs: [], queue: { pending: 0, items: [] } }),
        Submit: submit,
      },
    },
  };
});

afterEach(() => {
  dispose?.();
  dispose = null;
  document.body.innerHTML = "";
});

async function until<T>(fn: () => T | null | undefined | false): Promise<T> {
  for (let i = 0; i < 300; i++) {
    const v = fn();
    if (v) return v;
    await new Promise((r) => setTimeout(r, 5));
  }
  throw new Error("timed out");
}
const pause = (ms = 30) => new Promise((r) => setTimeout(r, ms));

async function mount(ready = ".start-composer") {
  const { boot } = await import("../src/main");
  const root = document.body.appendChild(document.createElement("div"));
  dispose = boot(root);
  await until(() => root.querySelector(ready));
  await pause();
  return root;
}
const field = (root: HTMLElement) => root.querySelector<HTMLTextAreaElement>(".start-composer textarea")!;
const type = (root: HTMLElement, text: string) => {
  field(root).value = text;
  field(root).dispatchEvent(new Event("input", { bubbles: true }));
};
const press = (el: Element | Window, init: KeyboardEventInit) => el.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, cancelable: true, ...init }));
const click = (root: ParentNode, text: string) => [...root.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes(text))!.click();

const send = async (root: HTMLElement) => (await until(() => root.querySelector<HTMLButtonElement>(".start-composer .send:not(:disabled)"))).click();

test("a phrase fills the field and sends nothing; Enter creates one conversation and sends the text once", async () => {
  const root = await mount();
  expect(document.activeElement).toBe(field(root));
  click(root, "Remind me tomorrow");
  expect(field(root).value).toBe("Remind me tomorrow at 9 to call the dentist.");
  click(root, "What can you do");
  expect(field(root).value).toBe("What can you do for me, and what should I try first?");
  await pause();
  expect(create).not.toHaveBeenCalled();

  // Its record is there before the draft goes.
  const record = () => localStorage.getItem("stead.composer.v1/default/new");
  let kept: string | null | undefined;
  const real = Storage.prototype.removeItem;
  const remove = vi.spyOn(Storage.prototype, "removeItem").mockImplementation(function (this: Storage, key: string) {
    if (kept === undefined && key.startsWith("stead.start") && submit.mock.calls.length) kept = record();
    real.call(this, key);
  });
  type(root, "/tidy my desk. Then rest.");
  press(field(root), { key: "Enter" });
  press(field(root), { key: "Enter" });
  await until(() => submit.mock.calls.length);
  await pause();
  expect(create).toHaveBeenCalledTimes(1);
  expect(create.mock.calls[0][2]).toEqual({ name: "/tidy my desk" });
  expect(submit).toHaveBeenCalledTimes(1);
  expect(submit.mock.calls[0].slice(2, 5)).toEqual(["new", "/tidy my desk. Then rest.", "follow_up"]);
  expect(root.querySelector(".conversation-pane")).not.toBeNull();
  remove.mockRestore();
  expect(kept).toContain("/tidy my desk. Then rest.");
  // Its record waits for its row there.
  expect(JSON.parse(localStorage.getItem("stead.composer.v1/default/new")!).sent).toMatchObject([{ requestID: submit.mock.calls[0][1], text: "/tidy my desk. Then rest.", state: "accepted", workID: "w" }]);
  // The next start screen is empty.
  press(window, { code: "KeyN", metaKey: true });
  await until(() => field(root));
  expect(field(root).value).toBe("");
});

test("/goal as the first message sets the goal of the new conversation, also when it is sent again", async () => {
  const goals: Mock<Bound> = vi.fn<Bound>((_p, rid, id) => (goals.mock.calls.length === 1 ? refuse({ code: "unavailable", message: "Connection lost.", retryable: true }) : reply({ request_id: rid, command_id: "s", type: "input.submit", conversation_id: id, status: "accepted", work_id: "w" })));
  const app = window.go.main.App as Record<string, unknown>;
  app.SubmitGoal = goals;
  app.Info = () => reply({ product: "Stead", protocol_version: 2, capabilities: ["conversation.create", "input.submit", "goal"], default_model: { provider: "anthropic", model: "opus" } }, "");
  const root = await mount();
  type(root, "/goal pause");
  await send(root);
  await until(() => root.querySelector(".composer-hint.error")?.textContent?.includes("There is no goal here yet"));
  expect(create).not.toHaveBeenCalled();
  type(root, "\n/goal Ship it\nuntil all tests pass");
  expect(await until(() => root.querySelector(".composer-hint:not(.error)")?.textContent)).toContain("Sets a goal");
  await send(root);
  await until(() => root.querySelector(".composer-hint.error")?.textContent === "Connection lost.");
  await send(root);
  await until(() => goals.mock.calls.length === 2);
  expect(create.mock.calls[0][2]).toEqual({ name: "Ship it" });
  expect(goals.mock.calls[0].slice(2)).toEqual(["new", "Ship it\nuntil all tests pass", "follow_up", [], 0, "", ""]);
  expect(goals.mock.calls[1]).toEqual(goals.mock.calls[0]);
  expect(submit).not.toHaveBeenCalled();
});

test("a lost answer is retried under the same request; a refused creation keeps the text", async () => {
  create.mockImplementationOnce(() => refuse({ code: "unavailable", message: "Connection lost.", retryable: true }));
  const root = await mount();
  type(root, "Hello");
  await send(root);
  await until(() => root.querySelector(".composer-hint.error")?.textContent === "Connection lost.");
  expect(field(root).value).toBe("Hello");
  await send(root);
  await until(() => submit.mock.calls.length);
  expect(create.mock.calls[1]).toEqual(create.mock.calls[0]);
});

test("a name taken elsewhere gets another one, and a retry after it stays one conversation", async () => {
  create.mockImplementationOnce(() => refuse({ code: "conflict", message: "sessions: name already exists" })).mockImplementationOnce(() => refuse({ code: "unavailable", message: "Connection lost." }));
  const root = await mount();
  type(root, "Hello");
  await send(root);
  await until(() => root.querySelector(".composer-hint.error"));
  await send(root);
  await until(() => submit.mock.calls.length);
  const [first, second, third] = create.mock.calls;
  expect(second[2].name).toMatch(/^Hello [0-9a-f]{4}$/);
  expect(second[1]).not.toBe(first[1]);
  expect(third).toEqual(second);
});

test("⌘N keeps the folder, the chosen model goes with the message, Escape returns; again ⌘N opens the form", async () => {
  listed = [conversation("c1", { cwd: "/home/owner/shop" })];
  const root = await mount(".conv-row");
  root.querySelector<HTMLButtonElement>(".conv-row")!.click();
  await until(() => root.querySelector(".conversation-pane"));
  press(window, { code: "KeyN", metaKey: true });
  await until(() => field(root));
  expect(root.querySelector(".start-composer .chip")!.textContent).toBe("shop");
  press(field(root), { key: "Escape" });
  await until(() => root.querySelector(".conversation-pane"));

  press(window, { code: "KeyN", metaKey: true });
  await until(() => field(root));
  root.querySelector<HTMLButtonElement>(".chip-model")!.click();
  (await until(() => [...root.querySelectorAll<HTMLElement>(".picker-row")].find((r) => r.textContent?.includes("Astra")))).click();
  await until(() => root.querySelector(".chip-model")!.textContent === "astra");
  press(window, { code: "KeyN", metaKey: true });
  const form = await until(() => root.querySelector<HTMLElement>(".create"));
  expect(form.querySelector<HTMLInputElement>("#create-cwd")!.value).toBe("/home/owner/shop");
  click(form, "Cancel");
  type(root, "Hello");
  await send(root);
  await until(() => create.mock.calls.length);
  expect(create.mock.calls[0][2]).toEqual({ name: "Hello", cwd: "/home/owner/shop", provider: "openai-codex", model: "astra" });
});

test("an owner with conversations gets the last three of his own, not the phrases; the draft survives a reload", async () => {
  listed = [
    conversation("old", { last_activity_at: "2026-12-01T10:00:00Z" }), conversation("b", { last_activity_at: "2026-12-19T10:00:00Z" }),
    conversation("a", { last_activity_at: "2026-12-21T10:00:00Z" }), conversation("c", { last_activity_at: "2026-12-18T10:00:00Z" }),
    conversation("slack", { origin: "slack", last_activity_at: "2026-12-22T10:00:00Z" }), conversation("bg", { background: true, last_activity_at: "2026-12-22T10:00:00Z" }),
  ];
  let root = await mount();
  expect([...root.querySelectorAll(".start-recent .start-row span")].map((e) => e.textContent)).toEqual(["My a", "My b", "My c"]);
  expect(root.textContent).not.toContain("call the dentist");
  type(root, "half a thought");
  dispose!();
  document.body.innerHTML = "";
  vi.resetModules();
  root = await mount();
  expect(field(root).value).toBe("half a thought");
});

test("titleOf: the first sentence, cut at a word, unlike the taken names", () => {
  expect(titleOf("What can you do for me, and what should I try first?", new Set())).toBe("What can you do for me, and what should I try first?");
  expect(titleOf("\n  Fix\tthe v2.4 build. Then test.", new Set())).toBe("Fix the v2.4 build");
  const long = titleOf("one two three four five six seven eight nine ten eleven twelve thirteen", new Set());
  expect(long).toBe("one two three four five six seven eight nine ten eleven…");
  expect(titleOf("Hello", new Set(["Hello", "Hello 2"]))).toBe("Hello 3");
  expect(titleOf("Bonjour ! Ça va ?", new Set())).toBe("Bonjour");
  expect(new TextEncoder().encode(titleOf("😀".repeat(60), new Set())).length).toBeLessThan(190);
  expect(titleOf("...", new Set())).toBe("New conversation");
});

const staged = (id: string, name: string) => reply([{ id, name, mime: "image/png", bytes: 3, inline: true }]);
const paste = (root: HTMLElement, name: string) => {
  const file = new File([new Uint8Array([1, 2, 3])], name, { type: "image/png" });
  const e = new Event("paste", { bubbles: true, cancelable: true });
  Object.assign(e, { clipboardData: { items: [{ kind: "file", type: file.type, getAsFile: () => file }] } });
  field(root).dispatchEvent(e);
};
const names = (root: HTMLElement) => [...root.querySelectorAll(".start-composer .attach-chip")].map((c) => c.querySelector("img")?.alt ?? c.querySelector(".file-name")!.textContent);

test("a pasted, a dropped and a chosen file wait on the screen and go with the message", async () => {
  const app = window.go.main.App as Record<string, unknown>;
  const pasteStage = vi.fn<Bound>(() => reply({ id: "s-paste", name: "shot.png", mime: "image/png", bytes: 3, inline: true }));
  const pathStage = vi.fn<Bound>((_p, _c, paths) => staged(`s-${paths[0]}`, paths[0]));
  Object.assign(app, { StageClipboardFile: pasteStage, StageDropped: pathStage, ChooseFiles: () => Promise.resolve(["/tmp/b.pdf"]) });
  const root = await mount();
  const { onDrop } = await import("../src/media/attachments");
  paste(root, "shot.png");
  onDrop(["/tmp/a.txt"]);
  root.querySelector<HTMLButtonElement>(".start-composer .attach-button")!.click();
  await until(() => names(root).length === 3 && root.querySelector(".attach-chip img"));
  expect(names(root)).toEqual(["shot.png", "a.txt", "b.pdf"]);
  root.querySelector<HTMLButtonElement>("[aria-label='Remove a.txt']")!.click();
  await until(() => names(root).length === 2);
  expect(create).not.toHaveBeenCalled();
  // No text: the conversation is named after the first file.
  await send(root);
  await until(() => submit.mock.calls.length);
  await pause();
  expect(create.mock.calls.map((c) => c[2])).toEqual([{ name: "shot.png" }]);
  expect(pasteStage.mock.calls[0].slice(0, 4)).toEqual(["default", "new", "shot.png", "image/png"]);
  expect(pathStage.mock.calls).toEqual([["default", "new", ["/tmp/b.pdf"]]]);
  expect(submit).toHaveBeenCalledTimes(1);
  expect(submit.mock.calls[0].slice(2, 6)).toEqual(["new", "", "follow_up", ["s-paste", "s-/tmp/b.pdf"]]);
});

test("a file that cannot be attached stays with the message, which is not sent; the next Send does only what is left", async () => {
  let bad = true;
  const stage = vi.fn<Bound>((_p, _c, paths) => (bad && paths[0] === "/tmp/bad.bin" ? refuse({ code: "invalid_request", message: "too large" }) : staged(`s-${paths[0]}`, "x")));
  Object.assign(window.go.main.App, { StageDropped: stage });
  const root = await mount();
  const { onDrop } = await import("../src/media/attachments");
  onDrop(["/tmp/ok.png", "/tmp/bad.bin"]);
  type(root, "Look at these");
  await send(root);
  await until(() => root.querySelector(".composer-hint.error"));
  expect(root.querySelector(".composer-hint.error")!.textContent).toContain("bad.bin: too large");
  expect([field(root).value, ...names(root)]).toEqual(["Look at these", "ok.png", "bad.bin"]);
  expect(submit).not.toHaveBeenCalled();
  bad = false;
  type(root, "Look at both");
  await send(root);
  await until(() => submit.mock.calls.length);
  expect(create).toHaveBeenCalledTimes(1);
  expect(stage.mock.calls.map((c) => c[2][0])).toEqual(["/tmp/ok.png", "/tmp/bad.bin", "/tmp/bad.bin"]);
  expect(submit.mock.calls[0].slice(2, 6)).toEqual(["new", "Look at both", "follow_up", ["s-/tmp/ok.png", "s-/tmp/bad.bin"]]);
});

test("a look at another conversation keeps the text, the files and the folder; a message on its way is not sent twice", async () => {
  listed = [conversation("c1", { cwd: "/home/owner/shop" }), conversation("c2", { cwd: "/home/owner/other" })];
  const row = (root: HTMLElement, name: string) => [...root.querySelectorAll<HTMLButtonElement>(".conv-row")].find((r) => r.textContent?.includes(name))!;
  const root = await mount(".conv-row");
  const { onDrop } = await import("../src/media/attachments");
  row(root, "My c1").click();
  await until(() => root.querySelector(".conversation-pane"));
  press(window, { code: "KeyN", metaKey: true });
  await until(() => field(root));
  type(root, "half a thought");
  onDrop(["/tmp/a.txt"]);
  row(root, "My c2").click();
  await until(() => root.querySelector(".conversation-pane"));
  press(window, { code: "KeyN", metaKey: true });
  await until(() => field(root) && names(root).length);
  expect([field(root).value, root.querySelector(".start-composer .chip")!.textContent, ...names(root)]).toEqual(["half a thought", "shop", "a.txt"]);

  let release!: () => void;
  Object.assign(window.go.main.App, { StageDropped: () => new Promise((r) => (release = () => r(staged("s1", "a.txt")))) });
  await send(root);
  await until(() => release);
  row(root, "My c1").click();
  await until(() => root.querySelector(".conversation-pane"));
  press(window, { code: "KeyN", metaKey: true });
  await until(() => field(root));
  expect([field(root).value, field(root).readOnly]).toEqual(["half a thought", true]);
  release();
  await until(() => submit.mock.calls.length);
  await until(() => !field(root).readOnly);
  expect(create).toHaveBeenCalledTimes(1);
  expect(submit.mock.calls.map((c) => c.slice(2, 6))).toEqual([["new", "half a thought", "follow_up", ["s1"]]]);
  // The owner stays where he went.
  expect(field(root).value).toBe("");
});

const reload = async (ready?: string) => {
  dispose!();
  document.body.innerHTML = "";
  vi.resetModules();
  return mount(ready);
};

test("the record of a first message is kept also when the storage has room only without its draft", async () => {
  const root = await mount();
  const real = Storage.prototype.setItem;
  const full = vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (this: Storage, key: string, value: string) {
    if (key.startsWith("stead.composer") && Object.keys(localStorage).some((k) => k.startsWith("stead.start") && localStorage.getItem(k)!.includes("a long one"))) throw new DOMException("full", "QuotaExceededError");
    real.call(this, key, value);
  });
  type(root, "a long one");
  await send(root);
  await until(() => root.querySelector(".conversation-pane"));
  full.mockRestore();
  expect(JSON.parse(localStorage.getItem("stead.composer.v1/default/new")!).sent).toMatchObject([{ text: "a long one", state: "accepted" }]);
});

test("a retry after a lost answer and a reload is the same creation; the same words later are another one", async () => {
  listed = [conversation("c1", { cwd: "/home/owner/shop" })];
  let root = await mount(".conv-row");
  root.querySelector<HTMLButtonElement>(".conv-row")!.click();
  await until(() => root.querySelector(".conversation-pane"));
  press(window, { code: "KeyN", metaKey: true });
  await until(() => field(root));
  create.mockImplementationOnce((_p, _rid, payload) => {
    listed.push(conversation("lost", { name: payload.name, title: payload.name }));
    return refuse({ code: "unavailable", message: "Connection lost.", retryable: true });
  });
  type(root, "Hello. First");
  await send(root);
  await until(() => root.querySelector(".composer-hint.error"));
  root = await reload(".conv-row");
  if (!field(root)) press(window, { code: "KeyN", metaKey: true });
  await until(() => field(root));
  expect(field(root).value).toBe("Hello. First");
  await send(root);
  await until(() => submit.mock.calls.length);
  await pause();
  expect(create.mock.calls[1]).toEqual(create.mock.calls[0]);
  expect(create.mock.calls[0][2]).toEqual({ name: "Hello", cwd: "/home/owner/shop" });

  press(window, { code: "KeyN", metaKey: true });
  await until(() => field(root));
  type(root, "Hello. Second");
  await send(root);
  await until(() => submit.mock.calls.length === 2);
  expect(create.mock.calls[2][1]).not.toBe(create.mock.calls[0][1]);
});

test("the new conversation opened early keeps what the owner types there; the message goes with its own files", async () => {
  let release!: () => void;
  Object.assign(window.go.main.App, { StageDropped: () => new Promise((r) => (release = () => r(staged("s1", "a.txt")))) });
  const root = await mount();
  const { onDrop } = await import("../src/media/attachments");
  onDrop(["/tmp/a.txt"]);
  type(root, "Hello");
  await send(root);
  await until(() => release);
  const { refreshList, selectConversation } = await import("../src/shell/data");
  const { activeStore } = await import("../src/state/profile");
  await refreshList(activeStore.value);
  selectConversation("new");
  const area = await until(() => root.querySelector<HTMLTextAreaElement>(".conversation-pane .composer textarea"));
  area.value = "a new draft";
  area.dispatchEvent(new Event("input", { bubbles: true }));
  release();
  await until(() => submit.mock.calls.length);
  await pause();
  expect(submit.mock.calls.map((c) => c.slice(2, 6))).toEqual([["new", "Hello", "follow_up", ["s1"]]]);
  expect(root.querySelector<HTMLTextAreaElement>(".conversation-pane .composer textarea")!.value).toBe("a new draft");
});

const failure = (root: HTMLElement) => until(() => root.querySelector(".composer-hint.error")?.textContent);

test("a refused message stays on the screen, also after a reload, and goes into the same conversation", async () => {
  submit.mockImplementationOnce(() => refuse({ code: "invalid_request", message: "too long" }));
  let root = await mount();
  type(root, "Hello. The second sentence.");
  await send(root);
  expect(await failure(root)).toBe("The message was not sent: too long");
  root = await reload();
  expect(field(root).value).toBe("Hello. The second sentence.");
  type(root, "Shorter.");
  await send(root);
  await until(() => submit.mock.calls.length === 2);
  expect(create).toHaveBeenCalledTimes(1);
  expect(submit.mock.calls[1].slice(2, 4)).toEqual(["new", "Shorter."]);
  expect(submit.mock.calls[1][1]).not.toBe(submit.mock.calls[0][1]);
});

test("after a lost answer the same message is posted again as it was, with its files, also after a reload", async () => {
  Object.assign(window.go.main.App, { StageDropped: () => staged("s1", "a.txt") });
  submit.mockImplementationOnce(() => refuse({ code: "unavailable", message: "Connection lost.", retryable: true }));
  let root = await mount();
  const { onDrop } = await import("../src/media/attachments");
  onDrop(["/tmp/a.txt"]);
  await send(root);
  expect(await failure(root)).toBe("Connection lost.");
  root = await reload();
  expect(root.textContent).toContain("It is not known whether this message arrived in “a.txt”");
  expect(root.querySelector(".attach-error")).toBeNull();
  await send(root);
  await until(() => submit.mock.calls.length === 2);
  expect(submit.mock.calls[1]).toEqual(submit.mock.calls[0]);
  expect(submit.mock.calls[0][5]).toEqual(["s1"]);
  expect(create).toHaveBeenCalledTimes(1);
});

test("a message without a known outcome is fixed; changed, it is a new one whose files are taken again", async () => {
  const lost = () => Promise.reject(new Error("the body of the answer did not come"));
  const pathStage = vi.fn<Bound>(() => staged("s-path", "b.txt"));
  let n = 0;
  const pasteStage = vi.fn<Bound>(() => reply({ id: `s-paste-${++n}`, name: "shot.png", mime: "image/png", bytes: 3, inline: true }));
  Object.assign(window.go.main.App, { StageDropped: pathStage, StageClipboardFile: pasteStage });
  submit.mockImplementationOnce(lost).mockImplementationOnce(lost);
  const root = await mount();
  const { onDrop } = await import("../src/media/attachments");
  paste(root, "shot.png");
  onDrop(["/tmp/b.txt"]);
  type(root, "Move files");
  await send(root);
  await failure(root);
  expect(field(root).readOnly).toBe(true);
  onDrop(["/tmp/c.txt"]);
  expect(names(root)).toHaveLength(2);
  expect(root.querySelector<HTMLButtonElement>("[aria-label='Remove b.txt']")!.disabled).toBe(true);
  await send(root);
  await until(() => submit.mock.calls.length === 2);
  expect(submit.mock.calls[1]).toEqual(submit.mock.calls[0]);

  await until(() => root.textContent!.includes("Change it"));
  click(root, "Change it");
  await until(() => !field(root).readOnly);
  expect(names(root)).toEqual(["shot.png"]);
  expect(root.querySelector(".attach-error")!.textContent).toContain("Attach them again");
  type(root, "Do not move files");
  await send(root);
  await until(() => submit.mock.calls.length === 3);
  expect(submit.mock.calls[2].slice(2, 6)).toEqual(["new", "Do not move files", "follow_up", ["s-paste-2"]]);
  expect(submit.mock.calls[2][1]).not.toBe(submit.mock.calls[0][1]);
  expect(create).toHaveBeenCalledTimes(1);
});

test.each(["internal", "unauthorized", "unavailable", "stale_generation"])("%s does not say that the message was refused", async (code) => {
  submit.mockImplementationOnce(() => refuse({ code, message: "x" }));
  const root = await mount();
  type(root, "Hello");
  await send(root);
  await failure(root);
  await send(root);
  await until(() => submit.mock.calls.length === 2);
  expect(submit.mock.calls[1]).toEqual(submit.mock.calls[0]);
});

test("a conversation deleted before its message came: the message stays and the next Send starts another one", async () => {
  submit.mockImplementationOnce(() => refuse({ code: "not_found", message: "conversation not found" }));
  const root = await mount();
  type(root, "Hello");
  await send(root);
  expect(await failure(root)).toContain("was deleted");
  expect(field(root).value).toBe("Hello");
  await send(root);
  await until(() => submit.mock.calls.length === 2);
  expect(create.mock.calls[1][1]).not.toBe(create.mock.calls[0][1]);
});

test("files that a reload lost: ⌘N keeps the creation, the files are asked for again; an emptied field gives it up", async () => {
  listed = [conversation("c1", { cwd: "/home/owner/shop" })];
  let hang = true;
  const app = { StageDropped: () => (hang ? new Promise(() => {}) : staged("s1", "a.txt")) };
  Object.assign(window.go.main.App, app);
  let root = await mount(".conv-row");
  const start = async () => {
    press(window, { code: "KeyN", metaKey: true });
    await until(() => field(root));
  };
  if (!field(root)) await start();
  (await import("../src/media/attachments")).onDrop(["/tmp/a.txt"]);
  await send(root);
  await until(() => create.mock.calls.length);
  await pause();
  hang = false;
  root = await reload(".conv-row");
  if (!field(root)) await start();
  expect(root.querySelector(".attach-error")!.textContent).toContain("Attach them again");
  (await import("../src/media/attachments")).onDrop(["/tmp/a.txt"]);
  await send(root);
  await until(() => submit.mock.calls.length);
  expect(create).toHaveBeenCalledTimes(1);

  const { startDraft, startScope, updateStart } = await import("../src/start/draft");
  const { activeStore } = await import("../src/state/profile");
  const scope = startScope(activeStore.value);
  await until(() => !startDraft(scope).busy);
  await start();
  type(root, "Never mind");
  updateStart(scope, { attempt: { about: "x", choice: "{}", request: "r", payload: { name: "x" }, created: "new" } });
  type(root, "");
  expect(startDraft(scope).attempt).toBeNull();
});

test("without storage the text stays on the screen and nothing is sent", async () => {
  const root = await mount();
  const full = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
    throw new Error("quota");
  });
  type(root, "Long text");
  await send(root);
  await until(() => root.querySelector(".composer-hint.error"));
  full.mockRestore();
  expect(root.querySelector(".composer-hint.error")!.textContent).toContain("Free up local storage");
  expect(field(root).value).toBe("Long text");
  expect(create).not.toHaveBeenCalled();
});

test("an answer that comes after another home was attached changes only the draft it belongs to", async () => {
  let release!: () => void;
  create.mockImplementationOnce((_p, rid) => new Promise((r) => (release = () => r(reply({ request_id: rid, conversation_id: "new", status: "settled" })))));
  const root = await mount();
  const { startDraft, startScope, updateStart } = await import("../src/start/draft");
  const { home, activeStore } = await import("../src/state/profile");
  const { adopt } = await import("../src/bridge/events");
  const first = startScope(activeStore.value);
  type(root, "Hello");
  await send(root);
  await until(() => release);
  adopt(2);
  home.value = { home: "/tmp/other", generation: 2, connection: "connected" };
  const second = startScope(activeStore.value);
  updateStart(second, { text: "other", busy: true });
  release();
  await until(() => !startDraft(first).busy);
  expect(startDraft(first)).toMatchObject({ text: "Hello" });
  expect(startDraft(second)).toMatchObject({ text: "other", busy: true });
  expect(submit).not.toHaveBeenCalled();
});

test.each([{ shiftKey: true }, { metaKey: true }])("a new line by %o changes neither a message on its way nor one without a known outcome", async (keys) => {
  let release!: () => void;
  create.mockImplementationOnce((_p, rid, payload) => new Promise((r) => (release = () => {
    listed.push(conversation("new", { name: payload.name, title: payload.name }));
    r(reply({ request_id: rid, conversation_id: "new", status: "settled" }));
  })));
  submit.mockImplementationOnce(() => refuse({ code: "unavailable", message: "Connection lost.", retryable: true })).mockImplementationOnce(() => refuse({ code: "invalid_request", message: "bad JSON" }));
  const root = await mount();
  const newline = () => {
    field(root).select();
    press(field(root), { key: "Enter", ...keys });
    // A field that takes the text all the same.
    field(root).value = "\n";
    field(root).dispatchEvent(new Event("input", { bubbles: true }));
    expect(field(root).value).toBe("Move files");
  };
  type(root, "Move files");
  await send(root);
  await until(() => release);
  newline();
  release();
  await failure(root);
  newline();
  // A refusal of the repeat says nothing about the first post: the id stays.
  await send(root);
  await until(() => root.querySelector(".composer-hint.error")?.textContent === "bad JSON");
  expect(field(root).readOnly).toBe(true);
  await send(root);
  await until(() => submit.mock.calls.length === 3);
  expect(submit.mock.calls[0].slice(2, 4)).toEqual(["new", "Move files"]);
  expect(submit.mock.calls[2]).toEqual(submit.mock.calls[0]);
  expect(submit.mock.calls[1]).toEqual(submit.mock.calls[0]);
});

test("a sent message opens its conversation although events arrive while the list of an agent with more pages is read", async () => {
  const { onEnvelope } = await import("../src/shell/data");
  let passes = 0;
  window.go.main.App.Conversations = (_p, _origin, _limit, cursor) => {
    if (cursor !== "older") return reply({ conversations: [conversation("busy")], next_cursor: "older" });
    if (submit.mock.calls.length && ++passes < 20) {
      onEnvelope({ generation: 1, profile_id: "default", event: { seq: 1, cursor: "1", profile_id: "default", conversation_id: "busy", kind: "run.started", payload: {} } } as never);
    }
    return reply({ conversations: listed });
  };
  const root = await mount();
  type(root, "Hello");
  await send(root);
  await until(() => submit.mock.calls.length);
  await until(() => root.querySelector(".conversation-pane"));
  expect(root.querySelector(".composer-hint.error")).toBeNull();
});

test.each(["missing", "overtaken"])("the last conversation is restored with the first list or not at all: %s", async (how) => {
  localStorage.setItem("stead.lastConversation.v1", JSON.stringify({ [JSON.stringify(["/tmp/home", "default"])]: "last" }));
  const seen = vi.fn<Bound>(() => reply({}));
  let second!: () => void;
  let pass = 0;
  const failed = conversation("last", { attention: { failed_run: "r2" }, last_run: { id: "r2", status: "failed" } });
  Object.assign(window.go.main.App, {
    Seen: seen,
    Conversations: async (_p: unknown, _o: unknown, _l: unknown, cursor: string) => {
      const { onEnvelope } = await import("../src/shell/data");
      if (!cursor && ++pass === 2) await new Promise<void>((r) => (second = r));
      if (pass > 1) return reply({ conversations: [failed, conversation("a")] });
      if (!cursor) return reply({ conversations: [conversation("a"), ...(how === "overtaken" ? [conversation("last")] : [])], next_cursor: "p2" });
      onEnvelope({ generation: 1, profile_id: "default", event: { seq: 1, cursor: "1", profile_id: "default", conversation_id: "last", kind: "run.finished", payload: { status: "failed" } } } as never);
      return reply({ conversations: [conversation("b")] });
    },
  });
  const root = await mount();
  type(root, "do not move me");
  await until(() => second);
  second();
  await until(() => root.textContent!.includes("My last"));
  await pause();
  expect(field(root)?.value).toBe("do not move me");
  expect(seen).not.toHaveBeenCalled();
});

test("the last conversation is restored from a quiet first list", async () => {
  localStorage.setItem("stead.lastConversation.v1", JSON.stringify({ [JSON.stringify(["/tmp/home", "default"])]: "last" }));
  listed = [conversation("a"), conversation("last")];
  const root = await mount(".conversation-pane");
  expect(root.querySelector(".conversation-pane")!.textContent).toContain("My last");
});

test("tools chosen before the first message are in the creation; an API model hides and keeps them", async () => {
  const app = window.go.main.App as Record<string, unknown>;
  app.Info = () => reply({ product: "Stead", protocol_version: 2, capabilities: ["conversation.create", "input.submit", "native_tools.set"], default_model: { provider: "claude-cli", model: "opus" } }, "");
  app.Profiles = () => reply({ profiles: [{ id: "default", name: "Stead", model: "claude-cli/opus" }] }, "");
  app.NativeTools = () => reply({ tools: [{ name: "Artifact" }, { name: "WebSearch" }] });
  app.NativeConnectors = () => reply({ tools: [{ name: "claude.ai Notes" }] });
  app.SetNativeTool = vi.fn();
  app.Models = () => reply({ models: [{ provider: "claude-cli", id: "opus", name: "CLI Opus", context_window: 1, input: ["text"], reasoning: false }, { provider: "openai-codex", id: "astra", name: "Astra", context_window: 1, input: ["text"], reasoning: false }] }, "");
  const root = await mount();
  type(root, "Draw it");
  (await until(() => root.querySelector<HTMLButtonElement>(".chip-native"))).click();
  (await until(() => root.querySelector<HTMLButtonElement>("[data-tool=Artifact]"))).click();
  (await until(() => root.querySelector<HTMLButtonElement>("[data-tool='claude.ai Notes']"))).click();
  await until(() => root.querySelector(".chip-native")?.textContent === "Tools · 2");
  press(document.activeElement!, { key: "Escape" });
  // To an API model: not shown, not sent.
  const pick = async (name: string) => {
    root.querySelector<HTMLButtonElement>(".chip-model")!.click();
    (await until(() => [...root.querySelectorAll<HTMLElement>("[role=option]")].find((o) => o.textContent!.includes(name)))).click();
    await until(() => !root.querySelector(".picker"));
  };
  await pick("Astra");
  await until(() => !root.querySelector(".chip-native"));
  create.mockImplementationOnce(() => refuse({ code: "internal", message: "Not now." }));
  await send(root);
  await until(() => root.querySelector(".composer-hint.error"));
  expect(create.mock.calls[0][2]).toEqual({ name: "Draw it", provider: "openai-codex", model: "astra" });
  // And back: the same choice, in the creation, before the message.
  await pick("CLI Opus");
  await until(() => root.querySelector(".chip-native")?.textContent === "Tools · 2");
  await send(root);
  await until(() => submit.mock.calls.length);
  expect(create.mock.calls[1][2]).toEqual({ name: "Draw it", provider: "claude-cli", model: "opus", native_tools: ["Artifact", "claude.ai Notes"] });
  expect(create.mock.invocationCallOrder[1]).toBeLessThan(submit.mock.invocationCallOrder[0]);
  expect(app.SetNativeTool).not.toHaveBeenCalled();
});

test("a creation without an answer stays the same one when the default model changes; one that is refused is made anew", async () => {
  const app = window.go.main.App as Record<string, unknown>;
  let model = "claude-cli/opus";
  app.Info = () => reply({ product: "Stead", protocol_version: 2, capabilities: ["conversation.create", "input.submit", "native_tools.set"], default_model: { provider: "claude-cli", model: "opus" } }, "");
  app.Profiles = () => reply({ profiles: [{ id: "default", name: "Stead", model }] }, "");
  app.NativeTools = () => reply({ tools: [{ name: "Artifact" }] });
  app.NativeConnectors = () => reply({ tools: [] });
  let root = await mount();
  type(root, "Draw it");
  (await until(() => root.querySelector<HTMLButtonElement>(".chip-native"))).click();
  (await until(() => root.querySelector<HTMLButtonElement>("[data-tool=Artifact]"))).click();
  await until(() => root.querySelector(".chip-native")?.textContent === "Tools · 1");
  create.mockImplementationOnce(() => refuse({ code: "unavailable", message: "Connection lost.", retryable: true }));
  await send(root);
  await until(() => root.querySelector(".composer-hint.error"));
  // A reload, and another device has chosen an API model as the default.
  dispose!();
  document.body.innerHTML = "";
  vi.resetModules();
  model = "anthropic/opus";
  root = await mount();
  expect(field(root).value).toBe("Draw it");
  create.mockImplementationOnce(() => refuse({ code: "invalid_request", message: "native_tools need a conversation on claude-cli" }));
  await send(root);
  await until(() => create.mock.calls.length === 2 && root.querySelector(".composer-hint.error"));
  expect(create.mock.calls[1]).toEqual(create.mock.calls[0]);
  await send(root);
  await until(() => submit.mock.calls.length);
  expect(create.mock.calls[2][1]).not.toBe(create.mock.calls[0][1]);
  expect(create.mock.calls[2][2]).toEqual({ name: "Draw it" });
});

test("a daemon without native tools is not sent any", async () => {
  const app = window.go.main.App as Record<string, unknown>;
  app.Profiles = () => reply({ profiles: [{ id: "default", name: "Stead", model: "claude-cli/opus" }] }, "");
  localStorage.clear();
  const root = await mount();
  const { startScope, updateStart } = await import("../src/start/draft");
  const { activeStore } = await import("../src/state/profile");
  updateStart(startScope(activeStore.value), { tools: ["Artifact"] });
  type(root, "Draw it");
  expect(root.querySelector(".chip-native")).toBeNull();
  await send(root);
  await until(() => submit.mock.calls.length);
  expect(create.mock.calls[0][2]).toEqual({ name: "Draw it" });
});

test("another choice of tools after a creation without an answer is a new creation", async () => {
  const app = window.go.main.App as Record<string, unknown>;
  app.Info = () => reply({ product: "Stead", protocol_version: 2, capabilities: ["conversation.create", "input.submit", "native_tools.set"], default_model: { provider: "claude-cli", model: "opus" } }, "");
  app.Profiles = () => reply({ profiles: [{ id: "default", name: "Stead", model: "claude-cli/opus" }] }, "");
  app.NativeTools = () => reply({ tools: [{ name: "Artifact" }, { name: "WebSearch" }] });
  app.NativeConnectors = () => reply({ tools: [] });
  const root = await mount();
  const choose = async (tool: string, label: string) => {
    if (!root.querySelector(".native-pop")) (await until(() => root.querySelector<HTMLButtonElement>(".chip-native"))).click();
    (await until(() => root.querySelector<HTMLButtonElement>(`[data-tool=${tool}]`))).click();
    await until(() => root.querySelector(".chip-native")?.textContent === label);
  };
  type(root, "Draw it");
  await choose("Artifact", "Tools · 1");
  create.mockImplementationOnce(() => refuse({ code: "unavailable", message: "Connection lost.", retryable: true }));
  await send(root);
  await until(() => root.querySelector(".composer-hint.error"));
  await choose("WebSearch", "Tools · 2");
  await send(root);
  await until(() => submit.mock.calls.length);
  expect(create.mock.calls[1][1]).not.toBe(create.mock.calls[0][1]);
  expect(create.mock.calls[1][2].native_tools).toEqual(["Artifact", "WebSearch"]);
});
