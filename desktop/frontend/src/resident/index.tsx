// Wiring of the Resident entry: the sheet overlay and the palette command. The entry calls installResident() once.

import { effect } from "@preact/signals";
import { register } from "../commands/dispatcher";
import { listKey } from "../shell/data";
import { slots } from "../shell/slots";
import { activeProfileId, activeStore } from "../state/profile";
import { openResident, residentSheet } from "./open";
import { ResidentSheet } from "./sheet";

function ResidentOverlay() {
  const store = activeStore.value;
  if (residentSheet.value !== store.profileId) {
    return null;
  }
  return <ResidentSheet key={listKey(store)} profileId={store.profileId} onClose={() => (residentSheet.value = null)} />;
}

/** installResident mounts the Resident sheet and registers /resident; returns the uninstall function. */
export function installResident(): () => void {
  slots.overlays.push(ResidentOverlay);
  // A sheet left open on another profile must not reappear when that profile is shown again.
  const scope = effect(() => {
    if (residentSheet.value !== null && residentSheet.value !== activeProfileId.value) {
      residentSheet.value = null;
    }
  });
  const unregister = register({ id: "resident", title: "Resident…", capability: "resident.manage", run: () => openResident() });
  return () => {
    unregister();
    scope();
    slots.overlays = slots.overlays.filter((o) => o !== ResidentOverlay);
  };
}
