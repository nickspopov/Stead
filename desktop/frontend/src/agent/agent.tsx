// Agent sheet (spec §3.5, ⌘,): a left list of sections and the selected
// section's content. Identity & defaults · Skills · MCP · Models · Diagnostics
// (daemon, capabilities, saved Python checkpoint, context policy) · Appearance.
// The sheet frame is the shell's (AgentSheet); this is its body.

import { signal } from "@preact/signals";
import type { ComponentChildren } from "preact";
import { useEffect, useState } from "preact/hooks";
import * as cap from "../bridge/capabilities";
import type { CatalogModel, Info } from "../bridge/types";
import * as bridge from "../bridge/wails";
import { commands, enabled } from "../commands/dispatcher";
import { homeOf } from "../conversation/pane";
import { AgentLifecycle } from "./lifecycle";
import { KernelCheckpoint } from "../inspector/kernel";
import { explainer } from "../inspector/context";
import { contextSizes, loadCatalog, loadContextSizes } from "../picker/state";
import { info, shownConversation } from "../shell/data";
import { phone } from "../shell/state";
import type { SectionProps } from "../shell/slots";
import { limits, prefs, setPref, type Appearance } from "../state/prefs";
import { home, profiles } from "../state/profile";
import { Button } from "../ui/Button";
import { Segmented } from "../ui/controls";
import { formatTokens } from "../ui/format";
import { Icon, type IconName } from "../ui/icons";
import { Badge, Tag } from "../ui/labels";
import { Path } from "../ui/Path";
import { KeyValue } from "../ui/Row";
import { VoiceSection } from "../voice/settings";
import { Freshness, useResource } from "./resource";

export const agentSections = [
  { id: "identity", label: "Identity & defaults", icon: "bot" },
  { id: "skills", label: "Skills", icon: "layers" },
  { id: "mcp", label: "MCP", icon: "branch" },
  { id: "models", label: "Models", icon: "brain" },
  { id: "voice", label: "Voice", icon: "mic" },
  { id: "diagnostics", label: "Diagnostics", icon: "cpu" },
  { id: "appearance", label: "Appearance", icon: "sliders" },
] as const satisfies readonly { id: string; label: string; icon: IconName }[];

export type AgentTab = (typeof agentSections)[number]["id"];

export const agentTab = signal<AgentTab>("identity");

/** Diagnostics parts a command can scroll to (ids of their section elements). */
export type DiagnosticsPart = "daemon" | "capabilities" | "kernel" | "context";
export const agentFocus = signal<DiagnosticsPart | null>(null);

const has = (capability: string) => (info.value?.capabilities ?? []).includes(capability);

function Absent({ what }: { what: string }) {
  return <p class="as-note">This daemon does not report {what}.</p>;
}

function Sec({ id, title, trail, children }: { id?: string; title: string; trail?: ComponentChildren; children: ComponentChildren }) {
  return (
    <section class="as-sec" id={id} aria-label={title}>
      <header class="as-sec-h">
        <h3 class="t1">{title}</h3>
        {trail}
      </header>
      {children}
    </section>
  );
}

