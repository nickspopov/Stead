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

const getTextarea = () => root.querySelector<HTMLTextAreaElement>("#owner-instructions-text")!;
const getButton = (label: string) =>
  Array.from(root.querySelectorAll<HTMLButtonElement>("button")).find((b) => b.textContent === label);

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

test("accessible markup: aria-describedby, no live region on counter, no placeholder, readOnly on save", async () => {
  const saveCall = deferred<unknown>();
  mockApp({
    OwnerInstructions: () => reply({ text: "" }),
    SaveOwnerInstructions: () => saveCall.promise,
  });
  agentTab.value = "instructions";
  await act(() => {
    render(<AgentSection store={profileStore("default")} />, root);
  });
  await flush();

  const ta = getTextarea();
  expect(ta.getAttribute("placeholder")).toBeNull();
  expect(ta.getAttribute("aria-label")).toBe("Instructions");
  expect(ta.getAttribute("aria-describedby")).toBe("owner-instructions-desc");
  expect(root.querySelector("#owner-instructions-desc")?.textContent).toBe(
    "Your own part of the system prompt. Every conversation of this agent reads it, and so does every subagent it starts, even one without memory.",
  );
  // Counter must not be a live region.
  const counter = Array.from(root.querySelectorAll("p")).find((p) => p.textContent === "0 of 8,000 characters")!;
  expect(counter.getAttribute("aria-live")).toBeNull();

  // During save, textarea is readOnly (keeps focus), not disabled.
  await act(() => {
    ta.value = "rule";
    ta.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await act(() => {
    getButton("Save")!.click();
  });
  expect(ta.readOnly).toBe(true);
  expect(ta.disabled).toBe(false);

  await act(async () => {
    saveCall.resolve({ generation: 1, profile_id: "default", data: { text: "rule" } });
    await flush();
  });
  expect(root.textContent).toContain("Saved.");
  expect(root.textContent).not.toContain("Saved. Applies");
});

test("other device saves during a draft: conflict on return, focusable saved text, alert only on one sentence", async () => {
  let server = { text: "v1 text" };
  mockApp({
    OwnerInstructions: () => reply(server),
    SaveOwnerInstructions: async (_p, req) => {
      const body = req as { text: string; base: string | null };
      if (body.base !== server.text) {
        throw JSON.stringify({ code: "conflict", message: "owner instructions changed elsewhere", retryable: false });
      }
      server = { text: body.text };
      return reply(server);
    },
  });

  agentTab.value = "instructions";
  await act(() => {
    render(<AgentSection store={profileStore("default")} />, root);
  });
  await flush();

  await act(() => {
    getTextarea().value = "my draft from v1";
    getTextarea().dispatchEvent(new Event("input", { bubbles: true }));
  });
  await act(() => { agentTab.value = "identity"; });
  await flush();

  // Another device saves a new text.
  server = { text: "saved on another device" };

  await act(() => { agentTab.value = "instructions"; });
  await flush();

  expect(getTextarea().value).toBe("my draft from v1");
  const alert = root.querySelector('[role="alert"]')!;
  expect(alert.textContent).toBe("This text was changed in another window. Your draft is kept.");
  const savedPre = root.querySelector<HTMLElement>(".inst-saved")!;
  expect(savedPre.textContent).toBe("saved on another device");
  expect(savedPre.tabIndex).toBe(0);
  expect(getButton("Save")!.disabled).toBe(true);

  // Keep my draft updates base and instructs owner to press Save.
  await act(() => { getButton("Keep my draft")!.click(); });
  expect(root.textContent).toContain("Press Save");
  expect(getButton("Save")!.disabled).toBe(false);
  await act(async () => {
    getButton("Save")!.click();
    await flush();
  });
  expect(server.text).toBe("my draft from v1");
});

test("failed read after 409 refusal clears server state, hides conflict buttons, keeps draft, and offers Retry", async () => {
  let reads = 0;
  let server = { text: "A" };
  mockApp({
    OwnerInstructions: () => {
      reads++;
      if (reads === 2) {
        return Promise.reject(JSON.stringify({ code: "unavailable", message: "daemon offline", retryable: true }));
      }
      return reply(server);
    },
    SaveOwnerInstructions: async () => {
      server = { text: "C" };
      throw JSON.stringify({ code: "conflict", message: "owner instructions changed elsewhere", retryable: false });
    },
  });

  agentTab.value = "instructions";
  await act(() => {
    render(<AgentSection store={profileStore("default")} />, root);
  });
  await flush();

  await act(() => {
    getTextarea().value = "B";
    getTextarea().dispatchEvent(new Event("input", { bubbles: true }));
  });
  await act(async () => {
    getButton("Save")!.click();
    await flush();
  });

  // Must NOT show obsolete "A" or conflict buttons while server is unknown.
  expect(getTextarea().value).toBe("B");
  expect(root.querySelector(".inst-saved")).toBeNull();
  expect(getButton("Keep my draft")).toBeUndefined();
  expect(getButton("Load the saved text")).toBeUndefined();
  expect(getButton("Save")!.disabled).toBe(true);
  expect(getButton("Retry")).toBeDefined();

  // Retry fetches "C" and reveals the real conflict cleanly.
  await act(async () => {
    getButton("Retry")!.click();
    await flush();
  });
  expect(getTextarea().value).toBe("B");
  expect(root.querySelector(".inst-saved")?.textContent).toBe("C");
});

test("lost save answer: confirmed when it landed, kept with exact message when it did not, and 409 after prior lost save reports Saved", async () => {
  let server = { text: "v1" };
  let dropAndCommit = false;
  let failRead = false;
  mockApp({
    OwnerInstructions: () => {
      if (failRead) {
        return Promise.reject(JSON.stringify({ code: "unavailable", message: "offline", retryable: true }));
      }
      return reply(server);
    },
    SaveOwnerInstructions: async (_p, req) => {
      const body = req as { text: string; base: string | null };
      if (dropAndCommit) {
        server = { text: body.text };
        throw JSON.stringify({ code: "unavailable", message: "connection lost", retryable: true });
      }
      if (body.base !== server.text) {
        throw JSON.stringify({ code: "conflict", message: "changed", retryable: false });
      }
      throw JSON.stringify({ code: "unavailable", message: "timeout", retryable: true });
    },
  });

  agentTab.value = "instructions";
  await act(() => {
    render(<AgentSection store={profileStore("default")} />, root);
  });
  await flush();

  // 1. Lost answer WITHOUT save landing.
  await act(() => {
    getTextarea().value = "unsaved attempt";
    getTextarea().dispatchEvent(new Event("input", { bubbles: true }));
  });
  await act(async () => {
    getButton("Save")!.click();
    await flush();
  });
  expect(getTextarea().value).toBe("unsaved attempt");
  expect(root.textContent).toContain("Stead has not confirmed the save. Your draft is kept.");

  // 2. Lost answer WITH save landing.
  dropAndCommit = true;
  await act(async () => {
    getButton("Save")!.click();
    await flush();
  });
  expect(root.textContent).toContain("Saved.");
  expect(getButton("Save")!.disabled).toBe(true);

  // 3. Lost answer WITH save landing AND failed check read, then Retry -> Saved (not false conflict!).
  failRead = true;
  await act(() => {
    getTextarea().value = "second commit";
    getTextarea().dispatchEvent(new Event("input", { bubbles: true }));
  });
  await act(async () => {
    getButton("Save")!.click();
    await flush();
  });
  expect(root.textContent).toContain("Stead has not confirmed the save. Your draft is kept.");

  failRead = false;
  await act(async () => {
    getButton("Retry")!.click();
    await flush();
  });
  expect(root.querySelector(".inst-saved")).toBeNull();
  expect(getTextarea().value).toBe("second commit");
  expect(getButton("Save")!.disabled).toBe(true);
});

test("reconnect refreshes without touching draft and surfaces remote edits", async () => {
  let server = { text: "initial" };
  mockApp({
    OwnerInstructions: () => reply(server),
  });

  agentTab.value = "instructions";
  await act(() => {
    render(<AgentSection store={profileStore("default")} />, root);
  });
  await flush();

  await act(() => {
    getTextarea().value = "local edit";
    getTextarea().dispatchEvent(new Event("input", { bubbles: true }));
  });

  // Disconnect, remote edits while offline, reconnect.
  await act(() => { connection.value = "reconnecting"; });
  server = { text: "remote edit while offline" };
  await act(async () => {
    connection.value = "connected";
    await flush();
  });

  expect(getTextarea().value).toBe("local edit");
  expect(root.querySelector(".inst-saved")?.textContent).toBe("remote edit while offline");
});

test("damaged record states old text cannot be shown and Replace the damaged text sends base: null", async () => {
  let damaged = true;
  let stored = { text: "" };
  const saveSpy = vi.fn<Handler>(async (_p, req) => {
    const body = req as { text: string; base: string | null };
    expect(body.base).toBeNull();
    damaged = false;
    stored = { text: body.text };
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

  expect(root.textContent).toContain("the old text cannot be shown");
  await act(() => {
    getTextarea().value = "Fresh instructions.";
    getTextarea().dispatchEvent(new Event("input", { bubbles: true }));
  });
  await act(async () => {
    getButton("Replace the damaged text")!.click();
    await flush();
  });
  expect(saveSpy).toHaveBeenCalledWith("default", { text: "Fresh instructions.", base: null });
  expect(root.textContent).toContain("Saved.");
});
