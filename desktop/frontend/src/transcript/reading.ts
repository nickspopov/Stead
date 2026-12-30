// Scroll contract (spec §5.4): each open conversation is FOLLOWING (pinned to
// the bottom after every size change) or READING (the first visible row keeps
// its pixel offset). Only user gestures leave FOLLOWING; a scroll event alone
// may only re-enter it near the bottom after a gesture. The state and anchor of
// every conversation survive switching and reload (localStorage).

import { signal } from "@preact/signals";
import { home } from "../state/profile";
import { readLocal, removeLocal, writeLocal } from "../state/storage";

export type Mode = "following" | "reading";

export interface Saved {
  state: Mode;
  anchorKey: string;
  offset: number;
  /** Message id of the anchor row (or the next visible row); a reload pages back until it is loaded. 0 when unknown. */
  anchorId: number;
  /** Newest committed message id when READING began; rows above it are "new". */
  newest: number;
}

/** What arrived since READING began, for the Latest pill. */
export interface Fresh {
  words: number;
  work: boolean;
  /** data-key of the first new level-1 row. */
  first: string;
}

interface Anchor {
  key: string;
  offset: number;
  /** data-id of the row; 0 for keyed rows without a message (fold buttons, live previews). */
  id: number;
}

/** View facts the transcript hands over on every render. */
export interface View {
  newest: number;
  /** Rows per running run (for freezing folds while READING). */
  runRows: ReadonlyMap<string, number>;
  loaded: boolean;
  /** Lowest loaded message id, and whether older rows exist. */
  oldest: number;
  olderMore: boolean;
  /**
   * Asks for older rows. Automatic requests (near the top after a render) stop at the retained-row budget;
   * an intent (the reader scrolling up, restoring a saved anchor) pages past it.
   */
  loadEarlier: (intent: boolean) => void;
  /** Replaces the way to the latest rows (Latest pill, End): a Chat that shows a quoted original leaves it first. */
  latest?: () => void;
  /** Called to sample visible answers on scroll (flush=false) and report on settle/follow/reveal/sync/detach (flush=true). */
  shown?: (flush: boolean) => void;
}

export const storageKey = "stead.reading.v1";
const maxSaved = 200;
/** Distance from the bottom at which a user gesture re-enters FOLLOWING. */
const slack = 24;
/** How long after a gesture scroll events still count as the user's. */
const gestureMs = 700;
const settleMs = 150;

const saved = new Map<string, Saved>();
try {
  for (const [k, v] of JSON.parse(readLocal(storageKey) || "[]") as [string, Saved][]) {
    saved.set(k, v);
  }
} catch {
  removeLocal(storageKey);
}

function remember(key: string, s: Saved): void {
  saved.delete(key);
  saved.set(key, s);
  for (const k of saved.keys()) {
    if (saved.size <= maxSaved) {
      break;
    }
    saved.delete(k);
  }
  writeLocal(storageKey, JSON.stringify([...saved]));
}

export function savedReading(key: string): Saved | undefined {
  return saved.get(key);
}

const noneFresh: Fresh = { words: 0, work: false, first: "" };
const editable = (t: EventTarget | null) => t instanceof HTMLElement && (t.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(t.tagName));

// Source links target raw transcript rows, including rows omitted from Resident Chat.
export const sourceJump = signal<Reading | null>(null);

export class Reading {
  readonly mode = signal<Mode>("following");
  readonly fresh = signal<Fresh>(noneFresh);
  /** Newest message id and running-run row counts when READING began. */
  baseline = 0;
  runRows: ReadonlyMap<string, number> = new Map();
  view: View = { newest: 0, runRows: new Map(), loaded: false, oldest: 0, olderMore: false, loadEarlier: () => {} };
  private el: HTMLElement | null = null;
  private anchors: Anchor[] = [];
  private pending: Saved | null = null;
  /** The pending position waits for its row even when the loaded rows lack it (restorePosition). */
  private strict = false;
  private gesture = 0;
  private drag: number | null = null;
  private touchY = 0;
  private expand: (Anchor & { at: number }) | null = null;
  /** scrollTop we set ourselves; its scroll event is not the reader's. */
  private own = -1;
  private settle = 0;

