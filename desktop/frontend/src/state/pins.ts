// Pins are the host's (Conversation.pinned), the same on every device. Before
// that each page kept its own in localStorage; this hands them over, once.
import * as bridge from "../bridge/wails";
import { homeScope } from "./profile";
import { readLocal, removeLocal, writeLocal } from "./storage";

const pinsKey = "stead.pins.v1";

/** kept reads the pins this page still keeps, by home and profile. */
function kept(): Record<string, string[]> {
  try {
    return JSON.parse(readLocal(pinsKey) || "{}");
  } catch {
    return {};
  }
}

const handing = new Set<string>();

/**
 * handOverPins gives the host the pins kept here for a profile of this home and
 * then deletes them. The host leaves alone what was pinned or unpinned on it, so
 * a late or repeated hand-over is harmless; one that fails waits for the next list.
 */
export async function handOverPins(profileId: string): Promise<void> {
  const scope = homeScope(profileId);
  const ids = kept()[scope];
  if (!ids || handing.has(scope)) {
    return;
  }
  handing.add(scope);
  try {
    if (ids.length) {
      await bridge.ImportPins(profileId, ids);
    }
    const { [scope]: _, ...rest } = kept();
    if (Object.keys(rest).length) {
      writeLocal(pinsKey, JSON.stringify(rest));
    } else {
      removeLocal(pinsKey);
    }
  } catch {
    // Still kept; the next list read tries again.
  } finally {
    handing.delete(scope);
  }
}
