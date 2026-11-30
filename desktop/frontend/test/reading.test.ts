// W4 (spec §5.4): the FOLLOWING/READING state machine on a scroller with
// scripted geometry (jsdom has no layout).
import { beforeEach, expect, test, vi } from "vitest";
import { Reading, savedReading, storageKey } from "../src/transcript/reading";

/** A scroller of `rows` 100 px rows, `above` px of extra content above row 0, viewport 400 px. */
function scroller(rows = 20) {
  const geo = { rows, first: 0, above: 0, top: 0, client: 400 };
  const el = document.createElement("div");
  const content = document.createElement("div");
  el.appendChild(content);
  document.body.appendChild(el);
  const height = () => geo.above + geo.rows * 100;
  const render = () => {
    content.replaceChildren();
    for (let i = 0; i < geo.rows; i++) {
      const row = document.createElement("div");
      row.dataset.key = `m:${geo.first + i}`;
      row.dataset.id = String(geo.first + i);
      row.getBoundingClientRect = () => ({ top: geo.above + i * 100 - geo.top, bottom: geo.above + i * 100 + 100 - geo.top }) as DOMRect;
      content.appendChild(row);
    }
  };
  render();
  Object.defineProperties(el, {
    scrollHeight: { get: height },
    clientHeight: { get: () => geo.client },
    clientWidth: { get: () => 700 },
    scrollTop: { get: () => geo.top, set: (v: number) => (geo.top = Math.max(0, Math.min(v, height() - geo.client))) },
  });
  el.getBoundingClientRect = () => ({ top: 0, bottom: geo.client }) as DOMRect;
  el.scrollTo = ((o: ScrollToOptions) => (el.scrollTop = o.top!)) as typeof el.scrollTo;
  const distance = () => height() - geo.client - geo.top;
  return { el, content, geo, render, distance };
}

const scroll = (el: HTMLElement) => el.dispatchEvent(new Event("scroll"));
const wheel = (el: HTMLElement, deltaY: number) => el.dispatchEvent(new WheelEvent("wheel", { deltaY }));

beforeEach(() => {
  localStorage.clear();
  document.body.replaceChildren();
});

test("scroll events with growing content never leave FOLLOWING; sync re-pins", () => {
  const s = scroller();
  const r = new Reading("h/p/grow");
  r.attach(s.el, s.content);
  expect(s.distance()).toBe(0);
  for (let i = 0; i < 10; i++) {
    s.geo.rows += 1; // content grew (an append): scrollTop stays, distance grows
    scroll(s.el);
    expect(r.mode.value).toBe("following");
    r.sync(); // the ResizeObserver callback
    expect(s.distance()).toBe(0);
  }
  s.geo.client = 300; // the composer grew
  r.sync();
  expect(s.distance()).toBe(0);
  // A programmatic scroll away from the bottom is not a gesture either.
  s.el.scrollTop = 0;
  scroll(s.el);
  expect(r.mode.value).toBe("following");
});

test("wheel up enters READING; the first visible row keeps its offset across appends and growth above", () => {
  const s = scroller();
  const r = new Reading("h/p/read");
  r.attach(s.el, s.content);
  wheel(s.el, -120);
  s.el.scrollTop -= 450;
  scroll(s.el);
  expect(r.mode.value).toBe("reading");
  const key = "m:11"; // top 1100 - 1150 = -50
  const offset = () => s.content.querySelector<HTMLElement>(`[data-key="${key}"]`)!.getBoundingClientRect().top;
  expect(offset()).toBe(-50);
  s.geo.rows += 5; // appends below
  r.sync();
  expect(offset()).toBe(-50);
  s.geo.above += 240; // an image above loaded / rows prepended
  r.sync();
  expect(offset()).toBe(-50);
  // Scroll events near the bottom without a recent gesture do not follow.
  const later = performance.now() + 5000;
  const now = vi.spyOn(performance, "now").mockReturnValue(later);
  s.el.scrollTop = 1e6;
  scroll(s.el);
  expect(r.mode.value).toBe("reading");
  now.mockRestore();
});

test("a gesture that reaches the bottom re-enters FOLLOWING; toLatest pins", () => {
  const s = scroller();
  const r = new Reading("h/p/back");
  r.attach(s.el, s.content);
  wheel(s.el, -120);
  s.el.scrollTop -= 300;
  scroll(s.el);
  expect(r.mode.value).toBe("reading");
  wheel(s.el, 120);
  s.el.scrollTop += 290; // 10 px from the bottom
  scroll(s.el);
  expect(r.mode.value).toBe("following");
  expect(s.distance()).toBe(0);
  wheel(s.el, -120);
  s.el.scrollTop -= 600;
  scroll(s.el);
  r.toLatest();
  expect(r.mode.value).toBe("following");
  expect(s.distance()).toBe(0);
});