  constructor(private key: string) {
    this.load();
  }

  private load(s = saved.get(this.key)): void {
    const read = s?.state === "reading" && !!s.anchorKey;
    this.mode.value = read ? "reading" : "following";
    this.baseline = read ? s.newest : 0;
    this.pending = read ? s : null;
    this.strict = false;
  }

  /** position is where the page is now: the anchor still being restored, else the first visible rows. */
  position(): Saved {
    if (this.pending) {
      return this.pending;
    }
    this.capture();
    const a = this.anchors[0];
    return { state: this.mode.value, anchorKey: a?.key ?? "", offset: a?.offset ?? 0, anchorId: this.anchors.find((x) => x.id)?.id ?? 0, newest: this.baseline };
  }

  /**
   * restorePosition returns to a position(), dropping a waiting jump; a following one pins to the bottom. A
   * reading one waits for its anchor row, so the view syncs once the rows it returns to render; the caller
   * follows if they never come.
   */
  restorePosition(s: Saved): void {
    this.target = "";
    this.unseenAfter = null;
    this.load(s);
    if (this.pending) {
      this.strict = true;
    } else {
      this.follow();
    }
  }

  /**
   * persistAs keeps the position under another key from now on (the Resident's Chat and Activity scroll
   * apart): the position is saved under the old key and the one saved under the new key is restored.
   * A waiting jump is no view's position and keeps the page.
   */
  persistAs(key: string): void {
    if (key === this.key) {
      return;
    }
    if (!this.target) {
      this.save();
    }
    clearTimeout(this.settle);
    this.settle = 0;
    this.key = key;
    this.anchors = [];
    this.fresh.value = noneFresh;
    if (!this.target) {
      this.load();
    }
  }

  /** attach observes the scroller and its content element; returns the detach function. */
  attach(el: HTMLElement, content: HTMLElement): () => void {
    this.el = el;
    const ro = typeof ResizeObserver === "function" ? new ResizeObserver(() => this.sync()) : null; // jsdom has none
    ro?.observe(content);
    ro?.observe(el);
    const wheel = (e: WheelEvent) => {
      if (e.deltaY >= 0) {
        this.touch();
        return;
      }
      this.read();
      // Content shorter than the viewport never scrolls, so the wheel itself asks for older rows.
      if (el.scrollTop < 2 * el.clientHeight) {
        this.view.loadEarlier(true);
      }
    };
    const touchstart = (e: TouchEvent) => (this.touchY = e.touches[0]?.clientY ?? 0);
    const touchmove = (e: TouchEvent) => ((e.touches[0]?.clientY ?? 0) > this.touchY ? this.read() : this.touch());
    const pointerdown = (e: PointerEvent) => {
      // The scrollbar belongs to the scroller itself, not to a row.
      if (e.target === el || e.offsetX >= el.clientWidth) {
        this.drag = el.scrollTop;
        this.touch();
      }
    };
    const pointerup = () => (this.drag = null);
    const click = (e: MouseEvent) => {
      const row = (e.target as HTMLElement).closest<HTMLElement>("[data-key]");
      if (row && this.mode.value === "following") {
        this.expand = { key: row.dataset.key!, offset: this.offsetOf(row), id: 0, at: performance.now() };
      }
    };
    const keydown = (e: KeyboardEvent) => {
      if (e.altKey || e.ctrlKey || editable(e.target) || (e.target instanceof Node && e.target !== document.body && !el.contains(e.target))) {
        return;
      }
      if (e.key === "PageUp" || e.key === "ArrowUp" || e.key === "Home" || (e.key === " " && e.shiftKey)) {
        this.read();
      } else if (e.key === "End" || (e.metaKey && e.key === "ArrowDown")) {
        e.preventDefault();
        this.toLatest();
      } else if (e.key === "PageDown" || e.key === "ArrowDown" || e.key === " ") {
        this.touch();
      }
    };
    const scroll = () => this.onScroll();
    el.addEventListener("wheel", wheel, { passive: true });
    el.addEventListener("touchstart", touchstart, { passive: true });
    el.addEventListener("touchmove", touchmove, { passive: true });
    el.addEventListener("pointerdown", pointerdown);
    el.addEventListener("click", click, { capture: true });
    el.addEventListener("scroll", scroll, { passive: true });
    window.addEventListener("pointerup", pointerup);
    document.addEventListener("keydown", keydown);
    this.sync();
    return () => {
      this.flushShown();
      this.save();
      ro?.disconnect();
      el.removeEventListener("wheel", wheel);
      el.removeEventListener("touchstart", touchstart);
      el.removeEventListener("touchmove", touchmove);
      el.removeEventListener("pointerdown", pointerdown);
      el.removeEventListener("click", click, { capture: true });
      el.removeEventListener("scroll", scroll);
      window.removeEventListener("pointerup", pointerup);
      document.removeEventListener("keydown", keydown);
      this.el = null;
    };
  }

