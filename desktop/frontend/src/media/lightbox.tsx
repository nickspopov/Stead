// The media lightbox (spec §3.1 Media). Images: fit, 100 % and zoom under the
// pointer (click, trackpad pinch through ctrl-wheel or Safari gesture events,
// two-finger touch, keys), drag and two-finger scroll to pan, paging by keys,
// buttons and a horizontal swipe. Videos: the native player, never autoplayed.
// Esc or a click on the background closes and returns focus to the opener.
// The viewer only displays URLs its openers already show: it creates and
// revokes no object URLs and fetches nothing else.

import { signal } from "@preact/signals";
import { useEffect, useLayoutEffect, useRef, useState } from "preact/hooks";
import { size } from "../transcript/step";
import { Button, IconButton, Spinner } from "../ui";
import { focusables, trapTab } from "../ui/focus";
import { track } from "./video";
import { clampView, clickZoom, fitScale, fitView, maxScale, panBy, wheelFactor, zoomAt, type Size, type View } from "./zoom";
import "./lightbox.css";

export interface LightboxItem {
  src: string;
  label: string;
  mime: string;
  bytes: number;
}

interface Open {
  items: LightboxItem[];
  index: number;
  opener: HTMLElement | null;
}

export const lightbox = signal<Open | null>(null);

const isVideo = (item: LightboxItem) => item.mime.startsWith("video/");

/**
 * openLightbox shows the media of opener; paging walks the media of its
 * [data-lightbox-scope] (the unsent composer tray), else of its transcript
 * (outside any scope), else of the document outside any scope, in reading
 * order. Inert or hidden copies are skipped.
 */
export function openLightbox(opener: HTMLElement): void {
  const scope = opener.closest("[data-lightbox-scope]");
  const root = scope ?? opener.closest(".transcript-host") ?? document;
  const thumbs = Array.from(root.querySelectorAll<HTMLElement>("[data-lightbox]")).filter(
    (t) => t === opener || (t.closest("[data-lightbox-scope]") === scope && !t.closest("[inert], [aria-hidden='true']")),
  );
  const at = thumbs.indexOf(opener);
  const list = at < 0 ? [opener] : thumbs;
  lightbox.value = { items: list.map((t) => JSON.parse(t.dataset.lightbox!) as LightboxItem), index: Math.max(0, at), opener };
}

function close(): void {
  const opener = lightbox.value?.opener;
  lightbox.value = null;
  if (opener?.isConnected) {
    opener.focus();
  }
}

/** page moves by step without wrapping; it reports whether it moved. */
function page(step: number): boolean {
  const open = lightbox.value;
  const index = (open?.index ?? 0) + step;
  if (!open || index < 0 || index >= open.items.length) {
    return false;
  }
  lightbox.value = { ...open, index };
  return true;
}

/** kind names a MIME type the way Finder does: PNG, JPEG, MP4. */
function kind(mime: string): string {
  const sub = mime.split(";")[0].split("/")[1] ?? "";
  return sub.replace(/\+.*$/, "").replace(/^x-/, "").toUpperCase() || mime;
}

interface Zoom {
  ready: boolean;
  s: number;
  min: number;
  max: number;
  fitted: boolean;
}

interface Control {
  zoomBy(factor: number): void;
  fit(): void;
  actual(): void;
  toggle(): void;
}

const idle: Zoom = { ready: false, s: 1, min: 1, max: 1, fitted: true };

export function Lightbox() {
  const open = lightbox.value;
  return open ? <Viewer open={open} /> : null;
}

