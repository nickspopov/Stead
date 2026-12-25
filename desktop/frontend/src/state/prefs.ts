// Window preferences (spec §3.9), kept in localStorage. The remembered home
// stays in the desktop config file; drafts are not preferences.

import { effect, signal } from "@preact/signals";
import { readLocal, writeLocal } from "./storage";

export type Appearance = "system" | "light" | "dark";
export type Disclosure = "collapsed" | "expanded";

export interface Prefs {
  appearance: Appearance;
  textSize: number;
  executionDetails: Disclosure;
  hostEvents: Disclosure;
  keyHints: boolean;
  sidebarWidth: number;
  sidebarCollapsed: boolean;
  panelWidth: number;
  backgroundOpen: boolean;
  boardListHidden: boolean;
}

export const prefsKey = "stead.prefs.v1";

export const defaults: Prefs = {
  appearance: "system",
  textSize: 14,
  executionDetails: "collapsed",
  hostEvents: "collapsed",
  keyHints: true,
  sidebarWidth: 248,
  sidebarCollapsed: false,
  panelWidth: 360,
  backgroundOpen: false,
  boardListHidden: false,
};

export const limits = {
  textSize: [12, 18],
  sidebarWidth: [216, 320],
  panelWidth: [320, 480],
} as const;

const clamp = (v: number, [lo, hi]: readonly [number, number]) => Math.min(hi, Math.max(lo, Math.round(v)));

function load(): Prefs {
  let stored: Partial<Prefs> = {};
  try {
    stored = JSON.parse(readLocal(prefsKey) || "{}");
  } catch {
    // a corrupt entry falls back to the defaults
  }
  return { ...defaults, ...stored };
}

export const prefs = signal<Prefs>(load());

/** applyExternalPrefs updates visual preferences in memory without touching localStorage (standalone board windows). */
export function applyExternalPrefs(partial: Partial<Pick<Prefs, "appearance" | "textSize">>): void {
  const next = { ...prefs.value };
  if (partial.appearance === "system" || partial.appearance === "light" || partial.appearance === "dark") {
    next.appearance = partial.appearance;
  }
  if (typeof partial.textSize === "number" && Number.isFinite(partial.textSize)) {
    next.textSize = clamp(partial.textSize, limits.textSize);
  }
  prefs.value = next;
}

/** setPref stores one preference; sizes are clamped to their ranges. */
export function setPref<K extends keyof Prefs>(key: K, value: Prefs[K]): void {
  let v = value;
  if (key in limits) {
    v = clamp(value as number, limits[key as keyof typeof limits]) as Prefs[K];
  }
  prefs.value = { ...prefs.value, [key]: v };
  writeLocal(prefsKey, JSON.stringify(prefs.value));
}

/** applyPrefs mirrors theme, text size and the side-panel width onto the document; returns the disposer.
 * The sidebar width depends on the window too and is set by the shell. */
export function applyPrefs(root: HTMLElement = document.documentElement): () => void {
  return effect(() => {
    const p = prefs.value;
    if (p.appearance === "system") {
      delete root.dataset.theme;
    } else {
      root.dataset.theme = p.appearance;
    }
    // Text size scales reading text only (--t-body: messages, memory); chrome keeps its fixed type.
    root.style.setProperty("--t-body", `400 ${p.textSize}px/${Math.round((p.textSize * 11) / 7)}px var(--font-sans)`);
    root.style.setProperty("--panel-w", `${p.panelWidth}px`);
  });
}
