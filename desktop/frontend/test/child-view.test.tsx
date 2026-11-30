// Open a subagent's conversation from its side panel (a ledger row or
// a Now row opens the panel), read-only, with a breadcrumb back to the parent
// and live header updates.
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { adopt } from "../src/bridge/events";
import type { Conversation, Envelope, Info } from "../src/bridge/types";
import { App } from "../src/shell/app";
import { info, onEnvelope, selectConversation } from "../src/shell/data";
import { slots } from "../src/shell/slots";
import { SidePanel } from "../src/panel";
import { openPanel, panelStack } from "../src/panel/state";
import { section, windowWidth } from "../src/shell/state";
import { connection, home, profileStore } from "../src/state/profile";
import { configureTranscriptAPI } from "../src/state/transcript";
import { installWork } from "../src/work/index";

const fsModule = "node:fs";
const { readFileSync } = (await import(fsModule)) as { readFileSync(path: string, encoding: "utf8"): string };
const fixture = (name: string) => JSON.parse(readFileSync(`../../internal/localapi/fixtures/${name}.json`, "utf8"));

// The panel previews the child transcript; this test only needs it to stay loading.
const never = () => new Promise<never>(() => {});
configureTranscriptAPI(() => ({ snapshot: never, before: never, after: never }));

const rootID = "c0ffee00000000000000000000000001";
const researcher = "c4110000000000000000000000000003";
const summarizer = "c4110000000000000000000000000004";

type Handler = (...args: unknown[]) => Promise<unknown>;
let app: Record<string, ReturnType<typeof vi.fn<Handler>>>;
let root: HTMLElement;
let uninstall: () => void;
let headers: Record<string, Partial<Conversation>>;

const reply = (data: unknown) => Promise.resolve({ generation: 1, profile_id: "default", data: structuredClone(data) });
const child = (id: string, title: string, parent: string, over: Partial<Conversation> = {}): Conversation => ({
  id,
  title,
  origin: "child",
  writable: false,
  parent_id: parent,
  model: { provider: "codex", model: "gpt-5.5" },
  active: false,
  ...over,
});

beforeEach(() => {
  headers = {
    [researcher]: child(researcher, "researcher", rootID, { active: true, last_run: { id: "run-r", status: "running" } }),
    [summarizer]: child(summarizer, "summarizer", researcher, { last_run: { id: "run-s", status: "completed" } }),
  };
  app = {
    Work: vi.fn<Handler>((_p, id) => reply(id === rootID ? fixture("work") : { root_id: id, agents: [] })),
    ProfileWork: vi.fn<Handler>(() => reply({ trees: [fixture("work")] })),
    ProfileShells: vi.fn<Handler>(() => reply({ shells: [] })),
    Snapshot: vi.fn<Handler>((_p, id) => reply({ version: "v", conversation: headers[id as string], queue: { pending: 0, steer_pending: 0, items: [] }, rows: [], has_more: false })),
  };
  window.runtime = { EventsOn: () => () => undefined };
  window.go = { main: { App: app as unknown as Record<string, Handler> } };
  adopt(1);
  home.value = { home: "/tmp/home", generation: 1, connection: "connected" };
  connection.value = "connected";
  info.value = fixture("info") as Info;
  windowWidth.value = 1280;
  const store = profileStore("default");
  store.conversations.value = [
    { id: rootID, title: "inbox", origin: "local", writable: true, model: { provider: "codex", model: "gpt-5.5" }, active: false },
  ];
  store.selected.value = rootID;
  store.childPath.value = [];
  section.value = "conversations";
  panelStack.value = [];
  slots.panel = SidePanel;
  slots.transcript = ({ conversation }) => <div class="stand-in-transcript">rows of {conversation.id}</div>;
  slots.composer = () => <textarea class="stand-in-composer" />;
  uninstall = installWork();
  root = document.createElement("div");
  document.body.appendChild(root);
});

afterEach(() => {
  render(null, root);
  root.remove();
  uninstall();
  panelStack.value = [];
  delete slots.panel;
});

async function flush() {
  for (let round = 0; round < 5; round++) {
    await act(async () => {
      for (let i = 0; i < 10; i++) {
        await Promise.resolve();
      }
    });
  }
}

async function click(el: Element) {
  await act(() => {
    (el as HTMLElement).click();
  });
  await flush();
}

async function mount() {
  await act(() => {
    render(<App />, root);
  });
  await flush();
}

const store = () => profileStore("default");
const button = (label: string) => Array.from(root.querySelectorAll("button")).find((b) => b.textContent?.trim() === label)!;
const crumbs = () => Array.from(root.querySelectorAll(".crumbs .crumb")).map((b) => b.textContent);
const heading = () => root.querySelector(".page-h h1")?.textContent;

