// Settings (profile menu), the Agent sheet (⌘,) and New conversation (⌘N).
import { signal } from "@preact/signals";
import { useLayoutEffect, useRef, useState } from "preact/hooks";
import { generation } from "../bridge/events";
import * as bridge from "../bridge/wails";
import type { ApiError } from "../bridge/types";
import { limits, prefs, setPref, type Appearance, type Disclosure } from "../state/prefs";
import { activeStore, connection, home } from "../state/profile";
import { Button } from "../ui/Button";
import { Segmented } from "../ui/controls";
import { Dot } from "../ui/labels";
import { Sheet } from "../ui/Sheet";
import { openResident } from "../resident/open";
import { VoiceKey } from "../voice/settings";
import { chooseHome, info, refreshList, selectConversation } from "./data";
import { focusComposer } from "./keys";
import { slots } from "./slots";
import { agentOpen, announce, createOpen, mutationBlock, phone, settingsOpen } from "./state";

const disclosure: { value: Disclosure; label: string }[] = [
  { value: "collapsed", label: "Collapsed" },
  { value: "expanded", label: "Expanded" },
];

/** diagnostics never includes message or draft bodies. */
export function diagnostics(): string {
  const i = info.value;
  return JSON.stringify(
    {
      home: home.value?.home ?? "",
      connection: connection.value,
      generation: generation.value,
      product: i?.product,
      protocol_version: i?.protocol_version,
      daemon_instance: i?.daemon_instance,
      daemon_state: i?.state,
      capabilities: i?.capabilities,
      user_agent: navigator.userAgent,
    },
    null,
    2,
  );
}

export function SettingsSheet() {
  const p = prefs.value;
  const i = info.value;
  const [lo, hi] = limits.textSize;
  const close = () => (settingsOpen.value = false);
  return (
    <Sheet title="Settings" onClose={close} class="settings">
      <div class="form-row">
        <span class="form-label">Appearance</span>
        <Segmented<Appearance>
          label="Appearance"
          value={p.appearance}
          options={[
            { value: "system", label: "System" },
            { value: "light", label: "Light" },
            { value: "dark", label: "Dark" },
          ]}
          onChange={(v) => setPref("appearance", v)}
        />
      </div>
      <div class="form-row">
        <span class="form-label">Text size</span>
        <div class="stepper">
          <button type="button" aria-label="Smaller text" disabled={p.textSize <= lo} onClick={() => setPref("textSize", p.textSize - 1)}>
            −
          </button>
          <span class="num" aria-live="polite">
            {p.textSize}
          </span>
          <button type="button" aria-label="Larger text" disabled={p.textSize >= hi} onClick={() => setPref("textSize", p.textSize + 1)}>
            +
          </button>
        </div>
      </div>
      <div class="form-row">
        <span class="form-label">Execution details</span>
        <Segmented label="Execution details" value={p.executionDetails} options={disclosure} onChange={(v) => setPref("executionDetails", v)} />
      </div>
      <div class="form-row">
        <span class="form-label">Host events</span>
        <Segmented label="Host events" value={p.hostEvents} options={disclosure} onChange={(v) => setPref("hostEvents", v)} />
      </div>
      <div class="form-row">
        <label class="form-label" for="pref-hints">
          Composer key hints
        </label>
        <input id="pref-hints" type="checkbox" checked={p.keyHints} onChange={(e) => setPref("keyHints", (e.target as HTMLInputElement).checked)} />
      </div>
      {slots.notifications && <slots.notifications />}
      <h3 class="t-caption muted">Connection</h3>
      <div class="form-row">
        <span class="mono connection-home">{home.value?.home ? `${home.value.root ? "Stead root " : ""}${home.value.home}` : "No Stead root or home selected"}</span>
        <span class="conn">
          <Dot tone={connection.value === "connected" ? "ok" : "warn"} /> {connection.value || "not connected"}
        </span>
      </div>
      {slots.connection ? (
        <slots.connection />
      ) : (
        <div class="form-row">
          <Button onClick={() => void chooseHome()}>Choose Stead root or home…</Button>
        </div>
      )}
      {!slots.connection && home.value?.home && (
        <>
          <h3 class="t-caption muted">Voice</h3>
          <VoiceKey key={`${activeStore.value.generation}:${activeStore.value.profileId}`} />
        </>
      )}
      <h3 class="t-caption muted">About</h3>
      <div class="form-row">
        <span>
          {i ? `${i.product} · protocol ${i.protocol_version}` : "Not connected"}
        </span>
        <Button onClick={() => void navigator.clipboard?.writeText(diagnostics()).then(() => announce("Diagnostics copied"))}>Copy diagnostics</Button>
      </div>
    </Sheet>
  );
}

/** The Agent sheet (spec §3.5): its body is the agent view of slots.sections.agent. */
export function AgentSheet() {
  const Body = slots.sections.agent;
  return (
    <Sheet title="Agent" onClose={() => (agentOpen.value = false)} class="agent-sheet">
      {Body && <Body store={activeStore.value} />}
    </Sheet>
  );
}