function Viewer({ open }: { open: Open }) {
  const { items, index } = open;
  const item = items[index];
  const video = isVideo(item);
  const dialog = useRef<HTMLDivElement>(null);
  const control = useRef<Control | null>(null);
  const [zoom, setZoom] = useState<Zoom>(idle);
  // Focus moves in the same commit as the open, so keys pressed right after the click reach the viewer.
  useLayoutEffect(() => dialog.current?.focus(), []);
  // Paging can disable the focused Next or remove the zoom buttons: focus then
  // moves to the surviving pager button, else to the dialog, so keys keep working.
  useEffect(() => {
    const d = dialog.current;
    const at = document.activeElement as HTMLButtonElement | null;
    if (!d || (at && d.contains(at) && !at.disabled)) {
      return;
    }
    const pager = Array.from(d.querySelectorAll<HTMLButtonElement>(".lightbox-pager button:not([disabled])"));
    (pager[0] ?? d).focus();
  });
  // The neighbours load ahead, so paging shows them at once.
  useEffect(() => {
    for (const n of [items[index - 1], items[index + 1]]) {
      if (n && !isVideo(n)) {
        new Image().src = n.src;
      }
    }
  }, [index, items]);
  const onKey = (e: KeyboardEvent) => {
    if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      close();
      return;
    }
    if (e.key === "Tab") {
      const d = dialog.current!;
      const items = focusables(d);
      // From the dialog itself (where focus starts) Tab enters at the first control and Shift+Tab at the last.
      if (document.activeElement === d || !d.contains(document.activeElement)) {
        e.preventDefault();
        (e.shiftKey ? items[items.length - 1] : items[0])?.focus();
        return;
      }
      trapTab(d, e);
      return;
    }
    // ⌘ and ⌃ keys stay with the app; the native video controls keep their keys.
    if (e.metaKey || e.ctrlKey || e.altKey || (e.target as HTMLElement).tagName === "VIDEO") {
      return;
    }
    const c = control.current;
    const keys: Record<string, () => unknown> = {
      ArrowLeft: () => page(-1),
      ArrowRight: () => page(1),
      Home: () => page(-index),
      End: () => page(items.length - 1 - index),
      "+": () => c?.zoomBy(1.25),
      "=": () => c?.zoomBy(1.25),
      "-": () => c?.zoomBy(0.8),
      "0": () => c?.fit(),
      "1": () => c?.actual(),
    };
    const run = keys[e.key];
    if (run) {
      e.preventDefault();
      run();
    }
  };
  const percent = `${Math.round(zoom.s * 100)}%`;
  return (
    <div class="lightbox lightbox-media" role="dialog" aria-modal="true" aria-label={item.label} tabIndex={-1} ref={dialog} onKeyDown={onKey}>
      <div class="lightbox-bar">
        <span class="lightbox-meta" aria-live="polite">
          <span class="lightbox-name">{item.label}</span>
          <span class="lightbox-detail">
            {kind(item.mime)} · {size(item.bytes)}
          </span>
        </span>
        {!video && zoom.ready && (
          <span class="lightbox-group" role="group" aria-label="Zoom">
            <IconButton icon="minus" label="Zoom out" shortcut="−" disabled={zoom.s <= zoom.min + 1e-3} onClick={() => control.current?.zoomBy(0.8)} />
            <Button variant="ghost" size="sm" class="lightbox-scale" tip={zoom.fitted ? "Zoom in" : "Fit to window"} shortcut={zoom.fitted ? undefined : "0"} aria-label={`${percent}, ${zoom.fitted ? "zoom in" : "fit to window"}`} onClick={() => control.current?.toggle()}>
              {percent}
            </Button>
            <IconButton icon="plus" label="Zoom in" shortcut="+" disabled={zoom.s >= zoom.max - 1e-3} onClick={() => control.current?.zoomBy(1.25)} />
          </span>
        )}
        {items.length > 1 && (
          <span class="lightbox-group lightbox-pager" role="group" aria-label="Browse">
            <IconButton icon="chevronLeft" label="Previous" shortcut="←" disabled={index === 0} onClick={() => page(-1)} />
            <span class="lightbox-count">
              {index + 1} of {items.length}
            </span>
            <IconButton icon="chevronRight" label="Next" shortcut="→" disabled={index === items.length - 1} onClick={() => page(1)} />
          </span>
        )}
        <IconButton icon="x" label="Close" shortcut="Esc" onClick={close} />
      </div>
      {video ? <VideoStage key={item.src} src={item.src} /> : <ImageStage key={item.src} item={item} control={control} onZoom={setZoom} />}
    </div>
  );
}

/** useBackground closes on the click that follows a press on the background, never on the press itself, so the click cannot land on what the viewer covered. */
function useBackground() {
  const armed = useRef(false);
  return {
    arm: () => (armed.current = true),
    disarm: () => (armed.current = false),
    onClick: () => {
      if (armed.current) {
        armed.current = false;
        close();
      }
    },
  };
}

