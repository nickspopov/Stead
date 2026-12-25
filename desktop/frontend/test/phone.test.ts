// Phone history (QA web-mobile #8, #1): each phone screen is a history entry; the
// browser Back closes the top screen and never leaves the app; Memory opens a file
// as its own screen.
import { afterAll, beforeAll, expect, test } from "vitest";
import type { Conversation } from "../src/bridge/types";
import { lightbox } from "../src/media/lightbox";
import { memoryState } from "../src/memory/state";
import { palette } from "../src/palette/state";
import { openPanel, panelStack } from "../src/panel/state";
import { newAgentOpen } from "../src/shell/agents";
import { installPhoneHistory, phoneBack, phoneDepth } from "../src/shell/phone";
import { phoneBoardOpen } from "../src/board/state";
import { viewer } from "../src/media/file";
import { stopSheet } from "../src/stop/sheet";
import { queueSheet } from "../src/work/cancel-queued";
import type { Signal } from "@preact/signals";
import { startConversation } from "../src/shell/data";
import { section, startOpen, windowWidth } from "../src/shell/state";
import { activeStore } from "../src/state/profile";

const conversation: Conversation = { id: "c1", title: "One", origin: "local", writable: true, model: { provider: "p", model: "m" }, active: false };
const popped = () => new Promise<void>((ok) => window.addEventListener("popstate", () => setTimeout(ok, 0), { once: true }));

let uninstall: () => void;
beforeAll(() => {
  // On the desktop (1440) installing touches no history, before or after a screen opens.
  windowWidth.value = 1440;
  const length = history.length;
  const state = history.state;
  const desktop = installPhoneHistory();
  section.value = "now";
  section.value = "conversations";
  expect([history.length, history.state]).toEqual([length, state]);
  desktop();
  windowWidth.value = 390;
  activeStore.value.conversations.value = [conversation];
  uninstall = installPhoneHistory();
});
afterAll(() => {
  uninstall();
  windowWidth.value = 1440;
});

test("opening screens pushes entries; browser Back closes them one at a time down to the list", async () => {
  const store = activeStore.value;
  const start = history.length;
  store.selected.value = "c1";
  openPanel({ kind: "details", conversationId: "c1" });
  expect(phoneDepth.value).toBe(3);
  expect(history.length).toBe(start + 2);
  expect(history.state.steadDepth).toBe(3);

  let back = popped();
  history.back();
  await back;
  expect(panelStack.value).toEqual([]);
  expect(store.selected.value).toBe("c1");

  back = popped();
  history.back();
  await back;
  expect(store.selected.value).toBe("");
  expect(phoneDepth.value).toBe(1);
  expect(history.state.steadDepth).toBe(1);
});

test("the in-app Back goes back in history too, so the next browser Back does not repeat it", async () => {
  section.value = "now";
  expect(history.state.steadDepth).toBe(2);
  const back = popped();
  phoneBack();
  await back;
  expect(section.value).toBe("conversations");
  expect(history.state.steadDepth).toBe(1);
});

test("two screens closed in the app at once go back two entries, not further", async () => {
  const store = activeStore.value;
  store.selected.value = "c1";
  openPanel({ kind: "details", conversationId: "c1" });
  expect(history.state.steadDepth).toBe(3);
  const settled = new Promise<void>((ok) => {
    let n = 0;
    const on = () => ++n === 2 && (window.removeEventListener("popstate", on), setTimeout(ok, 0));
    window.addEventListener("popstate", on);
  });
  phoneBack();
  phoneBack();
  await settled;
  expect(phoneDepth.value).toBe(1);
  expect(history.state.steadDepth).toBe(1);
});

test("the start screen is a screen over the list; Back returns to it", async () => {
  startConversation();
  expect(phoneDepth.value).toBe(2);
  const back = popped();
  history.back();
  await back;
  expect([startOpen.value, phoneDepth.value]).toEqual([false, 1]);
});

test("Memory on a phone: the file is a screen over the list", async () => {
  const s = memoryState(activeStore.value);
  section.value = "memory";
  s.selected.value = "notes.md";
  expect(phoneDepth.value).toBe(3);
  expect(history.state.steadDepth).toBe(3);
  const back = popped();
  history.back();
  await back;
  expect(s.selected.value).toBeNull();
  expect(section.value).toBe("memory");
});

test("Back from Insights ignores the selection in Files", async () => {
  const s = memoryState(activeStore.value);
  s.tab.value = "insights";
  s.selected.value = "notes.md";
  section.value = "memory";
  expect(phoneDepth.value).toBe(2);
  const back = popped();
  history.back();
  await back;
  expect(section.value).toBe("conversations");
  s.selected.value = null;
  s.tab.value = "files";
});

test.each([
  ["the text viewer", viewer],
  ["the stop sheet", stopSheet],
  ["the queue sheet", queueSheet],
] as [string, Signal<unknown>][])("Back closes %s and stays in the conversation", async (_, open) => {
  activeStore.value.selected.value = "c1";
  open.value = {};
  expect(phoneDepth.value).toBe(3);
  const back = popped();
  history.back();
  await back;
  expect(open.value).toBeNull();
  expect(activeStore.value.selected.value).toBe("c1");
});

test("Back dismisses the top overlay first: lightbox over a conversation, New agent over the list", async () => {
  const store = activeStore.value;
  store.selected.value = "c1";
  lightbox.value = { items: [{ src: "/x.png", label: "x", mime: "image/png", bytes: 1 }], index: 0, opener: document.body } as never;
  expect(history.state.steadDepth).toBe(3);
  let back = popped();
  history.back();
  await back;
  expect(lightbox.value).toBeNull();
  expect(store.selected.value).toBe("c1");
  back = popped();
  history.back();
  await back;
  expect(phoneDepth.value).toBe(1);

  newAgentOpen.value = true;
  palette.value = { mode: "all" } as never;
  expect(history.state.steadDepth).toBe(3);
  back = popped();
  history.back();
  await back;
  expect([palette.value, newAgentOpen.value]).toEqual([null, true]);
  back = popped();
  history.back();
  await back;
  expect(newAgentOpen.value).toBe(false);
  expect(history.state.steadDepth).toBe(1);
});

test("Back closes an open board back to the board list, then returns to conversations", async () => {
  phoneBoardOpen.value = false;
  section.value = "board";
  expect(phoneDepth.value).toBe(2);
  phoneBoardOpen.value = true;
  expect(phoneDepth.value).toBe(3);
  let back = popped();
  history.back();
  await back;
  expect([section.value, phoneBoardOpen.value, phoneDepth.value]).toEqual(["board", false, 2]);
  back = popped();
  history.back();
  await back;
  expect([section.value, phoneDepth.value]).toEqual(["conversations", 1]);
});
