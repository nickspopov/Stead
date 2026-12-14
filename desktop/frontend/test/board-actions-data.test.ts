// A data update while an actions template awaits its send result (src/board/runtime.ts)
// waits for the result, so the choice is kept or the rejection shown; own jsdom realm.
import { expect, test, vi } from "vitest";
import { boardRuntime } from "../src/board/runtime";

const message = (data: Record<string, unknown>) => window.dispatchEvent(new MessageEvent("message", { source: window, data: { steadBoard: 1, ...data } }));
const actions = (prompt: string) => ({ prompt, buttons: [{ id: "yes", label: "Deploy" }, { id: "no", label: "Not now" }] });
const button = (id: string) => document.querySelector<HTMLButtonElement>(`[data-choice="${id}"]`)!;
type Runtime = { state: { get(): Record<string, unknown> } };

vi.spyOn(window, "postMessage").mockImplementation(() => {});
document.body.innerHTML = '<div id="stead-board"></div>';
boardRuntime({ state: {}, template: "actions", data: actions("Deploy?") });

test("a rejection during a data update is shown, then the update applies", () => {
  button("no").click();
  message({ type: "data", data: actions("Deploy now?") });
  expect(document.querySelector("h2")!.textContent).toBe("Deploy?");
  message({ type: "rejected", reason: "no click in the board" });
  expect(document.querySelector("h2")!.textContent).toBe("Deploy now?");
  expect(button("no").disabled).toBe(false);
  expect(document.querySelector(".stead-status")!.textContent).toBe("Not sent: no click in the board");
});

test("an accepted choice in flight during a data update is kept", () => {
  button("yes").click();
  expect(button("yes").disabled).toBe(true);
  message({ type: "data", data: actions("Deploy today?") });
  message({ type: "sent" });
  expect((window as unknown as { SteadBoard: Runtime }).SteadBoard.state.get()).toEqual({ choice: "yes" });
  expect(document.querySelector("h2")!.textContent).toBe("Deploy today?");
  expect([button("yes").disabled, button("no").disabled]).toEqual([true, true]);
  expect(document.querySelector(".stead-chosen")!.textContent).toBe("Chosen: Deploy");
});
