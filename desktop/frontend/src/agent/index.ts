// Wiring of the Agent sheet (⌘,) and the commands that reach its sections and
// the side panel's Context view. The entry calls installAgent() once.

import { register } from "../commands/dispatcher";
import { openPanel } from "../panel/state";
import { slots } from "../shell/slots";
import { agentOpen, announce } from "../shell/state";
import { profileStore } from "../state/profile";
import "../ui/agent.css";
import { agentFocus, AgentSection, agentTab, type AgentTab, type DiagnosticsPart } from "./agent";
import { openCompact } from "./compaction";
import { NewAgentOverlay } from "./lifecycle";

/** openAgent opens the Agent sheet on a section (and a Diagnostics part). */
export function openAgent(tab: AgentTab, part: DiagnosticsPart | null = null): void {
  agentTab.value = tab;
  agentFocus.value = part;
  agentOpen.value = true;
}

/** The commands of the Agent sheet; the checklist test (test/agent-sheet.test.tsx) reads them. */
const sheetCommands: { id: string; title: string; capability?: string; shortcut?: string; tab: AgentTab; part?: DiagnosticsPart }[] = [
  { id: "agent", title: "Open Agent sheet", shortcut: "⌘,", tab: "identity" },
  { id: "skills", title: "Show skills", capability: "skills", tab: "skills" },
  { id: "mcp", title: "Show MCP connections", capability: "mcp", tab: "mcp" },
  { id: "models", title: "Show model catalog", tab: "models" },
  { id: "diagnostics", title: "Show diagnostics", tab: "diagnostics" },
  { id: "daemon", title: "Show daemon info", tab: "diagnostics", part: "daemon" },
  { id: "capabilities", title: "Show capabilities", tab: "diagnostics", part: "capabilities" },
  { id: "kernel", title: "Show saved Python checkpoint", capability: "kernel", tab: "diagnostics", part: "kernel" },
  { id: "context-policy", title: "Show context policy", tab: "diagnostics", part: "context" },
  { id: "appearance", title: "Appearance…", tab: "appearance" },
];

/** installAgent fills the Agent sheet slot and registers the commands; returns the unregister function. */
export function installAgent(): () => void {
  slots.sections.agent = AgentSection;
  slots.overlays.push(NewAgentOverlay);
  const unregister = [
    ...sheetCommands.map(({ tab, part, ...c }) => register({ ...c, run: () => openAgent(tab, part ?? null) })),
    register({
      id: "compact",
      title: "Request compaction…",
      capability: "context.compact",
      run: (args, ctx) => {
        if (!ctx.conversationId) {
          announce("Open a conversation to request compaction.");
          return;
        }
        openCompact(profileStore(ctx.profileId), ctx.conversationId, args.trim());
        openPanel({ kind: "context", conversationId: ctx.conversationId });
      },
    }),
    register({
      id: "context",
      title: "Show context",
      capability: "context",
      run: (_args, ctx) => {
        if (!ctx.conversationId) {
          announce("Open a conversation to see its context.");
          return;
        }
        openPanel({ kind: "context", conversationId: ctx.conversationId });
      },
    }),
  ];
  return () => {
    unregister.forEach((u) => u());
    delete slots.sections.agent;
    slots.overlays.splice(slots.overlays.indexOf(NewAgentOverlay), 1);
  };
}
