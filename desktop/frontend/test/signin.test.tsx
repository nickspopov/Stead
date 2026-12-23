// Signing in from the desktop app: the first screen, what follows a login, the
// question before a stored one is replaced, and the way in from a failed run.
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi, type Mock } from "vitest";
import { adopt, generation } from "../src/bridge/events";
import type { SignInState } from "../src/bridge/signin";
import type { RunState } from "../src/bridge/types";
import { slots } from "../src/shell/slots";
import { installSignIn } from "../src/signin";
import { Start } from "../src/start";
import { activeProfileId, connection, home, profiles, profileStore } from "../src/state/profile";
import { RunEnd } from "../src/transcript/ledger";

type Bound = (...args: any[]) => Promise<unknown>;
let host: SignInState;
let model: string;
let app: Record<string, Mock<Bound>>;
let root: HTMLElement;
let uninstall: () => void;

const reply = (data: unknown, profile = "") => Promise.resolve({ generation: generation.value, profile_id: profile, data: structuredClone(data) });
const list = () => [{ id: "default", name: "Stead", model }];
const store = (stored: string[]) => (host.providers = [["anthropic", "opus"], ["openai-codex", "astra"]].map(([provider, m]) => ({ provider, model: m, stored: stored.includes(provider), usable: stored.includes(provider) })));
const tick = (ms = 0) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
const button = (label: string) => [...root.querySelectorAll("button")].find((b) => b.textContent?.includes(label));
const press = async (label: string) => {
  await act(() => button(label)!.click());
  await tick();
};
const finish = (outcome: string, stored: string[] = []) => {
  host = { ...host, state: outcome ? "failed" : "done", reason: outcome || undefined, code: undefined, finished_at: new Date().toISOString() };
  store(stored);
  return tick(1000);
};

beforeEach(() => {
  vi.useFakeTimers({ now: new Date("2026-12-23T12:00:00Z") });
  localStorage.clear();
  adopt(generation.value + 1);
  model = "anthropic/opus";
  host = { state: "idle", providers: [] };
  store([]);
  let n = 0;
  app = {
    SignIn: vi.fn<Bound>(() => reply(host)),
    StartSignIn: vi.fn<Bound>((provider) => {
      host = { ...host, id: `l${++n}`, provider, state: "waiting", reason: undefined, code: provider === "openai-codex" ? "ABCD-1234" : undefined };
      return reply(host);
    }),
    CancelSignIn: vi.fn<Bound>(() => reply(host)),
    SetDefaultModel: vi.fn<Bound>((profile, rid, provider, id) => ((model = `${provider}/${id}`), reply({ request_id: rid, status: "settled" }, profile))),
    Home: vi.fn<Bound>(() => Promise.resolve({ home: "/tmp/home", generation: generation.value, connection: "connected" })),
    Profiles: vi.fn<Bound>(() => reply({ profiles: list() })),
    Info: vi.fn<Bound>(() => reply({ capabilities: [] })),
    Conversations: vi.fn<Bound>(() => reply({ conversations: [] }, "default")),
  };
  window.runtime = { EventsOn: () => () => {} };
  window.go = { main: { App: app } };
  home.value = { home: "/tmp/home", generation: generation.value, connection: "connected" };
  connection.value = "connected";
  profiles.value = list();
  activeProfileId.value = "default";
  root = document.body.appendChild(document.createElement("div"));
  uninstall = installSignIn();
});

afterEach(() => {
  render(null, root);
  root.remove();
  uninstall();
  vi.useRealTimers();
});

const start = async () => {
  await act(() => render(<Start store={profileStore("default")} />, root));
  await tick();
};

