// The goal of a conversation, on top of its composer: a line while there is one,
// and a card with the whole text and the actions. A reached goal stays until the
// owner closes it.

import { useEffect, useRef, useState } from "preact/hooks";
import type { Conversation, Goal } from "../bridge/types";
import { notice } from "../shell/notice";
import { announce, mutationBlock } from "../shell/state";
import { hhmm } from "../shell/time";
import type { ProfileStore } from "../state/profile";
import { refreshList } from "../shell/data";
import { Button, IconButton } from "../ui/Button";
import { formatTokens } from "../ui/format";
import { Icon } from "../ui/icons";
import { Popover } from "../ui/Popover";
import { actOnGoal, editGoal, editKey, goalCard, goalEdits, goalUnread, maxGoalChars, measures, reasons, resumable, setGoalEdit, type GoalAct } from "./state";
import "../ui/goal.css";

const titles = { active: "", paused: "Goal paused", idle: "Goal waiting", reached: "Goal reached" };

/** useNow ticks while time runs on. */
function useNow(goal: Goal): number {
  const [now, setNow] = useState(Date.now());
  const runs = goal.state === "active" || goal.state === "idle";
  useEffect(() => {
    setNow(Date.now());
    if (!runs) return;
    const t = setInterval(() => setNow(Date.now()), 10_000);
    return () => clearInterval(t);
  }, [runs, goal.as_of]);
  return now;
}

export function GoalLine({ store, conversation }: { store: ProfileStore; conversation: Conversation }) {
  const goal = conversation.goal;
  const key = editKey(store, conversation.id);
  const edit = goalEdits.value[key];
  const unknown = conversation.goal_unavailable && !goal;
  return (
    <>
      {edit && edit.from.id !== goal?.id && (
        <div class="goal paused lost" role="status" data-probe="goal-lost-edit">
          <p class="goal-main">
            <Icon name="flag" size={14} />
            <b>{unknown ? "The goal you edited cannot be read now" : "The goal you edited is gone"}</b>
            <span class="goal-text">{edit.text}</span>
          </p>
          <Button size="sm" variant="ghost" class="goal-resume" onClick={() => void navigator.clipboard?.writeText(edit.text).then(() => announce("Text copied"))}>Copy text</Button>
          <IconButton icon="x" dense label="Discard the text" onClick={() => setGoalEdit(key, null)} />
        </div>
      )}
      {unknown && (
        <div class="goal paused" role="status" data-probe="goal-unavailable">
          <p class="goal-main">
            <Icon name="flag" size={14} />
            <b>Goal unavailable</b>
            <span class="goal-text">Cannot be read now. See the log.</span>
          </p>
        </div>
      )}
      {goal && <Line key={goal.id} store={store} conversation={conversation} goal={goal} />}
    </>
  );
}

function Line({ store, conversation, goal }: { store: ProfileStore; conversation: Conversation; goal: Goal }) {
  const line = useRef<HTMLDivElement>(null);
  const [busy, setBusy] = useState(false);
  const unavailable = conversation.goal_unavailable;
  const clock = useNow(goal);
  const now = unavailable ? Date.parse(goal.as_of) : clock;
  const block = mutationBlock.value;
  const at = goalCard.value;
  const open = at?.profileId === store.profileId && at.conversationId === conversation.id;
  const close = () => (goalCard.value = null);
  useEffect(() => () => {
    if (goalCard.peek()?.conversationId === conversation.id) goalCard.value = null;
  }, []);
  const act = async (what: GoalAct) => {
    setBusy(true);
    const error = await actOnGoal(store, conversation.id, goal, what);
    setBusy(false);
    if (error) notice.value = { text: `Goal: ${error}` };
  };
  const title = unavailable ? "Goal unavailable" : titles[goal.state];
  const icon = goal.state === "reached" ? "check" : "flag";
  return (
    <div ref={line} class={`goal ${goal.state}`} data-probe="goal-line">
      <button type="button" class="goal-main" aria-haspopup="dialog" aria-expanded={open} aria-label={`${title || "Goal"}: ${goal.text}`}
        onClick={() => (goalCard.value = open ? null : { profileId: store.profileId, conversationId: conversation.id })}>
        <Icon name={icon} size={14} />
        {title && <b>{title}</b>}
        <span class="goal-text">{goal.text}</span>
        <span class="goal-meta num">{unavailable ? "as last read" : goal.reason ? reasons[goal.reason].short : measures(goal, now)}</span>
      </button>
      {!unavailable && goal.state === "active" && <IconButton icon="pause" dense label={block || "Pause the goal"} disabled={busy || !!block} onClick={() => void act("pause")} />}
      {!unavailable && resumable(goal) && (
        <Button size="sm" variant="ghost" class="goal-resume" disabled={busy || !!block} tip={block || undefined} onClick={() => void act("resume")}>
          Resume
        </Button>
      )}
      {!unavailable && goal.state === "reached" && <IconButton icon="x" dense label={block || "Close"} disabled={busy || !!block} onClick={() => void act("close")} />}
      {open && <Card store={store} conversation={conversation} goal={goal} anchor={line.current} now={now} onClose={close} />}
    </div>
  );
}

