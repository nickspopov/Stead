import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { AgentSection, agentTab } from "../src/agent/agent";
import { clearInstructionDrafts } from "../src/agent/instructions";
import { adopt } from "../src/bridge/events";
import { info } from "../src/shell/data";
import { windowWidth } from "../src/shell/state";
import { connection, home, profileStore, profiles } from "../src/state/profile";
import { failureText } from "../src/transcript/failure";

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

function deferred<T>() {
  let resolve!: (v: T) => void;
  let reject!: (e: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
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
    limits: {
      max_body_bytes: 1e6,
      max_input_bytes: 1e6,
      max_page_rows: 200,
      max_text_bytes: 1e6,
      max_code_bytes: 1e6,
      max_timing_runs: 50,
      max_shell_tail_lines: 200,
      max_shell_tail_bytes: 1e6,
      max_memory_bytes: 1e6,
      max_work_agents: 64,
      max_event_bytes: 1e6,
      max_attachment_bytes: 1e6,
    },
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

test("shows Instructions second after Identity & defaults with agreed copy and no placeholder", async () => {
  mockApp({
    OwnerInstructions: () => reply({ text: "", revision: 0, max_chars: 8000 }),
  });
  agentTab.value = "instructions";
  await act(() => {
    render(<AgentSection store={profileStore("default")} />, root);
  });
  await flush();

  const nav = Array.from(root.querySelectorAll<HTMLButtonElement>(".asheet-nav button")).map((b) => b.textContent);
  expect(nav[0]).toBe("Identity & defaults");
  expect(nav[1]).toBe("Instructions");

  const textarea = root.querySelector<HTMLTextAreaElement>("#owner-instructions-text")!;
  expect(textarea.getAttribute("placeholder")).toBeNull();
  expect(textarea.getAttribute("aria-label")).toBe("Instructions");
  expect(root.textContent).toContain("Your own part of the system prompt. Every conversation of this agent reads it, and so does every subagent it starts, even one without memory.");
  expect(root.textContent).toContain("0 of 8,000 characters");
  expect(root.textContent).toContain("Applies from the next run. The agent has no command to change this text; what it learns itself stays in Memory.");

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

  // Switch away and back while revision is unchanged: draft survives.
  await act(() => { agentTab.value = "identity"; });
  await flush();
  await act(() => { agentTab.value = "instructions"; });
  await flush();
  expect(textarea().value).toBe("Updated draft rule.");
  expect(saveBtn().disabled).toBe(false);

  await act(async () => {
    saveBtn().click();
    await flush();
  });
  expect(saveSpy).toHaveBeenCalledWith("default", { text: "Updated draft rule.", revision: 1 });
  expect(saveBtn().disabled).toBe(true);
  expect(root.textContent).toContain("Saved. Applies from the next run.");
});

test("draft started from an older revision opens in conflict after returning from another section", async () => {
  let server = { text: "v1 text", revision: 1, max_chars: 8000 };
  mockApp({
    OwnerInstructions: () => reply(server),
    SaveOwnerInstructions: async (_p, req) => {
      const body = req as { text: string; revision: number };
      if (body.revision !== server.revision) {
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

  // Edit here at revision 1, then leave the section.
  const ta = root.querySelector<HTMLTextAreaElement>("#owner-instructions-text")!;
  await act(() => {
    ta.value = "my draft from v1";
    ta.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await act(() => { agentTab.value = "identity"; });
  await flush();

  // Another device saves revision 2.
  server = { text: "saved on another device", revision: 2, max_chars: 8000 };

  // Returning to Instructions must open in conflict and show the saved text, not silently adopt rev 2.
  await act(() => { agentTab.value = "instructions"; });
  await flush();

  expect(root.querySelector<HTMLTextAreaElement>("#owner-instructions-text")!.value).toBe("my draft from v1");
  expect(root.textContent).toContain("This text was changed in another window. Your draft is kept.");
  expect(root.querySelector(".inst-saved")?.textContent).toBe("saved on another device");
  const saveBtn = Array.from(root.querySelectorAll<HTMLButtonElement>("button")).find((b) => b.textContent === "Save")!;
  expect(saveBtn.disabled).toBe(true);

  // Loading the saved text replaces the draft cleanly.
  const loadBtn = Array.from(root.querySelectorAll<HTMLButtonElement>("button")).find((b) => b.textContent === "Load the saved text")!;
  await act(async () => {
    loadBtn.click();
    await flush();
  });
  expect(root.querySelector<HTMLTextAreaElement>("#owner-instructions-text")!.value).toBe("saved on another device");
  expect(root.querySelector(".inst-saved")).toBeNull();
});

test("lost save answer checks what is saved and reports saved when it landed", async () => {
  let server = { text: "v1", revision: 1, max_chars: 8000 };
  mockApp({
    OwnerInstructions: () => reply(server),
    SaveOwnerInstructions: async (_p, req) => {
      const body = req as { text: string; revision: number };
      // Daemon actually committed it, then connection dropped before reply.
      server = { text: body.text, revision: server.revision + 1, max_chars: 8000 };
      throw JSON.stringify({ code: "unavailable", message: "connection lost", retryable: true });
    },
  });

  agentTab.value = "instructions";
  await act(() => {
    render(<AgentSection store={profileStore("default")} />, root);
  });
  await flush();

  const ta = root.querySelector<HTMLTextAreaElement>("#owner-instructions-text")!;
  await act(() => {
    ta.value = "new text after drop";
    ta.dispatchEvent(new Event("input", { bubbles: true }));
  });
  const saveBtn = Array.from(root.querySelectorAll<HTMLButtonElement>("button")).find((b) => b.textContent === "Save")!;
  await act(async () => {
    saveBtn.click();
    await flush();
  });

  expect(root.textContent).toContain("Saved. Applies from the next run.");
  expect(root.textContent).not.toContain("connection lost");
  expect(saveBtn.disabled).toBe(true);
});

test("save finishing after section closes clears its cached draft, and stale reads do not overwrite newer ones", async () => {
  const firstRead = deferred<unknown>();
  const saveCall = deferred<unknown>();
  let readCount = 0;
  let server = { text: "v1", revision: 1, max_chars: 8000 };

  mockApp({
    OwnerInstructions: () => {
      readCount++;
      if (readCount === 1) return firstRead.promise;
      return reply(server);
    },
    SaveOwnerInstructions: () => saveCall.promise,
  });

  agentTab.value = "instructions";
  await act(() => {
    render(<AgentSection store={profileStore("default")} />, root);
  });
  // Switch away and back so a second read runs before the first resolves.
  await act(() => { agentTab.value = "identity"; });
  await act(() => { agentTab.value = "instructions"; });
  await flush();
  expect(root.querySelector<HTMLTextAreaElement>("#owner-instructions-text")!.value).toBe("v1");

  // Resolve the stale first read with older text: must not overwrite.
  await act(async () => {
    firstRead.resolve({ generation: 1, profile_id: "default", data: { text: "stale v0", revision: 0, max_chars: 8000 } });
    await flush();
  });
  expect(root.querySelector<HTMLTextAreaElement>("#owner-instructions-text")!.value).toBe("v1");

  // Start a save, close the section while it is in flight, then finish the save.
  const ta = root.querySelector<HTMLTextAreaElement>("#owner-instructions-text")!;
  await act(() => {
    ta.value = "saved while closed";
    ta.dispatchEvent(new Event("input", { bubbles: true }));
  });
  const saveBtn = Array.from(root.querySelectorAll<HTMLButtonElement>("button")).find((b) => b.textContent === "Save")!;
  await act(() => { saveBtn.click(); });
  await act(() => { agentTab.value = "identity"; });
  await flush();

  server = { text: "saved while closed", revision: 2, max_chars: 8000 };
  await act(async () => {
    saveCall.resolve({ generation: 1, profile_id: "default", data: server });
    await flush();
  });

  // Reopening Instructions shows the saved text cleanly with Save disabled (draft was cleared).
  await act(() => { agentTab.value = "instructions"; });
  await flush();
  expect(root.querySelector<HTMLTextAreaElement>("#owner-instructions-text")!.value).toBe("saved while closed");
  const reopenedSave = Array.from(root.querySelectorAll<HTMLButtonElement>("button")).find((b) => b.textContent === "Save")!;
  expect(reopenedSave.disabled).toBe(true);
});

test("damaged record offers explicit Replace the damaged text action", async () => {
  let damaged = true;
  let stored = { text: "", revision: 0, max_chars: 8000 };
  const saveSpy = vi.fn<Handler>(async (_p, req) => {
    const body = req as { text: string; revision: number; replace_damaged?: boolean };
    expect(body.replace_damaged).toBe(true);
    damaged = false;
    stored = { text: body.text, revision: 1, max_chars: 8000 };
    return reply(stored);
  });
  mockApp({
    OwnerInstructions: () =>
      damaged
        ? Promise.reject(JSON.stringify({ code: "internal", message: "owner instructions are unreadable", retryable: false, details: { reason: "damaged" } }))
        : reply(stored),
    SaveOwnerInstructions: saveSpy,
  });

  agentTab.value = "instructions";
  await act(() => {
    render(<AgentSection store={profileStore("default")} />, root);
  });
  await flush();

  expect(root.textContent).toContain("The stored instructions record is damaged.");
  const ta = root.querySelector<HTMLTextAreaElement>("#owner-instructions-text")!;
  const replaceBtn = Array.from(root.querySelectorAll<HTMLButtonElement>("button")).find((b) => b.textContent === "Replace the damaged text")!;
  expect(replaceBtn.disabled).toBe(false);

  await act(() => {
    ta.value = "Fresh instructions.";
    ta.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await act(async () => {
    replaceBtn.click();
    await flush();
  });
  expect(saveSpy).toHaveBeenCalledWith("default", { text: "Fresh instructions.", revision: 0, replace_damaged: true });
  expect(root.textContent).toContain("Saved. Applies from the next run.");
});

test("host/instructions failure text names the Agent window, section Instructions", () => {
  const msg = failureText("host/instructions");
  expect(msg).toContain("Agent window, section Instructions");
});
