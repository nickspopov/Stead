// Rename of a local root conversation: the title on the conversation page, the
// row menu in the sidebar (also the phone's touch menu) and the Rename sheet.
// Children, Slack conversations and legacy roots outside the session catalog
// keep their names; the daemon refuses them too.
import { useLayoutEffect, useState } from "preact/hooks";
import type { ApiError, Conversation } from "../bridge/types";
import * as bridge from "../bridge/wails";
import { activeProfileId, activeStore, profiles, type ProfileStore } from "../state/profile";
import { Button } from "../ui/Button";
import { Sheet } from "../ui/Sheet";
import { Tooltip } from "../ui/Tooltip";
import { stateOf } from "./agents";
import { conversationTitle, info, refreshList } from "./data";
import { announce, mutationBlock, renameTarget } from "./state";

function renamable(c: Conversation): boolean {
  return !c.resident && c.origin === "local" && c.writable && !!c.name && (info.value?.capabilities ?? []).includes("conversation.rename");
}

/** Why a rename cannot run now, or "": no daemon connection, or the active profile is not running. */
function renameBlock(): string {
  const p = profiles.value.find((x) => x.id === activeProfileId.value);
  return mutationBlock.value || (p && stateOf(p) !== "running" ? `${p.name} is ${stateOf(p)}.` : "");
}

function openRename(store: ProfileStore, c: Conversation): void {
  renameTarget.value = { profileId: store.profileId, conversationId: c.id };
}

export function renameItems(store: ProfileStore, conversation: Conversation) {
  return renamable(conversation) ? [{ id: "rename", icon: "compose" as const, label: "Rename…", disabled: !!renameBlock(), onSelect: () => openRename(store, conversation) }] : [];
}

export function RenameTitle({ store, conversation }: { store: ProfileStore; conversation: Conversation }) {
  const title = conversationTitle(conversation);
  if (!renamable(conversation) || renameBlock()) {
    return <>{title}</>;
  }
  return (
    <Tooltip text="Rename">
      <button type="button" class="title-rename" aria-haspopup="dialog" onClick={() => openRename(store, conversation)}>
        <span>{title}</span>
      </button>
    </Tooltip>
  );
}

export function RenameSheet() {
  const target = renameTarget.value;
  const store = activeStore.value;
  const conversation = store.conversations.value.find((c) => c.id === target?.conversationId);
  const [name, setName] = useState(conversation?.name ?? "");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  useLayoutEffect(() => {
    if (target && renameTarget.value === target && (target.profileId !== store.profileId || !conversation)) {
      renameTarget.value = null;
    }
  }, [target, store, conversation]);
  if (!target || target.profileId !== store.profileId || !conversation) {
    return null;
  }
  const close = () => {
    if (renameTarget.value === target) renameTarget.value = null;
  };
  const next = name.trim();
  const block = renameBlock();
  const unchanged = next === conversation.name;
  const submit = async (e: Event) => {
    e.preventDefault();
    if (!next || unchanged || busy || block) {
      return;
    }
    setBusy(true);
    setError("");
    try {
      // Renaming to the same name twice is harmless, so every attempt takes a fresh request id.
      const receipt = await bridge.RenameConversation(store.profileId, bridge.requestID(), conversation.id, next);
      if (receipt.status === "rejected") {
        setError(receipt.detail || "The daemon rejected the name.");
        return;
      }
      if (renameTarget.value !== target) return;
      close();
      announce(`Renamed to ${next}`);
      await refreshList(store);
    } catch (err) {
      if (bridge.isStale(err)) {
        close();
        return;
      }
      const apiErr = err as ApiError;
      setError(apiErr.code === "conflict" ? "Another conversation already has this name." : (apiErr.message ?? String(err)));
    } finally {
      setBusy(false);
    }
  };
  const shown = error || block;
  return (
    <Sheet title="Rename conversation" onClose={close} class="rename">
      <form onSubmit={submit}>
        <label class="field">
          <span class="form-label">Name</span>
          <input
            value={name}
            aria-invalid={!!error}
            aria-describedby={shown ? "rename-error" : undefined}
            onInput={(e) => {
              setName((e.target as HTMLInputElement).value);
              setError("");
            }}
            autocomplete="off"
            spellcheck={false}
          />
        </label>
        <p class="muted">The conversation keeps its history and id.</p>
        {shown && (
          <p class="error" id="rename-error" role="alert">
            {shown}
          </p>
        )}
        <div class="sheet-actions">
          <Button onClick={close}>Cancel</Button>
          <Button variant="primary" type="submit" disabled={!next || unchanged || busy || !!block}>
            Rename
          </Button>
        </div>
      </form>
    </Sheet>
  );
}
