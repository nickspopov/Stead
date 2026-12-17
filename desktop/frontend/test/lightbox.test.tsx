// The image lightbox: zoom geometry, galleries per transcript, paging,
// zoom under the pointer by click, ctrl-wheel, Safari gesture events and two
// fingers, panning, swipe paging, background close and focus. jsdom has no
// layout: the stage and image sizes are set on the elements.
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { installMedia } from "../src/media";
import { focusables } from "../src/ui/focus";
import { lightbox, openLightbox, type LightboxItem } from "../src/media/lightbox";
import { clampView, clickZoom, fitScale, fitView, maxScale, panBy, wheelFactor, zoomAt } from "../src/media/zoom";
import { activeProfileId } from "../src/state/profile";

let root: HTMLElement;
let uninstall: () => void;

beforeEach(() => {
  window.runtime = { EventsOn: () => () => undefined } as never;
  activeProfileId.value = "default";
  root = document.createElement("div");
  document.body.appendChild(root);
  uninstall = installMedia();
});

afterEach(() => {
  act(() => void (lightbox.value = null));
  render(null, root);
  root.remove();
  uninstall();
  vi.restoreAllMocks();
});

const item = (label: string, mime = "image/png"): LightboxItem => ({ src: `/media/1/default/${label}`, label, mime, bytes: 2048 });

function Thumbs({ labels, mime }: { labels: string[]; mime?: string }) {
  return (
    <>
      {labels.map((l) => (
        <button type="button" key={l} class="media-thumb" data-lightbox={JSON.stringify(item(l, mime))} onClick={(e) => openLightbox(e.currentTarget)}>
          {l}
        </button>
      ))}
    </>
  );
}

/** stage sizes the stage (800×600, no padding in jsdom) and loads the image at w×h. */
function stage(w = 1600, h = 1200) {
  const el = document.querySelector<HTMLElement>(".lightbox-stage")!;
  Object.defineProperty(el, "clientWidth", { configurable: true, value: 800 });
  Object.defineProperty(el, "clientHeight", { configurable: true, value: 600 });
  el.getBoundingClientRect = () => ({ left: 0, top: 0, right: 800, bottom: 600, width: 800, height: 600, x: 0, y: 0, toJSON: () => ({}) });
  const img = el.querySelector<HTMLImageElement>("img")!;
  Object.defineProperty(img, "naturalWidth", { configurable: true, value: w });
  Object.defineProperty(img, "naturalHeight", { configurable: true, value: h });
  act(() => void img.dispatchEvent(new Event("load")));
  return { el, img };
}

/** transform reads the image's translate and scale. */
function transform(img: HTMLImageElement) {
  // jsdom shortens translate(0px, 0px) to translate(0px).
  const m = img.style.transform.match(/translate\(([^)]*)\) scale\(([^)]*)\)/)!;
  const [x, y = "0"] = m[1].split(",").map((v) => v.trim());
  return { x: parseFloat(x), y: parseFloat(y), s: parseFloat(m[2]) };
}

function pointer(target: EventTarget, type: string, x: number, y: number, extra: { id?: number; kind?: string } = {}) {
  const e = new MouseEvent(type, { bubbles: true, cancelable: true, clientX: x, clientY: y, button: 0 });
  Object.defineProperty(e, "pointerId", { value: extra.id ?? 1 });
  Object.defineProperty(e, "pointerType", { value: extra.kind ?? "mouse" });
  act(() => void target.dispatchEvent(e));
}

const press = (target: EventTarget, el: HTMLElement, x: number, y: number) => {
  pointer(target, "pointerdown", x, y);
  pointer(el, "pointerup", x, y);
  act(() => void el.dispatchEvent(new MouseEvent("click", { bubbles: true, clientX: x, clientY: y })));
};

function wheel(el: HTMLElement, init: WheelEventInit) {
  const e = new WheelEvent("wheel", { bubbles: true, cancelable: true, clientX: 200, clientY: 150, ...init });
  act(() => void el.dispatchEvent(e));
  return e;
}

function gesture(el: HTMLElement, type: string, scale: number) {
  const e = new Event(type, { bubbles: true, cancelable: true });
  Object.assign(e, { scale, clientX: 200, clientY: 150 });
  act(() => void el.dispatchEvent(e));
  return e;
}

const key = (k: string, init: KeyboardEventInit = {}) => act(() => void document.querySelector(".lightbox")!.dispatchEvent(new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true, ...init })));

function open(labels = ["a", "b", "c"], at = 0) {
  render(
    <div class="transcript-host">
      <Thumbs labels={labels} />
    </div>,
    root,
  );
  const thumb = root.querySelectorAll<HTMLButtonElement>(".media-thumb")[at];
  thumb.focus();
  act(() => thumb.click());
  return thumb;
}

