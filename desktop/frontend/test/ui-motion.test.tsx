// Motion primitives: overlays leave through leave.ts — a short-lived inert copy
// plays the exit animation while the component unmounts at once; no copy when
// the exit duration is 0 (prefers-reduced-motion zeroes the tokens).
import { render } from "preact";
import { act } from "preact/test-utils";
import { useState } from "preact/hooks";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { Popover, Sheet, Tooltip } from "../src/ui";
import { tooltipDelay } from "../src/ui/Tooltip";

let root: HTMLElement;
beforeEach(() => {
  vi.useFakeTimers();
  root = document.createElement("div");
  document.body.append(root);
  document.documentElement.style.setProperty("--d-fast", "100ms");
});
afterEach(() => {
  render(null, root);
  root.remove();
  document.documentElement.style.removeProperty("--d-fast");
  vi.runAllTimers();
  vi.useRealTimers();
});

let close = () => {};
function Harness({ kind }: { kind: "popover" | "sheet" }) {
  const [open, setOpen] = useState(true);
  close = () => setOpen(false);
  if (!open) {
    return null;
  }
  return kind === "popover" ? (
    <Popover label="Menu" onClose={close}>
      <button type="button" id="inside">Item</button>
    </Popover>
  ) : (
    <Sheet title="Settings" onClose={close}>
      <button type="button" id="inside">Item</button>
    </Sheet>
  );
}

for (const [kind, sel] of [["popover", ".pop"], ["sheet", ".sheet-scrim"]] as const) {
  test(`a closing ${kind} unmounts at once and leaves an inert copy for --d-fast`, () => {
    act(() => render(<Harness kind={kind} />, root));
    expect(root.querySelector(sel)).not.toBeNull();
    act(() => close());
    expect(root.querySelector(sel), "the component itself is gone").toBeNull();
    const ghost = document.body.querySelector<HTMLElement>(`${sel}.leaving`)!;
    expect(ghost).not.toBeNull();
    expect(ghost.hasAttribute("inert")).toBe(true);
    expect(ghost.getAttribute("aria-hidden")).toBe("true");
    expect(ghost.querySelector("[id]"), "no duplicate ids").toBeNull();
    expect(document.getElementById("inside")).toBeNull();
    act(() => void vi.advanceTimersByTime(99));
    expect(document.body.querySelector(`${sel}.leaving`)).not.toBeNull();
    act(() => void vi.advanceTimersByTime(1));
    expect(document.body.querySelector(`${sel}.leaving`)).toBeNull();
  });
}

test("a hidden tooltip leaves a copy; reduced motion (0 ms) leaves none", () => {
  act(() =>
    render(
      <Tooltip text="Stop the run">
        <button type="button">Stop</button>
      </Tooltip>,
      root,
    ),
  );
  const button = root.querySelector("button")!;
  const hover = () => {
    act(() => void button.dispatchEvent(new MouseEvent("mouseover", { bubbles: true })));
    act(() => void vi.advanceTimersByTime(tooltipDelay));
    expect(document.body.querySelector(".tip:not(.leaving)")).not.toBeNull();
    act(() => void button.dispatchEvent(new MouseEvent("mouseout", { bubbles: true })));
  };
  hover();
  expect(document.body.querySelector(".tip:not(.leaving)")).toBeNull();
  expect(document.body.querySelectorAll(".tip.leaving")).toHaveLength(1);
  act(() => void vi.advanceTimersByTime(100));
  expect(document.body.querySelector(".tip")).toBeNull();

  document.documentElement.style.setProperty("--d-fast", "0s");
  hover();
  expect(document.body.querySelector(".tip")).toBeNull();
});

test("with no exit duration a closing popover leaves nothing behind", () => {
  document.documentElement.style.setProperty("--d-fast", "0ms");
  act(() => render(<Harness kind="popover" />, root));
  act(() => close());
  expect(document.body.querySelector(".pop")).toBeNull();
});
