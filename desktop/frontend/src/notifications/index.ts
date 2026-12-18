import { effect } from "@preact/signals";
import { generation } from "../bridge/events";
import { slots } from "../shell/slots";
import { notice } from "../shell/notice";
import { openNotice, readingChat } from "./route";
import { NotificationSettings } from "./settings";

export function installNotifications(): void {
  slots.notifications = NotificationSettings;
  let attached = generation.value;
  effect(() => {
    if (attached !== generation.value) notice.value = null;
    attached = generation.value;
  });
  window.runtime.EventsOn("stead:notification", async (target) => {
    try {
      await openNotice(target);
    } catch {
      notice.value = { text: "Could not open this notification." };
    }
  });

  // Native delivery cannot depend on a hidden web view processing each
  // event. Send only changes of the displayed chat, in order.
  let last = "";
  let pending = Promise.resolve();
  effect(() => {
    const g = generation.value;
    const chat = readingChat();
    const args = [g, chat?.profile_id ?? "", chat?.conversation_id ?? ""];
    const key = JSON.stringify(args);
    if (!g || key === last) return;
    last = key;
    pending = pending.then(async () => {
      if (key !== last) return;
      try {
        await window.go.main.App.ReadingChat(...args);
      } catch {
        if (key === last) last = "";
      }
    });
  });
}
