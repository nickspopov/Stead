// F2 B1: the reconnect pause covers every mutating composer submission, not only the button.
import { h, render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test } from "vitest";
import type { Conversation } from "../src/bridge/types";
import { register } from "../src/commands/dispatcher";
import { Composer } from "../src/composer/composer";
import * as receipts from "../src/composer/receipts";
import { running } from "../src/shell/state";
import { connection, home, profileStore } from "../src/state/profile";
import { configureTranscriptAPI } from "../src/state/transcript";
import { reading, readingKey } from "../src/transcript/reading";
import { workData } from "../src/work/state";

const never = () => new Promise<never>(() => {});
configureTranscriptAPI(() => ({ snapshot: never, before: never, after: never }));

const conv: Conversation = { id: "c1", title: "UI v2", origin: "local", writable: true, model: { provider: "p", model: "m" }, active: true, last_run: { id: "r1", status: "running", started_at: new Date().toISOString() } };

// Mutating slash commands must be recognised to exercise the guard (B1b: /model called SetModel while paused).
const ran: string[] = [];
for (const id of ["model", "stop", "rename"]) register({ id, title: id, run: (args) => void ran.push(`${id}:${args}`) });

let root: HTMLElement;
let calls: string[];
let c: receipts.Composer;
beforeEach(async () => {
  root = document.createElement("div");
  document.body.appendChild(root);
  home.value = { home: "/h" } as never;
  running.value = { default: ["c1"] };
  workData(profileStore("default")).value = { trees: [], truncated: false, shells: [], queues: {}, loaded: true, error: "", fetchedAt: 0 };
  calls = [];
  c = receipts.create(() => `req-${calls.length + 1}`);
  const submit: receipts.SubmitFn = (_id, _conv, text, mode) => {
    calls.push(`${mode}:${text}`);
    return Promise.resolve({ request_id: "req", status: "accepted" } as never);
  };
  await act(() => render(h(Composer, { profileId: "default", conversation: conv, composer: c, capabilities: [], submit }), root));
});
afterEach(() => {
  render(null, root);
  root.remove();
  connection.value = "connected";
});

const area = () => root.querySelector("textarea")!;
async function type(text: string) {
  await act(() => {
    area().value = text;
    area().dispatchEvent(new Event("input", { bubbles: true }));
  });
}
const press = (init: KeyboardEventInit) => act(() => void area().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", code: "Enter", bubbles: true, cancelable: true, ...init })));

test("while reconnecting, Enter, ⇧⌘Enter and /queue submit nothing and keep the draft and reading state", async () => {
  connection.value = "reconnecting";
  const r = reading(readingKey("default", "c1"));
  let followed = 0;
  const follow = r.follow;
  r.follow = () => void followed++;
  try {
    for (const [text, init] of [["steer me", {}], ["queue me", { shiftKey: true, metaKey: true }], ["/queue later", {}], ["/model openai-codex/gpt-6-astra", {}], ["/stop", {}], ["/rename x", {}]] as const) {
      await type(text);
      await press(init);
      expect(area().value).toBe(text);
      expect(receipts.draft(c, "c1")).toBe(text);
    }
  } finally {
    r.follow = follow;
  }
  expect(calls).toEqual([]);
  expect(ran).toEqual([]);
  expect(followed).toBe(0);
  expect(root.querySelector(".composer-hint.note")!.textContent).toContain("Reconnecting to the daemon; commands are paused.");
});

test("once connected, Enter submits the same draft", async () => {
  connection.value = "connected";
  await type("steer me");
  await press({});
  await act(() => Promise.resolve());
  expect(calls).toEqual(["steer:steer me"]);
});
