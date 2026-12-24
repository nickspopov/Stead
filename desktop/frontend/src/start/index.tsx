// The start screen: what the page shows while no conversation is selected. The
// owner writes the first message at once; sending it creates the conversation,
// named after the message, stages the files and sends both. A new agent gets three
// ready phrases, one with conversations the ones used last.

import "../ui/start.css";
import "../ui/composer.css";
import { useEffect, useLayoutEffect, useRef, useState } from "preact/hooks";
import type { ApiError, Conversation, ModelSelection } from "../bridge/types";
import * as bridge from "../bridge/wails";
import { outboxKey, settled, upsert } from "../composer/outbox";
import { keep as keepMessage, settle, unsavedText, type Message } from "../composer/receipts";
import { insertNewline, keyAction, textAttributes } from "../composer/keys";
import { goalWord, parseGoal } from "../composer/slash";
import { goalHint, goalsOff, goalsOn } from "../goal/state";
import { homeOf } from "../conversation/pane";
import { HeldTray, HoldButton, stageHeld } from "../media/attachments";
import { nativeToolsOn, StartTools } from "../picker/native-tools";
import { Picker } from "../picker/picker";
import { nativeProvider } from "../picker/tools";
import { openResident } from "../resident/open";
import { createConversation, titleOf } from "../shell/create";
import { conversationTitle, info, listCreated, previousConversation, refreshList, runningTitles, selectConversation } from "../shell/data";
import { focusComposer } from "../shell/keys";
import { slots } from "../shell/slots";
import { announce, createOpen, mutationBlock, phone, softKeys } from "../shell/state";
import { stateSentence } from "../shell/tile";
import { hhmm, relative } from "../shell/time";
import { attention } from "../state/attention";
import { prefs } from "../state/prefs";
import { activeStore, connection, profiles, requireCurrent, type ProfileStore } from "../state/profile";
import { strictLocal } from "../state/storage";
import { Chip, Icon, Mark, Menu, Tooltip, type MenuItem } from "../ui";
import { canSend, clearStart, editStart, locked, release, startDraft, startScope, updateStart, type Attempt } from "./draft";

export const phrases = [
  "What can you do for me, and what should I try first?",
  "Look through my Downloads folder and suggest how to tidy it. Do not move anything yet.",
  "Remind me tomorrow at 9 to call the dentist.",
];

/** The answers with which the host says that it did not take a message. After any other failure it may have; on a repeat they tell nothing about the first post. */
const refusals = new Set(["invalid_request", "read_only", "too_large", "unsupported"]);

const recentCount = 3;
const folderCount = 5;
const activity = (c: Conversation) => c.last_activity_at ?? "";

/** The conversations an owner most likely wants back: those he used last, not Slack's, the Resident's or the background ones. */
export function recentConversations(list: Conversation[]): Conversation[] {
  return list
    .filter((c) => c.origin === "local" && !c.resident && !c.background)
    .sort((a, b) => activity(b).localeCompare(activity(a)))
    .slice(0, recentCount);
}

/** Folder is the working directory of the conversation: the home folder, one used lately or a chosen one. */
function Folder({ store, scope, disabled }: { store: ProfileStore; scope: string; disabled: boolean }) {
  const [open, setOpen] = useState(false);
  const host = useRef<HTMLSpanElement>(null);
  const cwd = startDraft(scope).folder;
  const setFolder = (folder: string) => editStart(scope, { folder });
  const name = (path: string) => path.split("/").filter(Boolean).at(-1) ?? path;
  const lately = [...store.conversations.value].sort((a, b) => activity(b).localeCompare(activity(a))).map((c) => c.cwd ?? "");
  const folders = [...new Set([cwd, ...lately])].filter((f) => f && f !== homeOf(f)).slice(0, folderCount);
  const choose = async () => {
    try {
      const dir = await bridge.ChooseDirectory();
      if (dir) {
        setFolder(dir);
      }
    } catch (err) {
      announce((err as ApiError).message ?? String(err));
    }
  };
  const items: MenuItem[] = [
    { id: "home", icon: "home", label: "Home folder", checked: !cwd, onSelect: () => setFolder("") },
    ...folders.map((f) => ({ id: f, icon: "folder" as const, label: name(f), hint: f.replace(homeOf(f), "~"), checked: f === cwd, onSelect: () => setFolder(f) })),
    { id: "choose", icon: "plus", label: "Another folder…", onSelect: () => void choose() },
  ];
  return (
    <span ref={host}>
      <Chip icon="folder" label={cwd ? name(cwd) : "Home folder"} tip={`The agent starts in ${cwd || "your home folder"}`} on={open} disabled={disabled} onClick={() => setOpen(!open)} />
      {open && <Menu label="Working directory" items={items} anchor={host.current} onClose={() => setOpen(false)} />}
    </span>
  );
}

