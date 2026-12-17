// Resident shows the last accepted input; other chats estimate the next
// request. Both use the model input limit. Click opens the
// Context popover; "Details" opens the side panel. It refetches like the
// Context panel and keeps the last value on a failed fetch.

import { useEffect, useRef, useState } from "preact/hooks";
import { stepAccepted, useRefreshOn, useResource } from "../agent/resource";
import * as cap from "../bridge/capabilities";
import type { Conversation } from "../bridge/types";
import { estimateCaption } from "../inspector/context";
import { openPanel } from "../panel/state";
import { pendingSelection } from "../picker/state";
import type { ProfileStore } from "../state/profile";
import { Button, formatPercent, formatTokens, Meter, Popover, Ring, Tooltip } from "../ui";

export function ContextGauge({ store, conversation }: { store: ProfileStore; conversation: Conversation }) {
  const [res, refresh] = useResource(`${store.generation}/${store.profileId}/${conversation.id}`, () => cap.Context(store.profileId, conversation.id));
  useRefreshOn(store, conversation.id, ["run.finished", "memory.committed"], ["context", "model"], refresh, conversation?.resident ? stepAccepted : undefined);
  const pending = pendingSelection(store, conversation.id).value;
  const pendingKey = pending ? `${pending.provider}/${pending.model}/${pending.thinking ?? ""}` : "";
  const seenPending = useRef(pendingKey);
  useEffect(() => {
    if (pendingKey !== seenPending.current) {
      seenPending.current = pendingKey;
      refresh();
    }
  }, [pendingKey]);
  const [open, setOpen] = useState(false);
  const button = useRef<HTMLButtonElement>(null);

  const empty = conversation.resident && res.data?.budget.input_limit === 0;
  const budget = empty ? undefined : res.data?.budget;
  // A provider-managed context has no enforced input limit: its use is measured against the model window.
  const managed = budget?.unbounded === true;
  const base = budget ? (managed ? budget.context_tokens : budget.input_limit) : 0;
  const share = budget && base > 0 ? (100 * budget.estimated_input_tokens) / base : null;
  const label = share === null ? "—" : formatPercent(share);
  const figure = budget ? `${formatTokens(budget.estimated_input_tokens)} of ${formatTokens(base)} ${managed ? "window" : "input"}` : "";
  const tip = empty ? "No accepted step yet" : budget ? (managed ? `${figure} · provider-managed context` : figure) : res.error ? `Refresh failed: ${res.error}` : "Context: measuring…";
  return (
    <>
      <Tooltip text={tip}>
        <button
          ref={button}
          type="button"
          class={`chip opt-n context-gauge${res.error ? " error" : ""}`}
          aria-label={`Context ${label}`}
          aria-haspopup="dialog"
          aria-expanded={open}
          onClick={() => setOpen(!open)}
        >
          <Ring percent={share ?? 0} />
          <span class="gauge-n num">{label}</span>
        </button>
      </Tooltip>
      {open && (
        <Popover label="Context" class="context-pop" anchor={button.current} side="top" align="start" onClose={() => setOpen(false)}>
          <p class="context-big num">{budget ? `${figure} · ${label}` : empty ? "No accepted step yet" : "Context unknown"}</p>
          {share !== null && <Meter value={share / 100} tone={!managed && share >= 70 ? "warn" : "accent"} lg label="Context used" />}
          {managed && <p class="context-basis">The provider keeps and compacts this context itself; Stead does not compact it.</p>}
          {budget && <p class="context-basis">{estimateCaption(budget)}</p>}
          {res.error && <p class="context-basis error">Refresh failed: {res.error}</p>}
          {pending && <p class="context-basis">The selected model applies from the next run.</p>}
          <div class="context-acts">
            <Button
              size="sm"
              onClick={() => {
                setOpen(false);
                openPanel({ kind: "context", conversationId: conversation.id });
              }}
            >
              Details
            </Button>
          </div>
        </Popover>
      )}
    </>
  );
}
