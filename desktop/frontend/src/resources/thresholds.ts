// Host resources constants (spec §6.3, §12): tuned after real samples.

export const pollMs = 5_000;
/** A sample older than this while the window is visible is stale. */
export const staleMs = 15_000;
/** Samples kept for the sparkline. */
export const historySize = 16;
/** Total CPU (100% = one core) that counts as elevated after `elevatedSamples` samples in a row. */
export const cpuElevated = 200;
/** Memory that counts as elevated at once. */
export const rssElevated = 2 * 2 ** 30;
/** Samples in a row above (CPU) or below (CPU and memory) that switch the elevated state. */
export const elevatedSamples = 3;
/** Full scale of the memory meter. */
export const rssScale = 4 * 2 ** 30;
