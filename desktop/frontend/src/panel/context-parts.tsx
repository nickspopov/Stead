// View pieces of the Context and Conversation details panels: the window bar,
// the compaction block, the diagnostics disclosure and small action rows.
import type { ComponentChildren } from "preact";
import { useEffect, useState } from "preact/hooks";
import { openAgent } from "../agent";
import { compactionView, requestCompaction, requestedFor, resultNote } from "../agent/compaction";
import type { ContextState } from "../bridge/capabilities";
import type { Conversation } from "../bridge/types";
import { openResidentSettings } from "../resident/open";
import { reveal } from "../palette/palette";
import { info, shownConversation } from "../shell/data";
import { announce, mutationBlock, phone, section } from "../shell/state";
import { reading, readingKey } from "../transcript/reading";
import { closePanel } from "./state";
import { fullDate, hhmm, sameLocalDay } from "../shell/time";
import { activeStore, type ProfileStore } from "../state/profile";
import { Button } from "../ui/Button";
import { formatTokens } from "../ui/format";
import { Icon, type IconName } from "../ui/icons";
import { Pill } from "../ui/labels";
import { Tooltip } from "../ui/Tooltip";
import type { BudgetFacts } from "./context-facts";

export const capable = (name: string) => (info.value?.capabilities ?? []).includes(name);

/** when is a local time today, else a date. */
export const when = (iso: string | undefined) => (!iso ? "" : sameLocalDay(iso) ? hhmm(Date.parse(iso)) : fullDate(iso));

export const copyText = (text: string, what: string) => void navigator.clipboard?.writeText(text).then(() => announce(`${what} copied`));

/** useNow ticks every second while on, for live durations. */
export function useNow(on: boolean): number {
  const [now, setNow] = useState(Date.now());
  useEffect(() => {
    if (!on) {
      return;
    }
    const t = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(t);
  }, [on]);
  return now;
}

/** WindowBar draws the whole model window: what is in context, the free input, the reply reserve and the safety margin. */
export function WindowBar({ f }: { f: BudgetFacts }) {
  const part = (n: number) => `${Math.max(0, Math.min(100, (n / Math.max(1, f.window)) * 100))}%`;
  if (f.managed) {
    const inWindow = Math.min(f.used, f.window);
    return (
      <div class="cx-bar" role="img" aria-label={`${formatTokens(f.used)} ${f.unit} in context of a ${formatTokens(f.window)} window; the provider manages the context`}>
        <i class="cx-used" style={{ width: part(inWindow) }} />
        <i class="cx-free cx-end" style={{ width: part(f.window - inWindow) }} />
      </div>
    );
  }
  const used = Math.min(f.used, f.limit);
  const label = `${formatTokens(f.used)} ${f.unit} in context, ${formatTokens(Math.max(0, f.limit - f.used))} free, ${formatTokens(f.reserve)} reserved for the reply, ${formatTokens(f.safety)} safety margin, of a ${formatTokens(f.window)} window`;
  return (
    <div class="cx-bar" role="img" aria-label={label}>
      <i class={`cx-used ${f.state}`} style={{ width: part(used) }} />
      <i class="cx-free" style={{ width: part(f.limit - used) }} />
      <i class="cx-reserve" style={{ width: part(f.reserve) }} />
      <i class="cx-safety cx-end" style={{ width: part(f.safety) }} />
    </div>
  );
}

/** Legend rows: a swatch, a label with an explanation, the amount. */
export function Legend({ items }: { items: { swatch: string; label: string; tip: string; value: string }[] }) {
  return (
    <ul class="cx-legend">
      {items.map((it) => (
        <li key={it.label}>
          <i class={`cx-sw ${it.swatch}`} aria-hidden="true" />
          <Tooltip text={it.tip}>
            <span class="cx-l" tabIndex={0}>
              {it.label}
            </span>
          </Tooltip>
          <span class="cx-v num">{it.value}</span>
        </li>
      ))}
    </ul>
  );
}

/**
 * showBoundary shows where the summary ends: the transcript's compaction
 * marker, through the conversation's own Reading so the jump holds. It acts
 * only while this conversation of this profile is on screen and stops when
 * that changes; on a phone the panel sheet closes first, since it covers the
 * transcript. When the part is not loaded, Reading's jump loads the page
 * around the boundary message first. A later Show supersedes a waiting one.
 */
let waiting = 0;
export function showBoundary(store: ProfileStore, conversationId: string, through: number): void {
  cancelAnimationFrame(waiting);
  const here = () => activeStore.value === store && section.value === "conversations" && shownConversation(store)?.id === conversationId;
  if (!here()) {
    announce("Open this conversation to see where its summary ends.");
    return;
  }
  const page = reading(readingKey(store.profileId, conversationId));
  const marker = () => document.querySelector<HTMLElement>(`.compaction-marker[data-through="${through}"]`);
  if (phone.value) {
    closePanel();
  }
  const found = marker();
  if (found) {
    page.reveal(found);
    return;
  }
  reveal(through, conversationId);
  let frames = 120;
  const wait = () => {
    if (!here()) {
      return;
    }
    const el = marker();
    if (el) {
      page.reveal(el);
    } else if (--frames > 0) {
      waiting = requestAnimationFrame(wait);
    } else {
      announce("The summary boundary is not shown in the loaded transcript.");
    }
  };
  waiting = requestAnimationFrame(wait);
}

