// Path (spec §4.4): home shown as "~"; the head shrinks with an ellipsis
// before the tail (last segments) gives up any width; click copies the full absolute path and
// the Tooltip shows it.
import { Tooltip } from "./Tooltip";

/** splitPath returns the display head and tail for path under home. */
export function splitPath(full: string, home = "", tailSegments = 2): { head: string; tail: string } {
  const shown = home && (full === home || full.startsWith(home.endsWith("/") ? home : home + "/")) ? "~" + full.slice(home.replace(/\/$/, "").length) : full;
  const parts = shown.split("/");
  if (parts.length <= tailSegments) {
    return { head: "", tail: shown };
  }
  const tail = parts.slice(-tailSegments).join("/");
  return { head: shown.slice(0, shown.length - tail.length), tail };
}

export function Path({ path, home, tail = 2, ui, onCopied }: { path: string; home?: string; tail?: 1 | 2; ui?: boolean; onCopied?: () => void }) {
  const { head, tail: t } = splitPath(path, home, tail);
  const copy = () => void navigator.clipboard?.writeText(path).then(onCopied);
  return (
    <Tooltip text={path}>
      <button type="button" class={ui ? "path ui" : "path"} aria-label={`Copy ${path}`} onClick={copy}>
        {head && <span class="h">{head}</span>}
        <span class="t">{t}</span>
      </button>
    </Tooltip>
  );
}
