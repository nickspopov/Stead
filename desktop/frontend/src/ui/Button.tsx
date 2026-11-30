import type { ButtonHTMLAttributes, ComponentChildren } from "preact";
import { Icon, type IconName } from "./icons";
import { Tooltip } from "./Tooltip";

type Variant = "default" | "primary" | "ghost" | "danger";

/** tip is the Tooltip text (for a disabled button: the reason, reachable by Tab). */
export function Button({
  variant = "default",
  size,
  tip,
  shortcut,
  class: cls,
  children,
  ...rest
}: { variant?: Variant; size?: "sm"; tip?: string; shortcut?: string; children?: ComponentChildren } & ButtonHTMLAttributes<HTMLButtonElement>) {
  const button = (
    <button type="button" class={["btn", variant !== "default" && variant, size, cls].filter(Boolean).join(" ")} {...rest}>
      {children}
    </button>
  );
  return tip ? (
    <Tooltip text={tip} shortcut={shortcut} reach={!!rest.disabled}>
      {button}
    </Tooltip>
  ) : (
    button
  );
}

/** label is both the accessible name and the Tooltip text (for a disabled button: the reason, reachable by Tab). */
export function IconButton({
  icon,
  label,
  shortcut,
  on,
  dense,
  class: cls,
  ...rest
}: { icon: IconName; label: string; shortcut?: string; on?: boolean; dense?: boolean } & ButtonHTMLAttributes<HTMLButtonElement>) {
  return (
    <Tooltip text={label} shortcut={shortcut} reach={!!rest.disabled}>
      <button type="button" class={["ib", on && "on", dense && "dense", cls].filter(Boolean).join(" ")} aria-label={label} aria-pressed={on} {...rest}>
        <Icon name={icon} size={dense ? 14 : 16} />
      </button>
    </Tooltip>
  );
}