function IdentityView({ store }: SectionProps) {
  const name = profiles.value.find((p) => p.id === store.profileId)?.name ?? store.profileId;
  const i = info.value;
  const d = i?.default_model;
  const caps = i?.capabilities ?? [];
  const [filter, setFilter] = useState("");
  const term = filter.trim().toLowerCase();
  const list = [...commands.value.values()].filter((c) => enabled(c, caps) && `/${c.id} ${c.title}`.toLowerCase().includes(term)).sort((a, b) => a.id.localeCompare(b.id));
  const root = home.value?.root;
  const dir = root ? `${home.value!.home}/agents/${store.profileId}` : home.value?.home;
  return (
    <>
      {root && <AgentLifecycle profileId={store.profileId} />}
      <Sec title="Identity">
        <KeyValue
          items={[
            { key: "Name", value: name },
            { key: "Profile", value: <span class="mono t1">{store.profileId}</span> },
            { key: "Model", value: d ? <span class="mono t1">{`${d.provider}/${d.model}`}</span> : "—" },
            { key: "Thinking", value: d?.thinking || "—" },
            { key: "Home", value: dir ? <Path path={dir} home={homeOf(dir)} /> : "—" },
          ]}
        />
      </Sec>
      <Sec title="Slash commands">
        <label class="field command-search">
          <input type="search" aria-label="Filter commands" placeholder="Filter by command or action…" value={filter} onInput={(e) => setFilter(e.currentTarget.value)} />
        </label>
        {list.length ? (
          <div class="as-list">
            {list.map((c) => (
              <div class="row dense" key={c.id}>
                <span class="lbl">
                  <span class="mono">/{c.id}</span>
                  <span class="as-desc"> {c.title}</span>
                </span>
                {c.shortcut && <span class="trail kbd">{c.shortcut}</span>}
              </div>
            ))}
          </div>
        ) : (
          <p class="as-note">{term ? "No matching commands." : "No commands registered."}</p>
        )}
      </Sec>
    </>
  );
}

function SkillsView({ store }: SectionProps) {
  const [res, refresh] = useResource<cap.SkillList>(`${store.generation}/${store.profileId}`, () => cap.Skills(store.profileId, ""));
  const [open, setOpen] = useState<{ name: string; text: string; truncated?: boolean } | null>(null);
  const [error, setError] = useState("");
  async function view(name: string) {
    setError("");
    try {
      const file = await cap.Skill(store.profileId, "", name);
      setOpen({ name, text: file.content.text, truncated: file.content.truncated });
    } catch (err) {
      setError((err as { message?: string }).message ?? String(err));
    }
  }
  return (
    <Sec title="Profile skills" trail={<Freshness resource={res} onRefresh={refresh} label="skills" />}>
      <p class="as-note">Project skills depend on a conversation's working directory: see Conversation details (⌘I).</p>
      {res.data && (
        <div class="as-list">
          {res.data.skills.map((s) => (
            <div class="row as-skill" key={s.name}>
              <span class="lbl">
                <span class="mono">{s.name}</span>
                <span class="as-desc"> {s.description}</span>
              </span>
              <span class="trail">
                {s.disable_model_invocation ? "owner only · " : ""}
                {s.origin}
                <Button variant="ghost" size="sm" onClick={() => void view(s.name)}>
                  View
                </Button>
              </span>
            </div>
          ))}
        </div>
      )}
      {res.data?.warnings.map((w) => (
        <p class="as-note err" key={w.path}>
          {w.path}: {w.message}
        </p>
      ))}
      {error && <p class="as-note err">{error}</p>}
      {open && (
        <div class="agent-skill">
          <h4 class="as-sub t1">{open.name} · SKILL.md</h4>
          <pre class="as-pre">{open.text}</pre>
          {open.truncated && <p class="as-note">Captured preview; the file is longer.</p>}
        </div>
      )}
    </Sec>
  );
}

function Tools({ store, connection }: SectionProps & { connection: cap.MCPConnection }) {
  const [tools, setTools] = useState<cap.MCPTool[] | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  async function inspect() {
    setBusy(true);
    setError("");
    try {
      setTools((await cap.MCPTools(store.profileId, connection.id)).tools);
    } catch (err) {
      setError((err as { message?: string }).message ?? String(err));
    }
    setBusy(false);
  }
  return (
    <>
      <Button size="sm" disabled={busy} tip="Contacts the MCP server" onClick={() => void inspect()}>
        Inspect tools
      </Button>
      {error && <p class="as-note err">{error}</p>}
      {tools && (
        <ul class="as-tools">
          {tools.map((t) => (
            <li key={t.name}>
              <span class="mono">{t.name}</span>
              {t.description ? ` — ${t.description}` : ""}
            </li>
          ))}
          {!tools.length && <li>No tools.</li>}
        </ul>
      )}
    </>
  );
}