test("ChatGPT on a new agent: the code, then its model is selected and the composer is there", async () => {
  await start();
  expect(root.querySelector("textarea")).toBeNull();
  await press("Sign in with ChatGPT");
  expect(app.StartSignIn.mock.calls).toEqual([["openai-codex", false]]);
  expect(root.querySelector(".signin-code code")!.textContent).toBe("ABCD-1234");
  expect(button("Sign in with Claude")).toBeUndefined();
  await finish("", ["openai-codex"]);
  await tick();
  expect(app.SetDefaultModel.mock.calls[0].filter((_, i) => i !== 1)).toEqual(["default", "openai-codex", "astra"]);
  expect(root.querySelector("textarea")).not.toBeNull();
  const reads = app.SignIn.mock.calls.length;
  await tick(5000);
  expect(app.SignIn.mock.calls.length).toBe(reads);
});

test("a model that works keeps its place after a login to the other provider", async () => {
  store(["anthropic"]);
  uninstall();
  uninstall = installSignIn();
  const Accounts = slots.signIn!.Accounts;
  await act(() => render(<Accounts />, root));
  await tick();
  await press("Sign in with ChatGPT");
  await finish("", ["anthropic", "openai-codex"]);
  expect(app.SetDefaultModel).not.toHaveBeenCalled();
});

test("each failure says what to do; a cancel says nothing; a restarted host ends the wait", async () => {
  await start();
  for (const [reason, text] of [["timeout", "within 10 minutes"], ["browser", "stead auth login --provider anthropic"], ["failed", "nothing was saved"]]) {
    await press("Sign in with Claude");
    await finish(reason);
    expect(root.querySelector("[role=alert]")!.textContent).toContain(text);
  }
  await press("Sign in with Claude");
  expect(root.querySelector("[role=alert]")).toBeNull();
  await finish("cancelled");
  expect(root.querySelector("[role=alert]")).toBeNull();
  await press("Sign in with Claude");
  app.SignIn.mockImplementationOnce(() => Promise.reject(JSON.stringify({ code: "unavailable", message: "gone", retryable: true })));
  await tick(1000);
  expect(root.querySelector(".signin-running")).not.toBeNull();
  host = { state: "idle", providers: host.providers };
  await tick(1000);
  expect(root.querySelector("[role=alert]")!.textContent).toContain("Stead restarted");
});

test("a stored login is replaced only after a yes, also when only the host knew of it", async () => {
  await start();
  await press("Sign in with Claude");
  await finish("exists");
  expect(root.querySelector(".signin-ask")).not.toBeNull();
  await press("Keep it");
  expect(app.StartSignIn).toHaveBeenCalledTimes(1);
  store(["anthropic"]);
  const Accounts = slots.signIn!.Accounts;
  await act(() => slots.signIn!.refresh());
  await act(() => render(<Accounts />, root));
  await tick();
  await press("Sign in to Claude again");
  expect(app.StartSignIn).toHaveBeenCalledTimes(1);
  await press("Sign in again");
  expect(app.StartSignIn.mock.calls[1]).toEqual(["anthropic", true]);
});

test("a login that another window started is shown, and its result is not lost", async () => {
  await start();
  app.StartSignIn.mockImplementationOnce(() => {
    host = { ...host, id: "other", provider: "openai-codex", state: "waiting", code: "WXYZ-1" };
    return Promise.reject(JSON.stringify({ code: "conflict", message: "another sign-in is running", retryable: false }));
  });
  await press("Sign in with Claude");
  expect(root.querySelector(".signin-stage")!.textContent).toContain("ChatGPT");
  await press("Cancel");
  expect(app.CancelSignIn.mock.calls).toEqual([["other"]]);
});

