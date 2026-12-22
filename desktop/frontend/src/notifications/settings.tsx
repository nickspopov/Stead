import { signal } from "@preact/signals";
import { useEffect } from "preact/hooks";
import { Button } from "../ui/Button";

interface Preference {
  enabled: boolean;
  status: "off" | "authorized" | "denied" | "unavailable";
  previews: boolean;
}

function hint({ enabled, status }: Preference): string {
  if (status === "denied") return "Blocked by macOS. Allow Stead in System Settings → Notifications.";
  if (status === "unavailable") return "Notifications unavailable. Check Stead in macOS System Settings.";
  if (status === "off" && enabled) return "Permission needed. Turn off and enable again to request access.";
  return "Replies, failed runs and due reminders from all agents while Stead is open.";
}

const PREVIEWS_ON = "Conversation titles, short reply text and reminder text, also of Background conversations, are sent to macOS and may appear on the lock screen. Requires macOS 12 or later.";
const PREVIEWS_OFF = "Banners show only the agent name and “New reply”, “Run failed” or “Reminder”.";

// Settings can close and reopen while the system prompt is on screen.
const pref = signal<Preference | undefined>(undefined);
const busy = signal<"enable" | "disable" | "previews" | null>(null);
const error = signal("");
let revision = 0;

async function update(change?: { enable: boolean } | { previews: boolean }) {
  if (!change && busy.value) return;
  const id = ++revision;
  if (change) busy.value = "previews" in change ? "previews" : change.enable ? "enable" : "disable";
  error.value = "";
  try {
    const app = window.go.main.App;
    const result = await (!change ? app.NotificationStatus() : "previews" in change ? app.SetNotificationPreviews(change.previews) : app.SetNotifications(change.enable));
    if (revision === id) pref.value = result as Preference;
  } catch {
    if (revision === id) error.value = change ? "Could not save notification settings." : "Could not check notification settings.";
  } finally {
    if (revision === id) busy.value = null;
  }
}

export function NotificationSettings() {
  useEffect(() => {
    const read = () => void update();
    read();
    window.addEventListener("focus", read);
    return () => window.removeEventListener("focus", read);
  }, []);
  const state = pref.value;
  const pending = busy.value === "enable";
  const blocked = !state || (!state.enabled && state.status === "denied");
  return (
    <>
      <div class="form-row">
        <span class="form-label">Notifications</span>
        <Button size="sm" disabled={blocked || busy.value === "disable" || busy.value === "previews"} onClick={() => void update({ enable: !pending && !state?.enabled })}>
          {pending ? "Cancel" : state?.enabled ? "Turn off" : "Enable…"}
        </Button>
      </div>
      {/* Changing previews would cancel a pending request, so it waits for the answer or Cancel. */}
      <label class="check-row" for="notification-previews">
        <input id="notification-previews" type="checkbox" checked={!!state?.previews} disabled={!state || !!busy.value} onChange={(e) => void update({ previews: (e.target as HTMLInputElement).checked })} />
        <span>Show previews</span>
      </label>
      <span class="t-caption muted">{state?.previews ? PREVIEWS_ON : PREVIEWS_OFF}</span>
      <span class="t-caption muted" role="status">
        {error.value || (pending ? "Waiting for macOS permission…" : state ? hint(state) : "Checking notification settings…")}
      </span>
    </>
  );
}
