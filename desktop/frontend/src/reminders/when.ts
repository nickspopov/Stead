// The due times a snooze offers. All of them are local wall-clock choices of
// this device, sent to the daemon as absolute times.

const pad = (n: number) => String(n).padStart(2, "0");

export const inOneHour = (now = Date.now()) => new Date(now + 60 * 60 * 1000);

/** tomorrowMorning is 9:00 on the next calendar day, also across a clock change. */
export function tomorrowMorning(now = Date.now()): Date {
  const d = new Date(now);
  return new Date(d.getFullYear(), d.getMonth(), d.getDate() + 1, 9);
}

/** localInput formats a time as the value of a datetime-local input. */
export const localInput = (d: Date) => `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;

/** parseInput reads a datetime-local value; null unless it is a time after now that the local clock shows (a spring change skips an hour). */
export function parseInput(value: string, now = Date.now()): Date | null {
  const d = new Date(value);
  return Number.isNaN(d.getTime()) || d.getTime() <= now || localInput(d) !== value.slice(0, 16) ? null : d;
}

/** when names a time as short as it stays clear: Today 09:00, Tomorrow 09:00, Wed, Jan 7, 09:00. */
export function when(d: Date, now = Date.now()): string {
  const time = `${pad(d.getHours())}:${pad(d.getMinutes())}`;
  const today = new Date(now);
  const days = Math.round((new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime() - new Date(today.getFullYear(), today.getMonth(), today.getDate()).getTime()) / 86_400_000);
  if (days === 0) return `Today ${time}`;
  if (days === 1) return `Tomorrow ${time}`;
  if (days === -1) return `Yesterday ${time}`;
  return `${d.toLocaleDateString("en-US", { weekday: "short", month: "short", day: "numeric", ...(d.getFullYear() === today.getFullYear() ? {} : { year: "numeric" }) })}, ${time}`;
}