test("READING state and anchor survive unmount and reload (localStorage)", () => {
  let s = scroller();
  const r = new Reading("h/p/keep");
  const off = r.attach(s.el, s.content);
  wheel(s.el, -120);
  s.el.scrollTop -= 450;
  scroll(s.el);
  off();
  expect(savedReading("h/p/keep")).toEqual({ state: "reading", anchorKey: "m:11", offset: -50, anchorId: 11, newest: 0 });
  expect(new Map(JSON.parse(localStorage.getItem(storageKey)!)).get("h/p/keep")).toEqual({ state: "reading", anchorKey: "m:11", offset: -50, anchorId: 11, newest: 0 });
  // Reopen: the transcript renders with more rows above (a longer page); the anchor returns.
  document.body.replaceChildren();
  s = scroller();
  s.geo.above = 300;
  const again = new Reading("h/p/keep");
  expect(again.mode.value).toBe("reading");
  again.attach(s.el, s.content);
  expect(s.content.querySelector<HTMLElement>('[data-key="m:11"]')!.getBoundingClientRect().top).toBe(-50);
});

test("saved states are bounded to 200 entries, oldest dropped", () => {
  for (let i = 0; i < 205; i++) {
    const s = scroller(2);
    new Reading(`h/p/c${i}`).attach(s.el, s.content)();
  }
  const saved = JSON.parse(localStorage.getItem(storageKey)!) as [string, unknown][];
  expect(saved.length).toBe(200);
  expect(saved[0][0]).toBe("h/p/c5");
});

test("opened from Needs you: the first unseen row is placed near the top in READING", () => {
  const s = scroller();
  const r = new Reading("h/p/unseen");
  r.startAt(7);
  r.attach(s.el, s.content);
  r.anchorAt({ key: "m:8", id: 8 }, 7);
  r.sync();
  expect(r.mode.value).toBe("reading");
  expect(r.baseline).toBe(7);
  expect(r.unseenAfter).toBeNull();
  expect(s.geo.top).toBe(800 - 16);
  // Nothing unseen: the page keeps its state (FOLLOWING at the bottom).
  const f = new Reading("h/p/none");
  const s2 = scroller();
  f.startAt(30);
  f.attach(s2.el, s2.content);
  f.anchorAt(null, 30);
  f.sync();
  expect(f.mode.value).toBe("following");
  expect(s2.distance()).toBe(0);
});

/** saveAnchorAt11 leaves a saved READING anchor m:11 at -50 px under key, as before a restart. */
function saveAnchorAt11(key: string) {
  const s = scroller();
  const r = new Reading(key);
  const off = r.attach(s.el, s.content);
  wheel(s.el, -120);
  s.el.scrollTop -= 450;
  scroll(s.el);
  off();
  document.body.replaceChildren();
}

test("B2: a cold reload pages back to a saved anchor older than the first page, then restores it", () => {
  saveAnchorAt11("h/p/deep");
  // Reload: only the newest page (m:15..m:19) is loaded; older rows exist.
  const s = scroller(5);
  s.geo.first = 15;
  s.render();
  const r = new Reading("h/p/deep");
  const loadEarlier = vi.fn();
  r.view = { newest: 19, runRows: new Map(), loaded: true, oldest: 15, olderMore: true, loadEarlier };
  r.attach(s.el, s.content);
  expect(loadEarlier).toHaveBeenCalledWith(true);
  expect(r.mode.value).toBe("reading");
  expect(savedReading("h/p/deep")?.anchorKey).toBe("m:11");
  // The page before arrives (m:5..m:19); the anchor returns to its offset.
  s.geo.first = 5;
  s.geo.rows = 15;
  s.render();
  r.view = { ...r.view, oldest: 5 };
  r.sync();
  expect(s.content.querySelector<HTMLElement>('[data-key="m:11"]')!.getBoundingClientRect().top).toBe(-50);
  expect(r.mode.value).toBe("reading");
});

test("B2: an anchor whose history is exhausted, or already loaded but not mounted, falls back to FOLLOWING", () => {
  for (const [olderMore, oldest] of [
    [false, 15],
    [true, 8],
  ] as const) {
    saveAnchorAt11("h/p/gone");
    const s = scroller(5);
    s.geo.first = 15;
    s.render();
    const r = new Reading("h/p/gone");
    const loadEarlier = vi.fn();
    r.view = { newest: 19, runRows: new Map(), loaded: true, oldest, olderMore, loadEarlier };
    r.attach(s.el, s.content);
    expect(loadEarlier).not.toHaveBeenCalledWith(true);
    expect(r.mode.value).toBe("following");
    expect(s.distance()).toBe(0);
  }
});

test("B4: renders ask for earlier rows automatically; the reader's wheel and scroll ask with intent", () => {
  const s = scroller(2); // content shorter than the viewport
  const r = new Reading("h/p/intent");
  const loadEarlier = vi.fn();
  r.view = { newest: 1, runRows: new Map(), loaded: true, oldest: 0, olderMore: true, loadEarlier };
  r.attach(s.el, s.content);
  expect(loadEarlier.mock.calls).toEqual([[false]]);
  wheel(s.el, -120);
  expect(loadEarlier.mock.calls).toEqual([[false], [true]]);
  expect(r.mode.value).toBe("reading");
});
