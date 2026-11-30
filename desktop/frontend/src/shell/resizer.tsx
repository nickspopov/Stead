// Drag handle that resizes a column and stores the width as a preference;
// ←/→ resize by 8 px while it has focus.
import { limits, prefs, setPref } from "../state/prefs";

const keyStep = 8;

export function Resizer({ pref, direction, label }: { pref: "sidebarWidth" | "panelWidth"; direction: 1 | -1; label: string }) {
  const onPointerDown = (e: PointerEvent) => {
    const startX = e.clientX;
    const startWidth = prefs.value[pref];
    const move = (m: PointerEvent) => setPref(pref, startWidth + (m.clientX - startX) * direction);
    const up = () => {
      window.removeEventListener("pointermove", move);
      window.removeEventListener("pointerup", up);
    };
    window.addEventListener("pointermove", move);
    window.addEventListener("pointerup", up);
  };
  const onKeyDown = (e: KeyboardEvent) => {
    if (e.key === "ArrowLeft" || e.key === "ArrowRight") {
      e.preventDefault();
      setPref(pref, prefs.value[pref] + (e.key === "ArrowRight" ? keyStep : -keyStep) * direction);
    }
  };
  const [min, max] = limits[pref];
  return (
    <div
      class="resizer"
      role="separator"
      aria-orientation="vertical"
      aria-label={label}
      aria-valuenow={prefs.value[pref]}
      aria-valuemin={min}
      aria-valuemax={max}
      tabIndex={0}
      onPointerDown={onPointerDown}
      onKeyDown={onKeyDown}
    />
  );
}