const mcpTone = { connected: "ok", error: "err", disabled: "neutral" } as const;

function MCPView({ store }: SectionProps) {
  const [res, refresh] = useResource<cap.MCPConnectionList>(`${store.generation}/${store.profileId}`, () => cap.MCPConnections(store.profileId));
  const list = res.data?.connections ?? [];
  const errors = list.filter((c) => c.status === "error").length;
  return (
    <Sec title="MCP connections" trail={<Freshness resource={res} onRefresh={refresh} label="MCP connections" />}>
      {res.data && (
        <p class="as-note">
          {list.length} connection{list.length === 1 ? "" : "s"}
          {errors ? ` · ${errors} error${errors === 1 ? "" : "s"}` : ""}
        </p>
      )}
      {list.map((c) => (
        <div class="mcp-connection" key={c.id}>
          <div class="as-conn">
            <strong class="t1">{c.name}</strong>
            <span class="mono as-desc t1">{c.id}</span>
            <Badge tone={mcpTone[c.status as keyof typeof mcpTone] ?? "neutral"}>{c.status}</Badge>
            {c.status === "connected" && <span class="as-desc">{c.tool_count} tools</span>}
          </div>
          {c.error && (
            <p class="as-note err">
              {c.error.kind}: {c.error.message}
            </p>
          )}
          {c.status !== "disabled" && <Tools store={store} connection={c} />}
        </div>
      ))}
    </Sec>
  );
}

function ModelsView({ store }: SectionProps) {
  const [models, setModels] = useState<CatalogModel[] | null>(null);
  const [error, setError] = useState("");
  useEffect(() => {
    loadCatalog().then(setModels, (err) => setError(err?.message ?? String(err)));
    void loadContextSizes(store);
  }, [store]);
  const sizes = contextSizes(store).models.value;
  const windowOf = (m: CatalogModel) => (sizes ? (sizes.find((s) => s.provider === m.provider && s.model === m.id)?.current ?? m.context_window) : 0);
  const providers = [...new Set((models ?? []).map((m) => m.provider))];
  return (
    <>
      {error && <p class="as-note err">Model catalog unavailable: {error}</p>}
      {models && <p class="as-note">{models.length} models in the catalog (daemon-wide). Catalog presence does not prove access.</p>}
      {providers.map((p) => (
        <Sec title={p} key={p}>
          <div class="as-list">
            {models!
              .filter((m) => m.provider === p)
              .map((m) => (
                <div class="row dense" key={m.id}>
                  <span class="lbl">
                    {m.name}
                    <span class="mono as-desc"> {m.id}</span>
                  </span>
                  {windowOf(m) ? <span class="trail">{formatTokens(windowOf(m))}</span> : null}
                </div>
              ))}
          </div>
        </Sec>
      ))}
    </>
  );
}

