// A template board (src/board/runtime.ts) renders again on each data update
// and keeps persisted state, focus and selection on the same control; own jsdom realm.
import { expect, test, vi } from "vitest";
import { boardRuntime } from "../src/board/runtime";

const push = (data: unknown) => window.dispatchEvent(new MessageEvent("message", { source: window, data: { steadBoard: 1, type: "data", data } }));
const q = (...ids: string[]) => ({ topics: [{ title: "T", questions: ids.map((id) => ({ id, prompt: `${id}?`, options: ["x", "y"] })) }] });
const area = (id: string) => document.querySelector<HTMLTextAreaElement>(`[data-question="${id}"] textarea`)!;

vi.spyOn(window, "postMessage").mockImplementation(() => {});
document.body.innerHTML = '<div id="stead-board"></div><button id="outside">outside</button>';
boardRuntime({ state: {}, template: "questionnaire", data: q("a", "b") });

test("focus and selection follow the question by id when questions are reordered", () => {
  area("a").focus();
  area("a").value = "draft";
  area("a").dispatchEvent(new Event("input"));
  area("a").setSelectionRange(1, 4, "backward");
  push(q("b", "a"));
  const next = area("a");
  expect([...document.querySelectorAll("legend")].map((l) => l.textContent)).toEqual(["b?", "a?"]);
  expect([next.value, document.activeElement === next, next.selectionStart, next.selectionEnd, next.selectionDirection]).toEqual(["draft", true, 1, 4, "backward"]);
});

test("a focused radio keeps its option; a control that is gone leaves focus alone", () => {
  document.querySelector<HTMLInputElement>('[data-question="b"] input[value="y"]')!.focus();
  push(q("a", "b"));
  expect(document.activeElement).toBe(document.querySelector('[data-question="b"] input[value="y"]'));
  area("b").focus();
  push(q("a"));
  expect(document.activeElement).toBe(document.body);
  document.getElementById("outside")!.focus();
  push(q("a", "b"));
  expect(document.activeElement).toBe(document.getElementById("outside"));
});