test("zoom geometry: fit never upscales, zoom keeps the point under the pointer, pan stays inside", () => {
  const img = { w: 1600, h: 1200 };
  const box = { w: 800, h: 600 };
  expect(fitScale(img, box)).toBe(0.5);
  expect(fitScale({ w: 100, h: 50 }, box)).toBe(1);
  expect(fitScale(img, box, 100)).toBeCloseTo(400 / 1200);
  expect(fitView({ w: 100, h: 50 }, box)).toEqual({ s: 1, x: 350, y: 275 });
  const z = zoomAt(fitView(img, box), 1, 200, 150, img, box);
  // The image point under (200, 150) at fit is (400, 300); at 100 % it is still under the pointer.
  expect(z).toEqual({ s: 1, x: 200 - 400, y: 150 - 300 });
  expect(zoomAt(z, 0.1, 0, 0, img, box).s).toBe(0.5);
  expect(zoomAt(z, 100, 0, 0, img, box).s).toBe(maxScale(img, box));
  expect(panBy(z, 10_000, -10_000, img, box)).toEqual({ s: 1, x: 0, y: 600 - 1200 });
  expect(clampView({ s: 1, x: 5, y: 5 }, { w: 100, h: 100 }, box)).toEqual({ s: 1, x: 350, y: 250 });
  expect(clickZoom(img, box)).toBe(1);
  expect(clickZoom({ w: 100, h: 50 }, box)).toBe(2);
  expect(wheelFactor(-10, 0)).toBeGreaterThan(1);
  expect(wheelFactor(3, 1)).toBe(wheelFactor(48, 0));
  expect(wheelFactor(-500, 0)).toBe(wheelFactor(-50, 0));
});

test("a gallery covers its own transcript only, skips inert copies, and pages without wrapping", () => {
  render(
    <>
      <div class="transcript-host" id="main">
        <Thumbs labels={["m1", "m2"]} />
        <div inert>
          <Thumbs labels={["ghost"]} />
        </div>
      </div>
      <div class="transcript-host" id="child">
        <Thumbs labels={["c1"]} />
      </div>
    </>,
    root,
  );
  act(() => root.querySelector<HTMLButtonElement>("#main .media-thumb")!.click());
  expect(lightbox.value!.items.map((i) => i.label)).toEqual(["m1", "m2"]);
  expect(document.querySelector(".lightbox-count")!.textContent).toBe("1 of 2");
  expect(document.querySelector<HTMLButtonElement>('[aria-label="Previous"]')!.disabled).toBe(true);
  key("ArrowLeft");
  expect(lightbox.value!.index).toBe(0);
  key("ArrowRight");
  expect(document.querySelector(".lightbox-count")!.textContent).toBe("2 of 2");
  expect(document.querySelector(".lightbox-meta")!.getAttribute("aria-live")).toBe("polite");
  key("ArrowRight");
  expect(lightbox.value!.index).toBe(1);
  key("Home");
  expect(lightbox.value!.index).toBe(0);
  key("End");
  expect(lightbox.value!.index).toBe(1);
  act(() => void (lightbox.value = null));
  act(() => root.querySelector<HTMLButtonElement>("#child .media-thumb")!.click());
  expect(lightbox.value!.items.map((i) => i.label)).toEqual(["c1"]);
  expect(document.querySelector(".lightbox-count")).toBeNull();
});

test("a click zooms to 100 % under the pointer, a drag pans, a second click fits; the bar follows", () => {
  open();
  const { el, img } = stage();
  expect(transform(img)).toEqual({ x: 0, y: 0, s: 0.5 });
  expect(el.dataset.zoom).toBe("fit");
  expect(document.querySelector(".lightbox-scale")!.textContent).toBe("50%");
  press(img, el, 200, 150);
  expect(transform(img)).toEqual({ x: -200, y: -150, s: 1 });
  expect(img.classList.contains("animate")).toBe(true);
  expect(el.dataset.zoom).toBe("in");
  expect(document.querySelector(".lightbox-scale")!.textContent).toBe("100%");
  // A drag pans and is no click.
  pointer(img, "pointerdown", 300, 300);
  pointer(el, "pointermove", 350, 320);
  expect(el.hasAttribute("data-drag")).toBe(true);
  expect(transform(img)).toEqual({ x: -150, y: -130, s: 1 });
  expect(img.classList.contains("animate")).toBe(false);
  pointer(el, "pointerup", 350, 320);
  expect(transform(img).s).toBe(1);
  expect(lightbox.value).not.toBeNull();
  press(img, el, 400, 300);
  expect(transform(img)).toEqual({ x: 0, y: 0, s: 0.5 });
});