/** Action is a row that opens or does something, with a trailing hint. */
export function Action({ icon, label, hint, onClick, disabled, tip }: { icon: IconName; label: string; hint?: ComponentChildren; onClick: () => void; disabled?: boolean; tip?: string }) {
  const button = (
    <button type="button" class="pact" onClick={onClick} disabled={disabled}>
      <Icon name={icon} size={14} />
      <span class="pact-l">{label}</span>
      {hint !== undefined && <span class="pact-h">{typeof hint === "string" ? <span class="pact-ht">{hint}</span> : hint}</span>}
      <Icon name="chevronRight" size={14} class="pact-c" />
    </button>
  );
  return tip ? (
    <Tooltip text={tip} reach={disabled}>
      {button}
    </Tooltip>
  ) : (
    button
  );
}

/** Fact is one line of "what the model sees": an icon, a title, a plain sentence, an optional action. */
export function Fact({ icon, name, children, action }: { icon: IconName; name: string; children: ComponentChildren; action?: ComponentChildren }) {
  return (
    <div class="pfact">
      <Icon name={icon} size={14} class="pfact-i" />
      <div class="pfact-b">
        <b>{name}</b>
        <span>{children}</span>
      </div>
      {action}
    </div>
  );
}

/** Disclosure hides debugging detail until asked for. */
export function Disclosure({ label, children }: { label: string; children: ComponentChildren }) {
  const [open, setOpen] = useState(false);
  return (
    <section class="sec pdiag">
      <button type="button" class="pdisc" aria-expanded={open} onClick={() => setOpen(!open)}>
        <Icon name={open ? "chevronDown" : "chevronRight"} size={14} />
        {label}
      </button>
      {open && <div class="pdiag-b">{children}</div>}
    </section>
  );
}

/**
 * CompactionBlock is the last compaction and Compact now (spec §3.4). The
 * status follows the context route, never the receipt alone. The Resident's
 * context is folded with its steps and has no compaction on request.
 */
export function CompactionBlock({ store, conversation, state, managed }: { store: ProfileStore; conversation: Conversation; state: ContextState | null; managed: boolean }) {
  const req = requestedFor(store, conversation.id).value;
  const [note, setNote] = useState("");
  const [busy, setBusy] = useState(false);
  if (conversation.resident) {
    return (
      <section class="sec">
        <div class="sec-h">
          <b>Folding</b>
        </div>
        <p class="pnote">The Resident folds older history into summaries as it works; there is no compaction on request.</p>
        <div class="pacts">
          <Action icon="sliders" label="Resident settings" hint="fold budget" onClick={openResidentSettings} />
        </div>
      </section>
    );
  }
  if (managed) {
    return (
      <section class="sec">
        <div class="sec-h">
          <b>Compaction</b>
        </div>
        <p class="pnote">Provider-managed context: the provider keeps and compacts it, so Stead does not, and Compact now does not apply.</p>
      </section>
    );
  }
  const view = compactionView(state, req);
  let status: ComponentChildren;
  if (view.kind === "pending") {
    status = (
      <>
        <Pill tone="run" spinner>
          <span class="compaction-pending">Compacting…</span>
        </Pill>
        <span class="t1">{conversation.active ? "Applies when the active run ends." : "Summarizing older history."}</span>
      </>
    );
  } else if (view.kind === "attempt") {
    const a = view.state.last_attempt!;
    const at = when(a.completed_at ?? a.finished_at);
    const tries = a.attempts > 1 ? `, after ${a.attempts} attempts` : "";
    status =
      a.status === "failed" ? (
        <span class="t1 err compaction-attempt">{`Last attempt failed${at ? ` at ${at}` : ""}${tries}: ${a.error || "no detail"}`}</span>
      ) : (
        <span class="t1 compaction-attempt">{`Last summary ${a.status}${at ? ` at ${at}` : ""}${a.through > 0 ? `, through message ${a.through}` : ""}${tries}`}</span>
      );
  } else if (view.kind === "failed") {
    status = <span class="t1 err compaction-failed">The request failed before a summary attempt; see the daemon log.</span>;
  } else {
    status = <span class="t1 compaction-none">{state ? "Not compacted yet: the model sees the full history." : ""}</span>;
  }
  const blocked = mutationBlock.value || (!conversation.writable ? "This conversation is read-only here." : "");

  async function submit() {
    setBusy(true);
    setNote("");
    const result = await requestCompaction(store, conversation.id, "");
    setBusy(false);
    setNote("ok" in result ? "" : resultNote(result));
  }

  return (
    <section class="sec">
      <div class="sec-h">
        <b>Compaction</b>
      </div>
      <div class="pline">{status}</div>
      <p class="pnote">Compact now replaces older history with a summary at once, or when the active run ends. The full history stays in the database.</p>
      <div class="pbtns">
        {capable("context.compact") ? (
          <Button size="sm" disabled={busy || view.kind === "pending" || !!blocked} tip={blocked || undefined} onClick={() => void submit()}>
            Compact now
          </Button>
        ) : (
          <span class="t1">This daemon does not accept compaction requests.</span>
        )}
        <Button size="sm" variant="ghost" onClick={() => openAgent("diagnostics", "context")}>
          Context policy
        </Button>
      </div>
      {note && (
        <p class="pnote" role="status">
          {note}
        </p>
      )}
    </section>
  );
}