function DiagnosticsView({ store }: SectionProps) {
  const [res, refresh] = useResource<Info>("daemon", bridge.Info);
  const i = res.data ?? info.value;
  const conversation = shownConversation(store);
  useEffect(() => {
    const part = agentFocus.value;
    if (part) {
      document.getElementById(`as-${part}`)?.scrollIntoView({ block: "start" });
      agentFocus.value = null;
    }
  }, [agentFocus.value]);
  return (
    <>
      <Sec id="as-daemon" title="Daemon" trail={<Freshness resource={res} onRefresh={refresh} label="daemon" />}>
        {i && (
          <KeyValue
            items={[
              { key: "State", value: i.state },
              { key: "Product", value: `${i.product} · protocol ${i.protocol_version}` },
              { key: "Home", value: <Path path={i.home} home={homeOf(i.home)} /> },
              { key: "Process", value: <span class="mono t1">{`pid ${i.pid} · instance ${i.daemon_instance}`}</span> },
              { key: "Slack", value: i.slack_enabled ? "enabled" : "disabled" },
              ...(i.memory_revision ? [{ key: "Memory", value: <span class="mono t1">{i.memory_revision.slice(0, 7)}</span> }] : []),
            ]}
          />
        )}
      </Sec>
      {i && (
        <Sec title="Limits">
          <div class="as-list">
            {Object.entries(i.limits ?? {}).map(([k, v]) => (
              <div class="row dense" key={k}>
                <span class="lbl mono">{k}</span>
                <span class="trail">{Number(v).toLocaleString("en-US")}</span>
              </div>
            ))}
          </div>
        </Sec>
      )}
      <Sec id="as-capabilities" title="Capabilities">
        <div class="as-tags">
          {(i?.capabilities ?? []).map((c) => (
            <Tag key={c}>{c}</Tag>
          ))}
        </div>
      </Sec>
      <div id="as-kernel">
        {conversation ? (
          <KernelCheckpoint store={store} conversation={conversation} />
        ) : (
          <Sec title="Saved Python checkpoint">
            <p class="as-note">Open a conversation to see its saved Python checkpoint.</p>
          </Sec>
        )}
      </div>
      <Sec id="as-context" title="Context policy">
        <p class="as-body">{explainer}</p>
        <p class="as-note">The context budget and compaction are per conversation: open a conversation and its Context panel.</p>
      </Sec>
    </>
  );
}

function AppearanceView() {
  const p = prefs.value;
  const [lo, hi] = limits.textSize;
  return (
    <Sec title="Appearance">
      <div class="as-form">
        <span class="as-label">Theme</span>
        <Segmented<Appearance>
          label="Theme"
          value={p.appearance}
          options={[
            { value: "system", label: "System" },
            { value: "light", label: "Light" },
            { value: "dark", label: "Dark" },
          ]}
          onChange={(v) => setPref("appearance", v)}
        />
        <span class="as-label">Text size</span>
        <Segmented
          label="Text size"
          value={String(p.textSize)}
          options={Array.from({ length: hi - lo + 1 }, (_, n) => ({ value: String(lo + n), label: String(lo + n) }))}
          onChange={(v) => setPref("textSize", Number(v))}
        />
      </div>
      <p class="as-note">Text size applies to message and memory text; the interface stays at its fixed size.</p>
    </Sec>
  );
}

/** AgentSection is the body of the Agent sheet (slots.sections.agent). */
export function AgentSection({ store }: SectionProps) {
  const tab = agentTab.value;
  return (
    <div class="asheet">
      {phone.value ? (
        <select class="field-input asheet-section" aria-label="Agent section" value={tab} onChange={(e) => (agentTab.value = e.currentTarget.value as AgentTab)}>
          {agentSections.map((t) => <option key={t.id} value={t.id}>{t.label}</option>)}
        </select>
      ) : (
        <nav class="asheet-nav" aria-label="Agent sections">
          {agentSections.map((t) => (
            <button type="button" key={t.id} class={`row${tab === t.id ? " selected" : ""}`} aria-current={tab === t.id || undefined} onClick={() => (agentTab.value = t.id)}>
              <span class="lead">
                <Icon name={t.icon} size={14} />
              </span>
              <span class="lbl">{t.label}</span>
            </button>
          ))}
        </nav>
      )}
      <div class="asheet-body" aria-label={agentSections.find((t) => t.id === tab)!.label}>
        {tab === "identity" && <IdentityView store={store} />}
        {tab === "skills" && (has("skills") ? <SkillsView store={store} /> : <Absent what="skills" />)}
        {tab === "mcp" && (has("mcp") ? <MCPView store={store} /> : <Absent what="MCP connections" />)}
        {tab === "models" && <ModelsView store={store} />}
        {tab === "voice" && <VoiceSection key={`${store.generation}:${store.profileId}`} store={store} />}
        {tab === "diagnostics" && <DiagnosticsView store={store} />}
        {tab === "appearance" && <AppearanceView />}
      </div>
    </div>
  );
}
