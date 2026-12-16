// The stop sheet (spec §3.6, port of the former dist/stop.js flow). It is
// frozen to the run and request id seen when it opened; a confirmation is
// never reused against a newer run. Slack runs cannot be fenced by run id on
// the server, so they send an empty expected run id; the sheet's own check
// still refuses a changed run.

import { signal } from "@preact/signals";
import { useState } from "preact/hooks";
import type { ApiError, Conversation, Receipt } from "../bridge/types";
import * as bridge from "../bridge/wails";
import { keepRequestID, settle } from "../composer/receipts";
import { conversationTitle } from "../shell/data";
import { announce, mutationBlock } from "../shell/state";
import { profileStore } from "../state/profile";
import { Button } from "../ui/Button";
import { Sheet } from "../ui/Sheet";
import { check, open, type StopTarget } from "./target";

export interface StopSheetState extends StopTarget {
  profileId: string;
  conversationId: string;
}

export const stopSheet = signal<StopSheetState | null>(null);

export const staleStop = "The run changed; review and try again.";

const scopeLabels: Record<string, string> = {
  active_run: "the current run",
  queued_work: "queued input",
  goal: "the goal (paused)",
  non_persistent_shells: "non-persistent shells",
};

function conversationOf(profileId: string, conversationId: string): Conversation | undefined {
  return profileStore(profileId).conversations.value.find((c) => c.id === conversationId);
}

/** openStop freezes the sheet to the conversation's running run; false when nothing runs. */
export function openStop(profileId: string, conversationId: string): boolean {
  const conversation = conversationOf(profileId, conversationId);
  const target = open(conversation?.last_run, bridge.requestID);
  if (!target) {
    announce("Nothing is running in this conversation.");
    return false;
  }
  stopSheet.value = { ...target, profileId, conversationId };
  return true;
}

export function StopSheet({ sheet }: { sheet: StopSheetState }) {
  const [sending, setSending] = useState(false);
  const [note, setNote] = useState("");
  const [refused, setRefused] = useState(false);
  const [requestID, setRequestID] = useState(sheet.requestID);
  const conversation = conversationOf(sheet.profileId, sheet.conversationId);
  const state = check(sheet, conversation?.last_run);
  const block = mutationBlock.value;
  const disabled = state !== "ok" || refused || sending || !!block;
  const close = () => (stopSheet.value = null);

  const confirm = async () => {
    if (check(sheet, conversation?.last_run) !== "ok") {
      return;
    }
    setSending(true);
    const expected = conversation?.origin === "slack" ? "" : sheet.runID;
    try {
      const receipt: Receipt = await settle(() => bridge.Stop(sheet.profileId, requestID, sheet.conversationId, expected));
      if (receipt.status === "pending") {
        setNote("Outcome unknown: click Stop again. A retry will not stop a different run.");
        setSending(false);
        return;
      }
      close();
      const stopped = (receipt.scope ?? []).map((s) => scopeLabels[s] ?? s).join(", ");
      announce(`Stopped: ${stopped || "nothing"}${receipt.detail ? ` (${receipt.detail})` : ""}`);
    } catch (e) {
      const err = e as ApiError;
      setSending(false);
      if (bridge.isStale(err)) {
        return;
      }
      if (err.code === "stale_target") {
        setRefused(true);
        setNote(staleStop);
        return;
      }
      if (!keepRequestID(err)) {
        setRequestID(bridge.requestID());
      }
      setNote(err.message);
    }
  };

  return (
    <Sheet title="Stop this conversation?" class="stop-sheet" onClose={close}>
      <p>
        Stops <strong>{conversation ? conversationTitle(conversation, sheet.profileId) : sheet.conversationId}</strong>, run <span class="mono">{sheet.runID}</span>:
      </p>
      <ul class="stop-scope">
        <li>the current run</li>
        <li>queued input</li>
        <li>the goal (paused)</li>
        <li>non-persistent shells of this conversation</li>
      </ul>
      <p class="muted">Not affected: subagents, schedules and persistent shells. Effects may already have occurred.</p>
      {(state !== "ok" || refused) && (
        <p class="error stop-note" role="alert">
          {staleStop}
        </p>
      )}
      {note && note !== staleStop && (
        <p class="error stop-note" role="alert">
          {note}
        </p>
      )}
      {block && <p class="muted">{block}</p>}
      <div class="sheet-actions">
        <Button variant="danger" disabled={disabled} onClick={() => void confirm()}>
          Stop
        </Button>
        <Button onClick={close}>Cancel</Button>
      </div>
    </Sheet>
  );
}
