// Row and KeyValue (spec §4.4).
import type { ComponentChildren } from "preact";

/** Row: [lead 16][label, shrinks with an ellipsis][trail, never shrinks]. */
export function Row({
  lead,
  label,
  trail,
  selected,
  dense,
  onSelect,
  class: cls,
}: { lead?: ComponentChildren; label: ComponentChildren; trail?: ComponentChildren; selected?: boolean; dense?: boolean; onSelect?: () => void; class?: string }) {
  const c = ["row", dense && "dense", selected && "selected", cls].filter(Boolean).join(" ");
  const body = (
    <>
      {lead !== undefined && <span class="lead">{lead}</span>}
      <span class="lbl">{label}</span>
      {trail !== undefined && <span class="trail">{trail}</span>}
    </>
  );
  return onSelect ? (
    <button type="button" class={c} aria-current={selected || undefined} onClick={onSelect}>
      {body}
    </button>
  ) : (
    <div class={c}>{body}</div>
  );
}

export type KV = { key: string; value: ComponentChildren; wrap?: boolean };

/** KeyValue: 88 px label column, one-line values (wrap only for tag sets). */
export function KeyValue({ items }: { items: KV[] }) {
  return (
    <dl class="kv">
      {items.map((it) => (
        <>
          <dt>{it.key}</dt>
          <dd class={it.wrap ? "wrap" : undefined}>{typeof it.value === "string" ? <span class="t1">{it.value}</span> : it.value}</dd>
        </>
      ))}
    </dl>
  );
}
