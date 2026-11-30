import { openPanel } from "../panel/state";
import { openChild, selectConversation } from "../shell/data";
import type { ProfileStore } from "../state/profile";
import { workData } from "./state";

/** openShell shows a shell in its owner: a subagent owner opens through its tree's child path, a root is selected. */
export function openShell(store: ProfileStore, ownerId: string, shellId: string): void {
  const tree = workData(store).value.trees.find((t) => t.agents.some((a) => a.id === ownerId));
  if (tree) {
    openChild(store, tree, ownerId);
  } else {
    selectConversation(ownerId);
  }
  openPanel({ kind: "shell", conversationId: ownerId, shellId });
}
