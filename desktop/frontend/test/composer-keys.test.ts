// FE-5 done-checks: composer keys, paste, attributes and growth (spec §3.2).
import { afterEach, expect, test } from "vitest";
import { h, render } from "preact";
import { act } from "preact/test-utils";
import type { Conversation, InputMode, Receipt } from "../src/bridge/types";
import { Composer, type ComposerProps } from "../src/composer/composer";

import * as receipts from "../src/composer/receipts";
import { softKeys, windowWidth } from "../src/shell/state";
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

let cleanup: (() => void) | null = null;
afterEach(() => {
  cleanup?.();
  cleanup = null;
});

async function setup(opts: Parameters<typeof mount>[0] = {}) {
  const m = await mount(opts);
  cleanup = m.unmount;
  return m;
}

test("Enter while idle sends a follow_up", async () => {
  const m = await setup();
  await m.type("hello");
  const e = await m.key({ key: "Enter" });
  expect(e.defaultPrevented).toBe(true);
  expect(m.sent).toEqual([{ id: "req-1", text: "hello", mode: "follow_up" }]);
  expect(m.area.value).toBe("");
});

test("with a soft keyboard (touch screen) Return is left to the textarea and the Send button sends", async () => {
  softKeys.value = true;
  try {
    const m = await setup();
    expect(m.area.getAttribute("enterkeyhint")).toBe("enter");
    await m.type("first line");
    const e = await m.key({ key: "Enter" });
    expect(e.defaultPrevented).toBe(false);
    expect(m.sent).toEqual([]);
    await act(() => m.root.querySelector<HTMLButtonElement>("button.send")!.click());
    expect(m.sent.map((s) => s.text)).toEqual(["first line"]);
  } finally {
    softKeys.value = false;
  }
});

test("a narrow window with a hardware keyboard keeps Enter = send", async () => {
  windowWidth.value = 390;
  try {
    const m = await setup();
    await m.type("hello");
    await m.key({ key: "Enter" });
    expect(m.sent.map((s) => s.text)).toEqual(["hello"]);
  } finally {
    windowWidth.value = 1440;
  }
});

test("Enter during a run steers", async () => {
  const m = await setup({ active: true });
  await m.type("look at the logs");
  await m.key({ key: "Enter" });
  expect(m.sent.map((s) => s.mode)).toEqual(["steer"]);
  expect(m.root.querySelector("button.send")!.textContent).toBe("Steer");
});

test("⌘⇧Enter during a run queues a follow_up", async () => {
  const m = await setup({ active: true });
  await m.type("next");
  await m.key({ key: "Enter", metaKey: true, shiftKey: true });
  expect(m.sent.map((s) => s.mode)).toEqual(["follow_up"]);
});

test("⌘Enter and ⇧Enter replace the selection with a newline", async () => {
  const m = await setup();
  for (const mod of [{ metaKey: true }, { shiftKey: true }]) {
    await m.type("abcdef");
    m.area.setSelectionRange(2, 4);
    const e = await m.key({ key: "Enter", ...mod });
    expect(e.defaultPrevented).toBe(true);
    expect(m.area.value).toBe("ab\nef");
    expect(m.area.selectionStart).toBe(3);
    expect(receipts.draft(m.composer, "c1")).toBe("ab\nef");
  }
  expect(m.sent).toEqual([]);
});

test("Enter during IME composition does nothing, also on keyCode 229", async () => {
  const m = await setup();
  await m.type("にほん");
  const composing = await m.key({ key: "Enter", isComposing: true });
  const ending = await m.key({ key: "Enter", keyCode: 229 });
  expect(ending.keyCode).toBe(229);
  expect([composing.defaultPrevented, ending.defaultPrevented]).toEqual([false, false]);
  expect(m.sent).toEqual([]);
  expect(m.area.value).toBe("にほん");
});

test("paste never sends", async () => {
  const m = await setup();
  await act(() => {
    m.area.dispatchEvent(new Event("paste", { bubbles: true, cancelable: true }));
  });
  await m.type("line one\nline two\n");
  await act(() => Promise.resolve());
  expect(m.sent).toEqual([]);
  expect(m.area.value).toBe("line one\nline two\n");
});

const textAttrs = (area: HTMLTextAreaElement) =>
  Object.fromEntries(["autocorrect", "autocapitalize", "spellcheck", "autocomplete", "writingsuggestions"].map((a) => [a, area.getAttribute(a)]));

/** space dispatches a typed space's beforeinput and, unless a handler took it, inserts the space as the browser would. */
async function space(area: HTMLTextAreaElement) {
  const e = new InputEvent("beforeinput", { bubbles: true, cancelable: true, inputType: "insertText", data: " " });
  await act(() => {
    if (area.dispatchEvent(e)) {
      area.setRangeText(" ", area.selectionStart, area.selectionEnd, "end");
      area.dispatchEvent(new InputEvent("input", { bubbles: true, inputType: "insertText", data: " " }));
    }
  });
  return e;
}

test("with a hardware keyboard text rewriting is off and a quick double space types a period", async () => {
  const m = await setup();
  expect(textAttrs(m.area)).toEqual({ autocorrect: "off", autocapitalize: "off", spellcheck: "false", autocomplete: "off", writingsuggestions: "false" });
  await m.type("hello");
  await space(m.area);
  const second = await space(m.area);
  expect([second.defaultPrevented, m.area.value, receipts.draft(m.composer, "c1")]).toEqual([true, "hello. ", "hello. "]);
});

test("a space after moving the caret is not a double space", async () => {
  const m = await setup();
  await m.type("one two");
  await space(m.area);
  m.area.setSelectionRange(4, 4);
  expect((await space(m.area)).defaultPrevented).toBe(false);
  expect(m.area.value).toBe("one  two ");
});

test("a soft keyboard keeps its own suggestions, corrections and double-space period", async () => {
  softKeys.value = true;
  try {
    const m = await setup();
    expect(textAttrs(m.area)).toEqual({ autocorrect: "on", autocapitalize: "sentences", spellcheck: "true", autocomplete: "on", writingsuggestions: "true" });
    await m.type("hello");
    await space(m.area);
    const second = await space(m.area);
    expect([second.defaultPrevented, m.area.value]).toEqual([false, "hello  "]);
  } finally {
    softKeys.value = false;
  }
});

// Growth up to min(40 % of the window, 12 lines) is CSS (field-sizing, ui/composer.css); the composer-type probe measures it.
test("a newline typed at the end scrolls the textarea to its end", async () => {
  const m = await setup();
  Object.defineProperty(m.area, "scrollHeight", { configurable: true, get: () => 900 });
  await m.type("x\n".repeat(30));
  await m.key({ key: "Enter", shiftKey: true });
  expect(m.area.scrollTop).toBe(900);
});

test("↑ on an empty field recalls the last sent text; Esc does nothing", async () => {
  const m = await setup();
  await m.type("first");
  await m.key({ key: "Enter" });
  await m.key({ key: "ArrowUp" });
  expect(m.area.value).toBe("first");
  m.area.focus();
  const esc = await m.key({ key: "Escape" });
  expect([document.activeElement === m.area, esc.defaultPrevented, m.area.value]).toEqual([true, false, "first"]);
  expect(m.sent.length).toBe(1);
});
