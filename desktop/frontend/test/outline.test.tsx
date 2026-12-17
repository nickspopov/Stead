import { render } from "preact";
import { act } from "preact/test-utils";
import { expect, test } from "vitest";
import { Outline } from "../src/conversation/outline";
import { setResidentView } from "../src/transcript/resident-mode";

test("outline filters loaded owner messages and releases Activity rows on a view change", () => {
  const root = document.createElement("div");
  document.body.append(root);
  const current = document.createElement("div");
  current.innerHTML = `<div class="item" data-key="m:1"><div class="owner"><div class="bubble">First</div></div></div>
    <div class="item" data-key="m:2"><div class="event">Tool</div></div>
    <div class="item" data-key="m:3"><div class="owner"><div class="bubble">Second</div></div></div>`;
  try {
    setResidentView("demo", "room", "activity");
    act(() => render(<Outline profile="demo" id="room" resident scroll={{ current }} />, root));
    act(() => root.querySelector("button")!.click());
    const labels = () => [...root.querySelectorAll(".outline-list button")].map((e) => e.textContent);
    expect(labels()).toEqual(["Second", "First"]);
    const input = root.querySelector("input")!;
    act(() => { input.value = "FIR"; input.dispatchEvent(new Event("input", { bubbles: true })); });
    expect(labels()).toEqual(["First"]);
    act(() => setResidentView("demo", "room", "chat"));
    expect(root.querySelector(".outline-pop")).toBeNull();
  } finally {
    render(null, root);
    root.remove();
  }
});
