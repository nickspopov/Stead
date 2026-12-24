// Agent sheet checklist (spec §3.5, §10 W9): every item of the round-1 Agent
// tabs (Overview, Skills, MCP, Models, Context, Daemon) and of the Kernel
// inspector tab is reachable from the Agent sheet and from a registered
// command (⌘K lists registered commands).
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { AgentSection, agentTab, type AgentTab } from "../src/agent/agent";
import { installAgent } from "../src/agent/index";
import { adopt } from "../src/bridge/events";
import type { Conversation, Info } from "../src/bridge/types";
import { commands, dispatch } from "../src/commands/dispatcher";
import { info } from "../src/shell/data";
import { agentOpen, windowWidth } from "../src/shell/state";
import { prefs } from "../src/state/prefs";
import { connection, home, profileStore } from "../src/state/profile";

const fsModule = "node:fs";
const { readFileSync } = (await import(fsModule)) as { readFileSync(path: string, encoding: "utf8"): string };
const fixture = (name: string) => JSON.parse(readFileSync(`../../internal/localapi/fixtures/${name}.json`, "utf8"));

const conv: Conversation = {
  id: "c0ffee00000000000000000000000001",
  title: "stead-dev",
  origin: "local",
  writable: true,
  cwd: "/home/owner/projects/stead",
  model: { provider: "anthropic", model: "claude-opus-5-5", thinking: "medium" },
  active: false,
};

/** Round-1 item → where it lives now: sheet section, text it shows, command id that reaches it. */
const checklist: { item: string; tab: AgentTab; shows: string; command: string }[] = [
  { item: "Overview: profile name and id", tab: "identity", shows: "default", command: "agent" },
  { item: "Overview: slash commands", tab: "identity", shows: "/skills", command: "agent" },
  { item: "Skills tab", tab: "skills", shows: "exa-search", command: "skills" },
  { item: "MCP tab", tab: "mcp", shows: "credential missing", command: "mcp" },
  { item: "Models tab", tab: "models", shows: "Catalog presence does not prove access.", command: "models" },
  { item: "Context tab (policy)", tab: "diagnostics", shows: "SQLite history is never deleted", command: "context-policy" },
  { item: "Daemon tab: state, home, pid, instance", tab: "diagnostics", shows: "pid ", command: "daemon" },
  { item: "Daemon tab: limits", tab: "diagnostics", shows: "max_body_bytes", command: "diagnostics" },
  { item: "Capabilities (Info.capabilities)", tab: "diagnostics", shows: "context.compact", command: "capabilities" },
  { item: "Kernel tab: saved Python checkpoint", tab: "diagnostics", shows: "Not saved: client, df", command: "kernel" },
  { item: "Appearance: theme and text size", tab: "appearance", shows: "Text size", command: "appearance" },
];

type Handler = (...args: unknown[]) => Promise<unknown>;
let root: HTMLElement;
const reply = (data: unknown, profile = "default") => Promise.resolve({ generation: 1, profile_id: profile, data: structuredClone(data) });

beforeEach(() => {
  const app: Record<string, Handler> = {
    Skills: vi.fn<Handler>(() => reply(fixture("skills"))),
    MCPConnections: vi.fn<Handler>(() => reply(fixture("mcp_connections"))),
    MCPTools: vi.fn<Handler>(() => Promise.reject(JSON.stringify({ code: "unsupported", message: "credential missing", retryable: false }))),
    Kernel: vi.fn<Handler>(() => reply(fixture("kernel"))),
    Info: vi.fn<Handler>(() => reply(fixture("info"), "")),
    Models: vi.fn<Handler>(() => reply(fixture("models"), "")),
  };
  window.runtime = { EventsOn: () => () => {} };
  window.go = { main: { App: app } };
  adopt(1);
  home.value = { home: "/tmp/home", generation: 1, connection: "connected" };
  connection.value = "connected";
  info.value = fixture("info") as Info;
  const store = profileStore("default");
  store.conversations.value = [conv];
  store.selected.value = conv.id;
  root = document.createElement("div");
  document.body.appendChild(root);
});