  /** read enters READING on a user intent (wheel up, keys, ⌘K jump, ⌘F hit). */
  read(): void {
    this.touch();
    if (this.mode.value === "reading") {
      return;
    }
    this.baseline = this.view.newest;
    this.runRows = this.view.runRows;
    this.fresh.value = noneFresh;
    this.capture();
    this.mode.value = "reading";
  }

  /** Opened from Needs you: the message id the owner had seen; consumed by anchorAt once rows load. */
  unseenAfter: number | null = null;

  /** startAt asks the page to open at the first word row newer than `after` (spec §5.4 decision 6). */
  startAt(after: number): void {
    this.unseenAfter = after;
  }

  /** anchorAt places the row near the top in READING, rows above `after` counting as seen; null keeps the saved state. */
  anchorAt(row: { key: string; id: number } | null, after: number): void {
    this.unseenAfter = null;
    if (!row) {
      return;
    }
    this.baseline = after;
    this.pending = { state: "reading", anchorKey: row.key, offset: 16 + this.inset(), anchorId: row.id, newest: after };
    this.strict = false;
    this.mode.value = "reading";
  }

  /** flushShown runs a pending scroll-settle report immediately (used when leaving a conversation). */
  flushShown(): void {
    if (this.settle) {
      clearTimeout(this.settle);
      this.settle = 0;
      this.view.shown?.(true);
    }
  }

  /**
   * visibleAnswer returns the highest message id among complete assistant answer
   * rows whose bottom edge is inside the settled viewport, or 0 if none.
   */
  visibleAnswer(): number {
    const el = this.el;
    if (!el || this.unseenAfter !== null || this.pending !== null || this.target) {
      return 0;
    }
    const vp = el.getBoundingClientRect();
    if (vp.width <= 0 || vp.height <= 0) {
      return 0;
    }
    const top = vp.top + this.inset();
    const bottom = vp.bottom + 1;
    const rows = el.querySelectorAll<HTMLElement>(".transcript > .item[data-answer][data-id]");
    let lo = 0;
    let hi = rows.length - 1;
    let last = -1;
    while (lo <= hi) {
      const mid = (lo + hi) >> 1;
      if (rows[mid].getBoundingClientRect().bottom <= bottom) {
        last = mid;
        lo = mid + 1;
      } else {
        hi = mid - 1;
      }
    }
    for (let i = last; i >= 0; i--) {
      const r = rows[i].getBoundingClientRect();
      if (r.bottom <= top) {
        break;
      }
      if (r.height > 0 && r.width > 0 && !rows[i].querySelector(".preview-notice")) {
        return Number(rows[i].dataset.id ?? 0);
      }
    }
    return 0;
  }

