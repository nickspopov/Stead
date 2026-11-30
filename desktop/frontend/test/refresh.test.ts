// Port of the "typing during a refresh" scenario of the former ui.test.js
// (headless Chrome) to jsdom: a live daemon event refetches the conversation
// list (new row, new model in the composer chips) while the owner types, and
// the textarea keeps its node, focus, value and caret.
import { expect, test } from "vitest";
import type { Conversation, Envelope } from "../src/bridge/types";

const conversation: Conversation = {
  id: "c1",
  title: "local conversation",
  origin: "local",
  writable: true,
  model: { provider: "fake", model: "echo" },
  last_run: { id: "run-A", status: "running" },
  active: true,
};
let conversations: Conversation[] = [conversation];
const handlers: ((e: Envelope) => void)[] = [];
const reply = (data: unknown, profile = "default") => Promise.resolve({ generation: 1, profile_id: profile, data: structuredClone(data) });

window.runtime = { EventsOn: (_name, fn) => (handlers.push(fn), () => {}) };
window.go = {
  main: {
    App: {
      Home: () => Promise.resolve({ home: "/tmp/h", generation: 1, connection: "connected" }),
      Profiles: () => reply({ profiles: [{ id: "default", name: "Stead" }] }, ""),
      Info: () => reply({ product: "Stead", protocol_version: 2, capabilities: ["model.set", "input.submit"], default_model: { provider: "fake", model: "echo" } }, ""),
      Conversations: () => reply({ conversations }),
    },
  },
};

const fire = (e: Envelope) => handlers.forEach((fn) => fn(e));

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

test("typing during a refresh keeps the textarea, focus, text and caret", async () => {
  const { boot } = await import("../src/main");
  const root = document.createElement("div");
  document.body.appendChild(root);
  boot(root);

  const open = await until(() => root.querySelector<HTMLButtonElement>('.conv-row[data-id="c1"]'));
  open.click();
  const area = await until(() => root.querySelector<HTMLTextAreaElement>(".composer-slot .composer textarea"));
  expect(root.querySelector(".chip-model")!.textContent).toBe("echo");

  area.focus();
  area.value = "hello world";
  area.dispatchEvent(new Event("input", { bubbles: true }));
  area.setSelectionRange(3, 3);

  // A detach drops IME composition even when focus is restored afterwards.
  let detached = 0;
  const observer = new MutationObserver((records) =>
    records.forEach((r) => r.removedNodes.forEach((n) => (n === area || n.contains(area)) && detached++)),
  );
  observer.observe(document.body, { childList: true, subtree: true });

  conversations = [
    { ...conversation, model: { provider: "fake", model: "echo-2" } },
    { ...conversation, id: "c2", title: "second", active: false, last_run: undefined },
  ];
  fire({ generation: 1, profile_id: "default", event: { seq: 1, cursor: "x:1", conversation_id: "c1", kind: "message.appended" } });
  fire({ generation: 1, profile_id: "default", event: { seq: 2, cursor: "x:2", conversation_id: "c1", kind: "run.started" } });
  await until(() => root.querySelector('.conv-row[data-id="c2"]') && root.querySelector(".chip-model")!.textContent === "echo-2");
  observer.disconnect();

  expect(root.querySelector(".composer-slot .composer textarea")).toBe(area);
  expect({ connected: area.isConnected, focused: document.activeElement === area, value: area.value, caret: area.selectionStart, detached }).toEqual({
    connected: true,
    focused: true,
    value: "hello world",
    caret: 3,
    detached: 0,
  });
});
