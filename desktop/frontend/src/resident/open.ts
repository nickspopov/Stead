// Owner entry to the Resident: open its chat, its settings sheet or its board.
// The sheet is open for one profile at a time; residentSheet names that profile.

import { signal } from "@preact/signals";
import { phoneBoardOpen, selectedBoard } from "../board/state";
import { refreshList, selectConversation, switchProfile } from "../shell/data";
import { section } from "../shell/state";
import { activeProfileId, activeStore, isCurrent } from "../state/profile";

/** The virtual board scope of the Resident inspection tab on the Board page. */
export const residentBoardScope = "system:resident";

/** The profile whose Resident sheet is open, or null. */
export const residentSheet = signal<string | null>(null);

/** openResidentSettings opens the Resident sheet of the active profile. */
export function openResidentSettings(): void {
  residentSheet.value = activeProfileId.value;
}

/** openResident shows the Resident chat of the active profile, else the sheet to create one; it never creates or turns on anything. */
export async function openResident(): Promise<void> {
  const store = activeStore.value;
  const find = () => store.conversations.value.find((c) => c.resident);
  if (!find()) {
    await refreshList(store);
    if (!isCurrent(store) || store !== activeStore.value) {
      return;
    }
  }
  const resident = find();
  if (resident) {
    selectConversation(resident.id);
  } else {
    openResidentSettings();
  }
}

/** openResidentBoard closes the sheet and shows the Resident tab of the Board page of profileId. */
export function openResidentBoard(profileId: string): void {
  residentSheet.value = null;
  switchProfile(profileId);
  selectedBoard.value = { ...selectedBoard.value, [profileId]: residentBoardScope };
  phoneBoardOpen.value = true;
  section.value = "board";
}
