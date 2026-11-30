// Tooltip (spec §4.4): replaces native title= on controls. Shows after 500 ms
// of hover, immediately on keyboard focus; placed by place.ts outside the
// traffic-light zone. Rendered into document.body so no transform clips it.
// While open, the focused element is described by the tip (aria-describedby).
// reach makes the host itself a tab stop, so a disabled control's reason can be
// read from the keyboard.
import type { ComponentChildren } from "preact";
import { createPortal } from "preact/compat";
import { useLayoutEffect, useRef, useState } from "preact/hooks";
import { leave } from "./leave";
import { place, rectOf, viewport, type Side } from "./place";

export const tooltipDelay = 500;

let tipIds = 0;

export function Tooltip({ text, shortcut, side = "bottom", reach, children }: { text: string; shortcut?: string; side?: Side; reach?: boolean; children: ComponentChildren }) {
  const host = useRef<HTMLSpanElement>(null);
  const tip = useRef<HTMLDivElement>(null);
  const timer = useRef<ReturnType<typeof setTimeout>>(undefined);
  const [open, setOpen] = useState(false);
  const [pos, setPos] = useState<{ x: number; y: number } | null>(null);
  const [id] = useState(() => `tip-${++tipIds}`);

  const anchor = () => host.current?.firstElementChild ?? host.current;
  const show = (delay: number) => {
    clearTimeout(timer.current);
    timer.current = setTimeout(() => setOpen(true), delay);
  };
  const hide = () => {
    clearTimeout(timer.current);
    leave(tip.current);
    setOpen(false);
    setPos(null);
  };
  useLayoutEffect(() => {
    const a = anchor();
    if (open && a && tip.current) {
      const r = tip.current.getBoundingClientRect();
      setPos(place(rectOf(a), { w: r.width, h: r.height }, viewport(), { side }));
    }
  }, [open, text]);
  useLayoutEffect(() => {
    const target = reach ? host.current : anchor();
    if (!open || !target || target.getAttribute("aria-label") === text) {
      return;
    }
    target.setAttribute("aria-describedby", id);
    return () => target.removeAttribute("aria-describedby");
  }, [open, text, reach]);
  useLayoutEffect(() => () => clearTimeout(timer.current), []);

  const long = text.length > 60;
  return (
    <span
      ref={host}
      class={reach ? "tip-host reach" : "tip-host"}
      tabIndex={reach ? 0 : undefined}
      onMouseOver={() => show(tooltipDelay)}
      onMouseOut={(e) => !host.current?.contains(e.relatedTarget as Node) && hide()}
      onFocusIn={(e) => (e.target as HTMLElement).matches(":focus-visible") && show(0)}
      onFocusOut={hide}
      onKeyDown={(e) => e.key === "Escape" && open && hide()}
      onMouseDown={hide}
    >
      {children}
      {open &&
        text &&
        createPortal(
          <div ref={tip} id={id} class={`tip${long ? " multi" : ""}`} role="tooltip" style={pos ? { left: `${pos.x}px`, top: `${pos.y}px` } : { left: "0px", top: "0px", visibility: "hidden" }}>
            <span class={long ? undefined : "t1"}>{text}</span>
            {shortcut && <span class="kbd">{shortcut}</span>}
          </div>,
          document.body,
        )}
    </span>
  );
}