function setAt(iso: string): string {
  const d = new Date(iso);
  const day = d.toDateString() === new Date().toDateString() ? "" : `${d.toLocaleDateString("en-US", { month: "short", day: "numeric" })} `;
  return `${day}at ${hhmm(d.getTime())}`;
}

function facts(goal: Goal, now: number): string {
  const by = goal.set_by === "owner" ? " by you" : goal.set_by === "agent" ? " by the agent on your word" : "";
  const limit = goal.token_budget ? ` of ${formatTokens(goal.token_budget)}` : "";
  return [
    `Set${by} ${setAt(goal.set_at)}`,
    measures(goal, now),
    `${goal.tokens_partial ? "at least " : ""}${formatTokens(goal.tokens)}${limit} tokens${goal.token_budget ? "" : ", no limit"}`,
  ].filter(Boolean).join(" · ");
}

function explain(goal: Goal, running: boolean): string {
  if (goal.state === "active") return "The agent keeps working until it marks the goal as reached. It pauses when you press Stop.";
  if (goal.state === "reached") return `The agent marked the goal as reached${goal.reached_at ? ` ${setAt(goal.reached_at)}` : ""}.`;
  const why = reasons[goal.reason!].long;
  return running && goal.state === "paused" ? `${why} The turn that is running is finished first.` : why;
}

