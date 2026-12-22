// The card of a due reminder in the feed. It stays until it is kicked off, done
// or snoozed; every answer names the showing on the card, so an answer given
// elsewhere first wins and this one only refreshes the list.
import { useLayoutEffect, useRef, useState } from "preact/hooks";
import type { Conversation, Reminder } from "../bridge/types";
import * as bridge from "../bridge/wails";
import { refreshList } from "../shell/data";
import { announce, mutationBlock, running } from "../shell/state";
import type { ProfileStore } from "../state/profile";
import { reading, readingKey } from "../transcript/reading";
import { Button } from "../ui/Button";
import { Icon } from "../ui/icons";
import { Menu, Popover } from "../ui/Popover";
import "../ui/reminders.css";
import { cardKey, hiddenReminders, revealNext, watchCard } from "./feed";
import { inOneHour, localInput, parseInput, tomorrowMorning, when } from "./when";

export function ReminderCard({ store, conversation, reminder }: { store: ProfileStore; conversation: Conversation; reminder: Reminder }) {
  const [open, setOpen] = useState<"menu" | "custom" | null>(null);
  const [custom, setCustom] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const snooze = useRef<HTMLSpanElement>(null);
  const card = useRef<HTMLElement>(null);
  const block = mutationBlock.value;
  const off = conversation.resident && conversation.resident.mode !== "on" ? "The Resident is off." : "";
  const key = cardKey(reminder);
  useLayoutEffect(() => watchCard(key, card.current!), [key]);

  const answer = async (send: () => Promise<unknown>, said: string) => {
    setOpen(null);
    setBusy(true);
    setError("");
    try {
      await send();
      announce(said);
    } catch (err) {
      if (bridge.isStale(err)) return;
      const text = (err as { message?: string })?.message || "Could not update the reminder";
      setError(text);
      announce(text);
    } finally {
      // Also after an error: the reminder may have been answered elsewhere.
      await refreshList(store);
      setBusy(false);
    }
  };
  const kickOff = () => {
    // The mode Send has now: a running run is steered, except a Slack conversation's.
    const active = conversation.active || (running.value[store.profileId] ?? []).includes(conversation.id);
    const mode = active && conversation.origin !== "slack" ? "steer" : "follow_up";
    return answer(async () => {
      await bridge.ReminderKickOff(store.profileId, bridge.requestID(), conversation.id, reminder.id, reminder.revision, mode, conversation.resident?.epoch ?? 0);
      // As after Send: the newest rows, out of any quoted original.
      const page = reading(readingKey(store.profileId, conversation.id));
      (page.view.latest ?? (() => page.follow()))();
    }, "Reminder kicked off");
  };
  const done = () => answer(() => bridge.ReminderDone(store.profileId, bridge.requestID(), conversation.id, reminder.id, reminder.revision), "Reminder done");
  const until = (at: Date) =>
    answer(() => bridge.ReminderSnooze(store.profileId, bridge.requestID(), conversation.id, reminder.id, reminder.revision, at.toISOString()), `Reminder snoozed until ${when(at)}`);
  const picked = parseInput(custom);

  return (
    <section ref={card} class="reminder" aria-label="Reminder" data-reminder={key}>
      <Icon name="clock" size={16} />
      <div class="reminder-text">
        <p>{reminder.text}</p>
        <small>Reminder · {when(new Date(reminder.due_at))}</small>
        <div class="reminder-actions">
          <Button size="sm" class="reminder-main" disabled={busy || !!block || !!off} tip={block || off || undefined} onClick={() => void kickOff()}>
            Kick off
          </Button>
          <Button size="sm" variant="ghost" disabled={busy || !!block} tip={block || undefined} onClick={() => void done()}>
            Mark as done
          </Button>
          <span ref={snooze}>
            <Button size="sm" variant="ghost" disabled={busy || !!block} tip={block || undefined} aria-haspopup="menu" aria-expanded={open === "menu"} onClick={() => setOpen(open ? null : "menu")}>
              Snooze
              <Icon name="chevronDown" size={12} />
            </Button>
          </span>
        </div>
        {error && <p class="reminder-error">{error}</p>}
      </div>
      {open === "menu" && (
        <Menu
          label="Snooze"
          anchor={snooze.current}
          side="top"
          align="start"
          onClose={() => setOpen(null)}
          items={[
            { id: "hour", label: "1 hour", hint: when(inOneHour()).replace("Today ", ""), onSelect: () => void until(inOneHour()) },
            { id: "morning", label: "Tomorrow morning", hint: when(tomorrowMorning()).replace("Tomorrow ", ""), onSelect: () => void until(tomorrowMorning()) },
            { id: "custom", label: "Custom time…", onSelect: () => (setCustom(localInput(tomorrowMorning())), setOpen("custom")) },
          ]}
        />
      )}
      {open === "custom" && (
        <Popover label="Snooze until" anchor={snooze.current} side="top" align="start" class="reminder-custom" onClose={() => setOpen(null)}>
          <form
            onSubmit={(e) => {
              e.preventDefault();
              if (picked) void until(picked);
            }}
          >
            <label class="field">
              <span>Snooze until</span>
              <input type="datetime-local" value={custom} min={localInput(new Date())} required onInput={(e) => setCustom(e.currentTarget.value)} />
            </label>
            <Button type="submit" size="sm" variant="primary" disabled={!picked} tip={picked ? undefined : "Choose a time that exists and is still ahead"}>
              Snooze
            </Button>
          </form>
        </Popover>
      )}
    </section>
  );
}

/** HiddenReminders is the small button by the composer while due cards are off screen; it goes through them, oldest first. */
export function HiddenReminders({ store, conversation }: { store: ProfileStore; conversation: Conversation }) {
  const hidden = hiddenReminders(store.profileId, conversation);
  if (!hidden.length) {
    return null;
  }
  return (
    <button type="button" class="reminders-pill" data-probe="reminders-pill" onClick={() => void revealNext(store.profileId, conversation)}>
      <Icon name="clock" size={12} />
      {hidden.length === 1 ? "1 reminder" : `${hidden.length} reminders`}
    </button>
  );
}
