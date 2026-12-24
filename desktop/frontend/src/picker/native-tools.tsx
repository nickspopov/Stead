// The chip and menu of the claude CLI's own tools, beside the model chips of a
// claude-cli conversation. The menu has a fixed size, and a row keeps its place
// while the menu is open, so nothing moves under the pointer when the
// connectors arrive.

import type { ComponentChildren } from "preact";
import { useEffect, useRef, useState } from "preact/hooks";
import type { Conversation, NativeTool } from "../bridge/types";
import { info } from "../shell/data";
import { mutationBlock } from "../shell/state";
import type { ProfileStore } from "../state/profile";
import { Chip, Icon, Popover } from "../ui";
import "../ui/native.css";
import { connectorPrefix, dropTool, lookForConnectors, lookForTools, nativeProvider, offersOf, readTools, retryTool, seenToolFailure, setTool, toolsOf, watchTools } from "./tools";
import { shownSelection } from "./picker";
import { pendingSelection } from "./state";

const known: Record<string, string> = { Artifact: "Artifacts and Claude Design", WebSearch: "Web search" };
export const labelOf = (name: string) => known[name] ?? (name.startsWith(connectorPrefix) ? name.slice(connectorPrefix.length) : name);
const isConnector = (name: string) => name.startsWith(connectorPrefix);

export const nativeToolsOn = () => (info.value?.capabilities ?? []).includes("native_tools.set");

const menuHeight = 440;

interface MenuProps {
  store: ProfileStore;
  tools: string[];
  /** Nothing can be changed now; notice says why. */
  locked?: boolean;
  /** The tool whose change is on its way. */
  busy?: string;
  footer: string;
  /** What to say above the footer, with its actions. */
  notice?: ComponentChildren;
  onSet: (name: string, on: boolean) => void;
}

/** act runs what a button that goes away stands for; the menu keeps the focus, and with it the arrow keys. */
function act(e: Event, run: () => void) {
  (e.currentTarget as HTMLElement).closest<HTMLElement>(".native-pop")?.focus();
  run();
}

/** useKept is the names seen since the menu opened, in the order in which they came. */
function useKept(names: string[]): string[] {
  const kept = useRef<string[]>([]);
  for (const name of names) {
    if (!kept.current.includes(name)) {
      kept.current.push(name);
    }
  }
  return kept.current;
}

