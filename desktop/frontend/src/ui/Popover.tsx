// Popover (spec §4.4): floating overlay anchored to its opener (or anchor),
// placed by place.ts with flip/shift outside the traffic-light zone. Esc and
// an outside click close it; when it closes with focus inside it or on <body>,
// focus returns to the opener.
import type { ComponentChildren } from "preact";
import { useLayoutEffect, useEffect, useRef, useState } from "preact/hooks";
import { focusables } from "./focus";
import { Icon, type IconName } from "./icons";
import { leave } from "./leave";
import { place, rectOf, viewport, type Align, type Side } from "./place";

export type PopoverProps = {
  label: string;
  onClose: () => void;
  children: ComponentChildren;
  class?: string;
  anchor?: HTMLElement | null;
  side?: Side;
  align?: Align;
  /** Fixed: a height that the content cannot change, less where it would cover clear, the surface it stands above or below. */
  fixed?: { height: number; clear: HTMLElement };
  search?: { value: string; onInput: (v: string) => void; placeholder: string };
  onKeyDown?: (e: KeyboardEvent) => void;
};

export function Popover({ label, onClose, children, class: cls, anchor, side = "bottom", align = "start", fixed, search, onKeyDown }: PopoverProps) {
  const panel = useRef<HTMLDivElement>(null);
  const opener = useRef<HTMLElement | null>(null);
  const [pos, setPos] = useState<{ x: number; y: number; origin: string } | null>(null);

  const reposition = () => {
    const a = anchor ?? opener.current;
    if (!a || !panel.current) {
      return;
    }
    const view = viewport();
    const ar = rectOf(a);
    if (fixed) {
      const c = rectOf(fixed.clear);
      ar.y = c.y;
      ar.h = c.h;
    }
    const gap = 4;
    // Its layout size: the open animation still scales the box on screen.
    const r = { width: panel.current.offsetWidth, height: fixed?.height ?? panel.current.offsetHeight };
    const put = () => place(ar, { w: r.width, h: r.height }, view, { side, align, gap });
    let p = put();
    if (fixed) {
      const over = () => (p.side === "top" ? p.y + r.height + gap - ar.y : ar.y + ar.h + gap - p.y);
      // A lower box can be placed elsewhere, so look again; a rest below 1 px is rounding.
      while (r.height > 0 && over() >= 1) {
        r.height = Math.max(0, r.height - over());
        p = put();
      }
      panel.current.style.height = panel.current.style.maxHeight = `${r.height}px`;
    }
    // The open animation scales from the edge that faces the anchor.
    const ox = Math.max(0, Math.min(r.width, ar.x + ar.w / 2 - p.x));
    const oy = Math.max(0, Math.min(r.height, ar.y + ar.h / 2 - p.y));
    const origin = p.side === "top" ? `${ox}px 100%` : p.side === "bottom" ? `${ox}px 0` : p.side === "left" ? `100% ${oy}px` : `0 ${oy}px`;
    setPos({ x: p.x, y: p.y, origin });
  };
  useLayoutEffect(() => {
    opener.current = document.activeElement as HTMLElement | null;
    reposition();
    (focusables(panel.current!)[0] ?? panel.current!).focus();
    const el = panel.current;
    // A layout cleanup: Preact 11 runs passive cleanups after the node is gone.
    return () => leave(el);
  }, []);
  useEffect(() => {
    const outside = (e: MouseEvent) => {
      const t = e.target as Node;
      if (!panel.current?.contains(t) && !(anchor ?? opener.current)?.contains(t)) {
        // Close after the click has moved focus, so the cleanup sees where it went.
        setTimeout(onClose);
      }
    };
    const esc = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.preventDefault();
        onClose();
      }
    };
    document.addEventListener("mousedown", outside);
    document.addEventListener("keydown", esc);
    window.addEventListener("resize", reposition);
    // The surface can scroll away from under the box; the box's own list can scroll too.
    const scrolled = (e: Event) => {
      if (fixed && !panel.current?.contains(e.target as Node)) {
        reposition();
      }
    };
    document.addEventListener("scroll", scrolled, true);
    const ro = typeof ResizeObserver === "function" ? new ResizeObserver(reposition) : null; // jsdom has none
    ro?.observe(panel.current!);
    if (fixed) {
      ro?.observe(fixed.clear);
    }
    const el = panel.current!;
    return () => {
      const a = document.activeElement;
      if (!a || a === document.body || el.contains(a)) {
        opener.current?.focus();
      }
      ro?.disconnect();
      document.removeEventListener("mousedown", outside);
      document.removeEventListener("keydown", esc);
      window.removeEventListener("resize", reposition);
      document.removeEventListener("scroll", scrolled, true);
    };
  }, []);
  const style = pos ? { left: `${pos.x}px`, top: `${pos.y}px`, right: "auto", bottom: "auto", transformOrigin: pos.origin } : { left: "0px", top: "0px", opacity: "0" }; // not visibility:hidden, which refuses focus
  return (
    <div ref={panel} class={`pop${cls ? ` ${cls}` : ""}`} role="dialog" aria-label={label} tabIndex={-1} style={style} onKeyDown={onKeyDown}>
      {search && (
        <label class="search">
          <Icon name="search" size={14} />
          <input type="text" value={search.value} placeholder={search.placeholder} aria-label={search.placeholder} onInput={(e) => search.onInput(e.currentTarget.value)} />
        </label>
      )}
      {children}
    </div>
  );
}

