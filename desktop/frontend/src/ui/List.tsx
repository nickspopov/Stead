// List with a roving tabindex: one item is tabbable, ↑/↓ move, Enter opens.
import type { ComponentChildren } from "preact";

export function List({ label, children, class: cls }: { label: string; children: ComponentChildren; class?: string }) {
  const onKeyDown = (e: KeyboardEvent) => {
    if (e.key !== "ArrowDown" && e.key !== "ArrowUp") {
      return;
    }
    const items = Array.from((e.currentTarget as HTMLElement).querySelectorAll<HTMLElement>("[data-item]"));
    const at = items.indexOf(document.activeElement as HTMLElement);
    const next = items[Math.min(items.length - 1, Math.max(0, at + (e.key === "ArrowDown" ? 1 : -1)))];
    if (next) {
      e.preventDefault();
      next.focus();
    }
  };
  return (
    <div class={`list${cls ? ` ${cls}` : ""}`} role="listbox" aria-label={label} onKeyDown={onKeyDown}>
      {children}
    </div>
  );
}
