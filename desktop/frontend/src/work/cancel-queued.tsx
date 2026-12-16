// "Cancel queued…" (spec §3.6, API-8c). The sheet freezes the queued work ids
// and their previews when it opens; the daemon cancels only listed ids that
// are still pending and reports an outcome per id, which the sheet shows.

import { signal } from "@preact/signals";
import { useState } from "preact/hooks";
import type { ApiError } from "../bridge/types";
import * as bridge from "../bridge/wails";
import { keepRequestID, settle } from "../composer/receipts";
import { conversationTitle } from "../shell/data";
import { announce, mutationBlock } from "../shell/state";
import { relative } from "../shell/time";
import { Button } from "../ui/Button";
import { Sheet } from "../ui/Sheet";
import { CancelQueued, QueueSnapshot, type QueueItem, type QueueOutcome } from "./api";

export interface QueueSheetState {
  profileId: string;
  conversationId: string;
  title: string;
  items: readonly QueueItem[];
  requestID: string;
}

export const queueSheet = signal<QueueSheetState | null>(null);

const outcomeLabels: Record<QueueOutcome, string> = {
  cancelled: "Cancelled",
  not_pending: "Already started or unresolved; not cancelled",
  not_found: "Not found",
};

export function openQueueCancel(profileId: string, conversationId: string, title: string, items: readonly QueueItem[]): void {
  if (items.length === 0) {
    announce("No queued input in this conversation.");
    return;
  }
  queueSheet.value = { profileId, conversationId, title, items: Object.freeze([...items]), requestID: bridge.requestID() };
}

/** openQueueCancelFresh reads the conversation's queue now and opens the sheet on it. */
export async function openQueueCancelFresh(profileId: string, conversationId: string): Promise<void> {
  try {
    const snapshot = await QueueSnapshot(profileId, conversationId);
    openQueueCancel(profileId, conversationId, conversationTitle(snapshot.conversation, profileId), snapshot.queue.items);
  } catch (err) {
    if (!bridge.isStale(err)) {
      announce((err as ApiError).message ?? String(err));
    }
  }
}

/** parseOutcomes reads Receipt.detail, a JSON object work id → outcome. */
export function parseOutcomes(detail: string | undefined): Record<string, QueueOutcome> {
  try {
    const parsed = JSON.parse(detail ?? "");
    return parsed && typeof parsed === "object" ? (parsed as Record<string, QueueOutcome>) : {};
  } catch {
    return {};
  }
}

export function QueueCancelSheet({ sheet }: { sheet: QueueSheetState }) {
  const [chosen, setChosen] = useState<ReadonlySet<string>>(() => new Set(sheet.items.map((i) => i.work_id)));
  const [requestID, setRequestID] = useState(sheet.requestID);
  const [sending, setSending] = useState(false);
  const [outcomes, setOutcomes] = useState<Record<string, QueueOutcome> | null>(null);
  const [note, setNote] = useState("");
  const block = mutationBlock.value;
  const close = () => (queueSheet.value = null);

  const toggle = (id: string) => {
    const next = new Set(chosen);
    next.has(id) ? next.delete(id) : next.add(id);
    setChosen(next);
  };

  const confirm = async () => {
    const ids = sheet.items.map((i) => i.work_id).filter((id) => chosen.has(id));
    setSending(true);
    setNote("");
    try {
      const receipt = await settle(() => CancelQueued(sheet.profileId, requestID, sheet.conversationId, ids));
      if (receipt.status === "pending") {
        setNote("Outcome unknown: click Cancel queued again. The same request will not run twice.");
        return;
      }
      const result = parseOutcomes(receipt.detail);
      setOutcomes(result);
      const cancelled = ids.filter((id) => result[id] === "cancelled").length;
      announce(`Cancelled ${cancelled} of ${ids.length} queued input${ids.length === 1 ? "" : "s"}`);
    } catch (e) {
      const err = e as ApiError;
      if (bridge.isStale(err)) {
        return;
      }
      if (!keepRequestID(err)) {
        setRequestID(bridge.requestID());
      }
      setNote(err.message);
    } finally {
      setSending(false);
    }
  };

  return (
    <Sheet title="Cancel queued input?" class="queue-sheet" onClose={close}>
      <p>
        Queued in <strong>{sheet.title}</strong> when this opened. Only inputs that are still pending are cancelled.
      </p>
      <ul class="queue-items">
        {sheet.items.map((item) => (
          <li key={item.work_id} class="queue-item" data-id={item.work_id}>
            <label>
              <input type="checkbox" checked={chosen.has(item.work_id)} disabled={!!outcomes || sending} onChange={() => toggle(item.work_id)} />{" "}
              <span class="mono">{item.work_id}</span> <span class="muted">· {item.mode === "steer" ? "steer" : "next turn"} · {relative(item.created_at)}</span>
            </label>
            <div class="queue-preview">
              {item.preview.text}
              {item.preview.truncated ? "…" : ""}
            </div>
            {outcomes && chosen.has(item.work_id) && (
              <div class={`queue-outcome outcome-${outcomes[item.work_id] ?? "unknown"}`}>{outcomeLabels[outcomes[item.work_id]] ?? "No outcome reported"}</div>
            )}
          </li>
        ))}
      </ul>
      {note && (
        <p class="error" role="alert">
          {note}
        </p>
      )}
      {block && <p class="muted">{block}</p>}
      <div class="sheet-actions">
        {outcomes ? (
          <Button variant="primary" onClick={close}>
            Done
          </Button>
        ) : (
          <>
            <Button variant="danger" disabled={sending || chosen.size === 0 || !!block} onClick={() => void confirm()}>
              Cancel queued
            </Button>
            <Button onClick={close}>Keep</Button>
          </>
        )}
      </div>
    </Sheet>
  );
}
