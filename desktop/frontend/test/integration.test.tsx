// FE-12 integration: the entry mounts the shell with the composer in its slot,
// the model picker opens from ⌘⇧M and `/model`, read-only conversations get no
// chips, and the New conversation sheet asks Go for the working directory.
import { afterEach, beforeEach, expect, onTestFinished, test, vi, type Mock } from "vitest";
import type { CatalogModel, Conversation, Envelope } from "../src/bridge/types";

const handlers: ((e: Envelope) => void)[] = [];
const models: CatalogModel[] = [
  { provider: "anthropic", id: "claude-opus-5-5", name: "Claude Opus 5.5", context_window: 200_000, input: ["text"], reasoning: true, thinking_levels: ["low", "medium"] },
  { provider: "openai-codex", id: "gpt-6-astra", name: "Astra 6", context_window: 400_000, input: ["text"], reasoning: true, thinking_levels: ["medium"] },
];
const conversation = (id: string, over: Partial<Conversation> = {}): Conversation => ({
  id,
  title: id,
  origin: "local",
  writable: true,
  model: { provider: "anthropic", model: "claude-opus-5-5", thinking: "medium" },
  active: false,
  last_activity_at: new Date().toISOString(),
  ...over,
});
const conversations = [
  conversation("c1", { title: "stead-dev", cwd: "/tmp/proj" }),
  conversation("c3", { title: "DM", origin: "slack" }),
  conversation("c4", { title: "busy", active: true }),
  conversation("c5", { title: "waiting", queued: 2 }),
];

type Bound = (...args: unknown[]) => Promise<unknown>;
let setModel: Mock<Bound>;
let chooseDirectory: Mock<Bound>;
let dispose: (() => void) | null = null;