function Rows({ store, tools, locked, busy, footer, notice, onSet }: MenuProps) {
  const { builtins, connectors } = offersOf(store);
  const [all, setAll] = useState(false);
  useEffect(() => {
    if (!builtins.tools.peek()) {
      void lookForTools(store);
    }
    void lookForConnectors(store); // again each time: the owner may have signed in meanwhile
  }, [store]);
  const offered = builtins.tools.value;
  const found = connectors.tools.value;
  const [first] = useState(() => [...new Set([...Object.keys(known), ...tools.filter((n) => !isConnector(n))])]);
  const others = (names: string[]) => names.filter((n) => !isConnector(n) && !first.includes(n));
  // Turned on since the menu opened, here or elsewhere: these stay when the others fold.
  const chosen = useKept(others(tools));
  const rest = [...new Set([...others((offered ?? []).map((t) => t.name)), ...chosen])];
  const folded = rest.length - chosen.length;
  const ready = (t: NativeTool) => !t.sign_in && !t.unavailable;
  const accounts = useKept([...tools.filter(isConnector), ...(found ?? []).filter(ready).map((t) => t.name), ...(found ?? []).map((t) => t.name)]);

  const row = (name: string) => {
    const on = tools.includes(name);
    const connector = isConnector(name);
    const list = connector ? found : offered;
    const tool = list?.find((t) => t.name === name);
    const missing = !list ? "" : !tool ? "Not offered now" : tool.sign_in ? "Sign in on claude.ai" : tool.unavailable ? "Not available now" : "";
    // A tool that is on can always be turned off.
    const off = locked || (!!busy && busy !== name) || (!!missing && !on);
    const label = labelOf(name);
    return (
      <button
        type="button"
        key={name}
        role="menuitemcheckbox"
        aria-checked={on}
        aria-disabled={off}
        aria-busy={busy === name}
        tabIndex={-1}
        class="mi native-row"
        data-tool={name}
        onClick={() => !off && !busy && onSet(name, !on)}
      >
        <span class="chk">{on && <Icon name="check" size={14} />}</span>
        <span class="native-l">{label}</span>
        {missing ? <span class="native-n">{missing}</span> : !connector && label !== name && <span class="native-n">{name}</span>}
      </button>
    );
  };
  /** A list that could not be read, in one row. */
  const failed = (text: string, error: string, retry: () => void) => (
    <button type="button" role="menuitem" tabIndex={-1} class="mi native-failed" aria-label={`${text}: ${error}. Retry`} onClick={(e) => act(e, retry)}>
      <span class="chk" />
      <span class="native-l">
        {text}: {error}
      </span>
      <span class="native-retry">Retry</span>
    </button>
  );
  const looking = (text: string) => (
    <p class="mi native-wait">
      <span class="chk" />
      {text}
    </p>
  );
  const reading = connectors.looking.value;
  return (
    <>
      <p class="sr-only" role="status">
        {reading ? "Looking for connectors" : connectors.error.value ? "Connectors not read" : found ? `${found.length} connectors found` : ""}
      </p>
      <div class="native-list" role="menu" aria-label="Tools">
        <div role="group" aria-label="Tools of the claude CLI">
          <div class="native-h" aria-hidden="true">
            Claude’s own tools
          </div>
          {first.map(row)}
          {builtins.error.value ? (
            failed("Other tools not read", builtins.error.value, () => void lookForTools(store))
          ) : !offered ? (
            looking("Looking for other tools…")
          ) : (
            folded > 0 && (
              <button type="button" role="menuitem" aria-expanded={all} tabIndex={-1} class="mi native-more" onClick={() => setAll(!all)}>
                <span class="chk">
                  <Icon name={all ? "chevronDown" : "chevronRight"} size={12} />
                </span>
                <span class="native-l">{all ? "Fewer" : `${folded} more`}</span>
              </button>
            )
          )}
          {(all ? rest : chosen).map(row)}
        </div>
        <div role="group" aria-label="Connectors of your Claude account">
          <div class="menu-group" aria-hidden="true">
            Connectors of your Claude account
          </div>
          {accounts.map(row)}
          {connectors.error.value
            ? failed(found ? "Connectors not read again" : "Connectors not read", connectors.error.value, () => void lookForConnectors(store))
            : reading || !found
              ? looking(found ? "Looking for changes…" : "Looking for connectors…")
              : !accounts.length && <p class="mi native-wait">None. Add them on claude.ai.</p>}
        </div>
      </div>
      {notice && <div class="native-note">{notice}</div>}
      <p class="native-f">{footer}</p>
    </>
  );
}

interface ToolsProps extends MenuProps {
  /** The change so far, for the closed chip. */
  status?: { text: string; icon: boolean };
  pending?: boolean;
  disabled?: boolean;
  onClose?: () => void;
}

function Tools(props: ToolsProps) {
  const [chip, setChip] = useState<HTMLButtonElement | null>(null);
  const { tools, status, pending } = props;
  const tip = `Claude’s own tools: ${tools.length ? tools.map(labelOf).join(", ") : "none"}`;
  const shown = chip ? undefined : status;
  const close = () => {
    const a = document.activeElement;
    // As from the model menu, focus goes back to the draft, unless the owner has put it elsewhere.
    if (!a || a === document.body || a.closest(".native-pop")) {
      (chip?.closest(".composer")?.querySelector<HTMLElement>("textarea") ?? chip)?.focus();
    }
    setChip(null);
    props.onClose?.();
  };
  const onKeyDown = (e: KeyboardEvent) => {
    const root = e.currentTarget as HTMLElement;
    const rows = [...root.querySelectorAll<HTMLElement>("button")];
    const at = rows.indexOf(document.activeElement as HTMLElement);
    const down = e.key === "ArrowDown" || (e.key === "Tab" && !e.shiftKey);
    const up = e.key === "ArrowUp" || (e.key === "Tab" && e.shiftKey);
    const next = down ? at + 1 : up ? (at < 0 ? rows.length : at) - 1 : e.key === "Home" ? 0 : e.key === "End" ? rows.length - 1 : null;
    if (next !== null && rows.length) {
      e.preventDefault();
      e.stopPropagation();
      rows[(next + rows.length) % rows.length].focus();
    }
  };
  return (
    <>
      <Chip
        class={["chip-native", pending && "pending", shown && (shown.icon ? "unresolved" : "applying")].filter(Boolean).join(" ")}
        icon={shown?.icon ? "alert" : undefined}
        label={tools.length ? `Tools · ${tools.length}` : "Tools"}
        tip={shown?.text ?? (pending ? `${tip} · applies from the next run` : tip)}
        aria-description={shown?.text}
        aria-haspopup="dialog"
        on={!!chip}
        disabled={props.disabled}
        onClick={(e) => (chip ? close() : setChip(e.currentTarget))}
      />
      {chip && (
        <Popover label="Claude’s own tools" anchor={chip} side="top" class="native-pop" fixed={{ height: menuHeight, clear: chip.closest<HTMLElement>(".composer") ?? chip }} onKeyDown={onKeyDown} onClose={close}>
          <Rows {...props} />
        </Popover>
      )}
    </>
  );
}

