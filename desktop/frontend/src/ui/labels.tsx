// Small labels (spec §4.4): Badge, Pill, Tag, Count, Spinner, Dot, Avatar.
import type { ComponentChildren } from "preact";

export type Tone = "neutral" | "ok" | "warn" | "err" | "accent";

/** Badge holds a state word of at most six letters. */
export function Badge({ tone = "neutral", children }: { tone?: Tone; children: string }) {
  return <span class={tone === "neutral" ? "badge" : `badge ${tone}`}>{children}</span>;
}

/** Pill shows a live state; idle is not rendered by callers. */
export function Pill({ tone, spinner, children }: { tone: "run" | "ok" | "warn" | "err"; spinner?: boolean; children: ComponentChildren }) {
  return (
    <span class={`pill ${tone}`}>
      {spinner && <Spinner />}
      {children}
    </span>
  );
}

export function Tag({ children }: { children: string }) {
  return <span class="tag">{children}</span>;
}

export function Count({ n }: { n: number }) {
  return <span class="count">{n}</span>;
}

export function Spinner() {
  return <span class="spin" aria-hidden="true" />;
}

export function Dot({ tone }: { tone?: "run" | "ok" | "warn" | "err" }) {
  return <span class={tone ? `dot ${tone}` : "dot"} aria-hidden="true" />;
}

/** hue maps a name to one of the six subagent hues (1–6), stable across runs. */
export function hue(name: string): number {
  let h = 0;
  for (const c of name) {
    h = (h * 31 + c.codePointAt(0)!) >>> 0;
  }
  return (h % 6) + 1;
}

export function Avatar({ name, size = 14 }: { name: string; size?: 14 | 20 }) {
  const n = hue(name);
  const letter = (name.match(/\p{L}|\p{N}/u)?.[0] ?? "?").toUpperCase();
  return (
    <span class={["av", size === 20 && "l", n > 1 && `h${n}`].filter(Boolean).join(" ")} aria-hidden="true">
      {letter}
    </span>
  );
}
