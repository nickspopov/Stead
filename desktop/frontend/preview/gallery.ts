// UI gallery (spec §10 W1): every src/ui primitive in both themes with
// pathological strings. Open gallery.html?theme=light|dark; after render,
// <html data-overflow> holds the overflow probe result as JSON:
// no .t1, .chip, .btn, .pill, .badge, .row * may have scrollHeight > clientHeight+1.
import { Fragment, h, render, type ComponentChildren } from "preact";
import { useEffect, useRef, useState } from "preact/hooks";
import "../src/ui/tokens.css";
import "../src/ui/base.css";
import {
  Avatar, Badge, Button, Chip, Count, Dot, Duration, EmptyState, Icon, iconNames, IconButton, KeyValue, Mark, Menu, Meter, Num, Path, Pill, Ring, Row, Segmented, Sparkline, Spinner, Tag, Tooltip,
} from "../src/ui";

const home = "/home/owner";
const longPath = "/home/owner/projects/stead/desktop/frontend/src/transcript/very-long-directory-name/rows.tsx";
const longTitle = "A very long conversation title about the desktop redesign and scrolling the message history";
const en = "UI v2 — design round with an extraordinarily long conversation title that must end in an ellipsis";
const model = "anthropic/claude-opus-5-5-20261127-experimental-preview-long-model-identifier";
const spark = [4, 5, 4, 7, 5, 4, 8, 10, 6, 5, 9, 12, 9, 11, 14, 12];

const css = `
body{overflow:auto}
.th{background:var(--bg-canvas);color:var(--text);padding:var(--s4);display:flex;flex-direction:column;align-items:flex-start;gap:var(--s3);min-width:0;min-height:100%}
.th>*{max-width:100%}
.th>h3{font:var(--t-caption);color:var(--text-3)}
.line{display:flex;align-items:center;gap:var(--s2);flex-wrap:wrap;min-width:0}
.box{width:220px;min-width:0}
.chrome{background:var(--bg-chrome);padding:var(--s2);border-radius:var(--r-md);min-width:0}
.res-row{display:grid;grid-template-columns:32px 1fr 56px;align-items:center;gap:var(--s2);height:18px;font:var(--t-caption);color:var(--text-3);white-space:nowrap}
.res-row b{font-weight:500;color:var(--text-2);text-align:right;font-variant-numeric:tabular-nums}
.menu-host{height:160px}
`;

const sect = (name: string, ...kids: ComponentChildren[]) => h(Fragment, null, h("h3", null, name), ...kids);
const line = (...kids: ComponentChildren[]) => h("div", { class: "line" }, ...kids);
const noop = () => {};

// The menu needs a mounted anchor, so it opens one frame after its button.
function MenuDemo() {
  const anchor = useRef<HTMLButtonElement>(null);
  const [open, setOpen] = useState(false);
  useEffect(() => setOpen(true), []);
  return h(
    "div",
    { class: "menu-host" },
    h(Button, { size: "sm", ref: anchor } as never, "Conversation menu"),
    open &&
      h(Menu, {
        label: "Conversation",
        anchor: anchor.current,
        onClose: noop,
        items: [
          { id: "r", label: "Rename…", hint: "⌘R", onSelect: noop },
          { id: "c", label: `Copy cwd ${longPath}`, checked: true, onSelect: noop },
          { id: "x", label: "Compact now…", disabled: true, onSelect: noop },
          { id: "s", label: "Stop", danger: true, onSelect: noop },
        ],
      }),
  );
}

