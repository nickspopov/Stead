// A short paid sample of a voice: a microphone-free Live session (no microphone,
// no chat, no tools) in which the backend has the model speak a greeting.
// One preview at a time; it is independent of a voice call.

import { signal } from "@preact/signals";
import { scoped } from "../bridge/wails";
import { LiveMedia } from "./media";

export interface PreviewState {
  profile: string;
  voice: string;
  phase: "connecting" | "playing" | "error";
}

export const preview = signal<PreviewState | null>(null);

/** The greeting is short; this caps billing if the session does not end on its own. */
export const PREVIEW_LIMIT_MS = 10_000;

let current: { media: LiveMedia; timer?: ReturnType<typeof setTimeout> } | undefined;

export function startPreview(profile: string, voice: string): void {
  stopPreview();
  const session: { media: LiveMedia; timer?: ReturnType<typeof setTimeout> } = {
    media: new LiveMedia(
      {
        exchange: (sdp) => scoped<string>("PreviewVoice", profile, voice, sdp),
        event: (e) => {
          if (e.type === "session.closed" && current === session) stopPreview();
        },
        failed: () => fail(session),
        level: () => {},
      },
      { preview: true },
    ),
  };
  current = session;
  preview.value = { profile, voice, phase: "connecting" };
  session.media.start().then(
    () => {
      if (current !== session) return;
      preview.value = { profile, voice, phase: "playing" };
      session.timer = setTimeout(stopPreview, PREVIEW_LIMIT_MS);
    },
    () => fail(session),
  );
}

export function stopPreview(): void {
  const session = current;
  current = undefined;
  preview.value = null;
  if (!session) return;
  clearTimeout(session.timer);
  session.media.close();
}

function fail(session: typeof current): void {
  if (current !== session) return;
  const state = preview.peek()!;
  stopPreview();
  preview.value = { ...state, phase: "error" };
}
