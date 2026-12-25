// The in-frame board runtime (src/board/runtime.ts), installed once in this
// file's jsdom realm: templates and the nested-frame scrub.
import { expect, test, vi } from "vitest";
import { boardRuntime } from "../src/board/runtime";

boardRuntime({ state: {} });
const SteadBoard = () => (window as unknown as { SteadBoard: { templates: Record<string, (el: Element, d: unknown) => void> } }).SteadBoard;

test("runtime templates: questionnaire sends partial answers with recommended defaults; todo and kanban persist state", async () => {
  vi.useFakeTimers();
  const sent = vi.spyOn(window, "postMessage").mockImplementation(() => {});
  document.body.innerHTML = '<div id="stead-board"></div>';
  SteadBoard().templates.questionnaire(document.getElementById("stead-board")!, { topics: [{ title: "A", questions: [{ id: "q1", prompt: "One?", options: ["x", "y"], recommended: "y" }] }, { title: "B", questions: [{ id: "q2", prompt: "Two?" }, { id: "q3", prompt: "Three?", options: ["m", "n"] }] }] });
  expect([...document.querySelectorAll("h2")].map((h) => h.textContent)).toEqual(["A", "B"]);
  const q2 = document.querySelector<HTMLTextAreaElement>('[data-question="q2"] textarea')!;
  q2.value = "free text";
  q2.dispatchEvent(new Event("input"));
  document.querySelector<HTMLButtonElement>(".stead-submit button")!.click();
  expect(sent).toHaveBeenCalledWith({ steadBoard: 1, type: "send", label: "Submit answers", payload: { answers: { q1: "y", q2: "free text" }, skipped: ["q3"] } }, "*");
  vi.advanceTimersByTime(300);
  expect(sent).toHaveBeenCalledWith({ steadBoard: 1, type: "state", state: { answers: { q1: { choice: "y" }, q2: { choice: undefined, note: "free text" }, q3: { choice: undefined } } } }, "*");

  sent.mockClear();
  document.body.innerHTML = '<div id="t"></div><div id="k"></div>';
  SteadBoard().templates.todo(document.getElementById("t")!, { groups: [{ title: "G", items: [{ id: "a", text: "Do" }] }] });
  document.querySelector<HTMLInputElement>("#t input")!.click();
  SteadBoard().templates.kanban(document.getElementById("k")!, { columns: [{ id: "c1", title: "One", cards: [{ id: "k1", title: "Card" }] }, { id: "c2", title: "Two", cards: [] }] });
  document.querySelector<HTMLButtonElement>('#k [aria-label="Move right"]')!.click();
  expect(document.querySelector('[data-column="c2"] [data-card="k1"]')).not.toBeNull();
  vi.advanceTimersByTime(300);
  expect(sent).toHaveBeenLastCalledWith({ steadBoard: 1, type: "state", state: { answers: expect.anything(), done: { a: true }, columns: { k1: "c2" } } }, "*");
  sent.mockRestore();
  vi.useRealTimers();
});

test("actions sends the button choice with its label and keeps it; a rejected send re-enables the buttons", () => {
  vi.useFakeTimers();
  const sent = vi.spyOn(window, "postMessage").mockImplementation(() => {});
  const reply = (m: Record<string, unknown>) => window.dispatchEvent(new MessageEvent("message", { source: window, data: { steadBoard: 1, ...m } }));
  document.body.innerHTML = '<div id="a"></div>';
  const data = { prompt: "Deploy now?", context: "Tests passed.", buttons: [{ id: "yes", label: "Deploy", style: "primary" }, { id: "no", label: "Not now", style: "danger" }] };
  SteadBoard().templates.actions(document.getElementById("a")!, data);
  const button = (id: string) => document.querySelector<HTMLButtonElement>(`#a [data-choice="${id}"]`)!;
  expect(button("yes").className).toBe("stead-primary");
  expect(button("no").className).toBe("stead-danger");
  button("no").click();
  expect(sent).toHaveBeenCalledWith({ steadBoard: 1, type: "send", label: "Not now", payload: { choice: "no" } }, "*");
  expect(button("yes").disabled).toBe(true);
  reply({ type: "rejected", reason: "no click" });
  expect(button("yes").disabled).toBe(false);
  expect(document.querySelector("#a .stead-status")!.textContent).toBe("Not sent: no click");
  button("yes").click();
  reply({ type: "sent" });
  expect(document.querySelector("#a .stead-chosen")!.textContent).toBe("Chosen: Deploy");
  expect([button("yes").disabled, button("no").disabled, button("yes").getAttribute("aria-pressed")]).toEqual([true, true, "true"]);
  vi.advanceTimersByTime(300);
  expect(sent).toHaveBeenLastCalledWith({ steadBoard: 1, type: "state", state: expect.objectContaining({ choice: "yes" }) }, "*");
  // A re-render from the persisted state shows the choice.
  SteadBoard().templates.actions(document.getElementById("a")!, data);
  expect(document.querySelector("#a .stead-chosen")!.textContent).toBe("Chosen: Deploy");
  sent.mockRestore();
  vi.useRealTimers();
});

