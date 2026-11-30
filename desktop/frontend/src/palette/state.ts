// Open state of the ⌘K palette. Closing returns focus to the element that had
// it when the palette opened (spec §3.10).

import { signal } from "@preact/signals";

/** "all" is ⌘K; "find" (⌘F) searches the loaded transcript of the selected conversation only. */
export type PaletteMode = "all" | "find";

export const palette = signal<{ mode: PaletteMode } | null>(null);

let opener: HTMLElement | null = null;

export function openPalette(mode: PaletteMode): void {
  if (!palette.value) {
    opener = document.activeElement as HTMLElement | null;
  }
  palette.value = { mode };
}

export function closePalette(): void {
  palette.value = null;
  opener?.focus();
  opener = null;
}
