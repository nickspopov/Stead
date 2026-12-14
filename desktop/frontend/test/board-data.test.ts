// SteadBoard data in the board frame (src/board/runtime.ts) with its own jsdom
// realm: onData, the text-only {{ path }} bindings and reactive templates.
import { expect, test, vi } from "vitest";
import { boardRuntime } from "../src/board/runtime";

type Runtime = { onData(cb: (d: unknown) => void): void; templates: Record<string, (el: Element, d: unknown) => void> };
const push = (data: unknown) => window.dispatchEvent(new MessageEvent("message", { source: window, data: { steadBoard: 1, type: "data", data } }));

test("bindings fill text and progress value/max as text only; onData gets the initial data and every update", () => {
  vi.spyOn(window, "postMessage").mockImplementation(() => {});
  document.body.innerHTML = '<p id="t">CPU {{ cpu.load }} on {{host}}</p><progress id="p" value="{{ cpu.load }}" max="{{ cpu.max }}" title="{{ cpu.load }}"></progress><script>var x = "{{ cpu.load }}";</script>';
  boardRuntime({ state: {} });
  expect(document.getElementById("t")!.textContent).toBe("CPU {{ cpu.load }} on {{host}}");
  push({ cpu: { load: 3, max: 8 }, host: "<b>m1</b>" });
  const seen: unknown[] = [];
  (window as unknown as { SteadBoard: Runtime }).SteadBoard.onData((d) => seen.push(d));
  const t = document.getElementById("t")!;
  const p = document.getElementById("p")!;
  expect(t.textContent).toBe("CPU 3 on <b>m1</b>");
  expect(t.children.length).toBe(0);
  expect([p.getAttribute("value"), p.getAttribute("max"), p.getAttribute("title")]).toEqual(["3", "8", "{{ cpu.load }}"]);
  expect(document.querySelector("script")!.textContent).toContain("{{ cpu.load }}");
  push({ cpu: { load: 5, max: 8 } });
  expect(t.textContent).toBe("CPU 5 on ");
  expect(p.getAttribute("value")).toBe("5");
  expect(seen).toEqual([{ cpu: { load: 3, max: 8 }, host: "<b>m1</b>" }, { cpu: { load: 5, max: 8 } }]);
  // Results and data are separate channels.
  const results: unknown[] = [];
  (window as unknown as { SteadBoard: { onResult(cb: (m: unknown) => void): void } }).SteadBoard.onResult((m) => results.push(m));
  push({});
  expect(results).toEqual([]);
  vi.restoreAllMocks();
});