function Card({ store, conversation, goal, anchor, now, onClose }: { store: ProfileStore; conversation: Conversation; goal: Goal; anchor: HTMLElement | null; now: number; onClose: () => void }) {
  const key = editKey(store, conversation.id);
  /** The goal as it was when the edit began; the edit is made from its text. */
  const kept = goalEdits.value[key];
  const lost = kept && kept.from.id !== goal.id;
  const { from, text } = kept && !lost ? kept : { from: null, text: "" };
  const edit = (from: Goal | null, text = "") => setGoalEdit(key, from && { from, text });
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const area = useRef<HTMLTextAreaElement>(null);
  // A goal that cannot be read now can only be cleared.
  const block = mutationBlock.value || (conversation.goal_unavailable ? goalUnread : "");
  const over = [...text.trim()].length - maxGoalChars;
  // Turns and tokens move during a turn without an event of their own.
  useEffect(() => void refreshList(store), []);
  useEffect(() => {
    if (from) {
      area.current?.focus();
      area.current?.setSelectionRange(text.length, text.length);
    }
  }, [from?.id]);
  const run = async (work: () => Promise<string>, done?: () => void) => {
    setBusy(true);
    setError("");
    const failed = await work();
    setBusy(false);
    setError(failed);
    if (!failed) done?.();
  };
  const act = (what: GoalAct, done?: () => void) => void run(() => actOnGoal(store, conversation.id, goal, what), done);
  const save = () => {
    if (busy || block || !text.trim() || over > 0 || !from) return;
    if (text.trim() === from.text) {
      edit(null);
      return;
    }
    void run(() => editGoal(store, conversation.id, from, text), () => {
      // The card may have been opened again and the text changed since.
      if (goalEdits.value[key] === kept) edit(null);
    });
  };
  const off = busy || !!block;
  return (
    <Popover label="Goal" class="goal-card" anchor={anchor} side="top" align="start" onClose={onClose}>
      {from ? (
        <>
          <textarea ref={area} class="goal-edit" aria-label="Goal" rows={3} value={text} readOnly={busy} onInput={(e) => edit(from, e.currentTarget.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter" && (e.metaKey || e.ctrlKey)) {
                e.preventDefault();
                save();
              }
            }} />
          {from.revision !== goal.revision && <p class="goal-note warn">Changed elsewhere meanwhile. It now reads: {goal.text}</p>}
          <p class="goal-note">{over > 0 ? `${over} characters too long. Keep the details in a file and name it here.` : "Time, turns and tokens go on. The agent sees the new text at its next step."}</p>
        </>
      ) : (
        <>
          <p class="goal-whole">{goal.text}</p>
          <p class="goal-facts num">{facts(goal, now)}</p>
          {!conversation.goal_unavailable && <p class="goal-note">{explain(goal, conversation.active)}</p>}
        </>
      )}
      {conversation.goal_unavailable && <p class="goal-note warn">{goalUnread} This is what was last read.</p>}
      {error && <p class="goal-note err" role="alert">{error}</p>}
      <div class="goal-acts">
        {from ? (
          <>
            <Button disabled={busy} onClick={() => (edit(null), setError(""))}>Cancel</Button>
            {from.revision === goal.revision ? (
              <Button variant="primary" disabled={off || !text.trim() || over > 0} tip={block || undefined} onClick={save}>Save</Button>
            ) : (
              <Button disabled={off} onClick={() => (edit(goal, text), setError(""))}>Edit the current goal</Button>
            )}
          </>
        ) : goal.state === "reached" ? (
          <Button disabled={off} tip={block || undefined} onClick={() => act("close", onClose)}>Close</Button>
        ) : (
          <>
            <Button disabled={off || lost} tip={block || (lost ? "Copy or discard the unsaved text first" : undefined)} onClick={() => (edit(goal, goal.text), setError(""))}>Edit</Button>
            {resumable(goal) && <Button disabled={off} tip={block || undefined} onClick={() => act("resume")}>Resume</Button>}
            {goal.state === "active" && <Button disabled={off} tip={block || undefined} onClick={() => act("pause")}>Pause</Button>}
            <Button disabled={busy || !!mutationBlock.value} tip={mutationBlock.value || (conversation.active ? "The running turn goes on; Stop ends it" : undefined)} onClick={() => act("clear", onClose)}>Clear</Button>
          </>
        )}
      </div>
    </Popover>
  );
}

/** ReplaceGoal asks before a new goal takes the place of the unfinished one; the draft stays until it is answered. */
export function ReplaceGoal({ goal, block, onKeep, onReplace }: { goal: Goal | undefined; block: string; onKeep: () => void; onReplace: () => void }) {
  const keep = useRef<HTMLDivElement>(null);
  useEffect(() => {
    keep.current?.querySelector("button")?.focus();
  }, []);
  return (
    <div ref={keep} class="goal-ask" role="alertdialog" aria-label="Replace the goal?" aria-describedby="goal-ask-text" data-probe="goal-replace"
      onKeyDown={(e) => {
        if (e.key === "Escape") {
          e.preventDefault();
          onKeep();
        }
      }}>
      <p id="goal-ask-text">
        <b>Replace the goal?</b> {goal ? "This conversation already has one:" : "This conversation already has another one."}
      </p>
      {goal && <p class="goal-old" tabIndex={0} aria-label="The goal there is">{goal.text}</p>}
      <div class="goal-acts">
        <Button onClick={onKeep}>Keep the old one</Button>
        <Button variant="primary" disabled={!!block} tip={block || undefined} onClick={onReplace}>Replace</Button>
      </div>
    </div>
  );
}