function Gallery({ theme }: { theme: string }) {
  return h(
    "section",
    { class: "th", "data-theme-panel": theme },
    sect("Mark", line(h(Mark, { size: 16 }), h(Mark, { size: 32, state: "running" }), h(Mark, { size: 48, state: "offline" }))),
    sect("Icon", line(...iconNames.map((n) => h(Icon, { name: n })))),
    sect(
      "Button",
      line(
        h(Button, null, "Open conversation"),
        h(Button, { variant: "primary" }, "Continue \u201ccore\u201d ↵"),
        h(Button, { variant: "ghost" }, "New conversation ⌘N"),
        h(Button, { variant: "danger" }, "Stop subagent"),
        h(Button, { disabled: true, tip: "Daemon offline" }, "Steer"),
        h(Button, { size: "sm" }, "Collapse"),
      ),
    ),
    sect("IconButton", line(h(IconButton, { icon: "panelRight", label: "Toggle side panel", shortcut: "⌘I" }), h(IconButton, { icon: "more", label: "Conversation menu", on: true }), h(IconButton, { icon: "x", label: "Close", dense: true }))),
    sect("Chip", line(h(Chip, { label: model, icon: "bot" }), h(Chip, { label: "medium" }), h(Chip, { label: longTitle, on: true }), h(Chip, { label: "disabled", disabled: true }))),
    sect(
      "Badge · Pill · Tag · Count · Spinner · Dot",
      line(
        h(Badge, null, "queued"), h(Badge, { tone: "ok", children: "done" }), h(Badge, { tone: "warn", children: "slow" }), h(Badge, { tone: "err", children: "failed" }), h(Badge, { tone: "accent", children: "live" }),
        h(Pill, { tone: "run", spinner: true, children: "Working 1m 13s · 31 steps" }), h(Pill, { tone: "ok", children: "Done 48.2 s" }), h(Pill, { tone: "warn", children: "Reconnecting…" }), h(Pill, { tone: "err", children: "Failed · exit 1" }),
        h(Tag, null, "stead-dev-test"), h(Tag, null, "skills/very-long-skill-name-for-overflow-check"), h(Count, { n: 3 }), h(Count, { n: 1240 }), h(Spinner, null),
        h(Dot, null), h(Dot, { tone: "run" }), h(Dot, { tone: "ok" }), h(Dot, { tone: "warn" }), h(Dot, { tone: "err" }),
      ),
    ),
    sect("Segmented", h("div", { class: "box" }, h(Segmented, { label: "Appearance", value: "dark", onChange: noop, options: [{ value: "system", label: "System" }, { value: "light", label: "Light" }, { value: "dark", label: "Dark (very long label)" }] }))),
    sect(
      "Row (in chrome, 220 px)",
      h(
        "div",
        { class: "chrome box" },
        h(Row, { lead: h(Dot, { tone: "run" }), label: en, trail: "1m", selected: true, onSelect: noop }),
        h(Row, { lead: h(Dot, null), label: longTitle, trail: "40m", onSelect: noop }),
        h(Row, { lead: h(Avatar, { name: "designer" }), label: "designer · running · claude-fable-5-2", trail: h(Duration, { ms: 124_000 }), dense: true }),
      ),
    ),
    sect("Path", h("div", { class: "box" }, h(Path, { path: longPath, home })), h("div", { class: "box" }, h(Path, { path: longPath, home, ui: true, tail: 1 }))),
    sect(
      "Duration · Num",
      line(
        ...[850, 3200, 73_000, 7_500_000, null].map((ms) => h(Duration, { ms })),
        h(Num, { value: 256_000, kind: "tokens" }), h(Num, { value: 1_240_000, kind: "tokens" }), h(Num, { value: 612 * 2 ** 20, kind: "bytes" }), h(Num, { value: 12.4 * 2 ** 30, kind: "bytes" }), h(Num, { value: 240, kind: "percent" }), h(Num, { value: undefined, kind: "percent" }),
      ),
    ),
    sect(
      "Meter · Sparkline · Ring (sidebar 216: 240% · 12.4 GB · 99 processes)",
      h(
        "div",
        { class: "chrome", style: { width: "216px" } },
        h("div", { class: "res-row" }, h("span", null, "CPU"), h(Sparkline, { values: spark, tone: "warn" }), h("b", null, "240%")),
        h("div", { class: "res-row" }, h("span", null, "Mem"), h(Meter, { value: 0.9, tone: "warn" }), h("b", null, "12.4 GB")),
        h("div", { class: "res-row" }, h("span", null, "CPU"), h(Sparkline, { values: spark, dim: true }), h("b", null, "—")),
        h(Row, { lead: h(Dot, { tone: "ok" }), label: "Host · 99 processes", dense: true }),
      ),
      line(h(Meter, { value: 0.26, tone: "accent", lg: true }), h(Ring, { percent: 26 }), h(Ring, { percent: 74 }), h(Ring, { percent: 93 })),
    ),
    sect(
      "KeyValue",
      h(
        "div",
        { class: "box" },
        h(KeyValue, {
          items: [
            { key: "Model", value: model },
            { key: "Working dir", value: h(Path, { path: longPath, home }) },
            { key: "Skills", value: h(Fragment, null, h(Tag, null, "stead-dev-test"), h(Tag, null, "stead-release"), h(Tag, null, "exa-search")), wrap: true },
            { key: "Memory", value: "d9c60b2 · 16:02" },
          ],
        }),
      ),
    ),
    sect("Avatar", line(...["designer", "product-review", "core", "a-refinement", "w1", "σχεδιαστής"].map((n) => h(Avatar, { name: n })), h(Avatar, { name: "designer", size: 20 }))),
    sect("Tooltip", line(h(Tooltip, { text: "Toggle side panel", shortcut: "⌘I", children: h(Button, { size: "sm", id: "tip" }, "Hover me") }))),
    sect("Menu (Popover)", h(MenuDemo, null)),
    sect("EmptyState", h(EmptyState, { title: longTitle, line: "Idle since 16:44 · memory d9c60b2", primary: { label: "Continue \u201ccore\u201d", onClick: noop, shortcut: "↵" }, suggestions: [{ label: "New conversation", onClick: noop, shortcut: "⌘N" }] })),
  );
}

function probe(): { pass: boolean; offenders: string[]; pageOverflowX: boolean } {
  const offenders: string[] = [];
  for (const el of document.querySelectorAll<HTMLElement>(".t1, .chip, .btn, .pill, .badge, .row *")) {
    if (el.scrollHeight > el.clientHeight + 1) {
      offenders.push(`${el.className || el.tagName} "${(el.textContent ?? "").slice(0, 40)}" ${el.scrollHeight}>${el.clientHeight}`);
    }
  }
  const pageOverflowX = document.documentElement.scrollWidth > document.documentElement.clientWidth;
  for (const el of document.querySelectorAll<HTMLElement>("#app *")) {
    if (el.getBoundingClientRect().right > document.documentElement.clientWidth + 1) {
      offenders.push(`outside window: ${el.className || el.tagName}`);
    }
  }
  return { pass: offenders.length === 0 && !pageOverflowX, offenders, pageOverflowX };
}

const style = document.createElement("style");
style.textContent = css;
document.head.append(style);
const theme = new URLSearchParams(location.search).get("theme") ?? "dark";
document.documentElement.dataset.theme = theme;
render(h(Gallery, { theme }), document.getElementById("app")!);
requestAnimationFrame(() =>
  requestAnimationFrame(() => {
    document.documentElement.dataset.overflow = JSON.stringify(probe());
    document.documentElement.dataset.previewReady = "1";
  }),
);
(window as unknown as { __galleryProbe: typeof probe }).__galleryProbe = probe;
