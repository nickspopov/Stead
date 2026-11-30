// W1 primitives: placement engine, formats, Path split, Avatar hue, and the
// interactive behaviour of Tooltip, Menu, Segmented, Sheet and the panel stub.
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { closePanel, openPanel, panelStack } from "../src/panel/state";
import { SidePanel } from "../src/panel";
import { Avatar, Badge, Button, EmptyState, formatBytes, formatDuration, formatPercent, formatTokens, hue, Icon, iconNames, IconButton, KeyValue, List, Menu, Meter, place, Ring, Row, Segmented, Sheet, splitPath, Tooltip, trafficLights } from "../src/ui";

let root: HTMLElement;
beforeEach(() => {
  root = document.createElement("div");
  document.body.append(root);
});
afterEach(() => {
  render(null, root);
  root.remove();
  vi.useRealTimers();
});

const intersects = (a: { x: number; y: number; w: number; h: number }, b: typeof a) => a.x < b.x + b.w && a.x + a.w > b.x && a.y < b.y + b.h && a.y + a.h > b.y;
const view = { w: 1000, h: 800 };

test("a tooltip anchored near (0,0) is placed outside the traffic-light zone", () => {
  for (const side of ["bottom", "top", "left", "right"] as const) {
    for (const anchor of [{ x: 0, y: 0, w: 28, h: 28 }, { x: 20, y: 10, w: 28, h: 28 }, { x: 60, y: 30, w: 16, h: 16 }]) {
      const size = { w: 120, h: 24 };
      const p = place(anchor, size, view, { side });
      expect(intersects({ x: p.x, y: p.y, ...size }, trafficLights), `${side} ${JSON.stringify(anchor)} → ${JSON.stringify(p)}`).toBe(false);
      expect(p.x).toBeGreaterThanOrEqual(8);
      expect(p.y).toBeGreaterThanOrEqual(8);
    }
  }
});

test("place flips to the other side when the preferred side has no room and shifts inside the window", () => {
  const size = { w: 200, h: 100 };
  expect(place({ x: 400, y: 760, w: 40, h: 24 }, size, view, { side: "bottom" }).side).toBe("top");
  expect(place({ x: 400, y: 10 + 48, w: 40, h: 24 }, size, view, { side: "top" }).side).toBe("bottom");
  const p = place({ x: 980, y: 400, w: 16, h: 16 }, size, view, { side: "bottom", align: "center" });
  expect(p.x + size.w).toBeLessThanOrEqual(view.w - 8);
  const left = place({ x: 300, y: 300, w: 40, h: 24 }, size, view, { side: "bottom", align: "start", gap: 4 });
  expect(left).toEqual({ x: 300, y: 328, side: "bottom" });
});

test("formats follow §4.4 and unknown is a dash, never 0", () => {
  expect([850, 3200, 48_200, 73_000, 124_000, 2 * 3600_000 + 5 * 60_000, 27 * 3600_000].map(formatDuration)).toEqual(["850 ms", "3.2 s", "48.2 s", "1m 13s", "2m 04s", "2h 05m", "1d 03h"]);
  expect([950, 4200, 256_000, 1_240_000].map(formatTokens)).toEqual(["950", "4.2k", "256k", "1.24M"]);
  expect([612 * 2 ** 20, 1.2 * 2 ** 30, 12.4 * 2 ** 30].map(formatBytes)).toEqual(["612 MB", "1.2 GB", "12.4 GB"]);
  expect(formatPercent(38.4)).toBe("38%");
  for (const f of [formatDuration, formatTokens, formatBytes, formatPercent]) {
    expect(f(null)).toBe("—");
    expect(f(undefined)).toBe("—");
    expect(f(NaN)).toBe("—");
  }
});

test("splitPath keeps the last two segments as a never-shrinking tail and shows home as ~", () => {
  const home = "/home/sam";
  expect(splitPath("/home/sam/projects/stead/desktop/frontend", home)).toEqual({ head: "~/projects/stead/", tail: "desktop/frontend" });
  expect(splitPath("/home/sam", home)).toEqual({ head: "", tail: "~" });
  expect(splitPath("/home/sammy/x/y/z", home)).toEqual({ head: "/home/sammy/x/", tail: "y/z" });
  expect(splitPath("/a/b/c", "", 1)).toEqual({ head: "/a/b/", tail: "c" });
});