test("under a failed run: sign in there, then the owner sends the message again; the web page has the command", async () => {
  store(["anthropic"]);
  uninstall();
  uninstall = installSignIn();
  const run = { id: "r1", status: "failed", failure: "model/sign-in", failed_model: "anthropic/opus", finished_at: "2026-12-23T11:59:00Z" } as RunState;
  const show = () => act(() => render(<RunEnd run={run} ctx={{ profileId: "default", conversationId: "c1", agentName: "Stead" }} />, root));
  await show();
  await tick();
  expect(root.textContent).not.toContain("terminal");
  await press("Sign in to Claude again");
  await press("Sign in again");
  await finish("", ["anthropic"]);
  expect(root.textContent).toContain("You are signed in to Claude. Send your message again.");
  expect(button("Sign in")).toBeUndefined();

  // An older failure has no button: the conversation went on after it.
  profileStore("default").conversations.value = [{ id: "c1", title: "c1", origin: "local", writable: true, active: false, model: { provider: "anthropic", model: "opus" }, last_run: { id: "r2", status: "completed" } }];
  await show();
  expect(root.querySelector(".errc-act")).toBeNull();
  profileStore("default").conversations.value = [];

  uninstall();
  render(null, root);
  await show();
  expect(root.textContent).toContain("stead auth login --provider anthropic");
  expect(button("Sign in")).toBeUndefined();
});

test("only a login this page started selects a model, for the agent it was started for", async () => {
  const two = () => [{ id: "default", name: "Stead", model }, { id: "second", name: "Second", model: "anthropic/opus" }];
  app.Profiles.mockImplementation(() => reply({ profiles: two() }));
  profiles.value = two();
  await start();
  await press("Sign in with ChatGPT");
  activeProfileId.value = "second";
  await finish("", ["openai-codex"]);
  expect(app.SetDefaultModel.mock.calls.map((c) => c[0])).toEqual(["default"]);

  // Another window's login is shown, but it is no choice of a model for this agent.
  app.SetDefaultModel.mockClear();
  activeProfileId.value = "default";
  model = "anthropic/opus";
  profiles.value = two();
  store([]);
  host = { ...host, state: "waiting", id: "other", provider: "openai-codex" };
  await act(() => slots.signIn!.refresh());
  await finish("", ["openai-codex"]);
  expect(app.SetDefaultModel).not.toHaveBeenCalled();
});

test("neither a late older answer nor a lost one hides a running login", async () => {
  await start();
  let late!: () => void;
  const idle = structuredClone(host);
  app.SignIn.mockImplementationOnce(() => new Promise((r) => (late = () => r(reply(idle)))));
  await act(() => slots.signIn!.refresh());
  await press("Sign in with ChatGPT");
  late();
  await tick();
  expect(root.querySelector(".signin-running")).not.toBeNull();
  await finish("cancelled");
  app.StartSignIn.mockImplementationOnce((provider) => {
    host = { ...host, id: "l9", provider, state: "waiting", reason: undefined };
    return Promise.reject(JSON.stringify({ code: "unavailable", message: "gone", retryable: true }));
  });
  await press("Sign in with Claude");
  expect(root.querySelector(".signin-running")).not.toBeNull();
});

test("a home attached during a call, and a read that fails, still end with the host's state", async () => {
  await start();
  let refuseStart!: () => void;
  app.StartSignIn.mockImplementationOnce(() => new Promise((_, reject) => (refuseStart = () => reject(JSON.stringify({ code: "stale_generation", message: "stale", retryable: false })))));
  await press("Sign in with Claude");
  let first!: () => void;
  app.SignIn.mockImplementationOnce(() => new Promise((r) => (first = () => r(reply(host)))));
  await act(() => void adopt(generation.value + 1));
  refuseStart();
  await tick();
  first();
  await tick();
  expect(button("Sign in with Claude")).toBeDefined();
  expect(root.querySelector("[role=alert]")).toBeNull();

  const gone = () => Promise.reject(JSON.stringify({ code: "unavailable", message: "gone", retryable: true }));
  app.StartSignIn.mockImplementationOnce((provider) => ((host = { ...host, id: "l9", provider, state: "waiting" }), gone()));
  app.SignIn.mockImplementationOnce(gone);
  const { SignIn } = await import("../src/signin");
  await act(() => render(<SignIn providers={["anthropic"]} />, root));
  await press("Sign in with Claude");
  await tick(1000);
  expect(root.querySelector(".signin-running")).not.toBeNull();
});
