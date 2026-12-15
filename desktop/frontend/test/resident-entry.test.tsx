// Resident owner entry: the agent menu, /resident, the header actions, the sheet host and the board link.
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { selectedBoard } from "../src/board/state";
import { adopt } from "../src/bridge/events";
import type { Conversation, Info } from "../src/bridge/types";
import { available, dispatch } from "../src/commands/dispatcher";
import { ConversationPane } from "../src/conversation/pane";
import { installResident } from "../src/resident";
import { openResident, openResidentBoard, residentSheet } from "../src/resident/open";
import { info, listKey, listsLoaded } from "../src/shell/data";
import { AgentTile } from "../src/shell/sidebar";
import { slots } from "../src/shell/slots";
import { section } from "../src/shell/state";
import { activeProfileId, connection, home, profileStore, profiles } from "../src/state/profile";

vi.mock("../src/resident/sheet", () => ({
  ResidentSheet: ({ profileId }: { profileId: string }) => <div class="resident-sheet-stub" data-profile={profileId} />,
}));

const conv = (id: string, over: Partial<Conversation> = {}): Conversation => ({ id, title: id, origin: "local", writable: true, model: { provider: "fake", model: "echo" }, active: false, ...over });
const resident = conv("res", { title: "Resident", resident: { mode: "on", epoch: 1 } } as Partial<Conversation>);
let calls: string[];
let listed: Conversation[];
let root: HTMLElement;
let uninstall: () => void;

beforeEach(() => {
  calls = [];
  listed = [conv("c1")];
  window.runtime = { EventsOn: () => () => {} };
  // Every binding call is recorded; only Conversations answers.
  const App = new Proxy({} as Record<string, (...args: unknown[]) => Promise<unknown>>, {
    get: (_t, name: string) => (profile: string) => {
      calls.push(name);
      return name === "Conversations" ? Promise.resolve({ generation: 1, profile_id: profile, data: { conversations: structuredClone(listed) } }) : Promise.reject(new Error(`unexpected ${name}`));
    },
  });
  window.go = { main: { App } };
  adopt(1);
  home.value = { home: "/tmp/home", generation: 1, connection: "connected" };
  connection.value = "connected";
  profiles.value = [{ id: "default", name: "Stead" }, { id: "other", name: "Other" }] as typeof profiles.value;
  activeProfileId.value = "default";
  for (const id of ["default", "other"]) {
    profileStore(id).conversations.value = [];
    profileStore(id).selected.value = null;
  }
  info.value = { product: "Stead", protocol_version: 2, capabilities: ["resident.manage", "resident.inspection"] } as unknown as Info;
  section.value = "conversations";
  residentSheet.value = null;
  selectedBoard.value = {};
  slots.overlays = [];
  uninstall = installResident();
  root = document.body.appendChild(document.createElement("div"));
});

afterEach(() => {
  render(null, root);
  root.remove();
  uninstall();
});

const Overlays = () => <>{slots.overlays.map((O, i) => <O key={i} />)}</>;
const settle = () => act(async () => void (await new Promise((r) => setTimeout(r, 0))));

test("with a Resident in the list, /resident opens its chat and calls nothing", async () => {
  const store = profileStore("default");
  store.conversations.value = [conv("c1"), resident];
  expect(dispatch("resident", "", { profileId: "default" }, info.value!.capabilities)).toBe(true);
  await settle();
  expect(store.selected.value).toBe("res");
  expect(residentSheet.value).toBeNull();
  expect(calls).toEqual([]);
});

test("without a Resident the entry rereads the list, then opens the sheet and creates nothing", async () => {
  await act(() => render(<Overlays />, root));
  await act(() => openResident());
  expect(calls).toEqual(["Conversations"]);
  expect(root.querySelector(".resident-sheet-stub")?.getAttribute("data-profile")).toBe("default");
  expect(profileStore("default").selected.value).toBeNull();
});

test("a Resident that only the reread list shows is opened, not created", async () => {
  listed = [conv("c1"), resident];
  await openResident();
  expect(profileStore("default").selected.value).toBe("res");
  expect(residentSheet.value).toBeNull();
});

test("the command and the agent menu item need resident.manage", async () => {
  expect(available("resident", [])).toBeUndefined();
  info.value = { ...info.value!, capabilities: [] };
  await act(() => render(<AgentTile />, root));
  await act(() => root.querySelector<HTMLButtonElement>(".tile")!.click());
  expect(document.querySelector("#mi-resident")).toBeNull();
  render(null, root);
  info.value = { ...info.value!, capabilities: ["resident.manage"] };
  profileStore("default").conversations.value = [];
  listsLoaded.value = [...listsLoaded.value, listKey(profileStore("default"))];
  await act(() => render(<><AgentTile /><Overlays /></>, root));
  await act(() => root.querySelector<HTMLButtonElement>(".tile")!.click());
  await act(() => document.querySelector<HTMLButtonElement>("#mi-resident")!.click());
  await settle();
  expect(residentSheet.value).toBe("default");
  expect(calls).toEqual(["Conversations"]);
});

test("the sheet belongs to one profile: switching profile closes it for good", async () => {
  await act(() => render(<Overlays />, root));
  residentSheet.value = "default";
  await settle();
  expect(root.querySelector(".resident-sheet-stub")).not.toBeNull();
  await act(() => void (activeProfileId.value = "other"));
  expect(root.querySelector(".resident-sheet-stub")).toBeNull();
  expect(residentSheet.value).toBeNull();
  await act(() => void (activeProfileId.value = "default"));
  expect(root.querySelector(".resident-sheet-stub")).toBeNull();
});

test("the board link closes the sheet and selects system:resident on the Board page of that profile", () => {
  residentSheet.value = "default";
  openResidentBoard("default");
  expect(residentSheet.value).toBeNull();
  expect(section.value).toBe("board");
  expect(selectedBoard.value).toEqual({ default: "system:resident" });
  expect(calls).toEqual([]);
});

test("an Off Resident keeps the composer slot instead of the subagent read-only line", async () => {
  const store = profileStore("default");
  slots.composer = () => <div class="composer-stub" />;
  const off = { ...resident, writable: false, resident: { mode: "off", epoch: 2 } } as Conversation;
  await act(() => render(<ConversationPane store={store} conversation={off} />, root));
  expect(root.querySelector(".composer-stub")).not.toBeNull();
  expect(root.textContent).not.toContain("Subagent of");
  delete slots.composer;
});

test("the Resident page header has settings and board actions; an ordinary conversation has none", async () => {
  const store = profileStore("default");
  store.conversations.value = [conv("c1"), resident];
  await act(() => render(<ConversationPane store={store} conversation={conv("c1")} />, root));
  expect(root.querySelector('[aria-label="Resident settings"]')).toBeNull();
  render(null, root);
  await act(() => render(<ConversationPane store={store} conversation={resident} />, root));
  await act(() => root.querySelector<HTMLButtonElement>('[aria-label="Resident settings"]')!.click());
  expect(residentSheet.value).toBe("default");
  await act(() => root.querySelector<HTMLButtonElement>('[aria-label="Conversation"]')!.click());
  expect(document.querySelector("#mi-resident-settings")).not.toBeNull();
  await act(() => document.querySelector<HTMLButtonElement>("#mi-resident-board")!.click());
  expect(section.value).toBe("board");
  expect(selectedBoard.value.default).toBe("system:resident");
  expect(calls).toEqual([]);
});
