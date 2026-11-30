// Model picker (spec §3.3): a searchable popover over the daemon's catalog
// with a thinking segment, and the composer chips that open it.

import { useEffect, useId, useMemo, useRef, useState } from "preact/hooks";
import type { CatalogModel, ModelSelection } from "../bridge/types";
import { isStale } from "../bridge/wails";
import type { ProfileStore } from "../state/profile";
import { Chip } from "../ui";
import { filterModels } from "./fuzzy";
import "../ui/picker.css";
import { commit, loadCatalog, pendingSelection, type Attempt } from "./state";

/** Closes the picker on screen: only one is open at a time (chip, ⌘⇧M or `/model`). */
let closeOpen: (() => void) | null = null;

export const footer = "Applies from the next run · catalog presence does not prove access";

export interface PickerProps {
  store: ProfileStore;
  conversationID: string;
  /** The conversation's selection as the daemon reports it. */
  current: ModelSelection;
  /** The profile default (Info.default_model). */
  profileDefault: ModelSelection;
  initialQuery?: string;
  focus?: "model" | "thinking";
  onClose: () => void;
}

interface Entry {
  model: CatalogModel;
  pin?: string;
}

const same = (a: ModelSelection, m: CatalogModel) => a.provider === m.provider && a.model === m.id;

function lookup(catalog: CatalogModel[], s: ModelSelection): CatalogModel {
  return catalog.find((m) => same(s, m)) ?? { provider: s.provider, id: s.model, name: s.model, context_window: 0, input: [], reasoning: false };
}

/** contextLabel renders a context window as 200k or 1M. */
export function contextLabel(tokens: number): string {
  if (tokens >= 1_000_000) {
    return `${+(tokens / 1_000_000).toFixed(1)}M`;
  }
  return `${Math.round(tokens / 1000)}k`;
}

/** shownSelection is what the next run will use: the pending selection over the reported one. */
export function shownSelection(current: ModelSelection, pending: ModelSelection | null): ModelSelection {
  return pending ? { ...pending, thinking: pending.thinking || current.thinking } : current;
}

