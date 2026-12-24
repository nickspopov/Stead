// The composer (spec §5.5): live status line, a native textarea
// that grows to min(40vh, 12 lines) in CSS (ui/composer.css), and the control row. Enter sends or
// steers (with a soft keyboard Return is a newline and Send sends), ⌘Enter inserts a newline, slash commands go to the dispatcher, and
// sent messages show as pending bubbles at the transcript tail (outbox.ts) until their row arrives,
// so delivery state never changes the composer's height.
// The textarea is uncontrolled so live re-renders never touch its value,
// caret or IME composition.

import type { ComponentChildren } from "preact";
import { useEffect, useLayoutEffect, useRef, useState } from "preact/hooks";
import * as bridge from "../bridge/wails";
import type { ApiError, Conversation, InputMode, ModelSelection } from "../bridge/types";
import { compactBlock } from "../conversation/compact";
import { available, register } from "../commands/dispatcher";
import { pickerRequest } from "../commands/registry";
import { NativeTools } from "../picker/native-tools";
import { ModelChips, Picker } from "../picker/picker";
import { change, loadCatalog, pickerQuery } from "../picker/state";
import { mutationBlock, softKeys } from "../shell/state";
import { profiles, profileStore, type ProfileStore } from "../state/profile";
import { reading, readingKey } from "../transcript/reading";
import { chatStore, leaveChatJumps } from "../transcript/resident-chat";
import { Icon, IconButton, Tooltip } from "../ui";
import "../ui/composer.css";
import { ContextGauge } from "./gauge";
import { insertNewline, keyAction, periodShortcut, textAttributes } from "./keys";
import { LiveLine, runActive } from "./live";
import { actions, drop, outboxKey, sentFor, settled, upsert, type Sent } from "./outbox";
import * as receipts from "./receipts";
import { replyRequest, type ReplyTo } from "./reply";
import { filter, goalWord, parse, parseGoal, query, slashCommands, type SlashCommand } from "./slash";
import { GoalLine, ReplaceGoal } from "../goal";
import { actOnGoal, goalCard, goalHint, goalsOff, goalsOn, goalUnread, unfinished } from "../goal/state";
import { refreshList } from "../shell/data";

const FADE_MS = 5000;
const STEER_HELP = "Added to the current run at its next safe boundary if the run can take it; otherwise it runs as the next turn.";
const builtins = new Set(["queue", "help", "cwd"]);

export interface ComposerProps {
  profileId: string;
  conversation: Conversation;
  composer: receipts.Composer;
  capabilities: readonly string[];
  submit?: receipts.SubmitFn;
  lookup?: receipts.LookupFn;
  showHints?: boolean;
  /** Ready attachments exist: whitespace-only text may be sent (spec §3.2). */
  allowEmpty?: boolean;
  /** The row above the controls: attachment thumbnails. */
  attachments?: ComponentChildren;
  /** Control-row items owned by other items: attach, model and thinking chips, context gauge. */
  footer?: ComponentChildren;
  /** Control-row items just before Send. */
  actions?: ComponentChildren;
}

/** Caption is a local command note (paused commands, /cwd), not delivery state; goal marks one that holds only while the goal is as it was. */
type Caption = { tone: "ok" | "error"; text: string; goal?: true } | null;

/** delivered applies a send result to the sent message; checked, the result only tells of an earlier post. */
function delivered(sent: Sent, result: receipts.SendResult, checked: boolean): Sent {
  if ("error" in result) {
    return { ...sent, state: result.keep ? "unknown" : "failed", error: result.error.message };
  }
  if (result.pending) {
    return { ...sent, state: "unknown", error: "not admitted yet" };
  }
  if (result.receipt.status === "rejected") {
    return { ...sent, state: "failed", error: result.receipt.detail || "rejected" };
  }
  return { ...sent, state: "accepted", error: undefined, workID: result.receipt.work_id, past: checked || result.receipt.duplicate };
}