beforeEach(() => {
  vi.resetModules();
  localStorage.clear();
  window.innerWidth = 1280;
  handlers.length = 0;
  const reply = (data: unknown, profile = "default") => Promise.resolve({ generation: 1, profile_id: profile, data: structuredClone(data) });
  setModel = vi.fn<Bound>((_p, rid, conv) => reply({ request_id: rid, command_id: "m", type: "model.set", conversation_id: conv, status: "settled" }));
  chooseDirectory = vi.fn<Bound>(() => Promise.resolve("/home/owner/picked"));
  window.runtime = { EventsOn: (_name, fn) => (handlers.push(fn), () => handlers.splice(handlers.indexOf(fn), 1)) };
  window.go = {
    main: {
      App: {
        Home: () => Promise.resolve({ home: "/tmp/home", generation: 1, connection: "connected" }),
        Profiles: () => reply({ profiles: [{ id: "default", name: "Stead" }] }, ""),
        Info: () =>
          reply(
            {
              product: "Stead",
              protocol_version: 2,
              capabilities: ["conversation.create", "input.submit", "model.set"],
              default_model: { provider: "openai-codex", model: "gpt-6-astra" },
            },
            "",
          ),
        Conversations: () => reply({ conversations }),
        Models: () => reply({ models }, ""),
        SetModel: setModel,
        ChooseDirectory: chooseDirectory,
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
  for (let i = 0; i < 200; i++) {
    const v = fn();
    if (v) {
      return v;
    }
    await new Promise((r) => setTimeout(r, 5));
  }
  throw new Error("timed out");
}

async function mount() {
  const { boot } = await import("../src/main");
  const root = document.createElement("div");
  document.body.appendChild(root);
  dispose = boot(root);
  await until(() => root.querySelector(".conv-row"));
  return root;
}

async function openConversation(root: HTMLElement, id: string) {
  root.querySelector<HTMLButtonElement>(`.conv-row[data-id="${id}"]`)!.click();
  await until(() => root.querySelector(`.conversation-pane`));
}

function typeInto(area: HTMLTextAreaElement, text: string) {
  area.value = text;
  area.dispatchEvent(new Event("input", { bubbles: true }));
}

const enter = (el: Element) => el.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
const picker = (root: HTMLElement) => root.querySelector<HTMLElement>(".picker");
const search = (root: HTMLElement) => root.querySelector<HTMLInputElement>(".picker-search");

test("the shell mounts with the composer and model chips in the composer slot", async () => {
  const root = await mount();
  expect(root.querySelector(".shell .sidebar")).not.toBeNull();
  await openConversation(root, "c1");
  const area = await until(() => root.querySelector<HTMLTextAreaElement>(".composer-slot .composer textarea"));
  expect(area.getAttribute("autocorrect")).toBe("off");
  const row = root.querySelector(".composer-slot .composer-row")!;
  expect(row.querySelector(".chip-model")!.textContent).toBe("claude-opus-5-5");
  expect(row.querySelector(".chip-thinking")!.textContent).toBe("medium");
  expect(row.querySelector(".send")!.textContent).toBe("Send");

  // Drafts persist per profile and conversation, and never enter diagnostics.
  typeInto(area, "secret draft body");
  expect(localStorage.getItem("stead.composer.v1/default/c1")).toContain("secret draft body");
  const { diagnostics } = await import("../src/shell/sheets");
  expect(diagnostics()).not.toContain("secret draft body");
});

test("⌘⇧M opens the picker and Esc returns focus to the composer", async () => {
  const root = await mount();
  await openConversation(root, "c1");
  const area = await until(() => root.querySelector<HTMLTextAreaElement>(".composer textarea"));
  area.focus();
  area.dispatchEvent(new KeyboardEvent("keydown", { code: "KeyM", key: "M", metaKey: true, shiftKey: true, bubbles: true, cancelable: true }));
  const input = await until(() => search(root));
  await until(() => document.activeElement === input);
  expect(input.value).toBe("");
  input.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
  await until(() => !picker(root));
  expect(document.activeElement).toBe(area);
});

test("/model opens the picker prefilled; an exact id sets the model directly", async () => {
  const root = await mount();
  await openConversation(root, "c1");
  const area = await until(() => root.querySelector<HTMLTextAreaElement>(".composer textarea"));

  typeInto(area, "/model astra");
  enter(area);
  const input = await until(() => search(root));
  expect(input.value).toBe("astra");
  expect(area.value).toBe("");
  await until(() => root.querySelector("[role=option][aria-selected=true] .picker-name")?.textContent === "Astra 6");
  enter(input);
  await until(() => setModel.mock.calls.length === 1 && !picker(root));
  expect(setModel.mock.calls[0].slice(2)).toEqual(["c1", "openai-codex", "gpt-6-astra", "medium"]);

  typeInto(area, "/model anthropic/claude-opus-5-5");
  enter(area);
  await until(() => setModel.mock.calls.length === 2);
  expect(setModel.mock.calls[1].slice(2)).toEqual(["c1", "anthropic", "claude-opus-5-5", ""]);
  await until(() => root.querySelector(".chip-model.pending")?.textContent === "claude-opus-5-5");
  expect(picker(root)).toBeNull();
});

test("picker A, exact /model B, picker A again: no spent request id is reused, so A ends active", async () => {
  // Like the host: a request id seen before returns its old receipt and applies nothing.
  const seen = new Set<unknown>();
  let actual = "claude-opus-5-5";
  setModel.mockImplementation((_p, rid, conv, _provider, model) => {
    if (!seen.has(rid)) {
      seen.add(rid);
      actual = model as string;
    }
    return Promise.resolve({ generation: 1, profile_id: "default", data: { request_id: rid, command_id: "m", type: "model.set", conversation_id: conv, status: "settled" } });
  });
  const root = await mount();
  await openConversation(root, "c1");
  const area = await until(() => root.querySelector<HTMLTextAreaElement>(".composer textarea"));
  const viaPicker = async (n: number) => {
    typeInto(area, "/model astra");
    enter(area);
    const input = await until(() => search(root));
    await until(() => root.querySelector("[role=option][aria-selected=true] .picker-name")?.textContent === "Astra 6");
    enter(input);
    await until(() => setModel.mock.calls.length === n && !picker(root));
  };
  await viaPicker(1);
  typeInto(area, "/model anthropic/claude-opus-5-5");
  enter(area);
  await until(() => setModel.mock.calls.length === 2);
  await until(() => root.querySelector(".chip-model")?.textContent === "claude-opus-5-5");
  await viaPicker(3);
  expect(setModel.mock.calls.map((c) => c[4])).toEqual(["gpt-6-astra", "claude-opus-5-5", "gpt-6-astra"]);
  expect(new Set(setModel.mock.calls.map((c) => c[1])).size).toBe(3);
  expect(actual).toBe("gpt-6-astra");
  await until(() => root.querySelector(".chip-model")?.textContent === "gpt-6-astra");
});

test("a Slack conversation is writable here and says its replies stay local", async () => {
  const root = await mount();
  root.querySelector<HTMLButtonElement>(".sect.fold")!.click(); // Slack starts folded
  await until(() => root.querySelector('.conv-row[data-id="c3"]'));
  await openConversation(root, "c3");
  await until(() => root.querySelector(".composer textarea"));
  expect(root.querySelector(".composer-slot .readonly")).toBeNull();
  expect([...root.querySelectorAll(".composer .composer-hint")].map((p) => p.textContent)).toEqual(["Slack conversation · replies here stay local"]);
});

test("a running Slack conversation queues local input instead of steering", async () => {
  conversations.push(conversation("c6", { title: "busy DM", origin: "slack", active: true }));
  onTestFinished(() => void conversations.pop());
  const root = await mount();
  await openConversation(root, "c4");
  await until(() => root.querySelector(".composer .send")?.textContent === "Steer");
  root.querySelector<HTMLButtonElement>(".sect.fold")!.click(); // Slack starts folded
  await until(() => root.querySelector('.conv-row[data-id="c6"]'));
  await openConversation(root, "c6");
  await until(() => root.querySelector(".composer .send")?.textContent === "Queue");
  expect(root.querySelector(".composer-keys")!.textContent).toBe("↵ Queue");
});

test("/new opens the sheet with the name and Choose… asks Go for the directory", async () => {
  const root = await mount();
  await openConversation(root, "c1");
  const area = await until(() => root.querySelector<HTMLTextAreaElement>(".composer textarea"));
  typeInto(area, "/new release notes");
  enter(area);
  const sheet = await until(() => root.querySelector<HTMLElement>(".create"));
  expect(sheet.querySelector<HTMLInputElement>(".field input")!.value).toBe("release notes");
  const cwd = sheet.querySelector<HTMLInputElement>("#create-cwd")!;
  expect(cwd.value).toBe("/tmp/proj");
  sheet.querySelector<HTMLButtonElement>(".choose-dir")!.click();
  await until(() => cwd.value === "/home/owner/picked");
  expect(chooseDirectory).toHaveBeenCalledTimes(1);
});

test("the Now count is running conversations plus conversations with queued input", async () => {
  const root = await mount();
  const now = [...root.querySelectorAll(".nav-item")].find((b) => b.textContent?.startsWith("Now"))!;
  await until(() => now.querySelector(".count")?.textContent === "2");
});

test("a conversation with only a shell left is active in the list and counted by Now; ⌥⌘↓ follows the shown order", async () => {
  const app = window.go.main.App as Record<string, Bound>;
  const infoOf = app.Info;
  app.Info = async () => {
    const r = (await infoOf()) as { data: { capabilities: string[] } };
    r.data.capabilities.push("profile.work", "profile.shells");
    return r;
  };
  app.ProfileWork = () => Promise.resolve({ generation: 1, profile_id: "default", data: { trees: [] } });
  app.ProfileShells = () => Promise.resolve({ generation: 1, profile_id: "default", data: { shells: [{ id: "s", conversation_id: "c1", command: "sleep", running: true }] } });
  const root = await mount();
  const row = await until(() => root.querySelector<HTMLElement>('[role=group][aria-label="Active"] .conv-row[data-id="c1"]'));
  expect(row.querySelector(".lead .dot")!.className).toBe("dot run");
  const now = [...root.querySelectorAll(".nav-item")].find((b) => b.textContent?.startsWith("Now"))!;
  expect(now.querySelector(".count")?.textContent).toBe("3");
  const shown = [...root.querySelectorAll<HTMLElement>(".conv-row")].map((r) => r.dataset.id);
  await openConversation(root, shown[0]!);
  window.dispatchEvent(new KeyboardEvent("keydown", { code: "ArrowDown", key: "ArrowDown", metaKey: true, altKey: true, bubbles: true, cancelable: true }));
  await until(() => root.querySelector(`.conv-row[data-id="${shown[1]}"][aria-selected="true"]`));
});
