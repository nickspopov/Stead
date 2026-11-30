// Wiring of the Memory page (⌘3): the entry calls installMemory() once.

import { onUpdate } from "../bridge/events";
import { register } from "../commands/dispatcher";
import { slots } from "../shell/slots";
import { section } from "../shell/state";
import { profileStore } from "../state/profile";
import "../ui/memory.css";
import { MemorySection } from "./memory";
import { loadMemory, memoryEnvelope, openMemoryFile } from "./state";

/** installMemory fills the Memory page slot, follows memory.committed and registers /memory [path]; returns the uninstall function. */
export function installMemory(): () => void {
  slots.sections.memory = MemorySection;
  const unsubscribe = onUpdate(memoryEnvelope);
  const unregister = register({
    id: "memory",
    title: "Show memory",
    capability: "memory",
    run: async (args, ctx) => {
      section.value = "memory";
      const path = args.trim();
      const store = profileStore(ctx.profileId);
      await (path ? openMemoryFile(store, path) : loadMemory(store));
    },
  });
  return () => {
    unsubscribe();
    unregister();
    delete slots.sections.memory;
  };
}