test("avatar hue is stable and within 1..6", () => {
  expect(hue("designer-fable")).toBe(hue("designer-fable"));
  const seen = new Set(["a", "b", "c", "d", "e", "f", "g", "po-astra", "designer-fable", "core"].map(hue));
  for (const n of seen) expect(n >= 1 && n <= 6).toBe(true);
  expect(seen.size).toBeGreaterThan(2);
  render(<Avatar name="σχεδιαστής" size={20} />, root);
  expect(root.textContent).toBe("Σ");
});

test("tooltip appears after 500 ms of hover, and Button/IconButton never set native title", async () => {
  vi.useFakeTimers();
  render(
    <>
      <IconButton icon="panelRight" label="Toggle side panel" shortcut="⌘I" />
      <Button tip="No connection">Send</Button>
    </>,
    root,
  );
  expect(root.querySelector("[title]")).toBeNull();
  const btn = root.querySelector("button")!;
  act(() => void btn.dispatchEvent(new MouseEvent("mouseover", { bubbles: true })));
  act(() => void vi.advanceTimersByTime(499));
  expect(document.querySelector(".tip")).toBeNull();
  act(() => void vi.advanceTimersByTime(1));
  const tip = document.querySelector(".tip")!;
  expect(tip.textContent).toBe("Toggle side panel⌘I");
  act(() => void btn.dispatchEvent(new MouseEvent("mouseout", { bubbles: true, relatedTarget: document.body })));
  expect(document.querySelector(".tip")).toBeNull();
});

test("tooltip text longer than 60 characters may wrap; shorter text stays one line", () => {
  vi.useFakeTimers();
  render(
    <Tooltip text={"x".repeat(80)}>
      <button type="button">a</button>
    </Tooltip>,
    root,
  );
  act(() => void root.querySelector("button")!.dispatchEvent(new MouseEvent("mouseover", { bubbles: true })));
  act(() => void vi.advanceTimersByTime(500));
  expect(document.querySelector(".tip")!.classList.contains("multi")).toBe(true);
});

test("menu: focus lands in the visible menu, keys work from the focused element, and focus returns to the opener", async () => {
  const chosen: string[] = [];
  let open = true;
  const items = ["Rename", "Copy cwd", "Compact…", "Delete"].map((label, i) => ({ id: String(i), label, disabled: i === 1, onSelect: () => chosen.push(label) }));
  const draw = () =>
    render(
      <List label="Conversations">
        <button type="button" data-item>
          row
        </button>
        <button type="button" class="opener">
          more
        </button>
        {open && <Menu label="Conversation" items={items} onClose={() => ((open = false), draw())} />}
      </List>,
      root,
    );
  open = false;
  draw();
  const opener = root.querySelector<HTMLButtonElement>(".opener")!;
  const reopen = () => {
    opener.focus();
    open = true;
    act(draw);
  };
  // A real browser refuses focus on a visibility:hidden element; jsdom does not, so check it at focus time.
  let hiddenAtFocus: string | null = null;
  root.addEventListener("focusin", (e) => (e.target as HTMLElement).closest(".pop") && (hiddenAtFocus = getComputedStyle((e.target as HTMLElement).closest(".pop")!).visibility));
  reopen();
  expect(hiddenAtFocus).not.toBe("hidden");
  expect(document.activeElement!.closest(".pop")).not.toBeNull();
  const key = (k: string) => act(() => void document.activeElement!.dispatchEvent(new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true })));
  expect(root.querySelector(".mi.sel")!.textContent).toBe("Rename");
  key("ArrowDown");
  expect(root.querySelector(".mi.sel")!.textContent).toBe("Compact…");
  expect(document.activeElement!.closest(".pop"), "an enclosing List must not take the arrow keys").not.toBeNull();
  key("End");
  expect(root.querySelector(".mi.sel")!.textContent).toBe("Delete");
  key("Home");
  expect(root.querySelector(".mi.sel")!.textContent).toBe("Rename");
  key("ArrowDown");
  key("Enter");
  expect(chosen).toEqual(["Compact…"]);
  expect(open).toBe(false);
  expect(document.activeElement).toBe(opener);

  reopen();
  key(" ");
  expect(chosen).toEqual(["Compact…", "Rename"]);
  expect(document.activeElement).toBe(opener);

  reopen();
  key("Escape");
  expect(open).toBe(false);
  expect(document.activeElement).toBe(opener);

  reopen();
  document.body.dispatchEvent(new MouseEvent("mousedown", { bubbles: true }));
  await act(() => new Promise((r) => setTimeout(r)));
  expect(open).toBe(false);
  expect(document.activeElement).toBe(opener);
});