  /** reveal shows a row for a ⌘K jump or ⌘F hit: a READING intent, and the row becomes the anchor. */
  reveal(node: HTMLElement): void {
    this.read();
    node.scrollIntoView({ block: "center" });
    this.own = this.el?.scrollTop ?? -1;
    this.capture();
    clearTimeout(this.settle);
    this.settle = 0;
    this.view.shown?.(true);
  }

  /** Selector of the row a jump waits for; sync reveals it once it renders. "" when none. */
  private target = "";

  /**
   * revealId is a jump to a message row that may still be loading: READING at once, so neither a
   * saved anchor, a Needs-you start nor the bottom pin moves the page meanwhile; 0 drops a waiting jump.
   */
  revealId(id: number): void {
    // The position before the jump stays the view's: a Resident jump leaves Chat for Activity.
    if (id && !this.target) {
      this.save();
    }
    this.wait(id ? `[data-key][data-id="${id}"]` : "");
  }

  /** revealKey is a jump to the keyed row (a Resident Chat item) that may still be loading. */
  revealKey(key: string): void {
    this.wait(`[data-key=${JSON.stringify(key)}]`);
  }

  private wait(target: string): void {
    this.pending = null;
    this.unseenAfter = null;
    this.target = target;
    if (target) {
      this.read();
      this.sync();
    }
  }

  /** A superseded jump or a result inside a folded row must not capture a later render. */
  cancelReveal(): void {
    if (this.target) this.follow();
  }

  /** follow pins to the bottom and enters FOLLOWING (sending, Latest pill, reaching the bottom). */
  follow(): void {
    this.pending = null;
    this.target = "";
    this.mode.value = "following";
    this.fresh.value = noneFresh;
    this.pin();
    this.save();
    clearTimeout(this.settle);
    this.settle = 0;
    this.view.shown?.(true);
  }

  /** toLatest: the first unseen word row near the top if it is below the view, else the bottom. */
  toLatest(): void {
    if (this.view.latest) {
      this.view.latest();
      return;
    }
    const el = this.el;
    const first = this.fresh.value.first && this.row(this.fresh.value.first);
    if (!el || !first || this.mode.value === "following") {
      this.follow();
      return;
    }
    const delta = this.offsetOf(first) - 16 - this.inset();
    if (delta <= 0) {
      this.follow();
      return;
    }
    this.touch();
    el.scrollTo({ top: el.scrollTop + delta, behavior: delta < 2 * el.clientHeight ? "smooth" : "auto" });
  }

  /** sync re-applies the invariant of the current mode; called by the ResizeObserver and after renders. */
  sync(): void {
    const el = this.el;
    if (!el) {
      return;
    }
    const target = this.target && el.querySelector<HTMLElement>(this.target);
    if (target) {
      this.target = "";
      this.reveal(target);
    }
    const p = this.pending;
    if (p) {
      if (this.row(p.anchorKey)) {
        this.anchors = [{ key: p.anchorKey, offset: p.offset, id: p.anchorId }];
        this.pending = null;
      } else if (this.strict || !this.view.loaded) {
        return;
      } else if (p.anchorId > 0 && this.view.olderMore && this.view.oldest > p.anchorId) {
        // The anchor is older than the loaded rows: page back to it; a failed page keeps the anchor pending.
        this.view.loadEarlier(true);
        return;
      } else {
        this.follow();
      }
    }
    if (this.mode.value === "following") {
      const expand = this.expand;
      this.expand = null;
      this.pin();
      const row = expand && performance.now() - expand.at < 1000 ? this.row(expand.key) : null;
      // Expanding a row whose top the pin would push out of view keeps it in place instead.
      if (expand && row && this.offsetOf(row) < 0) {
        this.read();
        this.anchors = [{ key: expand.key, offset: expand.offset, id: expand.id }];
        this.restore();
      }
    } else {
      this.restore();
    }
    // A waiting jump loads its own page; paging back meanwhile would only delay it.
    if (!this.target && el.scrollTop < 2 * el.clientHeight) {
      this.view.loadEarlier(false);
    }
    if (!this.settle) {
      this.view.shown?.(true);
    }
  }

