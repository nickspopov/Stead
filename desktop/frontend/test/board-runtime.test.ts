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

