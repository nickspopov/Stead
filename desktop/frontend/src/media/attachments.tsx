// Owner attachments (any file type): chips above
// the send button, staged through Go from the file dialog, a native drop or a
// pasted file. The composer snapshots the ready ids with the input (see
// composer/receipts); an input with images is always a follow_up.

import { signal } from "@preact/signals";
import * as bridge from "../bridge/wails";
import type { ApiError } from "../bridge/types";
import type { SubmitFn } from "../composer/receipts";
import { startDraft, startScope, updateStart, type HeldFile } from "../start/draft";
import { activeStore, isCurrent, type ProfileStore } from "../state/profile";
import { size } from "../transcript/step";
import { Icon, IconButton, Tooltip } from "../ui";
import { ChooseAttachments, ChooseFiles, RemoveAttachment, StageClipboardFile, StageDropped, type StagedAttachment } from "./bridge";
import { FileTile, fileKind } from "./file";
import { openLightbox, type LightboxItem } from "./lightbox";
import { stagedURL } from "./url";

export const maxAttachments = 8;
/** maxAttachmentBytes is the daemon's total inline image bytes per input (localapi.MaxInputAttachmentBytes); other files have no limit. */
export const maxAttachmentBytes = 10 << 20;
const tooMany = `At most ${maxAttachments} files per message.`;
const tooLarge = "Images exceed 10 MB in total per message.";
/** maxPasteBytes is the upload route's limit for pasted bytes (localapi.MaxAttachmentBytes). */
export const maxPasteBytes = 5 << 20;
const tooLargePaste = "Pasted files are limited to 5 MB. Attach larger files with the paperclip or drag them onto the window.";

export interface Chip {
  key: number;
  state: "staging" | "ready";
  staged?: StagedAttachment;
}

interface Tray {
  chips: Chip[];
  error: string;
}

/** Trays per `${profileId}/${conversationId}`. */
export const trays = signal<Record<string, Tray>>({});
let nextKey = 1;

const trayKey = (p: string, c: string) => `${p}/${c}`;

export function tray(p: string, c: string): Tray {
  return trays.value[trayKey(p, c)] ?? { chips: [], error: "" };
}

function update(p: string, c: string, change: (t: Tray) => Tray): void {
  trays.value = { ...trays.value, [trayKey(p, c)]: change(tray(p, c)) };
}

export function readyIDs(p: string, c: string): string[] {
  return tray(p, c).chips.flatMap((chip) => (chip.state === "ready" && chip.staged ? [chip.staged.id] : []));
}

export const hasReady = (p: string, c: string) => readyIDs(p, c).length > 0;

/**
 * stage shows `count` staging chips and replaces them with what the binding
 * staged; an error removes them and shows the reason.
 */
export async function stage(p: string, c: string, count: number, run: () => Promise<StagedAttachment[]>): Promise<void> {
  if (tray(p, c).chips.length + count > maxAttachments) {
    update(p, c, (t) => ({ ...t, error: tooMany }));
    return;
  }
  const keys = Array.from({ length: count }, () => nextKey++);
  update(p, c, (t) => ({ chips: [...t.chips, ...keys.map((key): Chip => ({ key, state: "staging" }))], error: "" }));
  let staged: StagedAttachment[] = [];
  let error = "";
  try {
    staged = await run();
  } catch (err) {
    error = (err as ApiError).message ?? String(err);
  }
  update(p, c, (t) => {
    const chips: Chip[] = [];
    const imageBytes = (s?: StagedAttachment) => (s?.inline ? s.bytes : 0);
    let bytes = t.chips.reduce((n, chip) => n + (keys.includes(chip.key) ? 0 : imageBytes(chip.staged)), 0);
    // An image that would pass the total byte limit is left out and named.
    const fits = (s: StagedAttachment) => {
      if (bytes + imageBytes(s) > maxAttachmentBytes) {
        error = tooLarge;
        return false;
      }
      bytes += imageBytes(s);
      return true;
    };
    for (const chip of t.chips) {
      const i = keys.indexOf(chip.key);
      if (i < 0) {
        chips.push(chip);
      } else if (staged[i] && fits(staged[i])) {
        chips.push({ key: chip.key, state: "ready", staged: staged[i] });
      }
    }
    // The dialog may return fewer files than the placeholders (or more, up to the cap).
    for (const s of staged.slice(keys.length)) {
      if (chips.length >= maxAttachments) {
        error = tooMany;
        break;
      }
      if (fits(s)) {
        chips.push({ key: nextKey++, state: "ready", staged: s });
      }
    }
    return { chips, error };
  });
}

