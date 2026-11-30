// Placement engine shared by Tooltip and Popover: preferred side, flip when
// it does not fit, shift inside the window, and keep out of the native
// traffic-light zone (spec §4.3: nothing renders in 0–80 × 0–48).

export type Rect = { x: number; y: number; w: number; h: number };
export type Side = "top" | "bottom" | "left" | "right";
export type Align = "start" | "center" | "end";
export type Placed = { x: number; y: number; side: Side };

export const trafficLights: Rect = { x: 0, y: 0, w: 80, h: 48 };

const opposite: Record<Side, Side> = { top: "bottom", bottom: "top", left: "right", right: "left" };

export function place(
  anchor: Rect,
  size: { w: number; h: number },
  view: { w: number; h: number },
  { side = "bottom", align = "center", gap = 6, margin = 8, avoid = [trafficLights] }: { side?: Side; align?: Align; gap?: number; margin?: number; avoid?: Rect[] } = {},
): Placed {
  const vertical = (s: Side) => s === "top" || s === "bottom";
  const room = (s: Side) =>
    s === "top" ? anchor.y - gap - margin
    : s === "bottom" ? view.h - (anchor.y + anchor.h) - gap - margin
    : s === "left" ? anchor.x - gap - margin
    : view.w - (anchor.x + anchor.w) - gap - margin;
  const need = (s: Side) => (vertical(s) ? size.h : size.w);
  let chosen = side;
  if (room(side) < need(side)) {
    chosen = room(opposite[side]) >= need(side) || room(opposite[side]) > room(side) ? opposite[side] : side;
  }
  const cross = (start: number, length: number, extent: number) =>
    align === "start" ? start : align === "end" ? start + length - extent : start + (length - extent) / 2;
  let x: number;
  let y: number;
  if (vertical(chosen)) {
    y = chosen === "top" ? anchor.y - gap - size.h : anchor.y + anchor.h + gap;
    x = cross(anchor.x, anchor.w, size.w);
  } else {
    x = chosen === "left" ? anchor.x - gap - size.w : anchor.x + anchor.w + gap;
    y = cross(anchor.y, anchor.h, size.h);
  }
  const clamp = (v: number, extent: number, limit: number) => Math.max(margin, Math.min(v, limit - extent - margin));
  x = clamp(x, size.w, view.w);
  y = clamp(y, size.h, view.h);
  for (const z of avoid) {
    if (x < z.x + z.w && x + size.w > z.x && y < z.y + z.h && y + size.h > z.y) {
      const right = z.x + z.w + margin - x;
      const down = z.y + z.h + margin - y;
      if (right <= down && z.x + z.w + margin + size.w <= view.w) {
        x += right;
      } else {
        y += down;
      }
    }
  }
  return { x: Math.round(x), y: Math.round(y), side: chosen };
}

export function rectOf(el: Element): Rect {
  const r = el.getBoundingClientRect();
  return { x: r.left, y: r.top, w: r.width, h: r.height };
}

export function viewport(): { w: number; h: number } {
  return { w: window.innerWidth, h: window.innerHeight };
}
