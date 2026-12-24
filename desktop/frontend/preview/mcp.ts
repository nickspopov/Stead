// The MCP tab: a small server, one with many groups of tools, one that does not
// answer and one that is off. ?mcp=new has tools the owner has not chosen about;
// ?mcp=unknown loses the answer to every switch, ?mcp=refused refuses it.
import type { MCPTarget, MCPTool } from "../src/bridge/capabilities";

const mode = new URLSearchParams(location.search).get("mcp") ?? "";
const tool = (name: string, effect?: MCPTool["effect"], description?: string): MCPTool => ({ name, effect, description, input_schema: { type: "object" }, on: true, ...(name.includes(".") ? { group: name.split(".")[0] } : {}) });

const groups = ["archive", "billing", "calendar", "contacts", "drive", "forms", "mail", "media", "notes", "reports", "search", "sites", "tasks", "teams"];
const verbs: [string, MCPTool["effect"]][] = [["list", "reads"], ["get", "reads"], ["find", "reads"], ["export", "reads"], ["create", "changes"], ["update", "changes"], ["share", "changes"], ["delete", "changes"], ["sync", undefined]];
const servers: Record<string, { name: string; tools: MCPTool[]; off?: boolean; error?: string }> = {
  tracker: {
    name: "Tracker",
    tools: [
      tool("list_tasks", "reads", "Lists tasks of a project."), tool("get_task", "reads", "Reads one task with its comments."), tool("search_tasks", "reads", "Finds tasks by text."),
      tool("create_task", "changes", "Creates a task."), tool("update_task", "changes", "Changes the fields of a task."), tool("add_comment", "changes", "Adds a comment to a task."),
      tool("delete_task", "changes", "Deletes a task for good."), tool("list_labels", undefined, "Lists the labels."), tool("sync", undefined, "Runs a sync with the server."),
    ],
  },
  workspace: { name: "Workspace", tools: groups.flatMap((g) => verbs.map(([v, effect]) => tool(`${g}.${v}_${g}`, effect))) },
  wiki: { name: "Old wiki", tools: [], error: "McpConnectionError: MCP handshake failed; check owner connection setup" },
  warehouse: { name: "Warehouse", tools: [], off: true },
};
const chosenOff = /^(billing|media)\.|\.delete_(sites|mail)$|^delete_task$/;
for (const t of Object.values(servers).flatMap((s) => s.tools)) {
  t.on = !chosenOff.test(t.name);
  if (mode === "new" && /^(sites\.(share|sync)|teams\.delete)/.test(t.name)) Object.assign(t, { on: false, new: true });
}
let changes = 0;
const refuse = (code: string, message: string) => {
  throw JSON.stringify({ code, message, retryable: false });
};

export const mcpBindings = {
  MCPConnections: () => ({ connections: Object.entries(servers).map(([id, s]) => ({ id, name: s.name, status: s.off ? "disabled" : "pending", tool_count: 0, tool_total: 0, revision: `${changes}` })) }),
  MCPTools: (_p: string, id: string) => {
    const { error, tools } = servers[id];
    if (error) refuse("unsupported", error);
    return { connection_id: id, tools: structuredClone(tools), revision: `${changes}` };
  },
  SwitchMCP: (_p: string, { connection, tool, group, on, revision }: MCPTarget & { on: boolean; revision: string }) => {
    if (mode === "unknown") refuse("unavailable", "The connection was lost.");
    if (mode === "refused" || revision !== `${changes}`) refuse("conflict", "the choices or the tools have changed meanwhile");
    changes++;
    const server = servers[connection];
    if (!tool && !group) {
      server.off = !on;
      return {};
    }
    for (const t of server.tools) {
      if (tool ? t.name === tool : t.group === group) t.on = on;
      delete t.new;
    }
    return {};
  },
};