/** The name the next New conversation sheet starts with (`/new [name]`); taken once. */
export const createName = signal("");

const adjectives = ["amber", "bold", "brisk", "calm", "clever", "eager", "gentle", "golden", "lucky", "quiet", "rapid", "silver", "steady", "sunny", "swift", "witty"];
const animals = ["badger", "beaver", "falcon", "fox", "heron", "koala", "lynx", "marten", "otter", "owl", "panda", "puffin", "raven", "seal", "tiger", "wren"];

/** defaultName derives the name of an unnamed conversation from its hex request id, so a retry keeps it. */
export function defaultName(requestID: string): string {
  const hex = requestID.slice(-8);
  return `${adjectives[parseInt(hex[0], 16)]}-${animals[parseInt(hex[1], 16)]}-${hex.slice(2)}`;
}

export function CreateSheet() {
  const store = activeStore.value;
  const current = store.conversations.value.find((c) => c.id === store.selected.value);
  const [name, setName] = useState(() => {
    const initial = createName.value;
    createName.value = "";
    return initial;
  });
  const [cwd, setCwd] = useState(current?.cwd ?? "");
  // One request id per command: a retry after an unknown outcome cannot create twice, and an edited form is
  // a new command. The offered name stays that of the first id.
  const [firstID] = useState(bridge.requestID);
  const attempt = useRef({ key: "", requestID: firstID });
  const fallback = defaultName(firstID);
  const [created, setCreated] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const block = mutationBlock.value;
  const dismissed = useRef(false);
  useLayoutEffect(() => () => { dismissed.current = true; }, []);
  const close = () => {
    dismissed.current = true;
    createOpen.value = false;
  };
  const choose = async () => {
    try {
      const dir = await bridge.ChooseDirectory();
      if (dir) {
        setCwd(dir);
      }
    } catch (err) {
      setError((err as ApiError).message ?? String(err));
    }
  };
  const submit = async (e: Event) => {
    e.preventDefault();
    if (busy || block) {
      return;
    }
    const chosen = name.trim() || fallback;
    setBusy(true);
    try {
      let id = created;
      if (!id) {
        const payload = { name: chosen, cwd: cwd.trim() || undefined };
        const key = JSON.stringify(payload);
        if (attempt.current.key !== key) {
          attempt.current = { key, requestID: attempt.current.key ? bridge.requestID() : firstID };
        }
        const receipt = await bridge.CreateConversation(store.profileId, attempt.current.requestID, payload);
        if (receipt.status === "rejected" || !receipt.conversation_id) {
          setError(receipt.detail || "The daemon did not confirm the conversation.");
          return;
        }
        id = receipt.conversation_id;
        setCreated(id);
      }
      await refreshList(store);
      if (dismissed.current || activeStore.value !== store) return;
      if (!store.conversations.value.some((c) => c.id === id)) {
        setError(`Created ${chosen}, but the list could not be refreshed. Retry to open it.`);
        return;
      }
      close();
      selectConversation(id);
      announce(`Created ${chosen}`);
      if (!phone.value) {
        // After the next render: closing the sheet gives the focus back to its opener.
        setTimeout(focusComposer);
      }
    } catch (err) {
      setError((err as ApiError).message ?? String(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Sheet title="New conversation" onClose={close} class="create">
      <form onSubmit={submit}>
        <label class="field">
          <span class="form-label">Name (optional)</span>
          <input disabled={busy || !!created} value={name} placeholder={fallback} onInput={(e) => setName((e.target as HTMLInputElement).value)} autocomplete="off" spellcheck={false} />
        </label>
        <div class="field">
          <label class="form-label" for="create-cwd">
            Working directory
          </label>
          <div class="form-row">
            <input disabled={busy || !!created} id="create-cwd" class="mono" value={cwd} placeholder="Your home folder" onInput={(e) => setCwd((e.target as HTMLInputElement).value)} autocomplete="off" spellcheck={false} />
            {!phone.value && (
              <Button disabled={busy || !!created} class="choose-dir" onClick={() => void choose()}>
                Choose…
              </Button>
            )}
          </div>
        </div>
        <p class="muted">The working directory is fixed once created. You can change the model in the conversation.</p>
        {!created && (info.value?.capabilities ?? []).includes("resident.manage") && (
          <div class="resident-alternative">
            <span>{store.conversations.value.some((c) => c.resident) ? "Continue the ongoing conversation?" : "Looking for a single conversation that stays with you?"}</span>
            <Button type="button" variant="ghost" disabled={busy || !!name || cwd !== (current?.cwd ?? "")} onClick={() => { close(); void openResident(); }}>Open Resident</Button>
          </div>
        )}
        {(error || block) && <p class="error">{error || block}</p>}
        <div class="sheet-actions">
          <Button onClick={close}>Cancel</Button>
          <Button variant="primary" type="submit" disabled={busy || !!block}>
            {created ? "Retry opening" : "Create"}
          </Button>
        </div>
      </form>
    </Sheet>
  );
}
