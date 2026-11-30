// Chip and Segmented (spec §4.4).
import type { ButtonHTMLAttributes } from "preact";
import { Icon, type IconName } from "./icons";
import { Tooltip } from "./Tooltip";

export function Chip({
  label,
  icon,
  chevron = true,
  on,
  tip,
  class: cls,
  ...rest
}: { label: string; icon?: IconName; chevron?: boolean; on?: boolean; tip?: string } & ButtonHTMLAttributes<HTMLButtonElement>) {
  return (
    <Tooltip text={tip ?? label}>
      <button type="button" class={["chip", on && "on", cls].filter(Boolean).join(" ")} aria-expanded={on} {...rest}>
        {icon && <Icon name={icon} size={14} />}
        <span class="t1">{label}</span>
        {chevron && <Icon name="chevronDown" class="chev" size={10} />}
      </button>
    </Tooltip>
  );
}

export function Segmented<T extends string>({ label, options, value, onChange }: { label: string; options: { value: T; label: string }[]; value: T; onChange: (v: T) => void }) {
  const onKeyDown = (e: KeyboardEvent) => {
    const step = e.key === "ArrowRight" || e.key === "ArrowDown" ? 1 : e.key === "ArrowLeft" || e.key === "ArrowUp" ? -1 : 0;
    if (!step) {
      return;
    }
    e.preventDefault();
    const at = options.findIndex((o) => o.value === value);
    const next = options[(at + step + options.length) % options.length];
    onChange(next.value);
    ((e.currentTarget as HTMLElement).children[options.indexOf(next)] as HTMLElement | undefined)?.focus();
  };
  return (
    <div class="seg" role="radiogroup" aria-label={label} onKeyDown={onKeyDown}>
      {options.map((o) => (
        <button type="button" role="radio" aria-checked={o.value === value} tabIndex={o.value === value ? 0 : -1} onClick={() => onChange(o.value)}>
          <span class="t1">{o.label}</span>
        </button>
      ))}
    </div>
  );
}