test("keys and buttons zoom about the centre; 0 fits and 1 is 100 %", () => {
  open();
  const { img } = stage();
  key("1");
  expect(transform(img)).toEqual({ x: -400, y: -300, s: 1 });
  key("0");
  expect(transform(img).s).toBe(0.5);
  expect(document.querySelector<HTMLButtonElement>('[aria-label="Zoom out"]')!.disabled).toBe(true);
  act(() => document.querySelector<HTMLButtonElement>('[aria-label="Zoom in"]')!.click());
  expect(transform(img).s).toBeCloseTo(0.625);
  key("-");
  expect(transform(img).s).toBeCloseTo(0.5);
  key("=");
  key("+");
  expect(transform(img).s).toBeCloseTo(0.78125);
  act(() => document.querySelector<HTMLButtonElement>(".lightbox-scale")!.click());
  expect(transform(img).s).toBe(0.5);
  // ⌘ keys stay with the app.
  key("1", { metaKey: true });
  expect(transform(img).s).toBe(0.5);
});

test("ctrl-wheel zooms under the pointer; a plain wheel pans when zoomed; both stay in the viewer", () => {
  open();
  const { el, img } = stage();
  const e = wheel(el, { deltaY: -50, ctrlKey: true });
  expect(e.defaultPrevented).toBe(true);
  const z = transform(img);
  expect(z.s).toBeCloseTo(0.5 * Math.E ** 0.5);
  // The image point under (200, 150) stays there: (200 - x) / s is 400 as at fit.
  expect((200 - z.x) / z.s).toBeCloseTo(400);
  wheel(el, { deltaX: 30, deltaY: 40 });
  const p = transform(img);
  expect(p.x).toBeCloseTo(z.x - 30);
  expect(p.y).toBeCloseTo(z.y - 40);
});

test("a Safari pinch zooms through gesture events once: the ctrl-wheels of the same pinch are ignored", () => {
  open();
  const { el, img } = stage();
  expect(gesture(el, "gesturestart", 1).defaultPrevented).toBe(true);
  gesture(el, "gesturechange", 2);
  expect(transform(img).s).toBeCloseTo(1);
  wheel(el, { deltaY: -50, ctrlKey: true });
  expect(transform(img).s).toBeCloseTo(1);
  gesture(el, "gesturechange", 3);
  expect(transform(img).s).toBeCloseTo(1.5);
  gesture(el, "gestureend", 3);
  wheel(el, { deltaY: -50, ctrlKey: true });
  expect(transform(img).s).toBeCloseTo(1.5);
  vi.spyOn(performance, "now").mockReturnValue(performance.now() + 1000);
  wheel(el, { deltaY: 50, ctrlKey: true });
  expect(transform(img).s).toBeCloseTo(1.5 / Math.E ** 0.5);
});

test("two fingers pinch about their midpoint; lifting one keeps panning without a tap", () => {
  open();
  const { el, img } = stage();
  pointer(img, "pointerdown", 300, 300, { id: 1, kind: "touch" });
  pointer(img, "pointerdown", 500, 300, { id: 2, kind: "touch" });
  // A gesture event of the same touch pinch (iOS) is not applied twice.
  gesture(el, "gesturestart", 1);
  gesture(el, "gesturechange", 4);
  expect(transform(img).s).toBe(0.5);
  pointer(el, "pointermove", 200, 300, { id: 1, kind: "touch" });
  pointer(el, "pointermove", 600, 300, { id: 2, kind: "touch" });
  const z = transform(img);
  expect(z.s).toBeCloseTo(1);
  expect((400 - z.x) / z.s).toBeCloseTo(800);
  pointer(el, "pointerup", 600, 300, { id: 2, kind: "touch" });
  pointer(el, "pointermove", 250, 300, { id: 1, kind: "touch" });
  expect(transform(img).x).toBeCloseTo(z.x + 50);
  pointer(el, "pointerup", 250, 300, { id: 1, kind: "touch" });
  expect(transform(img).s).toBeCloseTo(1);
});