/** remove drops a chip and deletes its staged copy; a failed delete leaves it to the daemon's 24 h sweep. */
export function remove(p: string, c: string, key: number): void {
  const staged = tray(p, c).chips.find((chip) => chip.key === key)?.staged;
  update(p, c, (t) => ({ chips: t.chips.filter((chip) => chip.key !== key), error: "" }));
  if (staged) {
    void RemoveAttachment(p, c, staged.id).catch(() => undefined);
  }
}

function current(): { p: string; c: string } | null {
  const store = activeStore.value;
  const c = store.selected.value;
  return c ? { p: store.profileId, c } : null;
}

function base64(data: ArrayBuffer): string {
  const bytes = new Uint8Array(data);
  let binary = "";
  for (let i = 0; i < bytes.length; i += 0x8000) {
    binary += String.fromCharCode(...bytes.subarray(i, i + 0x8000));
  }
  return btoa(binary);
}

/**
 * onPaste turns a pasted file in the composer into one chip. A clipboard with
 * a file usually also carries a text flavor (its name or URL); the file wins
 * and no text is inserted.
 */
export function onPaste(e: ClipboardEvent): void {
  const target = e.target as HTMLElement | null;
  const items = Array.from(e.clipboardData?.items ?? []);
  const item = items.find((i) => i.kind === "file");
  const at = current();
  const start = target?.closest(".start-composer");
  if (!item || !(start || (at && target?.closest(".composer")))) {
    return;
  }
  e.preventDefault();
  const file = item.getAsFile();
  if (!file) {
    return;
  }
  if (start || !at) {
    hold(startScope(activeStore.value), [file]);
    return;
  }
  // Pasted bytes cross the bridge as base64: refuse a large file before reading it.
  if (file.size > maxPasteBytes) {
    update(at.p, at.c, (t) => ({ ...t, error: tooLargePaste }));
    return;
  }
  void stage(at.p, at.c, 1, async () => [await StageClipboardFile(at.p, at.c, file.name, file.type, base64(await file.arrayBuffer()))]);
}

/** hold keeps files on the start screen (its scope) until its message creates the conversation they are staged in. */
export function hold(scope: string, sources: readonly (File | string)[]): void {
  const { files: held, busy } = startDraft(scope);
  if (busy) {
    return; // the message leaves without it
  }
  const fresh = sources.filter((s) => typeof s !== "string" || !held.some((h) => h.source === s));
  if (held.length + fresh.length > maxAttachments) {
    updateStart(scope, { fileError: tooMany });
    return;
  }
  if (fresh.some((s) => typeof s !== "string" && s.size > maxPasteBytes)) {
    updateStart(scope, { fileError: tooLargePaste });
    return;
  }
  const files = fresh.map((source): HeldFile => ({ key: nextKey++, source, name: (typeof source === "string" ? source.split("/").pop() : source.name) || "Pasted file" }));
  updateStart(scope, { files: [...held, ...files], fileError: "" });
  for (const { key, source } of files) {
    if (typeof source !== "string" && fileKind(source.name, source.type) === "image") {
      // The page's policy shows data: images only.
      void source.arrayBuffer().then((data) => change(scope, key, { preview: `data:${source.type};base64,${base64(data)}` }));
    }
  }
}

const change = (scope: string, key: number, to: Partial<HeldFile>) => updateStart(scope, { files: startDraft(scope).files.map((f) => (f.key === key ? { ...f, ...to } : f)) });

