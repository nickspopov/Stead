// Side-panel state (spec §3.2, §10.1 contract). The stack's last entry is
// shown; an empty stack means the panel is closed.
import { signal, type Signal } from "@preact/signals";
import { activeProfileId, home } from "../state/profile";

export type PanelTarget =
  | { kind: "subagent"; conversationId: string; childId: string }
  | { kind: "shell"; conversationId: string; shellId: string }
  | { kind: "run"; conversationId: string; runId: string }
  | { kind: "step"; conversationId: string; messageId: number }
  | { kind: "context"; conversationId: string }
  | { kind: "details"; conversationId: string }
  | { kind: "board"; conversationId: string }
  /** The conversation's voice calls; with callId, one call's transcript. */
  | { kind: "voice"; conversationId: string; callId?: string };

export const panelStack: Signal<PanelTarget[]> = signal([]);

/** The element focused when the panel opened; closing returns focus to it. */
let trigger: HTMLElement | null = null;

/** The last object shown per home, profile and conversation, whatever closed it: ⌘I reopens it (spec §3.2). */
const shown = new Map<string, PanelTarget>();
const shownKey = (conversationId: string) => `${home.value?.home ?? ""}\n${activeProfileId.value}\n${conversationId}`;

export const lastPanel = (conversationId: string): PanelTarget | undefined => shown.get(shownKey(conversationId));

function show(stack: PanelTarget[]): void {
  panelStack.value = stack;
  const top = stack.at(-1);
  if (top) {
    shown.set(shownKey(top.conversationId), top);
  }
}

/** openPanel shows t; push keeps the current object on the back stack. */
export function openPanel(t: PanelTarget, push = false): void {
  if (!panelStack.value.length) {
    trigger = document.activeElement instanceof HTMLElement ? document.activeElement : null;
  }
  show(push ? [...panelStack.value, t] : [t]);
}

/** backPanel shows the previous object of the stack. */
export function backPanel(): void {
  if (panelStack.value.length > 1) {
    show(panelStack.value.slice(0, -1));
  }
}

/** closePanel empties the stack; focus inside the panel goes back to the trigger. */
export function closePanel(): void {
  const active = document.activeElement;
  const fromPanel = !active || active === document.body || !!active.closest(".panel");
  const back = trigger;
  trigger = null;
  panelStack.value = [];
  if (fromPanel && back?.isConnected) {
    back.focus();
  }
}
