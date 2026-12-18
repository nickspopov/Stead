// A visible note the owner must act on or dismiss, above sheets: what a
// request from outside the window (a notification click) could not do.
import { signal } from "@preact/signals";
import { Button, IconButton } from "../ui/Button";

export interface Notice {
  text: string;
  action?: { label: string; run: () => void };
}

export const notice = signal<Notice | null>(null);

export function NoticeBar() {
  const n = notice.value;
  if (!n) {
    return null;
  }
  return (
    <div class="shell-notice" role="status">
      <span>{n.text}</span>
      {n.action && (
        <Button size="sm" onClick={n.action.run}>
          {n.action.label}
        </Button>
      )}
      <IconButton icon="x" label="Dismiss" dense onClick={() => (notice.value = null)} />
    </div>
  );
}
