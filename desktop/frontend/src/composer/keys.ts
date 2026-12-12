// Composer key handling (spec §3.2), free of components.

import type { InputMode } from "../bridge/types";

export type KeyAction = { send: InputMode } | { newline: true } | null;

type Key = Pick<KeyboardEvent, "key" | "metaKey" | "shiftKey" | "ctrlKey" | "altKey" | "isComposing" | "keyCode">;

/**
 * keyAction maps a keydown in the composer: Enter sends (steers while a run is
 * active), ⌘⇧Enter sends as a follow-up, ⌘Enter and ⇧Enter insert a newline.
 * With a soft keyboard plain Return is left to the textarea (a newline); the Send button sends.
 * Nothing happens during IME composition or on its final keydown (keyCode 229).
 */
export function keyAction(e: Key, running: boolean, soft = false): KeyAction {
  if (e.key !== "Enter" || e.isComposing || e.keyCode === 229 || (soft && !e.metaKey && !e.ctrlKey)) {
    return null;
  }
  if (e.metaKey && e.shiftKey) {
    return { send: "follow_up" };
  }
  if (e.metaKey || e.shiftKey) {
    return { newline: true };
  }
  if (e.ctrlKey || e.altKey) {
    return null;
  }
  return { send: running ? "steer" : "follow_up" };
}

/**
 * insertNewline replaces the selection with a newline. WebKit's insertText
 * keeps the native undo stack; jsdom has no execCommand, so setRangeText plus
 * an input event stands in there.
 */
export function insertNewline(area: HTMLTextAreaElement): void {
  if (!document.execCommand?.("insertText", false, "\n")) {
    area.setRangeText("\n", area.selectionStart, area.selectionEnd, "end");
    area.dispatchEvent(new Event("input", { bubbles: true }));
  }
  // The newline lands before the textarea grows (next layout), so the browser does not reveal the caret on the new line.
  if (area.selectionEnd === area.value.length) {
    area.scrollTop = area.scrollHeight;
  }
}

/**
 * periodShortcut returns the caret position of a "word␠" that a second space
 * should turn into "word.␠" (the macOS double-space period, which WebKit drops
 * together with autocorrection). The first space must be recent (≤ 600 ms).
 */
export function periodShortcut(value: string, start: number, end: number, sinceSpaceMs: number): number | null {
  if (start !== end || sinceSpaceMs > 600 || start < 2 || value[start - 1] !== " ") {
    return null;
  }
  return /[\p{L}\p{N}]/u.test(value[start - 2]) ? start : null;
}

/**
 * textAttributes are the composer's text attributes (spec §3.2): a soft keyboard keeps its suggestions,
 * autocorrection, sentence capitalisation, spell check and double-space period; with a hardware keyboard
 * text rewriting, inline predictions included, stays off.
 */
export function textAttributes(soft: boolean): Record<string, string> {
  return {
    autocorrect: soft ? "on" : "off",
    autocapitalize: soft ? "sentences" : "off",
    spellcheck: String(soft),
    autocomplete: soft ? "on" : "off",
    writingsuggestions: String(soft),
  };
}