export function Composer(props: ComposerProps) {
  const { profileId, conversation, composer: c, capabilities } = props;
  const id = conversation.id;
  const running = runActive(profileId, conversation);
  const resident = conversation.resident;
  const epoch = resident?.epoch ?? 0;
  // The draft's quote is sent by the Resident and by an ordinary conversation whose daemon links replies.
  const quotes = !!epoch || (!resident && capabilities.includes("input.reply_to"));
  // Local input never steers a Slack conversation's run; it queues as the next turn.
  const steers = running && conversation.origin !== "slack";
  const submit: receipts.SubmitFn =
    props.submit ??
    ((requestID, conversationID, text, mode, attachments, epoch, replyTo, goal) =>
      goal ? bridge.SubmitGoal(profileId, requestID, conversationID, text, mode, [...attachments], epoch, replyTo, goal.replaces ?? "") : epoch ? bridge.SubmitResident(profileId, requestID, conversationID, text, mode, [...attachments], epoch, replyTo) : bridge.Submit(profileId, requestID, conversationID, text, mode, [...attachments], replyTo));
  const lookup: receipts.LookupFn = props.lookup ?? ((requestID) => bridge.Receipt(profileId, requestID));

  const area = useRef<HTMLTextAreaElement>(null);
  const pasted = useRef(false);
  const dismissedQuery = useRef<string | null>(null);
  const fade = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const key = outboxKey(profileId, id);
  const [note, setNote] = useState<Caption>(null);
  const [popover, setPopover] = useState<{ items: SlashCommand[]; index: number } | null>(null);
  const [literal, setLiteral] = useState(false);
  const [setsGoal, setSetsGoal] = useState(false);
  /** A goal is there already: the id of the one that the draft would replace, and how the draft was sent. */
  const [asked, setAsked] = useState<{ goal: string; mode: InputMode } | null>(null);
  const [writing, setWriting] = useState(false);
  const [inFlight, setInFlight] = useState(false);
  const [, setQuoted] = useState(0);
  const reply = receipts.replyFor(c, id);
  const setReply = (r: ReplyTo | null) => {
    receipts.setReply(c, id, r);
    setQuoted((n) => n + 1);
  };
  const request = replyRequest.value;
  useEffect(() => {
    if (!request || request.profileId !== profileId || request.conversationId !== id) {
      return;
    }
    replyRequest.value = null;
    setReply(request.reply);
    area.current?.focus();
  }, [request]);

  const goals = goalsOn(capabilities);
  const visible = () => slashCommands.filter((s) => builtins.has(s.name) || (s.name === "goal" ? goals : available(s.name, capabilities)));
  const recognised = (text: string) => {
    const goal = parseGoal(text);
    if (goal !== null) {
      return { name: "goal", args: goal };
    }
    const parsed = pasted.current ? null : parse(text);
    return parsed && visible().some((s) => s.name === parsed.name) ? parsed : null;
  };

  const show = (next: Caption) => {
    clearTimeout(fade.current);
    setNote(next);
    if (next?.tone === "ok") {
      fade.current = setTimeout(() => setNote(null), FADE_MS);
    }
  };

  const goalNow = `${!!conversation.goal_unavailable} ${conversation.goal?.id ?? ""}`;
  useLayoutEffect(() => {
    setNote((n) => (n?.goal ? null : n));
    if (conversation.goal_unavailable) setAsked(null);
  }, [goalNow]);

  const setText = (text: string) => {
    const el = area.current!;
    el.value = text;
    receipts.setDraft(c, id, text);
    pasted.current = false;
    updateSlash();
  };

  const isGoal = (text: string) => {
    const goal = parseGoal(text);
    return goals && !!goal && !goalWord(goal);
  };
  const updateSlash = () => {
    const text = area.current?.value ?? "";
    const typed = pasted.current ? null : query(text);
    if (typed === null || typed === dismissedQuery.current) {
      setPopover(null);
    } else {
      dismissedQuery.current = null;
      const items = filter(visible(), typed);
      setPopover(items.length ? { items, index: 0 } : null);
    }
    const parsed = pasted.current ? null : parse(text);
    setLiteral(!!parsed && !recognised(text) && typed === null);
    setSetsGoal(isGoal(text));
    setAsked(null);
  };

  // A Resident that is not On shows a read-only line; the textarea comes back when it is On again.
  const closed = !!resident && resident.mode !== "on";
  useLayoutEffect(() => {
    for (const m of receipts.messages(c, id)) {
      if (!sentFor(key).some((s) => s.requestID === m.requestID)) {
        upsert(key, m.state ? { ...m, state: m.state, past: true } : { ...m, state: "unknown", error: "a message from before may not have been admitted" });
      }
    }
  }, []);
  useLayoutEffect(() => {
    const el = area.current;
    if (!el) {
      return;
    }
    for (const [name, value] of Object.entries(textAttributes(softKeys.value))) {
      el.setAttribute(name, value);
    }
    el.value = receipts.draft(c, id);
    setSetsGoal(isGoal(el.value));
  }, [closed]);

  useEffect(() => register({ id: "writing-mode", title: "Toggle writing mode", run: () => setWriting((w) => !w) }), []);
  useEffect(() => () => clearTimeout(fade.current), []);

  // track shows the request as a pending message at once; a message from the textarea (no `sent`) also leaves it.
  const track = (p: Promise<receipts.SendResult> | receipts.NotPosted, sent?: Sent, asked?: "check" | "renew") => {
    if (p === "unsaved" || p === "gone") {
      show({ tone: "error", text: p === "gone" ? receipts.goneText : receipts.unsavedText });
      return;
    }
    if (!p) {
      if (sent) {
        show({ tone: "error", text: receipts.busyText });
      }
      return;
    }
    // What is known of an earlier attempt does not hold for this one.
    const { requestID, text, mode, attachments, epoch, replyTo, goal: setsGoal } = c.inFlight[id]!;
    const base: Sent = { requestID, text, mode, attachments, epoch, replyTo, goal: setsGoal, state: "sending" };
    if (sent && sent.requestID !== base.requestID) {
      drop(key, sent.requestID);
    }
    upsert(key, base);
    if (!sent) {
      setText("");
      setReply(null);
    }
    setInFlight(true);
    void p.then((result) => {
      setInFlight(false);
      // Merge into the current state: reconciliation may have advanced it, or confirmed the message already.
      const current = sentFor(key).find((s) => s.requestID === base.requestID);
      const goal = "error" in result && result.error.details?.reason === "goal_active" ? result.error.details.goal_id : "";
      const refused = "error" in result ? !result.keep && result.error.message : result.receipt.status === "rejected" && (result.receipt.detail || "rejected");
      const record = receipts.messages(c, id).find((m) => m.requestID === base.requestID);
      if (current && refused && (!record || record.state === "accepted")) {
        // Another tab has dealt with it meanwhile, so this refusal is not the last word.
        upsert(key, record ? { ...current, state: "accepted", workID: record.workID } : { ...current, state: "unknown", error: "another window has dealt with it" });
        return;
      }
      if (current && base.goal && refused && asked !== "renew" && record?.state === "failed" && !base.attachments.length && receipts.vacant(c, id)) {
        // Nothing was sent, and a draft holds all of it (files would not survive a reload there): the goal is the saved draft again, also when the page has left the conversation or come back to it since.
        drop(key, base.requestID);
        receipts.takeBack(c, id, base.requestID, receipts.typedText(base), base.replyTo);
        actions.get(key)?.refused(base, goal, refused);
        return;
      }
      // Work that already finished (a duplicate request) has its row in history or never will.
      if (current && "receipt" in result && !result.pending && settled(result.receipt.work_status)) {
        drop(key, base.requestID);
      } else if (current) {
        upsert(key, delivered(current, result, !!asked));
      }
    });
  };

  actions.set(key, {
    refused: (s, goal, error) => {
      if (!area.current) {
        return; // a Resident that is Off has no field; the draft waits
      }
      setText(receipts.draft(c, id));
      setQuoted((n) => n + 1);
      if (goal && conversation.goal_unavailable) {
        unread();
      } else if (goal) {
        setAsked({ goal, mode: s.mode });
        void refreshList(profileStore(profileId));
      } else {
        show({ tone: "error", text: `The goal was not set: ${error}` });
      }
    },
    check: (s) => track(receipts.check(c, id, s, lookup), s, "check"),
    retry: (s) => {
      if (paused()) {
        return;
      }
      if (s.goal && s.state === "failed" && conversation.goal_unavailable) {
        unread(); // a refused goal is a new one; one without a known outcome repeats its request
        return;
      }
      follow();
      const failed = () => receipts.messages(c, id).find((m) => m.requestID === s.requestID && m.state === "failed");
      if (s.state !== "failed" || (failed()?.epoch ?? epoch) >= epoch) {
        track(receipts.retry(c, id, s.requestID, submit), s);
        return;
      }
      // Refused in an earlier Resident epoch: a new request in this one, once the host says that the old one was not admitted there after all.
      const asked = receipts.check(c, id, s, lookup);
      track(asked, s, "renew");
      void asked?.then((result) => {
        if (failed() && !paused() && ("error" in result ? result.error.code === "not_found" : result.receipt.status === "rejected")) {
          track(receipts.retry(c, id, s.requestID, submit, epoch), s);
        }
      });
    },
    dismiss: (s) => {
      receipts.dismiss(c, id, s.requestID);
      drop(key, s.requestID);
    },
    edit: (s) => {
      const el = area.current;
      if (!el) {
        return; // a Resident that is Off has no field; the message stays
      }
      if (receipts.messages(c, id).some((m) => m.requestID === s.requestID && m.state === "accepted")) {
        show({ tone: "error", text: "This message was sent from another window." });
        return;
      }
      const quoted = quotes ? receipts.replyFor(c, id) : undefined;
      // A draft is merged with the failed message only when both reply to the same message (or neither does).
      if ((el.value || quoted || c.attachments(id).length > 0) && quoted?.key !== s.replyTo?.key) {
        show({ tone: "error", text: "The draft replies to another message; send or clear it first." });
        return;
      }
      // Together the two would be one goal, or no goal.
      if (el.value.trim() && (s.goal || parseGoal(el.value) !== null)) {
        show({ tone: "error", text: "A goal is a message of its own; send or clear the draft first." });
        return;
      }
      drop(key, s.requestID);
      receipts.takeBack(c, id, s.requestID, el.value.trim() ? `${el.value}\n${s.text}` : receipts.typedText(s), s.replyTo ?? receipts.replyFor(c, id));
      setText(receipts.draft(c, id));
      setQuoted((n) => n + 1);
      el.focus();
    },
    confirmed: (s) => receipts.dismiss(c, id, s.requestID),
    verify: (s) => {
      // s is the message as this question left it: any change since, a later question or a new attempt, makes the answer out of date.
      const latest = () => sentFor(key).includes(s);
      void lookup(s.requestID).then(
        (r) => {
          if (settled(r.work_status)) {
            receipts.dismiss(c, id, s.requestID);
            drop(key, s.requestID);
          } else if (s.past && latest()) {
            upsert(key, { ...s, begun: r.work_status === "running" });
          }
        },
        (err: ApiError) => {
          if (err.code === "not_found" && latest()) {
            receipts.forgotten(c, id, s.requestID);
            upsert(key, { ...s, state: "unknown", workID: undefined, error: "the host does not know this message" });
          }
        },
      );
    },
  });
  useEffect(() => () => void actions.delete(key), [key]);

  // Every submission returns the page to the bottom and FOLLOWING (spec §5.4 decision 5), in a Resident's main Chat window.
  const follow = () => {
    if (resident) {
      leaveChatJumps(chatStore(profileId, id));
    }
    reading(readingKey(profileId, id)).follow();
  };

  // Mutating submissions are refused while commands are paused, before the draft or reading state changes.
  const mutating = new Set(["new", "model", "thinking", "stop", "queue", "cancel-queued", "compact", "rename"]);
  const paused = () => {
    const block = mutationBlock.value;
    if (block) {
      show({ tone: "error", text: block });
    }
    return !!block;
  };

  /** unread refuses what needs to know the goal, and asks for it again. */
  const unread = () => {
    show({ tone: "error", text: goalUnread, goal: true });
    void refreshList(profileStore(profileId));
  };

  /** setGoal sends the draft as the goal; replaces is the unfinished one the owner agreed to give up. */
  const setGoal = (text: string, mode: InputMode, replaces?: string) => {
    if (conversation.goal_unavailable) {
      unread();
      return;
    }
    const old = unfinished(conversation);
    if (old && !replaces) {
      setAsked({ goal: old.id, mode });
      return;
    }
    follow();
    track(receipts.send(c, id, mode, submit, text, false, epoch, quotes, replaces ? { replaces } : {}));
  };

  const goalCommand = async (args: string, mode: InputMode) => {
    const goal = conversation.goal;
    const word = goalWord(args);
    if (!goals) {
      show({ tone: "error", text: goalsOff });
    } else if (args && !word) {
      if (!paused()) setGoal(args, mode);
    } else if (conversation.goal_unavailable && (!goal || (word && (word !== "clear" || goal.state === "reached")))) {
      unread();
    } else if (!goal || (word && goal.state === "reached")) {
      if (!word) setText("/goal ");
      show({ tone: "error", text: word ? `There is no goal to ${word} here.` : "There is no goal here yet. Write what must be true after /goal.", goal: true });
    } else if (!word) {
      setText("");
      goalCard.value = { profileId, conversationId: id };
    } else if (!paused()) {
      setText("");
      const error = await actOnGoal(profileStore(profileId), id, goal, word);
      show(error ? { tone: "error", text: error } : { tone: "ok", text: { pause: "Goal paused", resume: "Goal resumed", clear: "Goal cleared" }[word] });
    }
  };

  const runCommand = (name: string, args: string, mode: InputMode = steers ? "steer" : "follow_up") => {
    if (name === "goal") {
      void goalCommand(args, mode);
      return;
    }
    const blocked = name === "compact" && compactBlock(conversation, profileStore(profileId));
    if (blocked) {
      show({ tone: "error", text: blocked });
      return;
    }
    if (mutating.has(name) && paused()) {
      return;
    }
    if (name !== "queue") {
      setText("");
    }
    switch (name) {
      case "help":
        setText("/");
        return;
      case "queue": {
        const goal = parseGoal(args);
        if (goal !== null) {
          setText(`/goal ${goal}`); // the question, if there is one, is about this draft
          void goalCommand(goal, "follow_up");
          return;
        }
        follow();
        track(receipts.send(c, id, "follow_up", submit, args, false, epoch, quotes));
        return;
      }
      case "cwd":
        if (conversation.cwd) {
          void navigator.clipboard?.writeText(conversation.cwd);
          show({ tone: "ok", text: `Working directory: ${conversation.cwd} (copied)` });
        } else {
          show({ tone: "ok", text: "No working directory recorded" });
        }
        return;
    }
    available(name, capabilities)?.run(args, { profileId, conversationId: id });
  };

  const sendMode = (mode: InputMode) => {
    const text = area.current!.value;
    const command = recognised(text);
    if (command) {
      runCommand(command.name, command.args, mode);
      return;
    }
    if (paused()) {
      return;
    }
    follow();
    track(receipts.send(c, id, mode, submit, undefined, props.allowEmpty, epoch, quotes));
  };

  const choose = (item: SlashCommand) => {
    const typed = query(area.current!.value);
    if (typed === item.name) {
      runCommand(item.name, "");
    } else {
      setText(`/${item.name} `);
    }
  };

  const onKeyDown = (e: KeyboardEvent) => {
    const el = area.current!;
    if (popover && !e.isComposing && e.keyCode !== 229) {
      const n = popover.items.length;
      if (e.key === "ArrowDown" || e.key === "ArrowUp") {
        e.preventDefault();
        setPopover({ ...popover, index: (popover.index + (e.key === "ArrowDown" ? 1 : n - 1)) % n });
        return;
      }
      if (e.key === "Escape") {
        e.preventDefault();
        dismissedQuery.current = query(el.value);
        setPopover(null);
        return;
      }
      if (e.key === "Enter" && !e.metaKey && !e.shiftKey && !e.ctrlKey && !e.altKey) {
        e.preventDefault();
        choose(popover.items[popover.index]);
        return;
      }
    }
    if (e.key === "ArrowUp" && !el.value && receipts.lastSent(c, id)) {
      e.preventDefault();
      setText(receipts.lastSent(c, id));
      return;
    }
    const action = keyAction(e, steers, softKeys.value);
    if (!action) {
      return;
    }
    e.preventDefault();
    if ("newline" in action) {
      insertNewline(el);
    } else {
      sendMode(action.send);
    }
  };

  const lastSpace = useRef<{ time: number; caret: number } | null>(null);
  // The macOS double-space period, kept by hand because autocorrect="off" also switches it off in WebKit.
  // A soft keyboard has its own.
  const onBeforeInput = (e: InputEvent) => {
    const previous = lastSpace.current;
    lastSpace.current = null;
    if (softKeys.value || e.inputType !== "insertText" || e.data !== " " || e.isComposing || !e.cancelable) {
      return;
    }
    const el = area.current!;
    const now = performance.now();
    const at = previous?.caret === el.selectionStart ? periodShortcut(el.value, el.selectionStart, el.selectionEnd, now - previous.time) : null;
    if (at === null) {
      lastSpace.current = { time: now, caret: el.selectionStart + 1 };
      return;
    }
    e.preventDefault();
    el.setSelectionRange(at - 1, at);
    if (!document.execCommand?.("insertText", false, ". ")) {
      el.setRangeText(". ", at - 1, at, "end");
      el.dispatchEvent(new Event("input", { bubbles: true }));
    }
  };

  const onInput = () => {
    const el = area.current!;
    if (!el.value) {
      pasted.current = false;
    }
    receipts.setDraft(c, id, el.value);
    updateSlash();
  };

  if (closed) {
    return <p class="composer-readonly">{resident.mode === "stopping" ? "Resident is stopping · read-only" : "Resident is off · read-only"}</p>;
  }
  if (!conversation.writable) {
    const parent = conversation.parent_id ? profileStore(profileId).conversations.value.find((p) => p.id === conversation.parent_id)?.title : undefined;
    return (
      <p class="composer-readonly">{`Subagent of ${parent ?? "its parent"} · read-only`}</p>
    );
  }

  const images = c.attachments(id).length > 0;
  const recipient = profiles.value.find((p) => p.id === profileId)?.name || "Stead";
  const primary: InputMode = steers ? "steer" : "follow_up";
  const label = running ? (images || !steers ? "Queue" : "Steer") : "Send";
  const block = mutationBlock.value;
  return (
    <div class={writing ? "composer writing" : "composer"} data-probe="composer">
      {popover && (
        <div class="pop slash-popover" role="listbox" aria-label="Commands">
          {popover.items.map((item, i) => (
            <div
              key={item.name}
              role="option"
              aria-selected={i === popover.index}
              class={i === popover.index ? "mi sel" : "mi"}
              onMouseDown={(e) => {
                e.preventDefault();
                choose(item);
              }}
            >
              <span class="usage mono">{item.usage}</span>
              <span class="lbl help">{item.help}</span>
            </div>
          ))}
        </div>
      )}
      {asked ? (
        <ReplaceGoal
          key={asked.goal}
          goal={conversation.goal?.id === asked.goal ? conversation.goal : undefined}
          block={mutationBlock.value}
          onKeep={() => {
            setAsked(null);
            area.current?.focus();
          }}
          onReplace={() => {
            const text = parseGoal(area.current!.value);
            setAsked(null);
            if (text && !paused()) setGoal(text, asked.mode, asked.goal);
            area.current?.focus();
          }}
        />
      ) : (
        <GoalLine store={profileStore(profileId)} conversation={conversation} />
      )}
      <LiveLine profileId={profileId} conversation={conversation} />
      {reply && quotes && (
        <div class="composer-reply" data-probe="composer-reply">
          <Icon name="reply" size={14} />
          <span class="composer-reply-to">{`Replying to ${recipient}`}</span>
          <span class="composer-reply-text">{reply.text || "Attachment"}</span>
          {reply.audience === "slack" && <span class="composer-reply-note">Local reply · not sent to Slack</span>}
          <IconButton icon="x" dense label="Cancel reply" onClick={() => setReply(null)} />
        </div>
      )}
      <textarea
        ref={area}
        rows={1}
        placeholder={label === "Queue" ? `Message ${recipient} for the next turn…` : steers ? `Steer ${recipient} while it works…` : `Message ${recipient}…`}
        aria-label="Message"
        enterkeyhint={softKeys.value ? "enter" : "send"}
        onBeforeInput={onBeforeInput}
        onInput={onInput}
        onKeyDown={onKeyDown}
        onPaste={() => {
          pasted.current = true;
        }}
      />
      {note && (
        <p class={`composer-hint note ${note.tone}`} role="status" aria-live="polite">
          {note.text}
        </p>
      )}
      {setsGoal && !asked && !conversation.goal_unavailable && <p class="composer-hint">{goalHint}</p>}
      {literal && <p class="composer-hint">Unknown command — it will be sent as text.</p>}
      {conversation.origin === "slack" && <p class="composer-hint">Slack conversation · replies here stay local</p>}
      {props.attachments}
      <div class="composer-row">
        {props.footer}
        {props.showHints !== false && !softKeys.value && (
          <span class="composer-keys">{running ? (images || !steers ? "↵ Queue" : "↵ Steer · ⇧⌘↵ Queue") : "↵ Send · ⇧↵ New line"}</span>
        )}
        {props.actions}
        <Tooltip text={block || (steers && !images ? STEER_HELP : "")}>
          <button type="button" class="btn primary send" disabled={inFlight || !!block} onClick={() => sendMode(primary)}>
            {label}
          </button>
        </Tooltip>
      </div>
    </div>
  );
}