function VideoStage({ src }: { src: string }) {
  const ref = useRef<HTMLVideoElement>(null);
  useEffect(() => (ref.current ? track(ref.current) : undefined), []);
  return (
    <div class="lightbox-stage video" onClick={(e) => e.target === e.currentTarget && close()}>
      <video ref={ref} class="lightbox-video" src={src} controls playsInline preload="metadata" />
    </div>
  );
}

/** A trackpad swipe pages once per gesture: its momentum, which outlives the page it started on, is spent here. */
const swipe = { sum: 0, last: 0, done: false };
/** Safari reports a trackpad pinch as gesture events; ctrl-wheels until shortly after one are the same pinch. */
let gestureUntil = 0;

interface Press {
  id: number;
  type: string;
  x0: number;
  y0: number;
  v0: View;
  moved: boolean;
  onImage: boolean;
  pinch?: { d0: number; mx: number; my: number; v0: View };
}

type Pt = { x: number; y: number };

function ImageStage({ item, control, onZoom }: { item: LightboxItem; control: { current: Control | null }; onZoom: (z: Zoom) => void }) {
  const stage = useRef<HTMLDivElement>(null);
  const img = useRef<HTMLImageElement>(null);
  const natural = useRef<Size | null>(null);
  const view = useRef<View>({ s: 1, x: 0, y: 0 });
  const fitted = useRef(true);
  const pointers = useRef(new Map<number, Pt>());
  const press = useRef<Press | null>(null);
  const lastTap = useRef({ t: 0, x: 0, y: 0 });
  const gesture = useRef<View | null>(null);
  const background = useBackground();
  const [state, setState] = useState<"loading" | "ready" | "failed">("loading");
  const alive = useRef(true);

  const box = (): Size => ({ w: stage.current?.clientWidth ?? 0, h: stage.current?.clientHeight ?? 0 });
  const pad = () => (stage.current ? parseFloat(getComputedStyle(stage.current).paddingLeft) || 0 : 0);
  const local = (x: number, y: number): Pt => {
    const r = stage.current?.getBoundingClientRect() ?? { left: 0, top: 0 };
    return { x: x - r.left, y: y - r.top };
  };
  const centre = (): Pt => ({ x: box().w / 2, y: box().h / 2 });

  const apply = (next: View, animate = false) => {
    const n = natural.current;
    if (!n || !alive.current || !stage.current) {
      return;
    }
    view.current = next;
    const fit = fitScale(n, box(), pad());
    fitted.current = next.s <= fit + 1e-3;
    const el = img.current;
    if (el) {
      el.classList.toggle("animate", animate);
      el.style.transform = `translate(${next.x}px, ${next.y}px) scale(${next.s})`;
    }
    if (stage.current) {
      stage.current.dataset.zoom = fitted.current ? "fit" : "in";
    }
    onZoom({ ready: true, s: next.s, min: fit, max: maxScale(n, box()), fitted: fitted.current });
  };
  const fit = (animate = true) => natural.current && apply(fitView(natural.current, box(), pad()), animate);
  const zoomTo = (s: number, at: Pt, animate = false) => natural.current && apply(zoomAt(view.current, s, at.x, at.y, natural.current, box(), pad()), animate);
  const toggleAt = (at: Pt) => natural.current && (fitted.current ? zoomTo(clickZoom(natural.current, box(), pad()), at, true) : fit());

  control.current = {
    zoomBy: (f) => zoomTo(view.current.s * f, centre(), true),
    fit: () => fit(),
    actual: () => zoomTo(1, centre(), true),
    toggle: () => toggleAt(centre()),
  };

  useLayoutEffect(() => {
    alive.current = true;
    onZoom(idle);
    return () => void (alive.current = false);
  }, []);

  useEffect(() => {
    const el = stage.current!;
    // The fitted view follows the window; a zoomed one only stays inside it.
    const resize = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(() => (fitted.current ? fit(false) : natural.current && apply(clampView(view.current, natural.current, box()))));
    resize?.observe(el);
    const onWheel = (e: WheelEvent) => {
      e.preventDefault();
      const n = natural.current;
      if (!n) {
        return;
      }
      if (e.ctrlKey) {
        if (performance.now() >= gestureUntil) {
          zoomTo(view.current.s * wheelFactor(e.deltaY, e.deltaMode), local(e.clientX, e.clientY));
        }
        return;
      }
      const unit = e.deltaMode === 1 ? 16 : e.deltaMode === 2 ? box().h : 1;
      if (!fitted.current) {
        apply(panBy(view.current, -e.deltaX * unit, -e.deltaY * unit, n, box()));
        return;
      }
      const now = performance.now();
      if (now - swipe.last > 300) {
        swipe.sum = 0;
        swipe.done = false;
      }
      swipe.last = now;
      if (!swipe.done && Math.abs(e.deltaX) > Math.abs(e.deltaY)) {
        swipe.sum += e.deltaX * unit;
        if (Math.abs(swipe.sum) > 80) {
          swipe.done = true;
          page(swipe.sum > 0 ? 1 : -1);
        }
      }
    };
    type Gesture = Event & { scale: number; clientX?: number; clientY?: number };
    const onGestureStart = (e: Event) => {
      e.preventDefault();
      // A touch pinch arrives as pointers too (iOS); the pointers drive it.
      if (pointers.current.size === 0 && natural.current) {
        gesture.current = view.current;
        gestureUntil = Infinity;
        img.current?.classList.remove("animate");
      }
    };
    const onGestureChange = (e: Event) => {
      e.preventDefault();
      const g = e as Gesture;
      if (gesture.current && natural.current) {
        const at = g.clientX === undefined || g.clientY === undefined ? centre() : local(g.clientX, g.clientY);
        apply(zoomAt(view.current, gesture.current.s * g.scale, at.x, at.y, natural.current, box(), pad()));
      }
    };
    const onGestureEnd = (e: Event) => {
      e.preventDefault();
      gesture.current = null;
      gestureUntil = performance.now() + 150;
    };
    el.addEventListener("wheel", onWheel, { passive: false });
    el.addEventListener("gesturestart", onGestureStart);
    el.addEventListener("gesturechange", onGestureChange);
    el.addEventListener("gestureend", onGestureEnd);
    return () => {
      resize?.disconnect();
      el.removeEventListener("wheel", onWheel);
      el.removeEventListener("gesturestart", onGestureStart);
      el.removeEventListener("gesturechange", onGestureChange);
      el.removeEventListener("gestureend", onGestureEnd);
      if (gestureUntil === Infinity) {
        gestureUntil = 0;
      }
    };
  }, []);

  const onLoad = (e: Event) => {
    // A load can land after the viewer closed or paged on (a fast click on the
    // background while the image loads): this stage is gone then, and so is the work.
    const el = e.currentTarget as HTMLImageElement;
    if (!alive.current || el !== img.current) {
      return;
    }
    // An SVG without intrinsic size reports 0: give it the stage.
    natural.current = { w: el.naturalWidth || box().w || 1, h: el.naturalHeight || box().h || 1 };
    el.style.width = `${natural.current.w}px`;
    el.style.height = `${natural.current.h}px`;
    fit(false);
    setState("ready");
  };

  const startPinch = (p: Press) => {
    const [a, b] = [...pointers.current.values()];
    const m = local((a.x + b.x) / 2, (a.y + b.y) / 2);
    p.pinch = { d0: Math.hypot(a.x - b.x, a.y - b.y) || 1, mx: m.x, my: m.y, v0: view.current };
    p.moved = true;
  };

  const onPointerDown = (e: PointerEvent) => {
    if (e.pointerType === "mouse" && e.button !== 0) {
      return;
    }
    background.disarm();
    e.preventDefault();
    stage.current?.setPointerCapture?.(e.pointerId);
    pointers.current.set(e.pointerId, { x: e.clientX, y: e.clientY });
    img.current?.classList.remove("animate");
    if (pointers.current.size === 1) {
      press.current = { id: e.pointerId, type: e.pointerType, x0: e.clientX, y0: e.clientY, v0: view.current, moved: false, onImage: e.target === img.current };
    } else if (pointers.current.size === 2 && press.current && natural.current) {
      startPinch(press.current);
    }
  };

  const onPointerMove = (e: PointerEvent) => {
    const p = press.current;
    const n = natural.current;
    if (!p || !pointers.current.has(e.pointerId)) {
      return;
    }
    pointers.current.set(e.pointerId, { x: e.clientX, y: e.clientY });
    if (p.pinch && n && pointers.current.size >= 2) {
      const [a, b] = [...pointers.current.values()];
      const m = local((a.x + b.x) / 2, (a.y + b.y) / 2);
      const s = (p.pinch.v0.s * Math.hypot(a.x - b.x, a.y - b.y)) / p.pinch.d0;
      apply(panBy(zoomAt(p.pinch.v0, s, p.pinch.mx, p.pinch.my, n, box(), pad()), m.x - p.pinch.mx, m.y - p.pinch.my, n, box()));
      return;
    }
    if (e.pointerId !== p.id || !n) {
      return;
    }
    const dx = e.clientX - p.x0;
    const dy = e.clientY - p.y0;
    if (!p.moved && Math.hypot(dx, dy) > (p.type === "mouse" ? 3 : 8)) {
      p.moved = true;
      stage.current?.setAttribute("data-drag", "");
    }
    if (!p.moved) {
      return;
    }
    if (!fitted.current) {
      apply(panBy(p.v0, dx, dy, n, box()));
    } else if (p.type !== "mouse") {
      // A finger at fit drags the image sideways: release past the threshold pages.
      const el = img.current;
      if (el) {
        el.style.transform = `translate(${p.v0.x + dx}px, ${p.v0.y}px) scale(${p.v0.s})`;
      }
    }
  };

  const onPointerUp = (e: PointerEvent) => {
    const p = press.current;
    if (!pointers.current.delete(e.pointerId) || !p) {
      return;
    }
    if (p.pinch) {
      if (pointers.current.size === 1) {
        // One finger stays down: it pans on from where it is, and its release is no tap.
        const [[id, q]] = [...pointers.current.entries()];
        press.current = { id, type: p.type, x0: q.x, y0: q.y, v0: view.current, moved: true, onImage: false };
      } else if (pointers.current.size === 0) {
        press.current = null;
        stage.current?.removeAttribute("data-drag");
        if (fitted.current) {
          fit();
        }
      }
      return;
    }
    if (pointers.current.size > 0) {
      return;
    }
    press.current = null;
    stage.current?.removeAttribute("data-drag");
    const dx = e.clientX - p.x0;
    const dy = e.clientY - p.y0;
    if (e.type === "pointercancel") {
      if (fitted.current) {
        fit(false);
      }
      return;
    }
    if (p.moved) {
      if (fitted.current && p.type !== "mouse") {
        const step = Math.abs(dx) > 60 && Math.abs(dx) > 1.5 * Math.abs(dy) ? (dx < 0 ? 1 : -1) : 0;
        if (!step || !page(step)) {
          fit();
        }
      }
      return;
    }
    const at = local(e.clientX, e.clientY);
    if (p.type !== "touch") {
      if (p.onImage) {
        toggleAt(at);
      } else {
        background.arm();
      }
      return;
    }
    // Touch: a double tap zooms; a single tap on the background closes.
    const now = performance.now();
    if (now - lastTap.current.t < 300 && Math.hypot(at.x - lastTap.current.x, at.y - lastTap.current.y) < 30) {
      lastTap.current.t = 0;
      toggleAt(at);
    } else {
      lastTap.current = { t: now, x: at.x, y: at.y };
      if (!p.onImage && fitted.current) {
        background.arm();
      }
    }
  };

  return (
    <div
      ref={stage}
      class="lightbox-stage"
      data-zoom="fit"
      onPointerDown={onPointerDown}
      onPointerMove={onPointerMove}
      onPointerUp={onPointerUp}
      onPointerCancel={onPointerUp}
      onClick={background.onClick}
    >
      {state === "failed" ? (
        <p class="media-missing lightbox-missing">{item.label} · Image unavailable</p>
      ) : (
        <img ref={img} class={state === "ready" ? "lightbox-image ready" : "lightbox-image"} src={item.src} alt={item.label} draggable={false} onLoad={onLoad} onError={(e) => alive.current && e.currentTarget === img.current && setState("failed")} />
      )}
      {state === "loading" && (
        <span class="lightbox-loading">
          <Spinner />
        </span>
      )}
    </div>
  );
}
