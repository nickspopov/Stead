// The MCP tab of the Agent sheet: which servers and tools the agent may use, with
// one switch per server, per group of tools and per tool.

import { useEffect, useState } from "preact/hooks";
import type { MCPConnection, MCPTarget, MCPTool } from "../bridge/capabilities";
import type { SectionProps } from "../shell/slots";
import { mutationBlock } from "../shell/state";
import { Button } from "../ui/Button";
import { Icon } from "../ui/icons";
import { Badge } from "../ui/labels";
import "../ui/mcp.css";
import { dropMCP, lookAt, mcpOf, readMCP, retryMCP, switchMCP, watchMCP, type Looked } from "./mcp-state";
import { Freshness } from "./resource";

/** A server with more tools gets a search field. */
const searchFrom = 13;

interface Switches {
  /** Nothing can be changed now. */
  locked: boolean;
  busy: (target: MCPTarget) => boolean;
  set: (target: MCPTarget, on: boolean) => void;
}

/** Switch is on, off or, for a group, "mixed". From mixed it goes off, so that one click never turns on what the owner had turned off. */
function Switch({ target, on, label, locked, busy, set }: Switches & { target: MCPTarget; on: boolean | "mixed"; label: string }) {
  const waiting = busy(target);
  return (
    <button type="button" class="sw" role="checkbox" aria-checked={on} aria-label={label} aria-busy={waiting} aria-disabled={locked} onClick={() => !locked && !waiting && set(target, !on)}>
      <span class="sw-t" />
    </button>
  );
}

function ToolRow({ connection, tool, name, ...switches }: Switches & { connection: string; tool: MCPTool; name: string }) {
  return (
    <div class="mcp-row mcp-tool" data-tool={tool.name}>
      <span class="mcp-l">
        <span class="mono">{name}</span>
        {tool.description && <span class="as-desc"> {tool.description}</span>}
      </span>
      {tool.new && <Badge tone="accent">new</Badge>}
      <span class={`mcp-effect ${tool.effect ?? ""}`}>{tool.effect ?? "not stated"}</span>
      <Switch {...switches} target={{ connection, tool: tool.name }} on={tool.on} label={tool.name} />
    </div>
  );
}

function Tools({ connection, tools, ...switches }: Switches & { connection: string; tools: MCPTool[] }) {
  const [query, setQuery] = useState("");
  const [open, setOpen] = useState<string[]>([]);
  const term = query.trim().toLowerCase();
  const hits = tools.filter((t) => `${t.name} ${t.description ?? ""}`.toLowerCase().includes(term));
  const groups = [...new Set(hits.map((t) => t.group ?? ""))].sort();
  const fresh = tools.filter((t) => t.new);
  const hidden = fresh.map((t) => t.group).filter((g): g is string => !!g && !open.includes(g));
  const row = (t: MCPTool) => <ToolRow key={t.name} {...switches} connection={connection} tool={t} name={t.group ? t.name.slice(t.group.length + 1) : t.name} />;
  return (
    <div class="mcp-tools">
      {(tools.length >= searchFrom || !!term) && (
        <label class="field mcp-search">
          <input type="search" aria-label="Search tools" placeholder={`Search ${tools.length} tools`} value={query} onInput={(e) => setQuery(e.currentTarget.value)} />
        </label>
      )}
      {!!fresh.length && !term && (
        <div class="mcp-new">
          <span>{fresh.length === 1 ? "1 new tool since your last choice. It stays off until you turn it on." : `${fresh.length} new tools since your last choice. They stay off until you turn them on.`}</span>
          {!!hidden.length && (
            <Button size="sm" onClick={() => setOpen([...new Set([...open, ...hidden])])}>
              Show
            </Button>
          )}
        </div>
      )}
      {groups.map((g) => {
        const found = hits.filter((t) => (t.group ?? "") === g);
        if (!g) {
          return found.map(row);
        }
        const all = tools.filter((t) => t.group === g);
        const on = all.filter((t) => t.on).length;
        const news = all.filter((t) => t.new).length;
        const expanded = !!term || open.includes(g);
        return (
          <div key={g} role="group" aria-label={g} class="mcp-group">
            <div class="mcp-row">
              <button type="button" class="mcp-open" aria-expanded={expanded} disabled={!!term} onClick={() => setOpen(expanded ? open.filter((x) => x !== g) : [...open, g])}>
                <Icon name={expanded ? "chevronDown" : "chevronRight"} size={12} />
                <span class="mcp-l">{g}</span>
              </button>
              {!!news && !term && <Badge tone="accent">{`${news} new`}</Badge>}
              <span class="mcp-n">{term ? `${found.length} found` : `${on} of ${all.length}`}</span>
              {/* While searching it would also change tools that are not on screen. */}
              {!term && <Switch {...switches} target={{ connection, group: g }} on={on === all.length || (on > 0 && "mixed")} label={`All of ${g}`} />}
            </div>
            {expanded && found.map(row)}
          </div>
        );
      })}
      {!hits.length && <p class="as-note">{term ? "No matching tools." : "No tools."}</p>}
    </div>
  );
}

