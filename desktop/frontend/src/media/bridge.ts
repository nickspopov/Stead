// Typed calls of the FE-7 native bindings (desktop/bindings_native.go). File
// bytes never cross the bridge except a pasted file; Go stages the rest by path.

import { scoped, toError } from "../bridge/wails";

export interface StagedAttachment {
  id: string;
  name: string;
  mime: string;
  bytes: number;
  /** inline: a decodable PNG/JPEG/GIF/WebP of at most 5 MiB, sent and shown as an image. */
  inline?: boolean;
}

export const ChooseAttachments = (p: string, conversationID: string) => scoped<StagedAttachment[]>("ChooseAttachments", p, conversationID);
/** ChooseFiles opens the file dialog; StageDropped takes the chosen paths later. */
export async function ChooseFiles(): Promise<string[]> {
  try {
    return ((await window.go.main.App.ChooseFiles()) as string[] | null) ?? [];
  } catch (err) {
    throw toError(err);
  }
}
export const StageDropped = (p: string, conversationID: string, paths: string[]) => scoped<StagedAttachment[]>("StageDropped", p, conversationID, paths);
export const StageClipboardFile = (p: string, conversationID: string, name: string, mime: string, base64: string) =>
  scoped<StagedAttachment>("StageClipboardFile", p, conversationID, name, mime, base64);

/** RevealArtifact copies the artifact to a temp file and shows it in Finder. */
export async function RevealArtifact(p: string, artifactID: number): Promise<void> {
  try {
    await window.go.main.App.RevealArtifact(p, artifactID);
  } catch (err) {
    throw toError(err);
  }
}

/** OpenFile opens a staged (stagedID) or sent (messageID, index) file in its default app; RevealFile shows it in Finder. Go acts on the path the daemon resolves. */
export async function OpenFile(p: string, conversationID: string, stagedID: string, messageID: number, index: number): Promise<void> {
  try {
    await window.go.main.App.OpenFile(p, conversationID, stagedID, messageID, index);
  } catch (err) {
    throw toError(err);
  }
}

export async function RevealFile(p: string, conversationID: string, stagedID: string, messageID: number, index: number): Promise<void> {
  try {
    await window.go.main.App.RevealFile(p, conversationID, stagedID, messageID, index);
  } catch (err) {
    throw toError(err);
  }
}

/** RemoveAttachment deletes the staged copy of a chip the owner removed. */
export async function RemoveAttachment(p: string, conversationID: string, stagedID: string): Promise<void> {
  try {
    await window.go.main.App.RemoveAttachment(p, conversationID, stagedID);
  } catch (err) {
    throw toError(err);
  }
}
