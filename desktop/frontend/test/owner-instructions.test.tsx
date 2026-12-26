import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { AgentSection, agentTab } from "../src/agent/agent";
import { clearInstructionDrafts } from "../src/agent/instructions";
import { adopt } from "../src/bridge/events";
import { info } from "../src/shell/data";
import { windowWidth } from "../src/shell/state";
import { connection, home, profileStore, profiles } from "../src/state/profile";

type Handler = (...args: unknown[]) => Promise<unknown>;
let root: HTMLDivElement;

const reply = (data: unknown, profile = "default") =>
  Promise.resolve({ generation: 1, profile_id: profile, data: structuredClone(data) });

async function flush() {
  for (let round = 0; round < 5; round++) {
    await act(async () => {
      for (let i = 0; i < 10; i++) {
        await Promise.resolve();
      }
    });
  }
}

function mockApp(handlers: Record<string, Handler>) {
  window.runtime = { EventsOn: () => () => {} };
  window.go = { main: { App: handlers } };
}

beforeEach(() => {
  root = document.createElement("div");
  document.body.append(root);
  clearInstructionDrafts();
  adopt(1);
  windowWidth.value = 1200;
  home.value = { home: "/tmp/stead", generation: 1, connection: "connected" };
  connection.value = "connected";
  profiles.value = [{ id: "default", name: "LPP", state: "running" }];
  info.value = {
    protocol_version: 2,
    daemon_instance: "inst-1",
    pid: 1,
    state: "running",
    home: "/tmp/stead",
    product: "Stead",
    default_model: { provider: "anthropic", model: "claude-opus-5-5", thinking: "high" },
    slack_enabled: false,
    limits: { max_body_bytes: 1e6, max_input_bytes: 1e6, max_page_rows: 200, max_text_bytes: 1e6, max_code_bytes: 1e6, max_timing_runs: 50, max_shell_tail_lines: 200, max_shell_tail_bytes: 1e6, max_memory_bytes: 1e6, max_work_agents: 64, max_event_bytes: 1e6, max_attachment_bytes: 1e6 },
    capabilities: ["owner.instructions", "skills", "mcp.switch"],
  };
  agentTab.value = "identity";
});

afterEach(() => {
  render(null, root);
  root.remove();
  windowWidth.value = 1200;
  clearInstructionDrafts();
});

test("hides Instructions section when daemon lacks owner.instructions capability", async () => {
  info.value = { ...info.value!, capabilities: ["skills"] };
  agentTab.value = "instructions";
  await act(() => {
    render(<AgentSection store={profileStore("default")} />, root);
  });
  const nav = Array.from(root.querySelectorAll<HTMLButtonElement>(".asheet-nav button")).map((b) => b.textContent);
  expect(nav).not.toContain("Instructions");
  expect(root.querySelector(".asheet-body")?.getAttribute("aria-label")).toBe("Identity & defaults");
});

test("shows Instructions second after Identity & defaults on desktop and phone", async () => {
  mockApp({
    OwnerInstructions: () => reply({ text: "Be concise.", revision: 1, max_chars: 8000 }),
  });
  await act(() => {
    render(<AgentSection store={profileStore("default")} />, root);
  });
  const nav = Array.from(root.querySelectorAll<HTMLButtonElement>(".asheet-nav button")).map((b) => b.textContent);
  expect(nav[0]).toBe("Identity & defaults");
  expect(nav[1]).toBe("Instructions");

  windowWidth.value = 390;
  await flush();
  const options = Array.from(root.querySelectorAll<HTMLOptionElement>(".asheet-section option")).map((o) => o.textContent);
  expect(options[0]).toBe("Identity & defaults");
  expect(options[1]).toBe("Instructions");
});

