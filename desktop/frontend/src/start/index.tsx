// The start screen: what the page shows while no conversation is selected. The
// owner writes the first message at once; sending it creates the conversation,
// named after the message, stages the files and sends both. A new agent gets three
// ready phrases, one with conversations the ones used last.

import "../ui/start.css";
import "../ui/composer.css";
import { useEffect, useLayoutEffect, useRef, useState } from "preact/hooks";
import type { ApiError, Conversation, ModelSelection } from "../bridge/types";
import * as bridge from "../bridge/wails";
import { insertNewline, keyAction, textAttributes } from "../composer/keys";
import { homeOf } from "../conversation/pane";
import { HeldTray, HoldButton, stageHeld } from "../media/attachments";
import { Picker } from "../picker/picker";
import { openResident } from "../resident/open";
import { creator, titleOf } from "../shell/create";
import { conversationTitle, info, previousConversation, refreshList, runningTitles, selectConversation } from "../shell/data";
import { focusComposer } from "../shell/keys";
import { slots } from "../shell/slots";
import { announce, createOpen, mutationBlock, phone, softKeys } from "../shell/state";
import { stateSentence } from "../shell/tile";
import { hhmm, relative } from "../shell/time";
import { attention } from "../state/attention";
import { prefs } from "../state/prefs";
import { activeStore, connection, profiles, type ProfileStore } from "../state/profile";
import { Chip, Icon, Mark, Menu, Tooltip, type MenuItem } from "../ui";
import { clearStart, setStartText, startDraft, startText, updateStart } from "./draft";

export const phrases = [
  "What can you do for me, and what should I try first?",
  "Look through my Downloads folder and suggest how to tidy it. Do not move anything yet.",
  "Remind me tomorrow at 9 to call the dentist.",
];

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
function Folder({ store, disabled }: { store: ProfileStore; disabled: boolean }) {
  const [open, setOpen] = useState(false);
  const host = useRef<HTMLSpanElement>(null);
  const cwd = startDraft(store).folder;
  const setFolder = (folder: string) => updateStart(store, { folder });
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

function Compose({ store, newcomer }: { store: ProfileStore; newcomer: boolean }) {
  const area = useRef<HTMLTextAreaElement>(null);
  const [creation] = useState(() => creator(store));
  // A retry keeps the name of its text: with another one it would be another conversation.
  const names = useRef(new Map<string, string>());
  const { folder, model, files, busy } = startDraft(store);
  const [picking, setPicking] = useState(false);
  const [empty, setEmpty] = useState(true);
  const [error, setError] = useState("");
  /** The provider that refused the creation for its sign-in, and when. */
  const [refused, setRefused] = useState<{ provider: string; since: string } | null>(null);
  const gone = useRef(false);
  const block = mutationBlock.value;
  const profile = profiles.value.find((p) => p.id === store.profileId);
  const [provider = "", id = ""] = profile?.model?.split(/\/(.*)/s) ?? [];
  const byDefault: ModelSelection = { provider, model: id };

  const setText = (text: string) => {
    area.current!.value = text;
    setEmpty(!text.trim());
    setStartText(store, text);
  };
  useLayoutEffect(() => {
    const el = area.current!;
    for (const [name, value] of Object.entries(textAttributes(softKeys.value))) {
      el.setAttribute(name, value);
    }
    setText(startText(store));
    return () => void (gone.current = true);
  }, []);
  // The text can have left with a screen that was open before this one.
  useEffect(() => {
    if (!busy) setText(startText(store));
  }, [busy]);
  useEffect(() => {
    if (!phone.value && !softKeys.value && document.activeElement === document.body) {
      area.current?.focus();
    }
  }, []);

  const send = async () => {
    const text = area.current!.value.trim();
    if ((!text && !files.length) || startDraft(store).busy) {
      return;
    }
    if (block) {
      setError(block);
      return;
    }
    updateStart(store, { busy: true });
    setError("");
    setRefused(null);
    const about = text || files[0].name;
    const name = names.current.get(about) ?? titleOf(about, new Set(store.conversations.value.map((c) => c.name ?? c.title)));
    names.current.set(about, name);
    const payload = { name, cwd: folder || undefined, ...(model ? { provider: model.provider, model: model.model, thinking: model.thinking || undefined } : {}) };
    try {
      let created: string;
      try {
        created = await creation.create(payload);
      } catch (err) {
        // A name that this list does not show, for example of a conversation created a moment ago elsewhere.
        if ((err as ApiError).code !== "conflict") throw err;
        const other = `${name} ${creation.firstID.slice(-4)}`;
        names.current.set(about, other);
        created = await creation.create({ ...payload, name: other });
      }
      // From here the message belongs to the conversation, also when the owner has gone elsewhere. It
      // stays a draft there if a file could not be attached or the owner has opened it meanwhile.
      slots.setDraft!(store.profileId, created, text);
      clearStart(store);
      if (!gone.current) {
        setText("");
      }
      if ((await stageHeld(store.profileId, created, files)) && store.selected.value !== created) {
        slots.sendFirst!(store.profileId, created, text);
      }
      await refreshList(store);
      if (gone.current || activeStore.value !== store) {
        return;
      }
      if (!store.conversations.value.some((c) => c.id === created)) {
        setError("The conversation was created, but the list could not be read. It appears on the left when the connection is back.");
        return;
      }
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
      updateStart(store, { busy: false });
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
          onKeyDown={onKeyDown} />
        {error && <p class="composer-hint error" role="alert">{error}</p>}
        <HeldTray store={store} disabled={busy} />
        <div class="composer-row">
          <HoldButton store={store} disabled={busy} />
          <Folder store={store} disabled={busy} />
          <Chip class="chip-model" label={shown.model || "Default model"} tip={`Model: ${shown.provider}/${shown.model}`} on={picking} disabled={busy} aria-haspopup="dialog" onClick={() => setPicking(true)} />
          {prefs.value.keyHints && !softKeys.value && <span class="composer-keys">↵ Send · ⇧↵ New line</span>}
          <Tooltip text={block}>
            <button type="button" class="btn primary send" disabled={busy || (empty && !files.length) || !!block} onClick={() => void send()}>
              {busy ? "Starting…" : "Send"}
            </button>
          </Tooltip>
        </div>
        {picking && (
          <Picker store={store} conversationID="" current={shown} profileDefault={byDefault} onChoose={(m) => (updateStart(store, { model: m }), setRefused(null))} onClose={(refocus) => {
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