/**
 * stageHeld stages the held files of scope in a new conversation, outside its
 * tray, which the owner may already use. problem names the files that could not
 * be attached. It throws when the home is no longer attached.
 */
export async function stageHeld(store: ProfileStore, scope: string, c: string): Promise<{ staged: StagedAttachment[]; problem: string }> {
  const p = store.profileId;
  const staged: StagedAttachment[] = [];
  const problems: string[] = [];
  let bytes = 0;
  for (const { key, name, source, staged: before } of startDraft(scope).files) {
    let file = before?.conversation === c ? before.file : undefined;
    if (!file) {
      try {
        const data = typeof source === "string" ? null : base64(await source.arrayBuffer());
        if (!isCurrent(store)) {
          throw new Error("The connection changed before the files were attached. Send the message again.");
        }
        file = data === null ? (await StageDropped(p, c, [source as string]))[0] : await StageClipboardFile(p, c, name, (source as File).type, data);
      } catch (err) {
        if (!isCurrent(store)) {
          throw err;
        }
        problems.push(`${name}: ${(err as ApiError).message ?? err}`);
        continue;
      }
      if (!file) {
        problems.push(`${name} could not be attached.`);
        continue;
      }
      change(scope, key, { staged: { conversation: c, file } });
    }
    bytes += file.inline ? file.bytes : 0;
    if (file.inline && bytes > maxAttachmentBytes) {
      bytes -= file.bytes;
      problems.push(`${name}: ${tooLarge}`);
      void RemoveAttachment(p, c, file.id).catch(() => undefined);
      continue;
    }
    staged.push(file);
  }
  return { staged, problem: problems.join(" ") };
}

/** addStaged puts staged files into the tray of a conversation, with the reason they wait there. */
export function addStaged(p: string, c: string, files: readonly StagedAttachment[], error: string): void {
  update(p, c, (t) => ({ chips: [...t.chips, ...files.map((staged): Chip => ({ key: nextKey++, state: "ready", staged }))], error }));
}

/** onDrop stages the paths Go reported for a native drop on the window. */
export function onDrop(paths: string[]): void {
  const at = current();
  if (at && paths?.length) {
    void stage(at.p, at.c, paths.length, () => StageDropped(at.p, at.c, paths));
  } else if (paths?.length && document.querySelector(".start-composer")) {
    hold(startScope(activeStore.value), paths);
  }
}

/**
 * submitWithAttachments posts the composer's snapshot, attachment ids
 * included, and clears their chips once the daemon admitted the input. The ids
 * come from the persisted snapshot, never from the current tray, so a retry
 * (also after a reload) re-sends the original payload.
 */
export function submitWithAttachments(p: string): SubmitFn {
  return async (requestID, conversationID, text, mode, attachments, epoch, replyTo) => {
    const receipt = await (epoch
      ? bridge.SubmitResident(p, requestID, conversationID, text, mode, [...attachments], epoch, replyTo)
      : bridge.Submit(p, requestID, conversationID, text, mode, [...attachments], replyTo));
    if (attachments.length && (receipt.status === "accepted" || receipt.status === "settled")) {
      const done = new Set(attachments);
      update(p, conversationID, (t) => ({ ...t, chips: t.chips.filter((chip) => !chip.staged || !done.has(chip.staged.id)) }));
    }
    return receipt;
  };
}

const attachLabel = (full: boolean) => (full ? tooMany.slice(0, -1) : `Attach files (any type · ${maxAttachments} per message · images up to 5 MB)`);

/** HoldButton and HeldTray are the paperclip and the files of the start screen, which has no conversation to stage them in yet. */
export function HoldButton({ scope, disabled }: { scope: string; disabled: boolean }) {
  const full = startDraft(scope).files.length >= maxAttachments;
  const choose = () =>
    ChooseFiles().then(
      (paths) => paths.length && hold(scope, paths),
      (err: ApiError) => updateStart(scope, { fileError: err.message ?? String(err) }),
    );
  return <IconButton icon="paperclip" class="attach-button" label={attachLabel(full)} disabled={full || disabled} onClick={() => void choose()} />;
}

