// Prompt-cache figures (spec §3.4). Read share = cache_read / (input +
// cache_read + cache_write), as the providers report it, and
// only for calls that report cache counters. A missing value is "Not reported".

import type { RunEvent, Usage } from "../bridge/capabilities";

export const notReported = "Not reported";

const hasCache = (u: Usage | undefined): u is Usage & { cache_read: number; cache_write: number } =>
  u?.cache_read !== undefined && u.cache_write !== undefined;

/** readShare is the cache read share of the given calls that report cache counters, or null. */
export function readShare(usages: (Usage | undefined)[]): number | null {
  let read = 0;
  let total = 0;
  let any = false;
  for (const u of usages) {
    if (hasCache(u)) {
      any = true;
      read += u.cache_read;
      total += u.input + u.cache_read + u.cache_write;
    }
  }
  return any && total > 0 ? read / total : null;
}

export const percent = (share: number | null) => (share === null ? notReported : `${Math.round(share * 100)} %`);

export const count = (n: number | undefined) => (n === undefined ? notReported : n.toLocaleString("en-US"));

/**
 * modelOf reads provider/model from a model event detail ("provider/model in=… out=…"),
 * shown as "provider/requested → served" when another model answered ("provider/requested→served").
 */
export function modelOf(event: RunEvent): string {
  const first = event.detail.split(" ")[0] ?? "";
  return first.includes("/") ? first.replace("→", " → ") : "";
}