export interface ModelControlsProps {
  store: ProfileStore;
  conversation: Conversation;
  /** Info.default_model. */
  profileDefault: ModelSelection;
  capabilities: readonly string[];
}

/**
 * ModelControls are the bottom-row model and thinking chips, the context
 * gauge, and the picker that ⌘⇧M (shell/keys.ts) and `/model [query]` open
 * through `pickerRequest` (spec §3.3). An exact `provider/id`, or
 * an id only one provider has, is set directly without the picker.
 */
export function ModelControls({ store, conversation, profileDefault, capabilities }: ModelControlsProps) {
  const query = pickerQuery.value;
  const setQuery = (q: string | null) => (pickerQuery.value = q);
  const opener = useRef<HTMLElement | null>(null);
  const request = pickerRequest.value;
  useEffect(() => () => setQuery(null), [store, conversation.id]);

  useEffect(() => {
    if (!request || request.profileId !== store.profileId || request.conversationId !== conversation.id) {
      return;
    }
    pickerRequest.value = null;
    opener.current = document.activeElement as HTMLElement | null;
    void open(request.query);
  }, [request]);

  const open = async (q: string) => {
    if (q) {
      const models = await loadCatalog().catch(() => []);
      const exact = models.filter((m) => `${m.provider}/${m.id}` === q || m.id === q);
      if (exact.length === 1) {
        const selection = { provider: exact[0].provider, model: exact[0].id, thinking: "" };
        if ("ok" in (await change(store, conversation.id, selection))) {
          return;
        }
      }
    }
    setQuery(q);
  };

  return (
    <>
      <ModelChips store={store} conversationID={conversation.id} current={conversation.model} profileDefault={profileDefault} />
      <NativeTools store={store} conversation={conversation} />
      {capabilities.includes("context") && <ContextGauge store={store} conversation={conversation} />}
      {query !== null && (
        <Picker
          store={store}
          conversationID={conversation.id}
          current={conversation.model}
          profileDefault={profileDefault}
          initialQuery={query}
          onClose={(refocus) => {
            setQuery(null);
            if (refocus) {
              opener.current?.focus();
            }
          }}
        />
      )}
    </>
  );
}
