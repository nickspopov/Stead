// The agent's mark (spec §4.2): gradient rounded square, rising pen stroke,
// presence dot with a halo that pulses while the agent runs.
import { useId } from "preact/hooks";

export type MarkState = "idle" | "running" | "offline";

export function Mark({ size = 16, state = "idle", label }: { size?: 16 | 32 | 48; state?: MarkState; label?: string }) {
  const id = useId();
  return (
    <svg class={`mk ${state}`} width={size} height={size} viewBox="0 0 24 24" role={label ? "img" : undefined} aria-label={label} aria-hidden={label ? undefined : "true"}>
      <defs>
        <linearGradient id={id} x1="0" y1="0" x2="1" y2="1" gradientTransform="rotate(5 .5 .5)">
          <stop offset="0" stop-color="var(--mark-a)" />
          <stop offset="1" stop-color="var(--mark-b)" />
        </linearGradient>
      </defs>
      <rect width="24" height="24" rx="7.2" fill={`url(#${id})`} />
      <rect x=".25" y=".25" width="23.5" height="23.5" rx="7" fill="none" stroke="rgba(255,255,255,.22)" stroke-width=".5" />
      <path d="M5.2 16.8c2.4.3 3.4-3.6 5.6-3.4 2 .2 2 2.4 3.9 1.6 1-.5 1.5-2.2 2-3.4" fill="none" stroke="#fff" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" />
      <circle class="halo" cx="17.4" cy="8.2" r="3.7" fill="rgba(255,255,255,.28)" />
      <circle cx="17.4" cy="8.2" r="2" fill="#fff" />
    </svg>
  );
}
