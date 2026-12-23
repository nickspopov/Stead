// The start screen: what the page shows while no conversation is selected. The
// owner writes the first message at once; sending it creates the conversation,
// named after the message, and its composer sends it. A new agent gets three
// ready phrases, one with conversations the ones used last.

import "../ui/start.css";
import "../ui/composer.css";
import { useEffect, useLayoutEffect, useRef, useState } from "preact/hooks";
import type { ApiError, Conversation, ModelSelection } from "../bridge/types";
import * as bridge from "../bridge/wails";
import { firstMessage } from "../composer/first";
import { insertNewline, keyAction, textAttributes } from "../composer/keys";
import { homeOf } from "../conversation/pane";
import { Picker } from "../picker/picker";
import { openResident } from "../resident/open";
import { creator, titleOf } from "../shell/create";
import { conversationTitle, info, previousConversation, refreshList, runningTitles, selectConversation } from "../shell/data";
import { focusComposer } from "../shell/keys";
import { slots } from "../shell/slots";
import { announce, createOpen, mutationBlock, phone, softKeys, startFolder } from "../shell/state";
import { stateSentence } from "../shell/tile";
import { hhmm, relative } from "../shell/time";
import { attention } from "../state/attention";
import { prefs } from "../state/prefs";
import { activeStore, connection, homeScope, profiles, type ProfileStore } from "../state/profile";
import { readLocal, removeLocal, writeLocal } from "../state/storage";
import { Chip, Icon, Mark, Menu, Tooltip, type MenuItem } from "../ui";

export const phrases = [
  "What can you do for me, and what should I try first?",
  "Look through my Downloads folder and suggest how to tidy it. Do not move anything yet.",
  "Remind me tomorrow at 9 to call the dentist.",
];

const recentCount = 3;
const folderCount = 5;
const draftKey = (store: ProfileStore) => `stead.start.v1/${homeScope(store.profileId)}`;
const activity = (c: Conversation) => c.last_activity_at ?? "";

/** The conversations an owner most likely wants back: those he used last, not Slack's, the Resident's or the background ones. */
export function recentConversations(list: Conversation[]): Conversation[] {
  return list
    .filter((c) => c.origin === "local" && !c.resident && !c.background)
    .sort((a, b) => activity(b).localeCompare(activity(a)))
    .slice(0, recentCount);
}

/** Folder is the working directory of the conversation: the home folder, one used lately or a chosen one. */
function Folder({ store, disabled }: { store: ProfileStore; disabled: boolean }) {
  const [open, setOpen] = useState(false);
  const host = useRef<HTMLSpanElement>(null);
  const cwd = startFolder.value;
  const name = (path: string) => path.split("/").filter(Boolean).at(-1) ?? path;
  const lately = [...store.conversations.value].sort((a, b) => activity(b).localeCompare(activity(a))).map((c) => c.cwd ?? "");
  const folders = [...new Set([cwd, ...lately])].filter((f) => f && f !== homeOf(f)).slice(0, folderCount);
  const choose = async () => {
    try {
      const dir = await bridge.ChooseDirectory();
      if (dir) {
        startFolder.value = dir;
      }
    } catch (err) {
      announce((err as ApiError).message ?? String(err));
    }
  };
  const items: MenuItem[] = [
    { id: "home", icon: "home", label: "Home folder", checked: !cwd, onSelect: () => (startFolder.value = "") },
    ...folders.map((f) => ({ id: f, icon: "folder" as const, label: name(f), hint: f.replace(homeOf(f), "~"), checked: f === cwd, onSelect: () => (startFolder.value = f) })),
    { id: "choose", icon: "plus", label: "Another folder…", onSelect: () => void choose() },
  ];
  return (
    <span ref={host}>
      <Chip icon="folder" label={cwd ? name(cwd) : "Home folder"} tip={`The agent starts in ${cwd || "your home folder"}`} on={open} disabled={disabled} onClick={() => setOpen(!open)} />
      {open && <Menu label="Working directory" items={items} anchor={host.current} onClose={() => setOpen(false)} />}
    </span>
  );
}