test("touch: a swipe at fit pages, a double tap zooms, a tap on the background closes", () => {
  open(["a", "b"]);
  let { el, img } = stage();
  pointer(img, "pointerdown", 600, 300, { kind: "touch" });
  pointer(el, "pointermove", 400, 310, { kind: "touch" });
  pointer(el, "pointerup", 400, 310, { kind: "touch" });
  expect(lightbox.value!.index).toBe(1);
  ({ el, img } = stage());
  // At the last photo the swipe springs back.
  pointer(img, "pointerdown", 400, 300, { kind: "touch" });
  pointer(el, "pointermove", 200, 300, { kind: "touch" });
  pointer(el, "pointerup", 200, 300, { kind: "touch" });
  expect(lightbox.value!.index).toBe(1);
  expect(transform(img)).toEqual({ x: 0, y: 0, s: 0.5 });
  pointer(img, "pointerdown", 200, 150, { kind: "touch" });
  pointer(el, "pointerup", 200, 150, { kind: "touch" });
  pointer(img, "pointerdown", 202, 151, { kind: "touch" });
  pointer(el, "pointerup", 202, 151, { kind: "touch" });
  expect(transform(img).s).toBe(1);
  key("0");
  vi.spyOn(performance, "now").mockReturnValue(performance.now() + 1000);
  pointer(el, "pointerdown", 790, 590, { kind: "touch" });
  pointer(el, "pointerup", 790, 590, { kind: "touch" });
  act(() => void el.dispatchEvent(new MouseEvent("click", { bubbles: true })));
  expect(lightbox.value).toBeNull();
});

test("a trackpad swipe at fit pages once per gesture, its momentum included", () => {
  open(["a", "b", "c"]);
  stage();
  for (let i = 0; i < 10; i++) {
    // Each page mounts a new stage; the gesture's momentum reaches it.
    stage();
    wheel(document.querySelector<HTMLElement>(".lightbox-stage")!, { deltaX: 30, deltaY: 2 });
  }
  expect(lightbox.value!.index).toBe(1);
});

test("a click on the background closes on the click, returns focus, and a drag that ends there does not", () => {
  const thumb = open();
  const { el, img } = stage();
  pointer(img, "pointerdown", 300, 300);
  pointer(el, "pointermove", 10, 10);
  pointer(el, "pointerup", 10, 10);
  act(() => void el.dispatchEvent(new MouseEvent("click", { bubbles: true })));
  expect(lightbox.value).not.toBeNull();
  pointer(el, "pointerdown", 790, 590);
  pointer(el, "pointerup", 790, 590);
  expect(lightbox.value, "the press alone does not close").not.toBeNull();
  act(() => void el.dispatchEvent(new MouseEvent("click", { bubbles: true })));
  expect(lightbox.value).toBeNull();
  expect(document.activeElement).toBe(thumb);
});

test("focus starts on the dialog, Tab stays inside, Esc closes", () => {
  const thumb = open();
  const dialog = document.querySelector<HTMLElement>(".lightbox")!;
  expect(document.activeElement).toBe(dialog);
  stage();
  const buttons = focusables(dialog);
  buttons[buttons.length - 1].focus();
  const tab = new KeyboardEvent("keydown", { key: "Tab", bubbles: true, cancelable: true });
  act(() => void buttons[buttons.length - 1].dispatchEvent(tab));
  expect(tab.defaultPrevented).toBe(true);
  expect(document.activeElement).toBe(buttons[0]);
  key("Escape");
  expect(document.querySelector(".lightbox")).toBeNull();
  expect(document.activeElement).toBe(thumb);
});

test("a video plays in the native player without zoom controls; its arrow keys stay with it", () => {
  render(
    <div class="transcript-host">
      <Thumbs labels={["clip"]} mime="video/mp4" />
      <Thumbs labels={["still"]} />
    </div>,
    root,
  );
  act(() => root.querySelector<HTMLButtonElement>(".media-thumb")!.click());
  const video = document.querySelector<HTMLVideoElement>(".lightbox video")!;
  expect(video.controls).toBe(true);
  expect(video.autoplay).toBe(false);
  expect(document.querySelector(".lightbox-scale")).toBeNull();
  expect(document.querySelector(".lightbox-meta")!.textContent).toBe("clipMP4 · 2.0 KB");
  act(() => void video.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true })));
  expect(lightbox.value!.index).toBe(0);
  key("ArrowRight");
  expect(document.querySelector(".lightbox img")).not.toBeNull();
});

test("an image that fails shows a message instead of zoom controls", () => {
  open(["gone"]);
  act(() => void document.querySelector(".lightbox img")!.dispatchEvent(new Event("error")));
  expect(document.querySelector(".lightbox-stage")!.textContent).toBe("gone · Image unavailable");
  expect(document.querySelector(".lightbox-scale")).toBeNull();
});

