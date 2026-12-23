// Modal sheet (spec §4.4): scrim, shadow-modal, focus trap; Esc closes and
// focus returns to the opener.
import type { ComponentChildren } from "preact";
import { useEffect, useLayoutEffect, useRef } from "preact/hooks";
import { IconButton } from "./Button";
import { focusables, trapTab } from "./focus";
import { leave } from "./leave";

export function Sheet({ title, onClose, children, class: cls }: { title: string; onClose: () => void; children: ComponentChildren; class?: string }) {
  const panel = useRef<HTMLDivElement>(null);
  const opener = useRef(document.activeElement as HTMLElement | null);
  useEffect(() => (focusables(panel.current!)[1] ?? panel.current!).focus(), []);
  // A control that is disabled while it has the focus drops it to the page, where neither Esc nor Tab reach the sheet.
  useLayoutEffect(() => {
    if (document.activeElement === document.body) {
      panel.current!.focus();
    }
  });
  useLayoutEffect(() => {
    const scrim = panel.current!.parentElement;
    // A layout cleanup: Preact 11 runs passive cleanups after the node is gone.
    return () => {
      leave(scrim);
      opener.current?.focus();
    };
  }, []);
  const onKeyDown = (e: KeyboardEvent) => {
    if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      onClose();
      return;
    }
    trapTab(panel.current!, e);
  };
  return (
    <div class="sheet-scrim" onMouseDown={(e) => e.target === e.currentTarget && onClose()}>
      <div ref={panel} class={`sheet${cls ? ` ${cls}` : ""}`} role="dialog" aria-modal="true" aria-label={title} tabIndex={-1} onKeyDown={onKeyDown}>
        <header class="sheet-head">
          <h2>{title}</h2>
          <IconButton icon="x" label="Close" onClick={onClose} />
        </header>
        <div class="sheet-body">{children}</div>
      </div>
    </div>
  );
}
