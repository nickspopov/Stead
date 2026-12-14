// Time formatting for the shell; all times are local.

export const fullDate = (iso: string | undefined) => (iso ? new Date(iso).toLocaleDateString("en-US", { month: "short", day: "numeric", year: "numeric" }) : "");

export function hhmm(ms: number): string {
  const d = new Date(ms);
  return `${String(d.getHours()).padStart(2, "0")}:${String(d.getMinutes()).padStart(2, "0")}`;
}

/** relative gives a compact age: now, 5m, 3h, 2d, then Nov 24. */
export function relative(iso: string | undefined, now = Date.now()): string {
  if (!iso) {
    return "";
  }
  const t = Date.parse(iso);
  const minutes = Math.floor((now - t) / 60000);
  if (minutes < 1) {
    return "now";
  }
  if (minutes < 60) {
    return `${minutes}m`;
  }
  if (minutes < 24 * 60) {
    return `${Math.floor(minutes / 60)}h`;
  }
  if (minutes < 7 * 24 * 60) {
    return `${Math.floor(minutes / 1440)}d`;
  }
  return new Date(t).toLocaleDateString("en-US", { month: "short", day: "numeric" });
}

export function sameLocalDay(iso: string | undefined, now = Date.now()): boolean {
  return !!iso && new Date(iso).toDateString() === new Date(now).toDateString();
}

/** elapsed formats a duration as 45 s, 1 m 12 s or 2 h 5 m. */
export function elapsed(ms: number): string {
  const s = Math.max(0, Math.floor(ms / 1000));
  if (s < 60) {
    return `${s} s`;
  }
  if (s < 3600) {
    return `${Math.floor(s / 60)} m ${s % 60} s`;
  }
  return `${Math.floor(s / 3600)} h ${Math.floor((s % 3600) / 60)} m`;
}
