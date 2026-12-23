// Model picker (spec §3.3): a compact popover over the daemon's catalog with
// the conversation's effort, and the composer chips that open it.
//
// The list is the catalog grouped by provider; the current model carries a
// check and the profile default a quiet tag, each exactly once. ↑/↓ move the
// highlight, Enter or a click applies; the Effort segment shows the levels of
// the highlighted model as the catalog reports them, and a click on a level
// applies it. A model with more than one context size has a Context row, which
// sets the size for the whole agent. Escape from anywhere and a click outside close the picker
// without a change; the outside click is consumed so it never lands on what
// lies beneath. Focus returns to the composer draft.

import { useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from "preact/hooks";
import type { CatalogModel, ContextSize, ModelSelection } from "../bridge/types";
import type { ProfileStore } from "../state/profile";
import { Chip, Icon, Tooltip } from "../ui";
import { filterModels, type Group } from "./fuzzy";
import "../ui/picker.css";
import { change, chooseContextSize, contextSizes, loadCatalog, loadContextSizes, outcomeOf, pendingSelection, seenSizeFailure, sizeKey } from "./state";

/** Closes the picker on screen: only one is open at a time (chip, ⌘⇧M or `/model`). */
let closeOpen: (() => void) | null = null;

export const footer = "Applies from the next run";

export interface PickerProps {
  store: ProfileStore;
  conversationID: string;
  /** The conversation's selection as the daemon reports it. */
  current: ModelSelection;
  /** The profile default (Info.default_model). */
  profileDefault: ModelSelection;
  initialQuery?: string;
  focus?: "model" | "thinking";
  /**
   * onClose closes the picker. refocus is false when focus already went
   * elsewhere (another surface, a newer picker): the parent must not take it back.
   */
  onClose: (refocus: boolean) => void;
  /** onChoose takes the choice instead of the conversation, for one that does not exist yet; conversationID is "". */
  onChoose?: (selection: ModelSelection) => void;
}

const same = (a: ModelSelection, m: CatalogModel) => a.provider === m.provider && a.model === m.id;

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

/**
 * withCurrent returns the groups with the current model in its provider's
 * group even when the catalog lacks it (an unlisted or failed catalog), so it
 * is always shown, once.
 */
export function withCurrent(groups: Group[], catalog: CatalogModel[], current: ModelSelection, query: string): Group[] {
  if (!current.model || query.trim() || catalog.some((m) => same(current, m))) {
    return groups;
  }
  const model: CatalogModel = { provider: current.provider, id: current.model, name: current.model, context_window: 0, input: [], reasoning: false };
  const at = groups.findIndex((g) => g.provider === current.provider);
  if (at >= 0) {
    return groups.map((g, i) => (i === at ? { ...g, models: [model, ...g.models] } : g));
  }
  return [{ provider: current.provider, models: [model] }, ...groups];
}

/** The effort a model takes, as the catalog reports it. */
export type EffortKind = { kind: "levels"; levels: string[] } | { kind: "none" } | { kind: "unknown" };

export function effortOf(m: CatalogModel | undefined): EffortKind {
  if (m?.thinking_levels?.length) {
    return { kind: "levels", levels: m.thinking_levels };
  }
  // Without levels, a model that does not reason takes no effort; for one
  // that does, only the provider knows and validates a typed value.
  return m && !m.reasoning && m.context_window > 0 ? { kind: "none" } : { kind: "unknown" };
}

/**
 * plan decides what applying model with the draft effort sends. model.set
 * keeps the current effort when it gets an empty one, so a model that cannot
 * take the current effort is refused here with the reason instead of being
 * sent, and nothing is chosen on the owner's behalf.
 */
export function plan(model: CatalogModel, draft: string, currentEffort: string): { thinking: string } | { refuse: string; pick?: true } {
  const effort = effortOf(model);
  const want = draft.trim();
  if (effort.kind === "levels") {
    if (!want || effort.levels.includes(want)) {
      return { thinking: want };
    }
    return { refuse: `${model.name} has no “${want}” effort. Choose one of its levels.`, pick: true };
  }
  if (effort.kind === "none") {
    if (want && want !== currentEffort) {
      return { refuse: `${model.name} has no effort setting.` };
    }
    if (currentEffort) {
      return { refuse: `${model.name} has no effort setting, and a model change keeps the current effort (${currentEffort}), so this switch would be refused.` };
    }
    return { thinking: "" };
  }
  return { thinking: want };
}

export const contextScope = "For all conversations of this agent with this model, from the next run.";
export const effortScope = "For this conversation, from the next run.";
export const newScope = "For the conversation your first message creates.";

/** sizesOf are the segments of the Context row, smallest first; a hand-made size stands between or beside the two. */
export function sizesOf(size: ContextSize): number[] {
  return [...new Set([size.standard, size.current, size.maximum!])].sort((a, b) => a - b);
}

/** sizeLabel is contextLabel, or the exact number where two sizes would read the same. */
function sizeLabel(tokens: number, all: number[]): string {
  return all.some((t) => t !== tokens && contextLabel(t) === contextLabel(tokens)) ? tokens.toLocaleString("en-US") : contextLabel(tokens);
}

/**
 * ContextRow chooses the context size of one model. Unlike the effort it
 * belongs to the agent, not to the conversation, so it applies at once and
 * leaves the picker open; its change and result live in state.ts, a failure in SizeFailure. The price
 * line shows while the chosen size reaches a higher price; a press on it shows
 * the factors, which a phone has no tooltip for.
 */
function ContextRow({ store, size, row }: { store: ProfileStore; size: ContextSize; row: { current: HTMLDivElement | null } }) {
  const id = useId();
  const key = sizeKey(size.provider, size.model);
  const change = contextSizes(store).changes.value[key];
  const busy = change?.status === "sending";
  const [exact, setExact] = useState(false);
  const sizes = sizesOf(size);

  function choose(tokens: number) {
    if (tokens !== size.current) {
      void chooseContextSize(store, size.provider, size.model, tokens === size.maximum ? "maximum" : "standard");
    }
  }

  function onKey(e: KeyboardEvent) {
    const step = e.key === "ArrowRight" || e.key === "ArrowDown" ? 1 : e.key === "ArrowLeft" || e.key === "ArrowUp" ? -1 : 0;
    const buttons = [...(row.current?.querySelectorAll<HTMLElement>("[role=radio]") ?? [])];
    if (step && buttons.length) {
      e.preventDefault();
      buttons[(buttons.indexOf(document.activeElement as HTMLElement) + step + buttons.length) % buttons.length].focus();
    }
  }

  const price = !!size.price_above && size.current > size.price_above;
  return (
    <div ref={row} class="picker-set" aria-busy={busy}>
      <span class="picker-label" id={`${id}-context`}>
        Context
      </span>
      <div class="picker-control">
        <div class="seg" role="radiogroup" aria-labelledby={`${id}-context`} aria-description={[contextScope, size.price_note].filter(Boolean).join(" ")} onKeyDown={onKey}>
          {sizes.map((tokens) => (
            <button
              type="button"
              role="radio"
              key={tokens}
              aria-checked={tokens === size.current}
              tabIndex={tokens === size.current ? 0 : -1}
              onMouseDown={(e) => e.preventDefault()}
              onClick={() => choose(tokens)}
            >
              <span class="t1">{sizeLabel(tokens, sizes)}</span>
            </button>
          ))}
        </div>
      </div>
      <Scope text={contextScope}>all conversations</Scope>
      {price && (
        <div class="picker-price">
          <Tooltip text={exact ? "" : size.price_note!}>
            <button type="button" aria-expanded={exact} onMouseDown={(e) => e.preventDefault()} onClick={() => setExact(!exact)}>
              API costs more above {contextLabel(size.price_above!)}.
            </button>
          </Tooltip>
          {exact && <p>{size.price_note}</p>}
        </div>
      )}
      {busy && (
        <p class="picker-price" role="status">
          Changing to {contextLabel(change.size === "maximum" ? size.maximum! : size.standard)}…
        </p>
      )}
    </div>
  );
}

/**
 * SizeFailure says why a size was not changed, or that this is not known. It
 * stands outside the Context row, which goes when the sizes are not known. A
 * failure has been seen once this goes.
 */
function SizeFailure({ store, model }: { store: ProfileStore; model: CatalogModel }) {
  const key = sizeKey(model.provider, model.id);
  const change = contextSizes(store).changes.value[key];
  const shown = change && change.status !== "sending" ? change : null;
  useEffect(() => () => seenSizeFailure(store, key), []);
  return shown ? (
    <p class="picker-note err" role="alert">
      {shown.status === "unknown" ? `It is not known whether the context size changed: ${shown.message}` : `Context size not changed: ${shown.message}`}
    </p>
  ) : null;
}

/** Scope names whom a row's setting is for; the tooltip says it in full. */
function Scope({ text, children }: { text: string; children: string }) {
  return (
    <span class="picker-scope">
      <Tooltip text={text}>
        <span>{children}</span>
      </Tooltip>
    </span>
  );
}

/** The composer draft the picker returns focus to, if any. */
const draftOf = (el: Element | null) => el?.closest(".composer")?.querySelector<HTMLTextAreaElement>("textarea") ?? null;

/**
 * swallowClick consumes the rest of a pointer press that dismissed the
 * picker (mousedown, mouseup, click), so it neither moves focus nor
 * activates what lies under the pointer.
 */
function swallowClick(): void {
  const types = ["mousedown", "mouseup", "click", "auxclick", "dblclick", "contextmenu"] as const;
  const eat = (e: Event) => {
    e.preventDefault();
    e.stopImmediatePropagation();
    if (e.type === "click" || e.type === "contextmenu") {
      done();
    }
  };
  // The press ends with pointerup; its click follows in the same task.
  const up = () => setTimeout(done, 0);
  const timer = setTimeout(done, 1500);
  function done() {
    clearTimeout(timer);
    types.forEach((t) => window.removeEventListener(t, eat, true));
    window.removeEventListener("pointerup", up, true);
    window.removeEventListener("pointercancel", up, true);
  }
  types.forEach((t) => window.addEventListener(t, eat, true));
  window.addEventListener("pointerup", up, true);
  window.addEventListener("pointercancel", up, true);
}

export function Picker(props: PickerProps) {
  const { store, conversationID, profileDefault } = props;
  const pending = pendingSelection(store, conversationID).value;
  const current = shownSelection(props.current, pending);
  const currentEffort = current.thinking ?? "";
  const outcome = outcomeOf(store, conversationID);
  // The conversation's unaccepted change, live: one sent from an earlier
  // opening (even one still sending) is highlighted with its effort until the
  // owner moves, so Enter retries it; its result shows here once it settles.
  const live = outcome.value;
  const final = live && live.status !== "sending" ? live : null;
  const [touched, setTouched] = useState(false);
  const shown = useRef<typeof live>(null);
  const id = useId();
  const [catalog, setCatalog] = useState<CatalogModel[]>([]);
  const [catalogError, setCatalogError] = useState("");
  const [query, setQuery] = useState(props.initialQuery ?? "");
  const [active, setActive] = useState(-1);
  const [chosenEffort, setEffort] = useState<string | null>(null);
  const effort = chosenEffort ?? ((!touched && live?.selection.thinking) || currentEffort);
  const [note, setNote] = useState("");
  const busy = live?.status === "sending";
  // A refusal of this picker's own choice comes first; otherwise the settled result of the unaccepted change.
  const message = note || final?.message || "";
  shown.current = note ? null : final;
  const root = useRef<HTMLDivElement>(null);
  const search = useRef<HTMLInputElement>(null);
  const segment = useRef<HTMLDivElement>(null);
  const context = useRef<HTMLDivElement>(null);
  const list = useRef<HTMLUListElement>(null);
  const draft = useRef<HTMLTextAreaElement | null>(null);
  const open = useRef(true);

  const onClose = useRef(props.onClose);
  onClose.current = props.onClose;
  /** finish closes the picker once; focus returns to the draft unless the parent placed it. */
  const finish = (refocus = true) => {
    if (!open.current) {
      return;
    }
    open.current = false;
    // A result this picker showed has been seen; one still on its way, or
    // one that arrived unseen, stays for the chips.
    if (shown.current && outcome.peek() === shown.current) {
      outcome.value = null;
    }
    onClose.current(refocus);
    const a = document.activeElement;
    if (refocus && (!a || a === document.body) && draft.current?.isConnected) {
      draft.current.focus();
    }
  };

  useLayoutEffect(() => {
    draft.current = draftOf(root.current);
  }, []);

  // On the start screen the picker opens below a composer in the middle of the
  // page: it takes only the room there, so its settings stay in the window.
  useLayoutEffect(() => {
    if (!props.onChoose) {
      return;
    }
    const pop = root.current!;
    const fit = () => pop.style.setProperty("--picker-room", `${Math.floor(window.innerHeight - pop.parentElement!.getBoundingClientRect().bottom)}px`);
    fit();
    window.addEventListener("resize", fit);
    return () => window.removeEventListener("resize", fit);
  }, []);

  useEffect(() => {
    const mine = () => finish(false);
    closeOpen?.();
    closeOpen = mine;
    const inside = (t: EventTarget | null) => t instanceof Node && !!root.current?.contains(t);
    const press = (e: PointerEvent) => {
      if (!inside(e.target)) {
        e.preventDefault();
        e.stopImmediatePropagation();
        swallowClick();
        finish();
      }
    };
    const key = (e: KeyboardEvent) => {
      if (e.key === "Escape" && !e.isComposing) {
        e.preventDefault();
        e.stopImmediatePropagation();
        finish();
      }
    };
    // Focus that moves elsewhere (another surface, a shortcut) closes the picker in place.
    const focus = (e: FocusEvent) => {
      if (e.target !== document.body && !inside(e.target)) {
        finish(false);
      }
    };
    window.addEventListener("pointerdown", press, true);
    window.addEventListener("keydown", key, true);
    window.addEventListener("focusin", focus, true);
    return () => {
      open.current = false;
      if (closeOpen === mine) {
        closeOpen = null;
      }
      window.removeEventListener("pointerdown", press, true);
      window.removeEventListener("keydown", key, true);
      window.removeEventListener("focusin", focus, true);
    };
  }, []);

  useEffect(() => {
    loadCatalog().then(setCatalog, (err) => setCatalogError(`Model catalog unavailable: ${err.message ?? err}`));
  }, []);
  useEffect(() => void loadContextSizes(store), [store]);
  const sizes = contextSizes(store).models.value;
  const sizeOf = (m: CatalogModel | undefined) => sizes?.find((s) => s.provider === m?.provider && s.model === m.id);
  const loaded = catalog.length > 0 || catalogError !== "";

  const groups = useMemo(() => withCurrent(filterModels(catalog, query), catalog, current, query), [catalog, query, current.provider, current.model]);
  const entries = useMemo(() => groups.flatMap((g) => g.models), [groups]);
  const target = !touched && live ? live.selection : current;
  const currentIndex = entries.findIndex((m) => same(target, m));
  // Before any move: the current model, or the best match of a query.
  const index = entries.length === 0 ? -1 : active < 0 ? (query.trim() ? 0 : Math.max(0, currentIndex)) : Math.min(active, entries.length - 1);
  const chosen = entries[index] as CatalogModel | undefined;
  const kind = effortOf(chosen);
  const levels = kind.kind === "levels" ? kind.levels : [];
  const checked = levels.includes(effort) ? effort : "";
  const size = sizeOf(chosen);

  useEffect(() => {
    if (!open.current) {
      return; // closed while the catalog loaded: focus is no longer the picker's
    } else if (props.focus !== "thinking") {
      search.current?.focus();
    } else if (loaded) {
      (segment.current?.querySelector<HTMLElement>("[tabindex='0'], input") ?? search.current)?.focus();
    }
  }, [loaded]);

  useLayoutEffect(() => {
    list.current?.querySelector(`[id="${id}-${index}"]`)?.scrollIntoView?.({ block: "nearest" });
  }, [index, loaded]);

  const move = (to: number) => {
    setActive(to);
    setTouched(true);
    setNote("");
  };

  async function apply(model = chosen, draftEffort = effort) {
    if (!model || busy) {
      return;
    }
    const decided = plan(model, draftEffort, currentEffort);
    if ("refuse" in decided) {
      setNote(decided.refuse);
      if (decided.pick) {
        segment.current?.querySelector<HTMLElement>("[tabindex='0']")?.focus();
      }
      return;
    }
    if (props.onChoose) {
      props.onChoose({ provider: model.provider, model: model.id, thinking: decided.thinking });
      finish();
      return;
    }
    if (!live && same(current, model) && (decided.thinking === "" || decided.thinking === currentEffort)) {
      finish(); // nothing changes, and no earlier change is unresolved
      return;
    }
    setNote("");
    const result = await change(store, conversationID, { provider: model.provider, model: model.id, thinking: decided.thinking });
    if (!open.current) {
      return; // closed meanwhile: the chips show what became of it
    }
    if ("ok" in result) {
      finish();
    } // otherwise the live outcome shows the result
  }

  function onSearchKey(e: KeyboardEvent) {
    if ((e.key === "ArrowDown" || e.key === "ArrowUp") && entries.length) {
      e.preventDefault();
      const step = e.key === "ArrowDown" ? 1 : -1;
      move((index + step + entries.length) % entries.length);
    } else if (e.key === "Enter" && !e.isComposing) {
      e.preventDefault();
      void apply();
    }
  }

  function onSegmentKey(e: KeyboardEvent) {
    const step = e.key === "ArrowRight" || e.key === "ArrowDown" ? 1 : e.key === "ArrowLeft" || e.key === "ArrowUp" ? -1 : 0;
    if (step && levels.length) {
      e.preventDefault();
      const n = levels.length;
      const at = levels.indexOf(checked);
      const next = at < 0 ? levels[step > 0 ? 0 : n - 1] : levels[(at + step + n) % n];
      setEffort(next);
      setNote("");
      segment.current?.querySelector<HTMLElement>(`[data-level="${next}"]`)?.focus();
    } else if (e.key === "Enter" && !e.isComposing) {
      e.preventDefault();
      void apply();
    }
  }

  // Tab cycles between the search field, the effort control and the context size.
  function onKey(e: KeyboardEvent) {
    if (e.key !== "Tab" || !root.current) {
      return;
    }
    const stops = [search.current, segment.current?.querySelector<HTMLElement>("[tabindex='0'], input"), ...(context.current?.querySelectorAll<HTMLElement>("[tabindex='0'], .picker-price button") ?? [])].filter((x): x is HTMLElement => !!x);
    const active = document.activeElement as HTMLElement;
    // Any segment stands for its control.
    const at = stops.findIndex((s) => s === active || s.closest("[role=radiogroup]")?.contains(active));
    e.preventDefault();
    stops[(at + (e.shiftKey ? -1 : 1) + stops.length) % stops.length]?.focus();
  }

  const isDefault = (m: CatalogModel) => !!profileDefault.model && same(profileDefault, m);
  let row = 0;
  const renderRow = (m: CatalogModel) => {
    const i = row++;
    const isCurrent = same(current, m);
    // Until this agent's sizes are read none is shown: the catalog has only the standard ones.
    const window = sizes ? (sizeOf(m)?.current ?? m.context_window) : 0;
    return (
      <li
        key={`${m.provider}/${m.id}`}
        id={`${id}-${i}`}
        role="option"
        aria-selected={i === index}
        aria-checked={isCurrent}
        class={["picker-row", i === index && "active", isCurrent && "current"].filter(Boolean).join(" ")}
        onMouseDown={(e) => e.preventDefault()}
        onClick={() => {
          move(i);
          void apply(m);
        }}
      >
        <span class="picker-check" aria-hidden="true">
          {isCurrent && <Icon name="check" size={14} />}
        </span>
        <span class="picker-name">{m.name}</span>
        {m.name !== m.id && <span class="picker-id">{m.id}</span>}
        {isDefault(m) && <span class="picker-tag">Default</span>}
        {window > 0 && (
          <span class="picker-context" aria-label={`${contextLabel(window)} context`}>
            {contextLabel(window)}
          </span>
        )}
      </li>
    );
  };

  return (
    <div ref={root} class="pop picker" role="dialog" aria-label="Model and effort" aria-busy={busy} onKeyDown={onKey}>
      <label class="picker-field">
        <Icon name="search" size={14} />
        <input
          ref={search}
          class="picker-search"
          type="text"
          role="combobox"
          aria-label="Search models"
          aria-expanded="true"
          aria-autocomplete="list"
          aria-controls={`${id}-list`}
          aria-activedescendant={index >= 0 ? `${id}-${index}` : undefined}
          placeholder="Search models"
          spellcheck={false}
          autocomplete="off"
          value={query}
          onInput={(e) => {
            setQuery(e.currentTarget.value);
            move(-1);
          }}
          onKeyDown={onSearchKey}
        />
      </label>
      <ul ref={list} id={`${id}-list`} role="listbox" aria-label="Models" class="picker-list">
        {groups.map((g) => (
          <li role="presentation" key={g.provider}>
            <div class="picker-provider" aria-hidden="true">
              {g.provider}
            </div>
            <ul role="group" aria-label={g.provider}>
              {g.models.map(renderRow)}
            </ul>
          </li>
        ))}
      </ul>
      {!loaded && <p class="picker-empty">Loading models…</p>}
      {loaded && entries.length === 0 && <p class="picker-empty">{query.trim() ? "No matching models" : "No models"}</p>}
      {catalogError && <p class="picker-note">{catalogError}</p>}
      <div class="picker-set picker-thinking" ref={segment}>
        <span class="picker-label" id={`${id}-effort`}>
          Effort
        </span>
        <div class="picker-control">
          {kind.kind === "levels" ? (
            <div class="seg" role="radiogroup" aria-labelledby={`${id}-effort`} aria-description={props.onChoose ? newScope : effortScope} onKeyDown={onSegmentKey}>
              {levels.map((l) => (
                <button
                  type="button"
                  role="radio"
                  data-level={l}
                  aria-checked={l === checked}
                  tabIndex={l === checked || (!checked && l === levels[0]) ? 0 : -1}
                  onMouseDown={(e) => e.preventDefault()}
                  onClick={() => {
                    setEffort(l);
                    void apply(chosen, l);
                  }}
                >
                  <span class="t1">{l}</span>
                </button>
              ))}
            </div>
          ) : kind.kind === "none" ? (
            <span class="picker-muted">{chosen ? "Not adjustable for this model" : ""}</span>
          ) : (
            <input
              class="picker-effort-input"
              aria-labelledby={`${id}-effort`}
              placeholder={currentEffort ? `Keep ${currentEffort}` : "Provider default"}
              spellcheck={false}
              autocomplete="off"
              value={effort}
              onInput={(e) => {
                setEffort(e.currentTarget.value);
                setNote("");
              }}
              onKeyDown={onSegmentKey}
            />
          )}
        </div>
        {chosen && kind.kind !== "none" && <Scope text={props.onChoose ? newScope : effortScope}>{props.onChoose ? "new conversation" : "this conversation"}</Scope>}
      </div>
      {size?.maximum && <ContextRow key={`${size.provider}/${size.model}`} store={store} size={size} row={context} />}
      {chosen && <SizeFailure key={`size:${chosen.provider}/${chosen.id}`} store={store} model={chosen} />}
      {busy && (
        <p class="picker-note" role="status">
          {`Changing to ${live!.selection.model}${live!.selection.thinking ? ` · ${live!.selection.thinking}` : ""}…`}
        </p>
      )}
      {message && (
        <p class="picker-error" role="alert">
          {message}
        </p>
      )}
      {!props.onChoose && !size?.maximum && <p class="picker-footer">{footer}</p>}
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
 * ModelChips are the composer's model and effort chips. They show the
 * selection the next run will use; a pending one is underlined (dotted) until
 * the conversation's next run.started. The effort chip drops first when the
 * composer is narrow; the picker's effort control stays reachable. A chip
 * press while the picker is open only closes it. A change sent from a picker
 * that closed before the daemon answered shows on the model chip: dimmed
 * while sending, then with an alert and the reason until the picker is opened.
 */
export function ModelChips(props: ModelChipsProps) {
  const pending = pendingSelection(props.store, props.conversationID).value;
  const outcome = outcomeOf(props.store, props.conversationID).value;
  const shown = shownSelection(props.current, pending);
  const [open, setOpen] = useState<"model" | "thinking" | null>(null);
  const opener = useRef<HTMLButtonElement | null>(null);
  const target = outcome && `${outcome.selection.model}${outcome.selection.thinking ? ` · ${outcome.selection.thinking}` : ""}`;
  // A change the picker sent and no longer shows: sending, or a result to open the picker for.
  const status = !outcome || open ? null : outcome.status === "sending" ? `Changing to ${target}…` : outcome.status === "unknown" ? `Unconfirmed change to ${target}: ${outcome.message}` : `Not changed to ${target}: ${outcome.message}`;
  const chip = (focus: "model" | "thinking", label: string, tip: string) => (
    <Chip
      label={label}
      icon={focus === "model" && outcome && !open && outcome.status !== "sending" ? "alert" : undefined}
      class={[`chip-${focus}`, focus === "thinking" && "opt", pending && "pending", status && (outcome!.status === "sending" ? "applying" : "unresolved")].filter(Boolean).join(" ")}
      tip={status ?? (pending ? `${tip} · applies from the next run` : tip)}
      aria-haspopup="dialog"
      aria-description={status ?? undefined}
      on={open === focus}
      onClick={(e) => {
        opener.current = e.currentTarget;
        setOpen(focus);
      }}
    />
  );
  return (
    <>
      {chip("model", shown.model || "Default model", `Model: ${shown.provider ? `${shown.provider}/` : ""}${shown.model || "default"}`)}
      {chip("thinking", shown.thinking || "Default effort", `Effort: ${shown.thinking || "default"}`)}
      {open && (
        <Picker
          store={props.store}
          conversationID={props.conversationID}
          current={props.current}
          profileDefault={props.profileDefault}
          focus={open}
          onClose={(refocus) => {
            setOpen(null);
            if (refocus) {
              (draftOf(opener.current) ?? opener.current)?.focus();
            }
          }}
        />
      )}
    </>
  );
}