test("the viewer creates no object URLs and closes on a profile switch", () => {
  const create = vi.spyOn(URL, "createObjectURL");
  const revoke = vi.spyOn(URL, "revokeObjectURL");
  open();
  stage();
  key("ArrowRight");
  expect(create).not.toHaveBeenCalled();
  expect(revoke).not.toHaveBeenCalled();
  act(() => void (activeProfileId.value = "other"));
  expect(lightbox.value).toBeNull();
  act(() => void (activeProfileId.value = "default"));
});

test("a load or error that lands after the viewer closed or paged on does nothing", () => {
  const errors: unknown[] = [];
  const onError = (e: ErrorEvent) => errors.push(e.error ?? e.message);
  window.addEventListener("error", onError);
  try {
    open(["a", "b"]);
    const first = document.querySelector<HTMLImageElement>(".lightbox img")!;
    Object.defineProperty(first, "naturalWidth", { configurable: true, value: 1600 });
    Object.defineProperty(first, "naturalHeight", { configurable: true, value: 1200 });
    // Page on before the first image loaded, then let it load and fail late.
    key("ArrowRight");
    const { img } = stage(800, 600);
    expect(document.querySelector(".lightbox-scale")!.textContent).toBe("100%");
    act(() => void first.dispatchEvent(new Event("load")));
    act(() => void first.dispatchEvent(new Event("error")));
    expect(document.querySelector(".lightbox-scale")!.textContent, "the old image does not move the readout").toBe("100%");
    expect(transform(img)).toEqual({ x: 0, y: 0, s: 1 });
    // Close on the background while the second image loads (the reported race), then it loads.
    key("ArrowLeft");
    const late = document.querySelector<HTMLImageElement>(".lightbox img")!;
    const el = document.querySelector<HTMLElement>(".lightbox-stage")!;
    pointer(el, "pointerdown", 790, 590);
    pointer(el, "pointerup", 790, 590);
    act(() => void el.dispatchEvent(new MouseEvent("click", { bubbles: true })));
    expect(lightbox.value).toBeNull();
    expect(() => act(() => void late.dispatchEvent(new Event("load")))).not.toThrow();
    act(() => void late.dispatchEvent(new Event("error")));
    expect(errors).toEqual([]);
  } finally {
    window.removeEventListener("error", onError);
  }
});

test("from the dialog Tab enters at the first control and Shift+Tab at the last", () => {
  open();
  stage();
  const dialog = document.querySelector<HTMLElement>(".lightbox")!;
  const items = focusables(dialog);
  expect(document.activeElement).toBe(dialog);
  const back = new KeyboardEvent("keydown", { key: "Tab", shiftKey: true, bubbles: true, cancelable: true });
  act(() => void dialog.dispatchEvent(back));
  expect(back.defaultPrevented).toBe(true);
  expect(document.activeElement).toBe(items[items.length - 1]);
  act(() => dialog.focus());
  const forward = new KeyboardEvent("keydown", { key: "Tab", bubbles: true, cancelable: true });
  act(() => void dialog.dispatchEvent(forward));
  expect(forward.defaultPrevented).toBe(true);
  expect(document.activeElement).toBe(items[0]);
  // Shift+Tab from the first control wraps to the last.
  const wrap = new KeyboardEvent("keydown", { key: "Tab", shiftKey: true, bubbles: true, cancelable: true });
  act(() => void items[0].dispatchEvent(wrap));
  expect(document.activeElement).toBe(items[items.length - 1]);
});

test("paging keeps focus in the dialog when the focused control is disabled or removed", () => {
  render(
    <div class="transcript-host">
      <Thumbs labels={["a", "b"]} />
      <Thumbs labels={["clip"]} mime="video/mp4" />
    </div>,
    root,
  );
  act(() => root.querySelector<HTMLButtonElement>(".media-thumb")!.click());
  stage();
  const next = document.querySelector<HTMLButtonElement>('[aria-label="Next"]')!;
  next.focus();
  act(() => next.click());
  stage();
  act(() => next.click());
  // Next is disabled on the last item: focus moves to Previous and keys still reach the viewer.
  expect(next.disabled).toBe(true);
  expect(document.activeElement).toBe(document.querySelector('[aria-label="Previous"]'));
  key("Home");
  expect(lightbox.value!.index).toBe(0);
  // The zoom buttons go away on a video: focus stays in the dialog.
  stage();
  const zoomIn = document.querySelector<HTMLButtonElement>('[aria-label="Zoom in"]')!;
  zoomIn.focus();
  key("End");
  expect(document.querySelector('[aria-label="Zoom in"]')).toBeNull();
  expect(document.querySelector(".lightbox")!.contains(document.activeElement)).toBe(true);
  key("ArrowLeft");
  expect(lightbox.value!.index).toBe(1);
});
