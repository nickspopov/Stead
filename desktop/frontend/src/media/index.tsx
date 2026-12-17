// FE-7 install: thumbnails and artifact cards into the transcript slots, the
// lightbox host, the paste and drop handlers, and the profile-switch pause.

import { effect } from "@preact/signals";
import { render } from "preact";
import { activeProfileId } from "../state/profile";
import { media } from "../transcript/step";
import { onDrop, onPaste } from "./attachments";
import { TextViewer } from "./file";
import { Lightbox, lightbox } from "./lightbox";
import { ArtifactCards, Thumbnail } from "./thumbnail";
import { pauseAll } from "./video";
import "../ui/content.css";

export { AttachButton, AttachTray, hasReady, readyIDs, submitWithAttachments } from "./attachments";

/** dropEvent is emitted by desktop/bindings_native.go after Go recorded the paths. */
export const dropEvent = "stead:drop";

export function installMedia(): () => void {
  media.Attachment = Thumbnail;
  media.Artifacts = ArtifactCards;
  const host = document.createElement("div");
  host.className = "lightbox-host";
  document.body.appendChild(host);
  render(
    <>
      <Lightbox />
      <TextViewer />
    </>,
    host,
  );
  document.addEventListener("paste", onPaste, true);
  const offDrop = window.runtime.EventsOn(dropEvent, onDrop);
  let first = true;
  const offProfile = effect(() => {
    void activeProfileId.value;
    if (!first) {
      pauseAll();
      // Media of the previous profile is never left on screen.
      lightbox.value = null;
    }
    first = false;
  });
  return () => {
    offProfile();
    offDrop();
    document.removeEventListener("paste", onPaste, true);
    render(null, host);
    host.remove();
    media.Attachment = undefined;
    media.Artifacts = undefined;
  };
}