  private touch(): void {
    this.gesture = performance.now();
  }

  private onScroll(): void {
    const el = this.el!;
    if (Math.abs(el.scrollTop - this.own) < 1) {
      return;
    }
    this.own = -1;
    const user = this.drag !== null || performance.now() - this.gesture < gestureMs;
    if (this.mode.value === "following") {
      if (this.drag !== null && el.scrollTop < this.drag) {
        this.read();
      }
      return;
    }
    if (user && el.scrollHeight - el.clientHeight - el.scrollTop <= slack) {
      this.follow();
      return;
    }
    this.capture();
    this.view.shown?.(false);
    if (el.scrollTop < 2 * el.clientHeight) {
      this.view.loadEarlier(true);
    }
    clearTimeout(this.settle);
    this.settle = window.setTimeout(() => {
      this.settle = 0;
      this.save();
      this.view.shown?.(true);
    }, settleMs);
  }

  private pin(): void {
    const el = this.el;
    if (el) {
      el.scrollTop = el.scrollHeight - el.clientHeight;
      this.own = el.scrollTop;
    }
  }

  /** Height of a bar stuck to the top of the scroller ([data-sticky]); rows under it are hidden. */
  private inset(): number {
    return this.el?.querySelector<HTMLElement>("[data-sticky]")?.offsetHeight ?? 0;
  }

  private row(key: string): HTMLElement | null {
    return this.el?.querySelector<HTMLElement>(`[data-key=${JSON.stringify(key)}]`) ?? null;
  }

  private offsetOf(node: HTMLElement): number {
    return node.getBoundingClientRect().top - this.el!.getBoundingClientRect().top;
  }

  /** capture records the first visible keyed rows (a few, in case the first folds away). */
  private capture(): void {
    const el = this.el;
    if (!el) {
      return;
    }
    const top = el.getBoundingClientRect().top;
    const out: Anchor[] = [];
    for (const node of el.querySelectorAll<HTMLElement>("[data-key]")) {
      const r = node.getBoundingClientRect();
      if (r.bottom > top + 1) {
        out.push({ key: node.dataset.key!, offset: r.top - top, id: Number(node.dataset.id ?? 0) });
        if (out.length === 3) {
          break;
        }
      }
    }
    this.anchors = out;
  }

  /** restore puts the first surviving anchor back at its offset. */
  private restore(): void {
    const el = this.el!;
    const i = this.anchors.findIndex((a) => this.row(a.key));
    if (i < 0) {
      this.capture();
      return;
    }
    const a = this.anchors[i];
    const delta = this.offsetOf(this.row(a.key)!) - a.offset;
    if (Math.abs(delta) >= 0.5) {
      el.scrollTop += delta;
      this.own = el.scrollTop;
    }
    if (i > 0) {
      this.capture();
    }
  }

  private save(): void {
    const a = this.anchors[0];
    if (this.pending) {
      return;
    }
    const anchorId = this.anchors.find((x) => x.id)?.id ?? 0;
    remember(this.key, { state: this.mode.value, anchorKey: a?.key ?? "", offset: a?.offset ?? 0, anchorId, newest: this.baseline });
  }
}

const live = new Map<string, Reading>();

export function readingKey(profileId: string, conversationId: string): string {
  return `${home.value?.home ?? ""}/${profileId}/${conversationId}`;
}

/** reading returns the scroll state of an open conversation, keyed homeId/profileId/conversationId. */
export function reading(key: string): Reading {
  let r = live.get(key);
  if (!r) {
    r = new Reading(key);
    live.set(key, r);
  }
  return r;
}

/** closeReading drops the live state of a conversation whose page unmounted (its saved state stays). */
export function closeReading(key: string): void {
  live.delete(key);
}
