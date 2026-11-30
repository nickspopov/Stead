// Slash command parsing (spec §3.2). A command is recognised only when the
// whole text is one line starting with "/"; "/stead <cmd>" aliases the same set.

export interface SlashCommand {
  name: string;
  usage: string;
  help: string;
}

export const slashCommands: readonly SlashCommand[] = [
  { name: "new", usage: "/new [name]", help: "New conversation" },
  { name: "model", usage: "/model [query]", help: "Choose the model for the next run" },
  { name: "thinking", usage: "/thinking <level>", help: "Set thinking for the next run" },
  { name: "status", usage: "/status", help: "Show status" },
  { name: "stop", usage: "/stop", help: "Stop the current run" },
  { name: "queue", usage: "/queue <text>", help: "Send as the next turn, even while running" },
  { name: "cancel-queued", usage: "/cancel-queued", help: "Cancel queued input" },
  { name: "compact", usage: "/compact [focus]", help: "Compact the context now" },
  { name: "context", usage: "/context", help: "Open the context inspector" },
  { name: "cwd", usage: "/cwd", help: "Copy the working directory" },
  { name: "rename", usage: "/rename <name>", help: "Rename this conversation" },
  { name: "memory", usage: "/memory [path]", help: "Open memory" },
  { name: "skills", usage: "/skills", help: "Open skills" },
  { name: "mcp", usage: "/mcp", help: "Open MCP connections" },
  { name: "help", usage: "/help", help: "List commands" },
];

const alias = /^\/stead(?:\s+|$)/;

function body(text: string): string | null {
  if (!text.startsWith("/") || text.includes("\n")) {
    return null;
  }
  return alias.test(text) ? "/" + text.replace(alias, "") : text;
}

/** parse splits "/name args" of a one-line text; null for anything else. */
export function parse(text: string): { name: string; args: string } | null {
  const line = body(text);
  const match = line && /^\/(\S+)(?:\s+([\s\S]*))?$/.exec(line);
  return match ? { name: match[1], args: (match[2] ?? "").trim() } : null;
}

/** query returns the typed command prefix while the popover applies ("/", "/mo"), else null. */
export function query(text: string): string | null {
  const line = body(text);
  const match = line && /^\/(\S*)$/.exec(line);
  return match ? match[1] : null;
}

export function filter(commands: readonly SlashCommand[], prefix: string): SlashCommand[] {
  return commands.filter((c) => c.name.startsWith(prefix.toLowerCase()));
}