test("tooltip describes the focused control; a disabled button's reason is a tab stop", () => {
  vi.useFakeTimers();
  render(
    <>
      <Button tip="Opens the run">Run</Button>
      <Button tip="No connection" disabled>
        Send
      </Button>
      <IconButton icon="x" label="Close" />
    </>,
    root,
  );
  const [run, send, close] = Array.from(root.querySelectorAll("button"));
  act(() => void run.dispatchEvent(new MouseEvent("mouseover", { bubbles: true })));
  act(() => void vi.advanceTimersByTime(500));
  const tip = document.querySelector(".tip")!;
  expect(run.getAttribute("aria-describedby")).toBe(tip.id);
  act(() => void run.dispatchEvent(new MouseEvent("mouseout", { bubbles: true, relatedTarget: document.body })));
  expect(run.hasAttribute("aria-describedby")).toBe(false);
  const host = send.parentElement!;
  expect(host.classList.contains("reach")).toBe(true);
  expect(host.tabIndex).toBe(0);
  expect(close.parentElement!.hasAttribute("tabindex")).toBe(false);
  act(() => void host.dispatchEvent(new MouseEvent("mouseover", { bubbles: true })));
  act(() => void vi.advanceTimersByTime(500));
  expect(host.getAttribute("aria-describedby")).toBe(document.querySelector(".tip")!.id);
  expect(document.querySelector(".tip")!.textContent).toBe("No connection");
});

test("segmented control moves with arrow keys", () => {
  let value = "system";
  const draw = () =>
    render(<Segmented label="Appearance" value={value} onChange={(v) => ((value = v), draw())} options={[{ value: "system", label: "System" }, { value: "light", label: "Light" }, { value: "dark", label: "Dark" }]} />, root);
  draw();
  act(() => void root.querySelector(".seg")!.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowLeft", bubbles: true })));
  expect(value).toBe("dark");
  expect(root.querySelector("[aria-checked=true]")!.textContent).toBe("Dark");
});

test("sheet closes on Escape", () => {
  let closed = false;
  render(
    <Sheet title="Agent" onClose={() => (closed = true)}>
      <button type="button">x</button>
    </Sheet>,
    root,
  );
  act(() => void root.querySelector(".sheet")!.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
  expect(closed).toBe(true);
});

test("ring tone thresholds, meter clamps, badges, rows, key-values and the empty state render", () => {
  render(
    <>
      <Ring percent={69} />
      <Ring percent={70} />
      <Ring percent={95} />
      <Meter value={1.7} />
      <Badge tone="ok">done</Badge>
      <Row lead={<Icon name="folder" size={14} />} label="stead-project.md" trail="16:02" selected onSelect={() => {}} />
      <KeyValue items={[{ key: "Model", value: "claude-opus-5-5" }]} />
      <EmptyState title="Stead" line="Idle since 16:44" primary={{ label: "New conversation", onClick: () => {} }} />
    </>,
    root,
  );
  expect(Array.from(root.querySelectorAll(".ring")).map((r) => r.className)).toEqual(["ring", "ring warn", "ring err"]);
  expect((root.querySelector(".meter > i") as HTMLElement).style.width).toBe("100%");
  expect(root.querySelector("button.row.selected .trail")!.textContent).toBe("16:02");
  expect(root.querySelector(".kv dd .t1")!.textContent).toBe("claude-opus-5-5");
  expect(root.querySelector(".empty .mk")).not.toBeNull();
  expect(iconNames.length).toBeGreaterThanOrEqual(35);
});

test("panel contract: open replaces or pushes, close empties, SidePanel renders only when open", () => {
  window.runtime = { EventsOn: () => () => {} };
  render(<SidePanel overlay={false} />, root);
  expect(root.innerHTML).toBe("");
  act(() => openPanel({ kind: "details", conversationId: "c1" }));
  act(() => openPanel({ kind: "subagent", conversationId: "c1", childId: "k" }, true));
  expect(panelStack.value.map((t) => t.kind)).toEqual(["details", "subagent"]);
  render(<SidePanel overlay={false} />, root);
  expect(root.querySelector(".panel .ptitle")!.textContent).toBe("Subagent");
  act(() => openPanel({ kind: "run", conversationId: "c1", runId: "r" }));
  expect(panelStack.value.length).toBe(1);
  act(() => closePanel());
  expect(panelStack.value).toEqual([]);
});
