// leave keeps a copy of a closing overlay on screen while its exit animation
// (class "leaving", --d-fast) plays, so Popover, Sheet and Tooltip unmount at
// once and no caller has to delay its state. The copy is inert, without ids and
// pinned to the original's box in document.body. --d-fast is 0 under
// prefers-reduced-motion (and unset in jsdom): then no copy is made.
export function leave(el: HTMLElement | null): void {
  const d = getComputedStyle(document.documentElement).getPropertyValue("--d-fast").trim();
  const ms = d.endsWith("ms") ? parseFloat(d) : parseFloat(d) * 1000;
  if (!el?.isConnected || !(ms > 0)) {
    return;
  }
  const r = el.getBoundingClientRect();
  const ghost = el.cloneNode(true) as HTMLElement;
  for (const n of [ghost, ...ghost.querySelectorAll("[id]")]) {
    n.removeAttribute("id");
  }
  ghost.classList.add("leaving");
  ghost.setAttribute("inert", "");
  ghost.setAttribute("aria-hidden", "true");
  Object.assign(ghost.style, { position: "fixed", left: `${r.left}px`, top: `${r.top}px`, right: "auto", bottom: "auto", width: `${r.width}px`, height: `${r.height}px`, margin: "0" });
  document.body.append(ghost);
  // A clone starts scrolled to the top; keep what the owner was looking at.
  const from = [el, ...el.querySelectorAll("*")];
  const to = [ghost, ...ghost.querySelectorAll("*")];
  from.forEach((n, i) => n.scrollTop && (to[i].scrollTop = n.scrollTop));
  setTimeout(() => ghost.remove(), ms);
}
