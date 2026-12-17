import { useLayoutEffect, useRef, useState } from "preact/hooks";
import { Icon } from "../ui/icons";
import { Popover } from "../ui/Popover";
import { chatStore, jumpChat } from "../transcript/resident-chat";
import { residentView } from "../transcript/resident-mode";
import { reading, readingKey } from "../transcript/reading";

// Only index bubbles from the window the reader can already see. In particular,
// never pull Activity events into a Resident's Chat or mark earlier pages seen.
function outline(root: HTMLElement) {
  const entries = [];
  for (const row of root.querySelectorAll<HTMLElement>(".item[data-key]")) {
    const owner = row.querySelector<HTMLElement>(":scope > .owner");
    if (!owner) continue;
    const bubble = owner.querySelector(".bubble:not(.board-action), .board-action > b");
    const text = bubble?.textContent?.trim().replace(/\s+/g, " ") || "Attachment";
    const time = owner.querySelector(".cap .time")?.textContent ?? "";
    entries.push({ row, text, time });
  }
  return entries.reverse();
}

type Props = { profile: string; id: string; resident: boolean; scroll: { current: HTMLElement | null } };

export function Outline({ profile, id, resident, scroll }: Props) {
  const trigger = useRef<HTMLButtonElement>(null);
  const [items, setItems] = useState<ReturnType<typeof outline> | null>(null);
  const [query, setQuery] = useState("");
  const view = resident ? residentView(profile, id) : null;
  const detached = view === "chat" ? chatStore(profile, id).detached.value : null;
  useLayoutEffect(() => { setItems(null); }, [view, detached]);
  const hits = items?.filter((item) => item.text.toLowerCase().includes(query.trim().toLowerCase()));
  const jump = (row: HTMLElement) => {
    setItems(null);
    if (!scroll.current?.contains(row)) return;
    if (view === "chat") {
      void jumpChat(chatStore(profile, id), row.dataset.key!);
    } else {
      reading(readingKey(profile, id)).reveal(row);
      if (!window.matchMedia?.("(prefers-reduced-motion: reduce)").matches) {
        row.querySelector(".bubble")?.animate?.([{ boxShadow: "var(--focus-inset)" }, { boxShadow: "none" }], 1500);
      }
    }
  };
  return (
    <>
      <button type="button" class="outline-trigger" ref={trigger} aria-haspopup="dialog" aria-expanded={!!items}
        aria-label="Conversation outline" onClick={() => {
          setQuery("");
          setItems(!items && scroll.current ? outline(scroll.current) : null);
        }}>
        <Icon name="outline" /><span>Outline</span>
      </button>
      {hits && <Popover class="outline-pop" label="Conversation outline" anchor={trigger.current} onClose={() => setItems(null)}
        search={{ value: query, onInput: setQuery, placeholder: "Find a message in this view…" }}
        onKeyDown={(e) => {
          if (e.isComposing || !hits.length) return;
          const panel = e.currentTarget as HTMLElement;
          const rows = Array.from(panel.querySelectorAll<HTMLButtonElement>("button"));
          const at = rows.indexOf(document.activeElement as HTMLButtonElement);
          if (e.key === "Enter" && at < 0) {
            e.preventDefault();
            jump(hits[0].row);
          } else if (e.key === "ArrowDown" || e.key === "ArrowUp") {
            e.preventDefault();
            const next = at + (e.key === "ArrowDown" ? 1 : -1);
            (next < 0 ? panel.querySelector("input") : rows[Math.min(next, rows.length - 1)])?.focus();
          }
        }}>
        <div class="outline-label">Loaded messages · Newest first</div>
        {!hits.length && <p class="outline-empty">{query ? "No matching messages in this view" : "No messages to jump to yet"}</p>}
        <div class="outline-list">
          {hits.map(({ row, text, time }) => (
            <button type="button" key={row.dataset.key} onClick={() => jump(row)}>
              <span>{text}</span><small>{time}</small>
            </button>
          ))}
        </div>
      </Popover>}
    </>
  );
}
