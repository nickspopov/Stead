// Tabular number spans (spec §4.4 Duration / Num).
import { formatBytes, formatDuration, formatPercent, formatTokens } from "./format";

export function Duration({ ms }: { ms: number | null | undefined }) {
  return <span class="num">{formatDuration(ms)}</span>;
}

const formats = { tokens: formatTokens, bytes: formatBytes, percent: formatPercent, count: (n: number | null | undefined) => (n == null ? "—" : String(n)) };

export function Num({ value, kind = "count" }: { value: number | null | undefined; kind?: keyof typeof formats }) {
  return <span class="num">{formats[kind](value)}</span>;
}