function Compose({ store, scope, newcomer }: { store: ProfileStore; scope: string; newcomer: boolean }) {
  const area = useRef<HTMLTextAreaElement>(null);
  const draft = startDraft(scope);
  const { text, model, files, busy, error, attempt } = draft;
  const fixed = locked(draft);
  const unknown = !busy && !!attempt?.input;
  const [picking, setPicking] = useState(false);
  /** The provider that refused the creation for its sign-in, and when. */
  const [refused, setRefused] = useState<{ provider: string; since: string } | null>(null);
  const gone = useRef(false);
  const block = mutationBlock.value;
  const goals = goalsOn(info.value?.capabilities ?? []);
  const goal = parseGoal(text);
  const profile = profiles.value.find((p) => p.id === store.profileId);
  const [provider = "", id = ""] = profile?.model?.split(/\/(.*)/s) ?? [];
  const byDefault: ModelSelection = { provider, model: id };

  const setText = (text: string) => {
    editStart(scope, { text });
    const kept = startDraft(scope).text;
    if (area.current!.value !== kept) {
      area.current!.value = kept; // locked
    }
  };
  useLayoutEffect(() => {
    const el = area.current!;
    for (const [name, value] of Object.entries(textAttributes(softKeys.value))) {
      el.setAttribute(name, value);
    }
    return () => void (gone.current = true);
  }, []);
  // What the owner types is there already; a phrase, a saved draft and a message that has left are not.
  useLayoutEffect(() => {
    if (area.current!.value !== text) {
      area.current!.value = text;
    }
  }, [text]);
  useEffect(() => {
    if (!phone.value && !softKeys.value && document.activeElement === document.body) {
      area.current?.focus();
    }
  }, []);

  /** create resolves with the conversation of the attempt, which it asks for under a saved request id. */
  const create = async (attempt: Attempt): Promise<string> => {
    try {
      return attempt.created ?? (await createConversation(store, attempt.request, attempt.payload));
    } catch (err) {
      // A name that this list does not show, for example of a conversation created a moment ago elsewhere.
      if ((err as ApiError).code !== "conflict") throw err;
      const request = bridge.requestID();
      const other = { ...attempt, request, payload: { ...attempt.payload, name: `${titleOf(attempt.about, new Set())} ${request.slice(-4)}` } };
      if (!updateStart(scope, { attempt: other })) throw new Error(unsavedText);
      return createConversation(store, other.request, other.payload);
    }
  };

  const post = (conversation: string, { request, text, attachments, goal }: NonNullable<Attempt["input"]>) =>
    settle(() => {
      requireCurrent(store);
      if (goal) return bridge.SubmitGoal(store.profileId, request, conversation, text, "follow_up", [...attachments], 0, "", "");
      return bridge.Submit(store.profileId, request, conversation, text, "follow_up", [...attachments]);
    });

  /**
   * send creates the conversation, stages the files there and posts the message.
   * Until the host has taken it, the message stays here, so that nothing is lost
   * and Send repeats exactly the step that is open.
   */
  const send = async () => {
    const draft = startDraft(scope);
    const goal = parseGoal(draft.text);
    const text = goal ?? draft.text.trim();
    if (!canSend(draft) || draft.busy) {
      return;
    }
    if (goal !== null && !draft.attempt?.input) {
      const wrong = !goals ? goalsOff : !goal || goalWord(goal) ? "There is no goal here yet. Write what must be true after /goal." : "";
      if (wrong) {
        updateStart(scope, { error: wrong });
        return;
      }
    }
    if (block) {
      updateStart(scope, { error: block });
      return;
    }
    setRefused(null);
    const { folder, model, tools, files } = draft;
    const chosen = { ...(folder ? { cwd: folder } : {}), ...(model ? { provider: model.provider, model: model.model, thinking: model.thinking || undefined } : {}) };
    // What the owner chose, whatever the default model is by now: a repeat must stay the same creation.
    const choice = JSON.stringify({ ...chosen, ...(tools.length ? { tools } : {}) });
    const native = tools.length && (model ?? byDefault).provider === nativeProvider && nativeToolsOn() ? { native_tools: [...tools] } : {};
    const about = text || files[0]?.name || draft.attempt!.about;
    const posted = draft.attempt?.input;
    let attempt = draft.attempt;
    // The same message again is the same creation; a changed one still belongs into the conversation it already has.
    if (!attempt || (!posted && (attempt.choice !== choice || (!attempt.created && attempt.about !== about)))) {
      const taken = new Set(store.conversations.value.map((c) => c.name ?? c.title));
      attempt = { about, choice, request: bridge.requestID(), payload: { name: titleOf(about, taken), ...chosen, ...native } };
    }
    const keep = (change: Partial<Attempt>) => updateStart(scope, { attempt: { ...startDraft(scope).attempt!, ...change } });
    updateStart(scope, { busy: true, error: "", fileError: "" });
    try {
      if (!updateStart(scope, { attempt })) {
        updateStart(scope, { attempt: draft.attempt });
        throw new Error(unsavedText);
      }
      const created = await create(attempt);
      keep({ created });
      const input = posted ?? { request: bridge.requestID(), text, attachments: await stageHeld(store, scope, created), ...(goal !== null ? { goal: true } : {}) };
      if (!posted && !keep({ input })) {
        keep({ input: undefined });
        throw new Error(unsavedText);
      }
      const receipt = await post(created, input);
      if (receipt.status === "rejected") {
        throw { code: "invalid_request", message: receipt.detail || "rejected", retryable: false } satisfies ApiError;
      }
      if (receipt.status !== "accepted" && receipt.status !== "settled") {
        throw new Error("Stead has not confirmed the message.");
      }
      if (settled(receipt.work_status)) {
        clearStart(scope);
      } else {
        // Shown there until its row is in the history, also after a reload.
        const message = { requestID: input.request, text: input.text, mode: "follow_up", attachments: input.attachments, state: "accepted", workID: receipt.work_id, ...(input.goal ? { goal: {} } : {}) } satisfies Message;
        upsert(outboxKey(store.profileId, created), message);
        const place = { storage: strictLocal, profileId: store.profileId };
        const kept = keepMessage(place, created, message);
        clearStart(scope);
        if (!kept) {
          keepMessage(place, created, message); // the draft has made room
        }
      }
      try {
        await listCreated(store, created);
      } catch (err) {
        if (bridge.isStale(err)) return;
        updateStart(scope, { error: `The message was sent, but its conversation could not be opened: ${(err as ApiError).message ?? err} It appears on the left when the list is read again.` });
        void refreshList(store);
        return;
      }
      if (gone.current || activeStore.value !== store) {
        return;
      }
      selectConversation(created);
      if (!phone.value) {
        setTimeout(focusComposer);
      }
    } catch (err) {
      const e = err as ApiError;
      const now = startDraft(scope).attempt;
      const needs = model?.provider ?? provider;
      let text = e.message ?? String(err);
      if (now?.created && e.code === "not_found") {
        release(scope, null);
        text = "The conversation of this message was deleted. Send it again to start a new one.";
      } else if (now?.input && !posted && refusals.has(e.code)) {
        release(scope, now);
        text = `The message was not sent: ${text}`;
      } else if (now?.payload.native_tools && !now.created && e.code === "invalid_request") {
        release(scope, null); // refused with these tools, as after a change of the default model: the next one is made anew
      }
      if (e.details?.reason === "sign_in" && slots.signIn?.can(needs)) {
        slots.signIn.refresh();
        setRefused({ provider: needs, since: new Date().toISOString() });
      } else {
        updateStart(scope, { error: text });
        announce(text);
      }
    } finally {
      updateStart(scope, { busy: false });
    }
  };

  const onKeyDown = (e: KeyboardEvent) => {
    const back = e.key === "Escape" && !area.current!.value && !files.length && previousConversation();
    if (back) {
      e.preventDefault();
      selectConversation(back);
      return;
    }
    const action = keyAction(e, false, softKeys.value);
    if (!action) {
      return;
    }
    e.preventDefault();
    if (!("newline" in action)) void send();
    else if (!fixed) insertNewline(area.current!);
  };
  /** offer puts a ready phrase into the field; the owner sends it, changed or not. */
  const offer = (phrase: string) => {
    const typed = area.current!.value.trim();
    area.current!.value = !typed || phrases.includes(typed) ? phrase : `${typed}\n${phrase}`;
    setText(area.current!.value);
    area.current!.focus();
    area.current!.setSelectionRange(area.current!.value.length, area.current!.value.length);
  };
  const shown = model ?? byDefault;
  const missing = refused?.provider ?? slots.signIn?.needed();
  const Line = slots.signIn?.Line;
  return (
    <>
      <div class="composer start-composer" data-probe="start-composer">
        <textarea ref={area} rows={2} placeholder={`Message ${profile?.name ?? "Stead"}…`} aria-label="Message" enterkeyhint={softKeys.value ? "enter" : "send"} readOnly={fixed}
          onInput={() => setText(area.current!.value)}
          onKeyDown={onKeyDown} />
        {goals && !!goal && !goalWord(goal) && <p class="composer-hint">{goalHint}</p>}
        {error && <p class="composer-hint error" role="alert">{error}</p>}
        {unknown && (
          <p class="composer-hint" role="status">
            {`It is not known whether this message arrived in “${attempt!.payload.name}”. Sent again as it is, it cannot arrive twice.`}{" "}
            <button type="button" class="link" onClick={() => (release(scope, attempt), updateStart(scope, { error: "" }))}>
              Change it and send it as a new message
            </button>
          </p>
        )}
        <HeldTray scope={scope} disabled={fixed} />
        <div class="composer-row">
          <HoldButton scope={scope} disabled={fixed} />
          <Folder store={store} scope={scope} disabled={fixed} />
          <Chip class="chip-model" label={shown.model || "Default model"} tip={`Model: ${shown.provider}/${shown.model}`} on={picking} disabled={fixed} aria-haspopup="dialog" onClick={() => setPicking(true)} />
          <StartTools store={store} provider={shown.provider} tools={[...draft.tools]} disabled={fixed} onChange={(tools) => editStart(scope, { tools })} />
          {prefs.value.keyHints && !softKeys.value && <span class="composer-keys">↵ Send · ⇧↵ New line</span>}
          <Tooltip text={block}>
            <button type="button" class="btn primary send" disabled={busy || !canSend(draft) || !!block} onClick={() => void send()}>
              {busy ? "Starting…" : unknown ? "Send again" : "Send"}
            </button>
          </Tooltip>
        </div>
        {picking && (
          <Picker store={store} conversationID="" current={shown} profileDefault={byDefault} onChoose={(m) => (editStart(scope, { model: m }), setRefused(null))} onClose={(refocus) => {
            setPicking(false);
            if (refocus) area.current?.focus();
          }} />
        )}
      </div>
      {missing && Line && <Line provider={missing} since={refused?.since} />}
      {newcomer && (
        <ul class="start-list" aria-label="First messages to try">
          {phrases.map((p) => (
            <li key={p}>
              <button type="button" class="start-row" disabled={fixed} onClick={() => offer(p)}>
                <span>{p}</span>
                <Icon name="arrowUp" size={14} />
              </button>
            </li>
          ))}
        </ul>
      )}
    </>
  );
}

