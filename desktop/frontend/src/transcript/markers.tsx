// Level-3 markers inside the transcript (spec §5.1): day dividers, the
// compaction boundary, history gaps and the "Load earlier" sentinel, plus the
// time formats rows share.

import { Button } from "../ui";
import type { GapItem } from "./completeness";

const pad = (n: number) => String(n).padStart(2, "0");

export function hhmm(iso: string): string {
  const d = new Date(iso);
  return `${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

/** fullTime is the hover text: 2026-11-26 14:02:31 CET (UTC+01:00). */
export function fullTime(iso: string): string {
  const d = new Date(iso);
  const off = -d.getTimezoneOffset();
  const sign = off < 0 ? "-" : "+";
  const utc = `UTC${sign}${pad(Math.floor(Math.abs(off) / 60))}:${pad(Math.abs(off) % 60)}`;
  const zone = new Intl.DateTimeFormat("en-US", { timeZoneName: "short" }).formatToParts(d).find((p) => p.type === "timeZoneName")?.value ?? "";
  const name = zone && !/^(GMT|UTC)/.test(zone) ? zone + " " : "";
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())} ${name}(${utc})`;
}

export function dayLabel(iso: string, now = Date.now()): string {
  const d = new Date(iso);
  const today = new Date(now);
  if (d.toDateString() === today.toDateString()) {
    return "Today";
  }
  today.setDate(today.getDate() - 1);
  if (d.toDateString() === today.toDateString()) {
    return "Yesterday";
  }
  return d.toLocaleDateString("en-US", { weekday: "long", month: "short", day: "numeric" });
}

export function DayDivider({ iso }: { iso: string }) {
  return (
    <div class="event" role="separator">
      <span class="t1">{dayLabel(iso)}</span>
    </div>
  );
}

/** CompactionMarker sits after the last message the context summary covers (summary_through). */
export function CompactionMarker({ through }: { through: number }) {
  return (
    <div class="event compaction-marker" role="separator" data-through={through}>
      <span class="t1">Context compacted here</span>
    </div>
  );
}

export function GapRow({ gap, onLoad }: { gap: GapItem; onLoad: (gap: GapItem) => void }) {
  return (
    <div class="event gap-row">
      <span class="t1">History gap</span>
      <Button variant="ghost" size="sm" onClick={() => onLoad(gap)}>
        Load
      </Button>
    </div>
  );
}

export function LoadEarlier({ onLoad }: { onLoad: () => void }) {
  return (
    <div class="load-earlier">
      <Button variant="ghost" size="sm" onClick={onLoad}>
        Load earlier
      </Button>
    </div>
  );
}