export type MenuItem = { id: string; icon?: IconName; group?: string; label: string; hint?: string; checked?: boolean; disabled?: boolean; danger?: boolean; onSelect: () => void };

/** Menu: a Popover of rows; ↑/↓/Home/End move the highlight, Enter or Space selects. */
export function Menu({ label, items, onClose, anchor, side, align }: { label: string; items: MenuItem[]; onClose: () => void; anchor?: HTMLElement | null; side?: Side; align?: Align }) {
  const [at, setAt] = useState(Math.max(0, items.findIndex((i) => !i.disabled)));
  const list = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    list.current?.querySelector(".mi.sel")?.scrollIntoView?.({ block: "nearest" });
  }, [at]);
  const choose = (i: MenuItem) => {
    if (i && !i.disabled) {
      onClose();
      i.onSelect();
    }
  };
  const step = (from: number, by: number) => {
    let next = from;
    for (let n = 0; n < items.length; n++) {
      next = (next + by + items.length) % items.length;
      if (!items[next].disabled) {
        break;
      }
    }
    return next;
  };
  const onKeyDown = (e: KeyboardEvent) => {
    const moves: Record<string, () => number> = {
      ArrowDown: () => step(at, 1),
      ArrowUp: () => step(at, -1),
      Home: () => step(-1, 1),
      End: () => step(items.length, -1),
    };
    // The menu owns these keys; an enclosing List must not move focus out of it.
    if (moves[e.key]) {
      e.preventDefault();
      e.stopPropagation();
      setAt(moves[e.key]());
    } else if (e.key === "Enter" || e.key === " ") {
      e.preventDefault();
      e.stopPropagation();
      choose(items[at]);
    }
  };
  return (
    <Popover label={label} onClose={onClose} anchor={anchor} side={side} align={align} onKeyDown={onKeyDown}>
      <div ref={list} role="menu" aria-label={label} aria-activedescendant={items[at] ? `mi-${items[at].id}` : undefined} tabIndex={0}>
        {items.map((it, i) => (
          <div key={it.id} role="none">
            {it.group && <div class="menu-group" aria-hidden="true">{it.group}</div>}
            <button
              type="button"
              id={`mi-${it.id}`}
              role={it.checked !== undefined ? "menuitemcheckbox" : "menuitem"}
              aria-checked={it.checked}
              tabIndex={-1}
              class={["mi", i === at && "sel", it.danger && "danger"].filter(Boolean).join(" ")}
              disabled={it.disabled}
              onMouseEnter={() => !it.disabled && setAt(i)}
              onClick={() => choose(it)}
            >
              {it.icon ? <Icon name={it.icon} size={16} /> : it.checked !== undefined && <span class="chk">{it.checked && <Icon name="check" size={14} />}</span>}
              <span class="lbl">{it.label}</span>
              {it.hint && <span class="r">{it.hint}</span>}
            </button>
          </div>
        ))}
      </div>
    </Popover>
  );
}