function Compose({ store, newcomer }: { store: ProfileStore; newcomer: boolean }) {
  const area = useRef<HTMLTextAreaElement>(null);
  const [creation] = useState(() => creator(store));
  // A retry keeps the name of its text: with another one it would be another conversation.
  const names = useRef(new Map<string, string>());
  const [model, setModel] = useState<ModelSelection | null>(null);
  const [picking, setPicking] = useState(false);
  const [empty, setEmpty] = useState(true);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  /** The provider that refused the creation for its sign-in, and when. */
  const [refused, setRefused] = useState<{ provider: string; since: string } | null>(null);
  const gone = useRef(false);
  /** Set at once: a second Enter can come before busy renders. */
  const sending = useRef(false);
  const block = mutationBlock.value;
  const profile = profiles.value.find((p) => p.id === store.profileId);
  const [provider = "", id = ""] = profile?.model?.split(/\/(.*)/s) ?? [];
  const byDefault: ModelSelection = { provider, model: id };

  const setText = (text: string) => {
    area.current!.value = text;
    setEmpty(!text.trim());
    if (text) writeLocal(draftKey(store), text);
    else removeLocal(draftKey(store));
  };
  useLayoutEffect(() => {
    const el = area.current!;
    for (const [name, value] of Object.entries(textAttributes(softKeys.value))) {
      el.setAttribute(name, value);
    }
    setText(readLocal(draftKey(store)));
    return () => void (gone.current = true);
  }, []);
  useEffect(() => {
    if (!phone.value && !softKeys.value && document.activeElement === document.body) {
      area.current?.focus();
    }
  }, []);

  const send = async () => {
    const text = area.current!.value.trim();
    if (!text || sending.current) {
      return;
    }
    if (block) {
      setError(block);
      return;
    }
    sending.current = true;
    setBusy(true);
    setError("");
    setRefused(null);
    const name = names.current.get(text) ?? titleOf(text, new Set(store.conversations.value.map((c) => c.name ?? c.title)));
    names.current.set(text, name);
    const payload = { name, cwd: startFolder.value || undefined, ...(model ? { provider: model.provider, model: model.model, thinking: model.thinking || undefined } : {}) };
    try {
      let created: string;
      try {
        created = await creation.create(payload);
      } catch (err) {
        // A name that this list does not show, for example of a conversation created a moment ago elsewhere.
        if ((err as ApiError).code !== "conflict") throw err;
        const other = `${name} ${creation.firstID.slice(-4)}`;
        names.current.set(text, other);
        created = await creation.create({ ...payload, name: other });
      }
      await refreshList(store);
      if (gone.current || activeStore.value !== store) {
        return; // the owner went elsewhere; the text stays here as a draft
      }
      if (!store.conversations.value.some((c) => c.id === created)) {
        setError("The conversation was created, but the list could not be read. Send again to open it.");
        return;
      }
      removeLocal(draftKey(store));
      firstMessage.value = { profileId: store.profileId, conversationId: created, text };
      selectConversation(created);
      if (!phone.value) {
        setTimeout(focusComposer);
      }
    } catch (err) {
      const e = err as ApiError;
      const needs = model?.provider ?? provider;
      if (e.details?.reason === "sign_in" && slots.signIn?.can(needs)) {
        slots.signIn.refresh();
        setRefused({ provider: needs, since: new Date().toISOString() });
      } else {
        setError(e.message ?? String(err));
      }
    } finally {
      sending.current = false;
      setBusy(false);
    }
  };

  const onKeyDown = (e: KeyboardEvent) => {
    const back = e.key === "Escape" && !area.current!.value && previousConversation();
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
    if ("newline" in action) insertNewline(area.current!);
    else void send();
  };
  /** offer puts a ready phrase into the field; the owner sends it, changed or not. */
  const offer = (phrase: string) => {
    const typed = area.current!.value.trim();
    setText(!typed || phrases.includes(typed) ? phrase : `${typed}\n${phrase}`);
    area.current!.focus();
    area.current!.setSelectionRange(area.current!.value.length, area.current!.value.length);
  };
  const shown = model ?? byDefault;
  const missing = refused?.provider ?? slots.signIn?.needed();
  const Line = slots.signIn?.Line;
  return (
    <>
      <div class="composer start-composer" data-probe="start-composer">
        <textarea ref={area} rows={2} placeholder={`Message ${profile?.name ?? "Stead"}…`} aria-label="Message" enterkeyhint={softKeys.value ? "enter" : "send"} readOnly={busy}
          onInput={() => setText(area.current!.value)}
          onPaste={(e) => {
            if (e.clipboardData?.files.length) {
              e.preventDefault();
              setError("Send a message first; then you can add files in the conversation.");
            }
          }}
          onKeyDown={onKeyDown} />
        {error && <p class="composer-hint error" role="alert">{error}</p>}
        <div class="composer-row">
          <Folder store={store} disabled={busy} />
          <Chip class="chip-model" label={shown.model || "Default model"} tip={`Model: ${shown.provider}/${shown.model}`} on={picking} disabled={busy} aria-haspopup="dialog" onClick={() => setPicking(true)} />
          {prefs.value.keyHints && !softKeys.value && <span class="composer-keys">↵ Send · ⇧↵ New line</span>}
          <Tooltip text={block}>
            <button type="button" class="btn primary send" disabled={busy || empty || !!block} onClick={() => void send()}>
              {busy ? "Starting…" : "Send"}
            </button>
          </Tooltip>
        </div>
        {picking && (
          <Picker store={store} conversationID="" current={shown} profileDefault={byDefault} onChoose={(m) => (setModel(m), setRefused(null))} onClose={(refocus) => {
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
              <button type="button" class="start-row" disabled={busy} onClick={() => offer(p)}>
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
      <Compose key={store.profileId} store={store} newcomer={newcomer} />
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