function Server({ store, connection: c, looked, ...switches }: SectionProps & Switches & { connection: MCPConnection; looked?: Looked }) {
  const [open, setOpen] = useState(false);
  const off = c.status === "disabled";
  const current = !off && looked?.of === c.revision ? looked : undefined;
  const error = off ? "" : (current?.error ?? c.error?.message ?? "");
  const tools = off || error ? null : (looked?.tools ?? null);
  const shown = !off && (open || !!error);
  const count = off ? "off" : tools ? `${tools.filter((t) => t.on).length} of ${tools.length} tools` : looked?.looking && !error ? "looking…" : "";
  return (
    <section class="mcp-server" aria-label={c.name}>
      <div class="mcp-row mcp-head">
        <button type="button" class="mcp-open" aria-expanded={shown} disabled={off || !!error} onClick={() => setOpen(!open)}>
          <Icon name={shown ? "chevronDown" : "chevronRight"} size={12} />
          <strong class="mcp-l">{c.name}</strong>
        </button>
        {error && <Badge tone="err">error</Badge>}
        <span class="mcp-n">{count}</span>
        <Switch {...switches} target={{ connection: c.id }} on={!off} label={c.name} />
      </div>
      {shown &&
        (error ? (
          <div class="mcp-down">
            <p class="as-note err">{error}</p>
            <p class="as-note">Its tools can be changed when it answers. What you chose before still holds.</p>
            <Button size="sm" disabled={looked?.looking} onClick={() => void lookAt(store, c)}>
              {looked?.looking ? "Looking…" : "Retry"}
            </Button>
          </div>
        ) : tools ? (
          // Out of date until it is looked at again: shown, but not for a choice.
          <Tools {...switches} locked={switches.locked || !current} connection={c.id} tools={tools} />
        ) : (
          <p class="as-note mcp-down">Looking for its tools…</p>
        ))}
    </section>
  );
}

export function MCPView({ store }: SectionProps) {
  const known = mcpOf(store);
  useEffect(() => watchMCP(store), [store]);
  const list = known.connections.value;
  const change = known.change.value;
  const paused = mutationBlock.value;
  const looks = known.looked.value;
  const same = (t: MCPTarget) => change?.target.connection === t.connection && change.target.tool === t.tool && change.target.group === t.group;
  const switches: Switches = {
    locked: !!paused || (!!change && change.status !== "failed"),
    busy: (t) => change?.status === "sending" && same(t),
    set: (t, on) => void switchMCP(store, t, on),
  };
  const resource = { data: list, error: known.error.value, fetchedAt: known.readAt.value, loading: known.reading.value };
  const t = change?.target;
  const name = t && (t.tool ?? (t.group ? `all of ${t.group}` : (list?.find((c) => c.id === t.connection)?.name ?? t.connection)));
  return (
    <div class="mcp">
      <section class="as-sec" aria-label="MCP connections">
        <header class="as-sec-h">
          <h3 class="t1">MCP connections</h3>
          <Freshness resource={resource} onRefresh={() => void readMCP(store, true)} label="MCP connections" />
        </header>
        <p class="as-note">For every conversation of this agent, from its next call. “Reads” and “changes” are what the server says about a tool.</p>
        {list?.map((c) => (
          <Server key={c.id} store={store} connection={c} looked={looks[c.id]} {...switches} />
        ))}
        {list?.length === 0 && <p class="as-note">None. Add servers to mcp.json in the agent’s home.</p>}
        {!list && known.error.value && <p class="as-note err">{known.error.value}</p>}
      </section>
      {paused ? (
        <p class="mcp-told" role="status">
          {paused}
        </p>
      ) : (
        change &&
        change.status !== "sending" && (
          <div class="mcp-told err" role="alert">
            <p>
              {change.status === "unknown" ? "Not known whether this was done" : "Not done"}: {name} {change.on ? "on" : "off"}. {change.message}
            </p>
            {change.status === "unknown" && (
              <Button size="sm" onClick={() => void retryMCP(store)}>
                Try again
              </Button>
            )}
            <Button size="sm" onClick={() => dropMCP(store)}>
              {change.status === "unknown" ? "Leave it" : "Close"}
            </Button>
          </div>
        )
      )}
    </div>
  );
}
