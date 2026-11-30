// Meter, Sparkline, Ring (spec §4.4).

export function Meter({ value, tone, lg, label }: { value: number; tone?: "accent" | "warn"; lg?: boolean; label?: string }) {
  const pct = Math.max(0, Math.min(1, value)) * 100;
  return (
    <span class={["meter", lg && "lg", tone].filter(Boolean).join(" ")} role="meter" aria-label={label} aria-valuenow={Math.round(pct)} aria-valuemin={0} aria-valuemax={100}>
      <i style={{ width: `${pct}%` }} />
    </span>
  );
}

/** Sparkline draws the last 16 values; the newest three are highlighted. */
export function Sparkline({ values, max, tone, dim }: { values: number[]; max?: number; tone?: "warn"; dim?: boolean }) {
  const last = values.slice(-16);
  const top = max ?? Math.max(1, ...last);
  return (
    <span class={["spark", tone, dim && "dim"].filter(Boolean).join(" ")} aria-hidden="true">
      {last.map((v, i) => (
        <i class={i >= last.length - 3 ? "hot" : undefined} style={{ height: `${Math.max(1, Math.round((Math.min(v, top) / top) * 14))}px` }} />
      ))}
    </span>
  );
}

/** Ring is the 14 px context ring: accent below 70%, warn from 70%, err from 90%. */
export function Ring({ percent, label }: { percent: number; label?: string }) {
  const p = Math.max(0, Math.min(100, percent));
  const tone = p >= 90 ? " err" : p >= 70 ? " warn" : "";
  return <span class={`ring${tone}`} role="img" aria-label={label ?? `${Math.round(p)}%`} style={{ "--p": String(p) }} />;
}
