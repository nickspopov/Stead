// Pins are the host's (Conversation.pinned), the same on every device. Before
// that each page kept its own in localStorage; this hands them over, once.
import * as bridge from "../bridge/wails";
import { homeScope } from "./profile";
import { readLocal, removeLocal, writeLocal } from "./storage";

const pinsKey = "stead.pins.v1";
/** localapi.MaxImportedPins */
const batch = 1000;
const retryMs = 5000;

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
 * a late or repeated hand-over is harmless; one that fails is repeated.
 */
export async function handOverPins(profileId: string): Promise<void> {
  const scope = homeScope(profileId);
  const ids = kept()[scope];
  if (!ids || handing.has(scope)) {
    return;
  }
  handing.add(scope);
  try {
    for (let i = 0; i < ids.length; i += batch) {
      await bridge.ImportPins(profileId, ids.slice(i, i + batch));
    }
  } catch {
    setTimeout(() => void handOverPins(profileId), retryMs);
    return;
  } finally {
    handing.delete(scope);
  }
  const { [scope]: now, ...rest } = kept();
  if (now && JSON.stringify(now) !== JSON.stringify(ids)) {
    return handOverPins(profileId); // a tab of the old version changed them meanwhile
  }
  if (Object.keys(rest).length) {
    writeLocal(pinsKey, JSON.stringify(rest));
  } else {
    removeLocal(pinsKey);
  }
}