/** NativeTools is the chip of a conversation or subagent; nothing on another provider, where its list waits unused. */
export function NativeTools({ store, conversation }: { store: ProfileStore; conversation: Conversation }) {
  const { provider } = shownSelection(conversation.model, pendingSelection(store, conversation.id).value);
  return provider === nativeProvider && nativeToolsOn() ? <Live key={conversation.id} store={store} conversation={conversation} /> : null;
}

function Live({ store, conversation }: { store: ProfileStore; conversation: Conversation }) {
  const { id, active } = conversation;
  const state = toolsOf(store, id);
  useEffect(() => {
    state.tools.value = null; // read when it was last on screen; the list of conversations is newer
    return watchTools(store, id);
  }, [store, id]);
  const change = state.change.value;
  const read = state.tools.value;
  const error = state.error.value;
  const verb = change && `${labelOf(change.name)} ${change.on ? "on" : "off"}`;
  const told = [
    change?.status === "unknown" ? `Not known whether this was done: ${verb}. ${change.message}` : change?.status === "failed" ? `Not done: ${verb}. ${change.message}` : "",
    error && `The tools of this conversation could not be read: ${error}`,
  ].filter(Boolean);
  const paused = mutationBlock.value;
  const button = (label: string, run: () => void) => (
    <button type="button" class="btn sm" disabled={!!paused} onClick={(e) => act(e, run)}>
      {label}
    </button>
  );
  const notice = paused ? (
    <p role="status">{paused}</p>
  ) : told.length ? (
    <>
      <div role="alert">
        {told.map((line) => (
          <p key={line}>{line}</p>
        ))}
      </div>
      {change?.status === "unknown" && button("Try again", () => void retryTool(store, id, active))}
      {change?.status === "unknown" && button("Leave it", () => dropTool(store, id))}
      {error && change?.status !== "unknown" && button("Retry", () => void readTools(store, id))}
    </>
  ) : undefined;
  return (
    <Tools
      store={store}
      tools={read ?? conversation.native_tools ?? []}
      locked={!!paused || change?.status === "unknown" || !!error || !read}
      busy={change?.status === "sending" ? change.name : undefined}
      status={told.length ? { text: told.join(" "), icon: true } : change ? { text: `Turning ${verb}…`, icon: false } : undefined}
      pending={state.pending.value && active}
      footer={active ? "Applies from the next run; this one keeps its tools" : "Applies from the next message"}
      notice={notice}
      onSet={(name, on) => void setTool(store, id, name, on, active)}
      onClose={() => seenToolFailure(store, id)}
    />
  );
}

/** StartTools chooses the tools that a new conversation is created with. */
export function StartTools({ store, provider, tools, disabled, onChange }: { store: ProfileStore; provider: string; tools: string[]; disabled: boolean; onChange: (tools: string[]) => void }) {
  if (provider !== nativeProvider || !nativeToolsOn()) {
    return null;
  }
  return (
    <Tools store={store} tools={tools} disabled={disabled} footer="Applies from the next message" onSet={(name, on) => onChange(on ? [...tools, name] : tools.filter((n) => n !== name))} />
  );
}