afterEach(() => {
  render(null, root);
  root.remove();
});

async function flush() {
  for (let round = 0; round < 5; round++) {
    await act(async () => {
      for (let i = 0; i < 10; i++) {
        await Promise.resolve();
      }
    });
  }
}

test.each(checklist)("$item is in the Agent sheet ($tab)", async ({ tab, shows }) => {
  const off = installAgent();
  try {
    agentTab.value = tab;
    await act(() => {
      render(<AgentSection store={profileStore("default")} />, root);
    });
    await flush();
    expect(root.textContent).toContain(shows);
  } finally {
    off();
  }
});

test.each(checklist)("$item is reachable by the command /$command", async ({ tab, command }) => {
  const off = installAgent();
  try {
    agentOpen.value = false;
    agentTab.value = tab === "identity" ? "models" : "identity";
    expect(commands.value.has(command)).toBe(true);
    expect(dispatch(command, "", { profileId: "default", conversationId: conv.id }, info.value!.capabilities)).toBe(true);
    expect(agentOpen.value).toBe(true);
    expect(agentTab.value).toBe(tab);
  } finally {
    off();
  }
});

test("each section button switches the sheet; the text size option writes the reading size", async () => {
  const off = installAgent();
  try {
    agentTab.value = "identity";
    await act(() => {
      render(<AgentSection store={profileStore("default")} />, root);
    });
    const nav = Array.from(root.querySelectorAll<HTMLButtonElement>(".asheet-nav button"));
    expect(nav.map((b) => b.textContent)).toEqual(["Identity & defaults", "Skills", "MCP", "Models", "Voice", "Diagnostics", "Appearance"]);
    await act(() => nav[6].click());
    expect(agentTab.value).toBe("appearance");
    const size = Array.from(root.querySelectorAll<HTMLButtonElement>('[aria-label="Text size"] button')).find((b) => b.textContent === "16")!;
    await act(() => size.click());
    expect(prefs.value.textSize).toBe(16);
  } finally {
    off();
  }
});

test("⌘K lists every checklist command under Diagnostics/Actions (W10: palette groups)", async () => {
  const { commandEntries } = await import("../src/palette/palette");
  const off = installAgent();
  try {
    const entries = commandEntries("", conv);
    for (const { command } of checklist) {
      const entry = entries.find((e) => e.key === `cmd:${command}`);
      expect(["Diagnostics", "Actions"], command).toContain(entry?.section);
      expect(entry?.disabled, command).toBeUndefined();
    }
  } finally {
    off();
  }
});

test("the identity tab shows the agent home under the user's home as ~", async () => {
  const off = installAgent();
  try {
    home.value = { home: "/home/owner/.stead", generation: 1, connection: "connected" };
    agentTab.value = "identity";
    await act(() => {
      render(<AgentSection store={profileStore("default")} />, root);
    });
    await flush();
    const path = root.querySelector<HTMLButtonElement>('.path[aria-label="Copy /home/owner/.stead"]')!;
    expect(path.textContent).toBe("~/.stead");
  } finally {
    off();
  }
});

test("the phone section picker leaves the width of the sheet for voice controls", async () => {
  const width = windowWidth.peek();
  try {
    windowWidth.value = 390;
    agentTab.value = "appearance";
    await act(() => { render(<AgentSection store={profileStore("default")} />, root); });
    const picker = root.querySelector<HTMLSelectElement>(".asheet-section")!;
    expect(root.querySelector(".asheet-nav")).toBeNull();
    expect(picker.value).toBe("appearance");
    await act(() => {
      picker.value = "voice";
      picker.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(agentTab.value).toBe("voice");
  } finally {
    windowWidth.value = width;
    agentTab.value = "identity";
  }
});