export function HeldTray({ scope, disabled }: { scope: string; disabled: boolean }) {
  const { files, fileError } = startDraft(scope);
  if (!files.length && !fileError) {
    return null;
  }
  return (
    <div class="attach-tray">
      {files.map((f) => {
        const remover = <IconButton icon="x" dense class="attach-remove" label={`Remove ${f.name}`} disabled={disabled} onClick={() => updateStart(scope, { files: startDraft(scope).files.filter((h) => h.key !== f.key), fileError: "" })} />;
        return f.preview ? (
          <span key={f.key} class="attach-chip ready">
            <img src={f.preview} alt={f.name} />
            {remover}
          </span>
        ) : (
          <span key={f.key} class="attach-chip file">
            <span class="file-card">
              <span class="file-main">
                <span class="file-badge" aria-hidden="true">
                  <Icon name="file" size={16} />
                </span>
                <span class="file-text">
                  <span class="file-name">{f.name}</span>
                </span>
              </span>
            </span>
            {remover}
          </span>
        );
      })}
      {fileError && (
        <span class="attach-error" role="alert">
          {fileError}
        </span>
      )}
    </div>
  );
}

/** AttachButton: the control-row button that opens the file dialog. */
export function AttachButton({ profileId, conversationId }: { profileId: string; conversationId: string }) {
  const full = tray(profileId, conversationId).chips.length >= maxAttachments;
  return (
    <IconButton
      icon="paperclip"
      class="attach-button"
      label={attachLabel(full)}
      disabled={full}
      onClick={() => void stage(profileId, conversationId, 0, () => ChooseAttachments(profileId, conversationId))}
    />
  );
}

/**
 * AttachTray: the composer row of thumbnails and file tiles above the
 * controls, wrapping, and its error; a thumbnail or video opens the lightbox
 * over the tray's media.
 */
export function AttachTray({ profileId, conversationId }: { profileId: string; conversationId: string }) {
  const t = tray(profileId, conversationId);
  if (t.chips.length === 0 && !t.error) {
    return null;
  }
  return (
    <div class="attach-tray" data-lightbox-scope>
      {t.chips.map((chip, i) => {
        if (!chip.staged) {
          return <span key={chip.key} class="attach-chip staging" role="img" aria-label="Attaching…" />;
        }
        const name = chip.staged.name || `File ${i + 1}`;
        const src = stagedURL(profileId, conversationId, chip.staged.id);
        const remover = <IconButton icon="x" dense class="attach-remove" label={`Remove ${name}`} onClick={() => remove(profileId, conversationId, chip.key)} />;
        // Only an image the daemon found inline-eligible is loaded as a thumbnail.
        const sorted = fileKind(name, chip.staged.mime);
        const kind = sorted === "image" && !chip.staged.inline ? "other" : sorted;
        if (kind !== "image") {
          return (
            <span key={chip.key} class={`attach-chip file ${kind}`}>
              <FileTile file={{ profileId, conversationId, name, mime: chip.staged.mime, bytes: chip.staged.bytes, ref: { stagedId: chip.staged.id }, src }} />
              {remover}
            </span>
          );
        }
        const item: LightboxItem = { src, label: name, mime: chip.staged.mime, bytes: chip.staged.bytes };
        return (
          <span key={chip.key} class="attach-chip ready">
            <Tooltip text={`${name} · ${size(chip.staged.bytes)}`}>
              <button type="button" class="attach-open" data-lightbox={JSON.stringify(item)} aria-label={`Open ${name}`} onClick={(e) => openLightbox(e.currentTarget)}>
                <img src={src} alt={name} />
              </button>
            </Tooltip>
            {remover}
          </span>
        );
      })}
      {t.error && (
        <span class="attach-error" role="alert">
          {t.error}
        </span>
      )}
    </div>
  );
}