/** status is what the agent does now, in one line. */
function status(store: ProfileStore): string {
  const list = store.conversations.value;
  const s = stateSentence({ online: connection.value === "connected", running: runningTitles(store), subagents: slots.counts.subagents?.() ?? 0, needYou: 0 });
  const last = list.reduce((t, c) => Math.max(t, Date.parse(activity(c)) || 0), 0);
  const needYou = list.filter((c) => attention(store.profileId, c.id)).length;
  return [
    s.word === "Idle" && last ? `Idle since ${hhmm(last)}` : s.word + s.rest,
    needYou ? `${needYou} ${needYou === 1 ? "conversation needs" : "conversations need"} you` : "",
  ].filter(Boolean).join(" · ");
}

export function Start({ store }: { store: ProfileStore }) {
  const list = store.conversations.value;
  const newcomer = !list.length;
  const needed = slots.signIn?.needed();
  if (newcomer && slots.signIn) {
    if (needed === undefined) {
      return null; // a local answer away; the composer would flash before "Connect a model"
    }
    if (needed) {
      return <slots.signIn.Connect />;
    }
  }
  const recent = recentConversations(list);
  const resident = !list.some((c) => c.resident) && (info.value?.capabilities ?? []).includes("resident.manage");
  return (
    <div class="start">
      <Mark size={48} state={runningTitles(store).length ? "running" : "idle"} />
      <h2>What should we work on?</h2>
      <p class="start-line">{newcomer ? `Write in your own words. ${profiles.value.find((p) => p.id === store.profileId)?.name ?? "Stead"} can read and change files on ${slots.signIn ? "this Mac" : "the computer it runs on"}.` : status(store)}</p>
      <Compose key={startScope(store)} store={store} scope={startScope(store)} newcomer={newcomer} />
      {recent.length > 0 && (
        <section class="start-recent" aria-label="Continue">
          <h3 class="t-caption">Continue</h3>
          <ul class="start-list">
            {recent.map((c) => (
              <li key={c.id}>
                <button type="button" class="start-row" onClick={() => selectConversation(c.id)}>
                  <span class="t1">{conversationTitle(c)}</span>
                  <small class="num">{relative(c.last_activity_at)}</small>
                </button>
              </li>
            ))}
          </ul>
        </section>
      )}
      <p class="start-more">
        <button type="button" class="link" onClick={() => (createOpen.value = true)}>
          Set a name first
        </button>
        {resident && (
          <>
            <span class="sep">·</span>
            <span>Want one conversation that stays with you?</span>
            <button type="button" class="link" onClick={() => void openResident()}>
              Meet Resident
            </button>
          </>
        )}
      </p>
    </div>
  );
}
