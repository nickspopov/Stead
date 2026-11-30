// FE-5 done-checks: slash commands (spec §3.2).
import { afterEach, expect, test } from "vitest";
import { register } from "../src/commands/dispatcher";
import { parse, query } from "../src/composer/slash";
import { h, render } from "preact";
import { act } from "preact/test-utils";
import type { Conversation, InputMode, Receipt } from "../src/bridge/types";
import { Composer, type ComposerProps } from "../src/composer/composer";
import * as receipts from "../src/composer/receipts";
import { connection, home } from "../src/state/profile";

// A connected home: submissions are paused otherwise (composer-pause.test.tsx).
home.value = { home: "/h" } as never;
connection.value = "connected";

function conversationFixture(active: boolean): Conversation {
  return { id: "c1", title: "t", origin: "local", writable: true, model: { provider: "p", model: "m" }, active, cwd: "/tmp/work" };
}

interface Sent {
  id: string;
  text: string;
  mode: InputMode;
}

async function mount(opts: { active?: boolean; capabilities?: string[]; answer?: (s: Sent) => Promise<Receipt>; composer?: receipts.Composer; extra?: Partial<ComposerProps> } = {}) {
  let n = 0;
  const composer = opts.composer ?? receipts.create(() => "req-" + ++n, () => Promise.resolve());
  const sent: Sent[] = [];
  const answer = opts.answer ?? ((s: Sent) => Promise.resolve({ request_id: s.id, status: "accepted" } as Receipt));
  const root = document.createElement("div");
  document.body.appendChild(root);
  await act(() => {
    render(
      h(Composer, {
        profileId: "default",
        conversation: conversationFixture(!!opts.active),
        composer,
        capabilities: opts.capabilities ?? [],
        submit: (id, _conv, text, mode) => {
          const s = { id, text, mode };
          sent.push(s);
          return answer(s);
        },
        ...opts.extra,
      }),
      root,
    );
  });
  const area = root.querySelector("textarea")!;
  const type = async (text: string) => {
    await act(() => {
      area.value = text;
      area.setSelectionRange(text.length, text.length);
      area.dispatchEvent(new Event("input", { bubbles: true }));
    });
  };
  const key = async (init: KeyboardEventInit) => {
    const e = new KeyboardEvent("keydown", { bubbles: true, cancelable: true, ...init });
    await act(() => {
      area.dispatchEvent(e);
    });
    await act(() => Promise.resolve());
    return e;
  };
  const unmount = () => {
    render(null, root);
    root.remove();
  };
  return { root, area, sent, composer, type, key, unmount };
}

let cleanup: (() => void)[] = [];
afterEach(() => {
  cleanup.forEach((f) => f());
  cleanup = [];
});

async function setup(opts: Parameters<typeof mount>[0] = {}) {
  const m = await mount({ capabilities: ["model.set", "input.submit"], ...opts });
  cleanup.push(m.unmount);
  return m;
}

function modelCommand() {
  const calls: string[] = [];
  cleanup.push(register({ id: "model", title: "Switch model…", capability: "model.set", run: (args) => void calls.push(args) }));
  return calls;
}

test("parse and query read only a one-line text that starts with /", () => {
  expect(parse("/model x")).toEqual({ name: "model", args: "x" });
  expect(parse("/stead model x y")).toEqual({ name: "model", args: "x y" });
  expect(parse("hello\n/model x")).toBe(null);
  expect(parse(" /model")).toBe(null);
  expect(query("/mo")).toBe("mo");
  expect(query("/")).toBe("");
  expect(query("/model x")).toBe(null);
});

test("/model x dispatches without submitting text", async () => {
  const calls = modelCommand();
  const m = await setup();
  await m.type("/model x");
  await m.key({ key: "Enter" });
  expect(calls).toEqual(["x"]);
  expect(m.sent).toEqual([]);
  expect(m.area.value).toBe("");
});

test("the /stead alias dispatches the same command", async () => {
  const calls = modelCommand();
  const m = await setup();
  await m.type("/stead model opus");
  await m.key({ key: "Enter" });
  expect(calls).toEqual(["opus"]);
  expect(m.sent).toEqual([]);
});

test("unknown /foo stays literal with a hint", async () => {
  const m = await setup();
  await m.type("/foo bar");
  expect(m.root.querySelector(".composer-hint")?.textContent).toContain("sent as text");
  await m.key({ key: "Enter" });
  expect(m.sent.map((s) => s.text)).toEqual(["/foo bar"]);
});

test("a command whose capability is missing is hidden and stays literal", async () => {
  const calls = modelCommand();
  const m = await setup({ capabilities: [] });
  await m.type("/mo");
  expect(m.root.querySelector(".slash-popover")).toBe(null);
  await m.type("/model x");
  await m.key({ key: "Enter" });
  expect(calls).toEqual([]);
  expect(m.sent.map((s) => s.text)).toEqual(["/model x"]);
});

test("/ inside line 2 does nothing", async () => {
  const calls = modelCommand();
  const m = await setup();
  await m.type("hello\n/model x");
  expect(m.root.querySelector(".slash-popover")).toBe(null);
  expect(m.root.querySelector(".composer-hint")).toBe(null);
  await m.key({ key: "Enter" });
  expect(calls).toEqual([]);
  expect(m.sent.map((s) => s.text)).toEqual(["hello\n/model x"]);
});

test("pasted /model x is never a command", async () => {
  const calls = modelCommand();
  const m = await setup();
  await act(() => {
    m.area.dispatchEvent(new Event("paste", { bubbles: true }));
  });
  await m.type("/model x");
  expect(m.root.querySelector(".slash-popover")).toBe(null);
  await m.key({ key: "Enter" });
  expect(calls).toEqual([]);
  expect(m.sent.map((s) => s.text)).toEqual(["/model x"]);
});

test("the popover filters, completes with Enter and dismisses with Esc", async () => {
  const calls = modelCommand();
  const m = await setup();
  await m.type("/");
  const names = () => Array.from(m.root.querySelectorAll(".slash-popover .usage"), (n) => n.textContent);
  expect(names()).toEqual(["/model [query]", "/queue <text>", "/cwd", "/help"]);
  await m.type("/mo");
  expect(names()).toEqual(["/model [query]"]);
  await m.key({ key: "Enter" });
  expect(m.area.value).toBe("/model ");
  expect(m.root.querySelector(".slash-popover")).toBe(null);
  await m.type("/q");
  await m.key({ key: "Escape" });
  expect(m.root.querySelector(".slash-popover")).toBe(null);
  expect(calls).toEqual([]);
  expect(m.sent).toEqual([]);
});

test("/queue sends its text as a follow_up during a run", async () => {
  const m = await setup({ active: true });
  await m.type("/queue then run the tests");
  await m.key({ key: "Enter" });
  expect(m.sent).toEqual([{ id: "req-1", text: "then run the tests", mode: "follow_up" }]);
  expect(m.area.value).toBe("");
});