test("save is active only on change, survives section switch, and saves cleanly", async () => {
  let stored = { text: "Initial rule.", revision: 1, max_chars: 8000 };
  const saveSpy = vi.fn<Handler>(async (_p, req) => {
    const body = req as { text: string; revision: number };
    stored = { text: body.text, revision: body.revision + 1, max_chars: 8000 };
    return reply(stored);
  });
  mockApp({
    OwnerInstructions: () => reply(stored),
    SaveOwnerInstructions: saveSpy,
  });

  agentTab.value = "instructions";
  await act(() => {
    render(<AgentSection store={profileStore("default")} />, root);
  });
  await flush();

  const textarea = () => root.querySelector<HTMLTextAreaElement>("#owner-instructions-text")!;
  const saveBtn = () => Array.from(root.querySelectorAll<HTMLButtonElement>("button")).find((b) => b.textContent === "Save" || b.textContent === "Saving…")!;

  expect(textarea().value).toBe("Initial rule.");
  expect(saveBtn().disabled).toBe(true);

  await act(() => {
    textarea().value = "Updated draft rule.";
    textarea().dispatchEvent(new Event("input", { bubbles: true }));
  });
  expect(saveBtn().disabled).toBe(false);

  // Switch away to Identity & defaults and back: draft survives.
  await act(() => {
    agentTab.value = "identity";
  });
  await flush();
  await act(() => {
    agentTab.value = "instructions";
  });
  await flush();
  expect(textarea().value).toBe("Updated draft rule.");
  expect(saveBtn().disabled).toBe(false);

  // Save updates revision and disables button.
  await act(async () => {
    saveBtn().click();
    await flush();
  });
  expect(saveSpy).toHaveBeenCalledWith("default", { text: "Updated draft rule.", revision: 1 });
  expect(saveBtn().disabled).toBe(true);
  expect(root.textContent).toContain("Saved. Applies from the next run.");
});

test("refused stale save keeps draft and allows keeping draft or loading latest", async () => {
  let server = { text: "v1", revision: 1, max_chars: 8000 };
  mockApp({
    OwnerInstructions: () => reply(server),
    SaveOwnerInstructions: async (_p, req) => {
      const body = req as { text: string; revision: number };
      if (body.revision !== server.revision) {
        server = { text: "v2 from other device", revision: 2, max_chars: 8000 };
        throw JSON.stringify({ code: "conflict", message: "owner instructions changed elsewhere", retryable: false });
      }
      server = { text: body.text, revision: server.revision + 1, max_chars: 8000 };
      return reply(server);
    },
  });

  agentTab.value = "instructions";
  await act(() => {
    render(<AgentSection store={profileStore("default")} />, root);
  });
  await flush();

  server = { text: "v2 from other device", revision: 2, max_chars: 8000 };

  const textarea = root.querySelector<HTMLTextAreaElement>("#owner-instructions-text")!;
  await act(() => {
    textarea.value = "my local draft";
    textarea.dispatchEvent(new Event("input", { bubbles: true }));
  });
  const saveBtn = () => Array.from(root.querySelectorAll<HTMLButtonElement>("button")).find((b) => b.textContent === "Save")!;
  await act(async () => {
    saveBtn().click();
    await flush();
  });

  expect(textarea.value).toBe("my local draft");
  expect(root.textContent).toContain("Instructions changed elsewhere");

  const keepBtn = Array.from(root.querySelectorAll<HTMLButtonElement>("button")).find((b) => b.textContent === "Keep my draft")!;
  await act(async () => {
    keepBtn.click();
    await flush();
  });
  expect(textarea.value).toBe("my local draft");
  await act(async () => {
    saveBtn().click();
    await flush();
  });
  expect(server.text).toBe("my local draft");
  expect(server.revision).toBe(3);
});

test("unreadable load error shows alert instead of empty form", async () => {
  mockApp({
    OwnerInstructions: () =>
      Promise.reject(JSON.stringify({ code: "internal", message: "owner instructions are unreadable", retryable: false })),
  });

  agentTab.value = "instructions";
  await act(() => {
    render(<AgentSection store={profileStore("default")} />, root);
  });
  await flush();

  expect(root.querySelector("#owner-instructions-text")).toBeNull();
  expect(root.textContent).toContain("owner instructions are unreadable");
});