test("options lists recommended first and sends the pick with the note", () => {
  vi.useFakeTimers();
  const sent = vi.spyOn(window, "postMessage").mockImplementation(() => {});
  document.body.innerHTML = '<div id="o"></div>';
  const items = [{ id: "a", title: "Rewrite", text: "Two weeks" }, { id: "b", title: "Patch", text: "Two days", recommended: true }];
  SteadBoard().templates.options(document.getElementById("o")!, { prompt: "Which way?", items });
  expect([...document.querySelectorAll("#o [data-option]")].map((n) => n.getAttribute("data-option"))).toEqual(["b", "a"]);
  expect(document.querySelector('#o [data-option="b"] em')!.textContent).toBe("Recommended");
  const note = document.querySelector<HTMLTextAreaElement>("#o textarea")!;
  note.value = " after the release ";
  note.dispatchEvent(new Event("input"));
  document.querySelector<HTMLButtonElement>('#o [data-option="a"] button')!.click();
  expect(sent).toHaveBeenCalledWith({ steadBoard: 1, type: "send", label: "Rewrite", payload: { choice: "a", note: "after the release" } }, "*");
  expect(note.disabled).toBe(true);
  window.dispatchEvent(new MessageEvent("message", { source: window, data: { steadBoard: 1, type: "sent" } }));
  expect(document.querySelector("#o .stead-chosen")!.textContent).toBe("Picked: Rewrite");
  expect([...document.querySelectorAll<HTMLButtonElement>("#o button")].every((b) => b.disabled)).toBe(true);
  vi.advanceTimersByTime(300);
  expect(sent).toHaveBeenLastCalledWith({ steadBoard: 1, type: "state", state: expect.objectContaining({ choice: "a", note: " after the release " }) }, "*");
  sent.mockRestore();
  vi.useRealTimers();
});

test("options without free text sends no note, also with a persisted draft", () => {
  const sent = vi.spyOn(window, "postMessage").mockImplementation(() => {});
  (SteadBoard() as unknown as { state: { set(s: object): void } }).state.set({ note: "stale draft" });
  document.body.innerHTML = '<div id="o"></div>';
  SteadBoard().templates.options(document.getElementById("o")!, { free_text: false, items: [{ id: "a", title: "A" }] });
  expect(document.querySelector("#o textarea")).toBeNull();
  document.querySelector<HTMLButtonElement>('#o [data-option="a"] button')!.click();
  expect(sent).toHaveBeenCalledWith({ steadBoard: 1, type: "send", label: "A", payload: { choice: "a", note: "" } }, "*");
  sent.mockRestore();
});

test("kanban columns collapse and the collapse persists", () => {
  vi.useFakeTimers();
  const sent = vi.spyOn(window, "postMessage").mockImplementation(() => {});
  document.body.innerHTML = '<div id="k"></div>';
  SteadBoard().templates.kanban(document.getElementById("k")!, { columns: [{ id: "c1", title: "One", cards: [{ id: "k1", title: "Card" }] }] });
  document.querySelector<HTMLButtonElement>("#k .stead-col-toggle")!.click();
  expect(document.querySelector('#k [data-column="c1"]')!.classList.contains("collapsed")).toBe(true);
  expect(document.querySelector("#k .stead-col-toggle")!.getAttribute("aria-expanded")).toBe("false");
  vi.advanceTimersByTime(300);
  expect(sent).toHaveBeenLastCalledWith({ steadBoard: 1, type: "state", state: expect.objectContaining({ collapsed: { c1: true } }) }, "*");
  sent.mockRestore();
  vi.useRealTimers();
});

test("nested frames are removed with captured DOM methods, also inside shadow roots", async () => {
  vi.spyOn(window, "postMessage").mockImplementation(() => {});
  document.body.innerHTML = "";
  const { remove, matches, querySelectorAll } = Element.prototype;
  Element.prototype.remove = function () {};
  Element.prototype.matches = (() => false) as never;
  Element.prototype.querySelectorAll = (() => []) as never;
  try {
    document.body.insertAdjacentHTML("beforeend", "<div><iframe srcdoc='x'></iframe></div><object></object>");
    const host = document.createElement("div");
    document.body.append(host);
    const shadow = host.attachShadow({ mode: "closed" });
    shadow.innerHTML = "<p><iframe></iframe></p>";
    await new Promise((r) => setTimeout(r, 0));
    expect(document.getElementsByTagName("iframe").length + document.getElementsByTagName("object").length).toBe(0);
    expect(shadow.firstElementChild!.getElementsByTagName("iframe").length).toBe(0);
    expect(() => Object.defineProperty(Element.prototype, "attachShadow", { value: () => null })).toThrow();
  } finally {
    Object.assign(Element.prototype, { remove, matches, querySelectorAll });
    vi.restoreAllMocks();
  }
});


test("boardRuntime coalesces 50ms bursts, flushes pending state before send, and answers drain with state then drained", () => {
  vi.useFakeTimers();
  const posted: Record<string, unknown>[] = [];
  const spy = vi.spyOn(window, "postMessage").mockImplementation((msg: Record<string, unknown>) => {
    posted.push(msg);
  });
  try {
    const sb = (window as unknown as { SteadBoard: { state: { set(v: unknown): void }; send(p: unknown, o?: { label?: string }): void } }).SteadBoard;

    for (let i = 1; i <= 20; i++) sb.state.set({ n: i });
    expect(posted.filter((m) => m.type === "state")).toHaveLength(0);
    vi.advanceTimersByTime(50);
    expect(posted.filter((m) => m.type === "state")).toEqual([{ steadBoard: 1, type: "state", state: { n: 20 } }]);

    posted.length = 0;
    sb.state.set({ n: 21 });
    sb.send({ ok: true }, { label: "Go" });
    expect(posted.map((m) => m.type)).toEqual(["state", "send"]);
    expect(posted[0].state).toEqual({ n: 21 });

    posted.length = 0;
    sb.state.set({ n: 22 });
    window.dispatchEvent(new MessageEvent("message", { data: { steadBoard: 1, type: "drain" }, source: window }));
    expect(posted.map((m) => m.type)).toEqual(["state", "drained"]);
    expect(posted[0].state).toEqual({ n: 22 });
  } finally {
    spy.mockRestore();
    vi.useRealTimers();
  }
});
