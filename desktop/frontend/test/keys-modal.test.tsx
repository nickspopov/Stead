// F2 (review-fable N2): global shortcuts do not act behind an open modal sheet.
import { h, render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, expect, test } from "vitest";
import { closePalette, palette } from "../src/palette/state";
import { installKeys } from "../src/shell/keys";
import { createOpen, section } from "../src/shell/state";
import { Sheet } from "../src/ui/Sheet";

const root = document.body.appendChild(document.createElement("div"));
installKeys();
afterEach(() => {
  act(() => render(null, root));
  createOpen.value = false;
  closePalette();
  section.value = "conversations";
});

const press = (code: string) => act(() => void window.dispatchEvent(new KeyboardEvent("keydown", { code, metaKey: true, bubbles: true, cancelable: true })));

test("with a sheet open, ⌘2, ⌘N and ⌘K do nothing; after it closes they work", async () => {
  section.value = "conversations";
  await act(() => render(h(Sheet, { title: "Agent", onClose: () => {}, children: "body" }), root));
  await press("Digit2");
  await press("KeyN");
  await press("KeyK");
  expect([section.value, createOpen.value, palette.value]).toEqual(["conversations", false, null]);
  await act(() => render(null, root));
  await press("Digit2");
  expect(section.value).toBe("now");
});
