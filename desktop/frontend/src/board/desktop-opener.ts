// Installs the macOS desktop board-window opener and forwards appearance/text-size
// preference changes to open board windows. Non-macOS hosts leave the opener unset.
import { effect } from "@preact/signals";
import * as bridge from "../bridge/wails";
import { announce } from "../shell/state";
import { prefs } from "../state/prefs";
import { setOpenBoardWindow } from "./window";

const currentBoardPrefs = () => ({
  appearance: prefs.value.appearance,
  textSize: prefs.value.textSize,
});

export function installDesktopBoardWindows(): () => void {
  let active = true;
  let stopSync: (() => void) | null = null;
  let installed = false;

  void bridge
    .Home()
    .then((h) => {
      if (!active || !h.board_windows) {
        return;
      }
      installed = true;
      setOpenBoardWindow((profileId, scope) => {
        void bridge.OpenBoardWindow(profileId, scope, currentBoardPrefs()).catch((err: { message?: string }) => {
          announce(err?.message || "Could not open board window.");
        });
      });
      let prev = currentBoardPrefs();
      stopSync = effect(() => {
        const next = currentBoardPrefs();
        if (next.appearance === prev.appearance && next.textSize === prev.textSize) {
          return;
        }
        prev = next;
        void bridge.SetBoardWindowPrefs(next).catch(() => {});
      });
    })
    .catch(() => {
      // If Home() is not ready yet, keep the button hidden.
    });

  return () => {
    active = false;
    stopSync?.();
    if (installed) {
      setOpenBoardWindow(null);
    }
  };
}