/** openFromPanel is what a subagent row does (transcript ledger, Now): the side panel on the child, then Open conversation. */
async function openFromPanel(conversationId: string, childId: string) {
  await act(() => openPanel({ kind: "subagent", conversationId, childId }));
  await flush();
  expect(root.querySelector(".panel .ptitle")).not.toBeNull();
    await click(button("Open conversation"));
}

test("Open conversation on a nested subagent's panel opens it read-only with the path to it", async () => {
  await mount();
  await openFromPanel(rootID, summarizer);
  expect(app.Work).toHaveBeenCalledWith("default", rootID);
  expect(store().selected.value).toBe(rootID);
  expect(store().childPath.value.map((c) => c.id)).toEqual([researcher, summarizer]);
  expect(app.Snapshot).toHaveBeenCalledWith("default", summarizer, 1);
  expect(heading()).toBe("summarizer");
  expect(crumbs()).toEqual(["inbox", "researcher"]);
  expect(root.querySelector(".stand-in-transcript")!.textContent).toBe(`rows of ${summarizer}`);
  expect(root.querySelector(".stand-in-composer")).toBeNull();
  expect(root.querySelector(".composer-slot .readonly")!.textContent).toBe("Subagent of researcher·Open parent");
});

test("the breadcrumb goes back one level, then to the root and its composer", async () => {
  await mount();
  await openFromPanel(rootID, summarizer);
  await click(root.querySelectorAll(".crumbs .crumb")[1]);
  expect(store().childPath.value.map((c) => c.id)).toEqual([researcher]);
  expect(heading()).toBe("researcher");
  expect(crumbs()).toEqual(["inbox"]);
  await click(root.querySelector(".crumbs .crumb")!);
  expect(store().childPath.value).toEqual([]);
  expect(heading()).toBe("inbox");
  expect(root.querySelector(".crumbs")).toBeNull();
  expect(root.querySelector(".stand-in-composer")).not.toBeNull();
});

test("Open parent on the read-only line goes up one level", async () => {
  await mount();
  await openFromPanel(rootID, summarizer);
  await click(button("Open parent"));
  expect(store().childPath.value.map((c) => c.id)).toEqual([researcher]);
  expect(root.querySelector(".composer-slot .readonly")!.textContent).toBe("Subagent of inbox·Open parent");
});

test("Stop subagent in the panel does not open it; a conversation pick from the list clears the path", async () => {
  app.CancelAgent = vi.fn<Handler>((_p, rid) => reply({ request_id: rid, command_id: "x", type: "agent.cancel", status: "settled" }));
  await mount();
  await act(() => openPanel({ kind: "subagent", conversationId: rootID, childId: researcher }));
  await flush();
  await click(button("Stop subagent"));
  expect(app.CancelAgent).toHaveBeenCalledTimes(1);
  expect(store().childPath.value).toEqual([]);
  await click(button("Open conversation"));
  expect(store().childPath.value.map((c) => c.id)).toEqual([researcher]);
  // A subagent's page is read-only: no composer, so no live line and no Stop there.
  expect(root.querySelector(".stand-in-composer")).toBeNull();
  await act(() => selectConversation(rootID));
  expect(store().childPath.value).toEqual([]);
});

test("the subagent header follows its runs and task row", async () => {
  await mount();
  await openFromPanel(rootID, researcher);
  expect(store().childPath.value.at(-1)!.last_run?.status).toBe("running");
  headers[researcher] = { ...headers[researcher], active: false, last_run: { id: "run-r", status: "failed" } };
  const calls = app.Snapshot.mock.calls.length;
  const envelope: Envelope = {
    generation: 1,
    profile_id: "default",
    event: { seq: 2, cursor: "x:2", profile_id: "default", conversation_id: researcher, kind: "run.finished", payload: { run_id: "run-r", status: "failed" } },
  };
  await act(() => onEnvelope(envelope));
  await flush();
  expect(app.Snapshot.mock.calls.length).toBe(calls + 1);
  expect(store().childPath.value.at(-1)!.last_run?.status).toBe("failed");
  expect(heading()).toBe("researcher");
  // child.changed carries the parent as conversation id and the child in the payload.
  await act(() =>
    onEnvelope({ generation: 1, profile_id: "default", event: { seq: 3, cursor: "x:3", profile_id: "default", conversation_id: rootID, kind: "child.changed", payload: { child_id: researcher, parent_id: rootID, status: "failed" } } }),
  );
  await flush();
  expect(app.Snapshot.mock.calls.length).toBe(calls + 2);
});