export function Picker(props: PickerProps) {
  const { store, conversationID, profileDefault, onClose } = props;
  const pending = pendingSelection(store, conversationID).value;
  const current = shownSelection(props.current, pending);
  const id = useId();
  const [catalog, setCatalog] = useState<CatalogModel[]>([]);
  const [catalogError, setCatalogError] = useState("");
  const [query, setQuery] = useState(props.initialQuery ?? "");
  const [active, setActive] = useState(0);
  const [thinking, setThinking] = useState(current.thinking ?? "");
  const [note, setNote] = useState("");
  const [busy, setBusy] = useState(false);
  const attempt = useRef<Attempt>({ key: "", requestID: "" });
  const search = useRef<HTMLInputElement>(null);
  const segment = useRef<HTMLDivElement>(null);

  const close = useRef(onClose);
  close.current = onClose;
  useEffect(() => {
    const mine = () => close.current();
    closeOpen?.();
    closeOpen = mine;
    return () => {
      if (closeOpen === mine) {
        closeOpen = null;
      }
    };
  }, []);

  useEffect(() => {
    loadCatalog().then(setCatalog, (err) => setCatalogError(`Model catalog unavailable: ${err.message ?? err}`));
  }, []);
  // The thinking segment exists only once the catalog says which kind it is.
  const loaded = catalog.length > 0 || catalogError !== "";
  useEffect(() => {
    if (props.focus !== "thinking") {
      search.current?.focus();
    } else if (loaded) {
      segment.current?.querySelector<HTMLElement>("[tabindex='0'], input")?.focus();
    }
  }, [loaded]);

  const groups = useMemo(() => filterModels(catalog, query), [catalog, query]);
  const pinned = useMemo<Entry[]>(() => {
    if (query.trim()) {
      return [];
    }
    const entries: Entry[] = [{ model: lookup(catalog, current), pin: "Current" }];
    if (same(profileDefault, entries[0].model)) {
      entries[0].pin = "Current · default";
    } else if (profileDefault.model) {
      entries.push({ model: lookup(catalog, profileDefault), pin: "Default" });
    }
    return entries;
  }, [catalog, query, current.provider, current.model, profileDefault.provider, profileDefault.model]);
  const entries: Entry[] = [...pinned, ...groups.flatMap((g) => g.models.map((model) => ({ model })))];
  const index = Math.min(active, entries.length - 1);
  const chosen = entries[index]?.model;
  const levels = chosen?.thinking_levels ?? [];
  const level = levels.length ? (levels.includes(thinking) ? thinking : "") : thinking;

  async function apply(model = chosen) {
    if (!model || busy) {
      return;
    }
    const thinkingLevel = model === chosen ? level : (model.thinking_levels ?? []).includes(thinking) ? thinking : "";
    setBusy(true);
    const result = await commit(store, conversationID, { provider: model.provider, model: model.id, thinking: thinkingLevel.trim() }, attempt.current);
    setBusy(false);
    if ("ok" in result) {
      onClose();
    } else if ("unknown" in result) {
      setNote("Outcome unknown. Press Enter to try again; the same request id will not apply twice.");
    } else if (!isStale(result.error)) {
      setNote(result.error.message);
    }
  }

  function onSearchKey(e: KeyboardEvent) {
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      const step = e.key === "ArrowDown" ? 1 : -1;
      setActive((index + step + entries.length) % entries.length);
    } else if (e.key === "Enter" && !e.isComposing) {
      e.preventDefault();
      void apply();
    }
  }

  function onKey(e: KeyboardEvent) {
    if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      onClose();
    }
  }

  function onSegmentKey(e: KeyboardEvent) {
    if (e.key === "ArrowRight" || e.key === "ArrowLeft") {
      e.preventDefault();
      const n = levels.length;
      const at = levels.indexOf(level);
      const right = e.key === "ArrowRight";
      const next = at < 0 ? levels[right ? 0 : n - 1] : levels[(at + (right ? 1 : n - 1)) % n];
      setThinking(next);
      segment.current?.querySelector<HTMLElement>(`[data-level="${next}"]`)?.focus();
    } else if (e.key === "Enter" && !e.isComposing) {
      e.preventDefault();
      void apply();
    }
  }

  let row = 0;
  const renderEntry = (entry: Entry) => {
    const i = row++;
    const m = entry.model;
    return (
      <li
        id={`${id}-${i}`}
        role="option"
        aria-selected={i === index}
        class={i === index ? "picker-row active" : "picker-row"}
        onMouseDown={(e) => e.preventDefault()}
        onClick={() => {
          setActive(i);
          void apply(m);
        }}
      >
        <span class="picker-name">{m.name}</span>
        {entry.pin && <span class="picker-pin">{entry.pin}</span>}
        <span class="picker-id mono">{`${m.provider}/${m.id}`}</span>
        {m.context_window > 0 && <span class="picker-context">{contextLabel(m.context_window)}</span>}
        {m.reasoning && <span class="picker-reasoning">reasoning</span>}
        {m.input.includes("image") && <span class="picker-image">image</span>}
      </li>
    );
  };

  return (
    <div class="pop picker" role="dialog" aria-label="Choose model" onKeyDown={onKey}>
      <input
        ref={search}
        class="picker-search"
        role="combobox"
        aria-label="Search models"
        aria-expanded="true"
        aria-controls={`${id}-list`}
        aria-activedescendant={entries.length ? `${id}-${index}` : undefined}
        placeholder="Search models…"
        value={query}
        onInput={(e) => {
          setQuery(e.currentTarget.value);
          setActive(0);
        }}
        onKeyDown={onSearchKey}
      />
      <ul id={`${id}-list`} role="listbox" aria-label="Models" class="picker-list">
        {pinned.length > 0 && (
          <li role="presentation">
            <ul role="group" aria-label="Pinned">
              {pinned.map(renderEntry)}
            </ul>
          </li>
        )}
        {groups.map((g) => (
          <li role="presentation" key={g.provider}>
            <div class="picker-provider" aria-hidden="true">
              {g.provider}
            </div>
            <ul role="group" aria-label={g.provider}>
              {g.models.map((model) => renderEntry({ model }))}
            </ul>
          </li>
        ))}
      </ul>
      {entries.length === 0 && <p class="picker-empty">No matching models</p>}
      <div class="picker-thinking" ref={segment}>
        {levels.length > 0 ? (
          <div role="radiogroup" aria-label="Thinking" onKeyDown={onSegmentKey}>
            {levels.map((l) => (
              <button
                type="button"
                role="radio"
                data-level={l}
                aria-checked={l === level}
                tabIndex={l === level || (!level && l === levels[0]) ? 0 : -1}
                onClick={() => setThinking(l)}
              >
                {l}
              </button>
            ))}
          </div>
        ) : (
          <input
            aria-label="Thinking"
            placeholder="Thinking level (empty keeps the current one)"
            value={thinking}
            onInput={(e) => setThinking(e.currentTarget.value)}
            onKeyDown={onSegmentKey}
          />
        )}
      </div>
      {catalogError && <p class="picker-note">{catalogError}</p>}
      {note && (
        <p class="picker-error" role="alert">
          {note}
        </p>
      )}
      <p class="picker-footer">{footer}</p>
    </div>
  );
}

export interface ModelChipsProps {
  store: ProfileStore;
  conversationID: string;
  current: ModelSelection;
  profileDefault: ModelSelection;
}

/**
 * ModelChips are the composer's model and thinking chips. They show the
 * selection the next run will use; a pending one is underlined (dotted) until
 * the conversation's next run.started. The thinking chip drops first when the
 * composer is narrow; the picker's thinking segment stays reachable.
 */
export function ModelChips(props: ModelChipsProps) {
  const pending = pendingSelection(props.store, props.conversationID).value;
  const shown = shownSelection(props.current, pending);
  const [open, setOpen] = useState<"model" | "thinking" | null>(null);
  const opener = useRef<HTMLButtonElement | null>(null);
  const chip = (focus: "model" | "thinking", label: string) => (
    <Chip
      label={label}
      class={[`chip-${focus}`, focus === "thinking" && "opt", pending && "pending"].filter(Boolean).join(" ")}
      tip={pending ? `${label} · applies from the next run` : label}
      aria-haspopup="dialog"
      on={open === focus}
      onClick={(e) => {
        opener.current = e.currentTarget;
        setOpen(focus);
      }}
    />
  );
  return (
    <>
      {chip("model", shown.model || "default model")}
      {chip("thinking", shown.thinking || "default thinking")}
      {open && (
        <Picker
          store={props.store}
          conversationID={props.conversationID}
          current={props.current}
          profileDefault={props.profileDefault}
          focus={open}
          onClose={() => {
            setOpen(null);
            opener.current?.focus();
          }}
        />
      )}
    </>
  );
}
