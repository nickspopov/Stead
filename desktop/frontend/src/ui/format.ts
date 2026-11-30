// Number formats (spec §4.4 Duration/Num). Unknown values render "—", never 0.

const unknown = (v: number | null | undefined): v is null | undefined => v == null || !Number.isFinite(v) || v < 0;
const pad = (n: number) => String(n).padStart(2, "0");

/** formatDuration: 850 ms · 3.2 s · 1m 13s · 2h 05m · 3d 04h (at most two units). */
export function formatDuration(ms: number | null | undefined): string {
  if (unknown(ms)) {
    return "—";
  }
  if (ms < 1000) {
    return `${Math.round(ms)} ms`;
  }
  if (ms < 59_950) {
    return `${(ms / 1000).toFixed(1)} s`;
  }
  const s = Math.round(ms / 1000);
  if (s < 3600) {
    return `${Math.floor(s / 60)}m ${pad(s % 60)}s`;
  }
  const m = Math.floor(s / 60);
  if (m < 24 * 60) {
    return `${Math.floor(m / 60)}h ${pad(m % 60)}m`;
  }
  const h = Math.floor(m / 60);
  return `${Math.floor(h / 24)}d ${pad(h % 24)}h`;
}

/** formatTokens: 950 · 4.2k · 256k · 1.24M. */
export function formatTokens(n: number | null | undefined): string {
  if (unknown(n)) {
    return "—";
  }
  if (n < 1000) {
    return String(Math.round(n));
  }
  if (n < 10_000) {
    return `${(n / 1000).toFixed(1)}k`;
  }
  if (n < 999_500) {
    return `${Math.round(n / 1000)}k`;
  }
  return `${(n / 1e6).toFixed(2)}M`;
}

/** formatBytes: binary units labelled like Activity Monitor: 612 MB · 1.2 GB. */
export function formatBytes(n: number | null | undefined): string {
  if (unknown(n)) {
    return "—";
  }
  const mb = n / 2 ** 20;
  return mb < 1023.5 ? `${Math.round(mb)} MB` : `${(mb / 1024).toFixed(1)} GB`;
}

export function formatPercent(n: number | null | undefined): string {
  return unknown(n) ? "—" : `${Math.round(n)}%`;
}
