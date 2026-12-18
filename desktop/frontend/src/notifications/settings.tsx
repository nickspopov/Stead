import { signal } from "@preact/signals";
import { useEffect } from "preact/hooks";
import { Button } from "../ui/Button";

interface Preference {
  enabled: boolean;
  status: "off" | "authorized" | "denied" | "unavailable";
}

function hint({ enabled, status }: Preference): string {
  if (status === "denied") return "Blocked by macOS. Allow Stead in System Settings → Notifications.";
  if (status === "unavailable") return "Notifications unavailable. Check Stead in macOS System Settings.";
  if (status === "off" && enabled) return "Permission needed. Turn off and enable again to request access.";
  return "Replies and failed runs from all agents while Stead is open. No message previews.";
}

// Settings can close and reopen while the system prompt is on screen.
const pref = signal<Preference | undefined>(undefined);
const busy = signal<"enable" | "disable" | null>(null);
const error = signal("");
let revision = 0;

async function update(enable?: boolean) {
  if (enable === undefined && busy.value) return;
  const id = ++revision;
  if (enable !== undefined) busy.value = enable ? "enable" : "disable";
  error.value = "";
  try {
    const app = window.go.main.App;
    const result = await (enable === undefined ? app.NotificationStatus() : app.SetNotifications(enable));
    if (revision === id) pref.value = result as Preference;
  } catch {
    if (revision === id) error.value = enable === undefined ? "Could not check notification settings." : "Could not save notification settings.";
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
        <Button size="sm" disabled={blocked || busy.value === "disable"} onClick={() => void update(!pending && !state?.enabled)}>
          {pending ? "Cancel" : state?.enabled ? "Turn off" : "Enable…"}
        </Button>
      </div>
      <span class="t-caption muted" role="status">
        {error.value || (pending ? "Waiting for macOS permission…" : state ? hint(state) : "Checking notification settings…")}
      </span>
    </>
  );
}
