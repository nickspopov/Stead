// Preview entry: installs the fixture App for ?scenario= and boots the real
// app (src/main.tsx). The import order matters: ./setup must run before the
// app module evaluates.
// Query: scenario, theme=dark|light, inspector=0|1, stream=<ms> (0 = off),
// appends=<n>, section=<id>, panel=<kind>[:<id>], select=<id>|none,
// resources=<phase>, keep=1 (keep localStorage), memory=<path> (open a memory file),
// open=palette|host|agent|resident|resident-off|resident-board|quote-jump|reply[,…] (named surfaces, after panel=; none = no scenario default).
// window.__preview holds the helpers probes drive.

import { prefsStorageKey } from "./storage";
import { daemon, params, resources, scenario, signIn } from "./setup";
import { boot } from "../src/main";
import { selectConversation, switchProfile } from "../src/shell/data";
import { newAgentOpen } from "../src/shell/agents";
import type { Board } from "../src/board/api";
import { boardDocument } from "../src/board/document";
import { phoneBoardOpen } from "../src/board/state";
import { boardWindowURL, bootBoardWindow, parseBoardWindow, setOpenBoardWindow } from "../src/board/window";
import { slots } from "../src/shell/slots";
import { installSignIn } from "../src/signin";
import { NotificationSettings } from "../src/notifications/settings";
import { section, sections, settingsOpen } from "../src/shell/state";
import { prefsKey, setPref } from "../src/state/prefs";
import { profileStore } from "../src/state/profile";
import { openMemoryFile } from "../src/memory/state";
import { openPanel as showPanel, type PanelTarget } from "../src/panel/state";
import { openPalette } from "../src/palette/state";
import { openAgent } from "../src/agent";
import { trays } from "../src/media/attachments";
import { openResidentBoard, openResidentSettings } from "../src/resident/open";
import { profileId } from "./fixture";
import type { Phase } from "./host";

if (prefsKey !== prefsStorageKey) {
  throw new Error(`preview/storage.ts writes ${prefsStorageKey} but src/state/prefs.ts reads ${prefsKey}`);
}

declare global {
  interface Window {
    __preview: Record<string, unknown>;
    __previewHost?: (message: string) => void;
  }
}

slots.notifications = NotificationSettings;
if (location.pathname.endsWith("web.html") || params.get("web") === "1") {
  setOpenBoardWindow((p, scope) => {
    window.open(boardWindowURL(p, scope), "_blank", "noopener");
  });
} else {
  installSignIn();
}
if (params.get("list") === "hidden") {
  setPref("boardListHidden", true);
}
const boardTarget = parseBoardWindow(location.search);
if (boardTarget) {
  bootBoardWindow(document.getElementById("app")!, boardTarget);
} else {
  boot(document.getElementById("app")!);
}

const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));
const frames = async (n = 2) => {
  for (let i = 0; i < n; i++) {
    await new Promise((r) => requestAnimationFrame(r));
  }
};
const until = async (fn: () => unknown, what: string, ms = 10_000) => {
  const end = performance.now() + ms;
  while (!fn()) {
    if (performance.now() > end) {
      throw new Error(`preview: timed out waiting for ${what}`);
    }
    await sleep(20);
  }
};
/** quiet resolves once no fixture call is in flight and none finished for 120 ms. */
const quiet = () => until(() => daemon.calls.inflight === 0 && performance.now() - daemon.calls.last > 120, "fixture calls to settle");

const selected = params.get("select") === "none" ? "" : (params.get("select") ?? scenario.selected);

async function select(id: string) {
  selectConversation(id);
  const rows = daemon.conversations.get(id)?.rows.length ?? 0;
  await until(() => rows === 0 || document.querySelector("[data-key]"), `rows of ${id}`);
  await quiet();
  await frames();
}

function setSection(id: string) {
  if (!sections.some((s) => s.id === id)) {
    console.warn(`preview: section ${id} is not in this build (${sections.map((s) => s.id).join(", ")})`);
    return;
  }
  section.value = id as typeof section.value;
}

async function openPanel(spec: string) {
  const [kind, id = ""] = spec.split(":");
  const key = { subagent: "childId", shell: "shellId", run: "runId", step: "messageId" }[kind];
  showPanel({ kind, conversationId: selected, ...(key ? { [key]: kind === "step" ? Number(id) : id } : {}) } as PanelTarget);
  await frames();
}

/** surfaces are the named UI hooks of ?open= (comma list) and __preview.open(name). */
const surfaces: Record<string, () => void> = {
  palette: () => openPalette("all"),
  agent: () => openAgent("identity"),
  instructions: () => openAgent("instructions"),
  mcp: () => openAgent("mcp"),
  switcher: () => document.querySelector<HTMLButtonElement>("button.tile")!.click(),
  "new-agent": () => (newAgentOpen.value = true),
  settings: () => { settingsOpen.value = true; },
  resident: openResidentSettings,
  /** resident-off presses "Turn off…" in the open Resident sheet: the confirmation, before any call. */
  "resident-off": () => {
    const button = [...document.querySelectorAll<HTMLButtonElement>(".resident-sheet button")].find((b) => b.textContent?.trim() === "Turn off…");
    if (!button) {
      throw new Error("preview: no Turn off… button; open=resident first");
    }
    button.click();
  },
  /** board-access opens the folder access dialog of the shown board. */
  "board-access": () => document.querySelector<HTMLButtonElement>(".board-access-ask .btn, .board-access-grant")!.click(),
  "resident-board": () => openResidentBoard(profileId),
  /** quote-jump presses the newest quote of the Resident Chat. */
  "quote-jump": () => [...document.querySelectorAll<HTMLButtonElement>("button.chat-quote")].at(-1)!.click(),
  /** reply presses Reply on the newest agent message of the Resident Chat that went to Slack. */
  reply: () => [...document.querySelectorAll<HTMLElement>(".item")].filter((i) => i.querySelector(".msg-head .badge")?.textContent === "Slack").at(-1)!.querySelector<HTMLButtonElement>(".chat-reply")!.click(),
  host: () => {
    const button = document.querySelector<HTMLButtonElement>("button.res");
    if (!button) {
      throw new Error("preview: no host resources button (button.res)");
    }
    button.click();
  },
};

async function open(name: string) {
  if (!surfaces[name]) {
    throw new Error(`preview: unknown surface ${name}; known: ${Object.keys(surfaces).join(", ")}`);
  }
  surfaces[name]();
  await quiet();
  await frames();
}

/** stopActivity ends the selected conversation's run, its subagents and its shells, as the daemon events would. */
async function stopActivity() {
  for (const tree of scenario.work) {
    tree.agents.forEach((a) => a.status === "running" && (a.status = "completed"));
  }
  (scenario.shells ?? []).forEach((s) => s.running && Object.assign(s, { running: false, status: "exited", exit_code: 0, finished_at: new Date().toISOString() }));
  if (daemon.conversations.get(selected)?.meta.active) {
    daemon.setRunning(selected, false);
  }
  daemon.emit(selected, "child.changed", {});
  daemon.emit(selected, "shell.changed", {});
  await quiet();
  await frames();
}

let appended = 0;
const pendingHost = new Map<number, () => void>();
let hostSeq = 0;

window.__preview = {
  boardDocument,
  selected,
  frames,
  quiet,
  select,
  /** writeBoard replaces a board as board.write would and emits board.changed. */
  writeBoard(scope: string, board: Board) {
    scenario.boards = { ...scenario.boards, [scope]: board };
    const global = scope.startsWith("global");
    daemon.emit(global ? "" : scope, "board.changed", { scope: global ? scope : "conversation" });
  },
  /** append commits the next n live changes of the scenario, two frames apart. */
  async append(n = 1) {
    for (let i = 0; i < n; i++) {
      scenario.tick(appended++);
      document.documentElement.dataset.previewAppends = String(appended);
      await frames();
    }
    return appended;
  },
  /** attach puts n staged images in the selected conversation's composer; returns the thumbnail count. */
  async attach(n = 1) {
    const chips = Array.from({ length: n }, (_, i) => ({
      key: 1000 + i,
      state: "ready" as const,
      staged: { id: `preview-${i}`, name: `screenshot-${i + 1}.png`, mime: "image/png", bytes: 180_000 + i * 1000, inline: true },
    }));
    trays.value = { ...trays.value, [`${profileId}/${selected}`]: { chips, error: "" } };
    await frames();
    return document.querySelectorAll(".attach-chip").length;
  },
  /** attachMixed puts an image, a video, a PDF, a .ts file and a .zip in the composer tray; returns the chip count. */
  async attachMixed() {
    const files = [
      ["shot.png", "image/png", 180_000],
      ["screen-recording.mp4", "video/mp4", 48_000_000],
      ["design-spec.pdf", "application/pdf", 2_400_000],
      ["counter.ts", "text/plain", 1_200],
      ["build-artifacts-2026-11-28.zip", "application/zip", 52_428_800],
    ] as const;
    const chips = files.map(([name, mime, bytes], i) => ({
      key: 2000 + i,
      state: "ready" as const,
      staged: { id: `preview-${i}-${name}`, name, mime, bytes, inline: mime === "image/png" },
    }));
    trays.value = { ...trays.value, [`${profileId}/${selected}`]: { chips, error: "" } };
    await frames();
    return document.querySelectorAll(".attach-chip").length;
  },
  /** sendMixed appends an owner row carrying the same mixed attachments, as the daemon describes a sent message. */
  async sendMixed() {
    const files = [
      ["image", "shot.png", "image/png", 180_000],
      ["file", "screen-recording.mp4", "video/mp4", 48_000_000],
      ["file", "design-spec.pdf", "application/pdf", 2_400_000],
      ["file", "counter.ts", "text/plain", 1_200],
      ["file", "build-artifacts-2026-11-28.zip", "application/zip", 52_428_800],
    ] as const;
    const attachments = files.map(([kind, name, mime, bytes], index) => ({ index, kind, name, mime, bytes }));
    daemon.append(selected, { t: "owner", text: "Here are the build outputs and the spec.", attachments });
    await sleep(600);
    await frames();
    return document.querySelectorAll(".attachments .file-card, .attachments .file-video, .attachments .media-thumb").length;
  },
  /** grow types a draft of n lines into the composer textarea; returns its height. */
  async grow(lines = 10) {
    const area = document.querySelector<HTMLTextAreaElement>("[data-probe=composer] textarea, .composer textarea");
    if (!area) {
      throw new Error("preview: no composer textarea");
    }
    area.focus();
    area.value = Array.from({ length: lines }, (_, i) => `draft line ${i + 1}`).join("\n");
    area.dispatchEvent(new Event("input", { bubbles: true }));
    await frames();
    return area.getBoundingClientRect().height;
  },
  /** unreadGoal makes the goal of the selected conversation unreadable for the daemon, as after a rollback. */
  async unreadGoal() {
    const meta = daemon.conversations.get(selected)!.meta;
    delete meta.goal;
    meta.goal_unavailable = true;
    daemon.emit(selected, "snapshot.invalidate", { sections: ["conversations"] });
    await sleep(1000);
    await frames();
  },
  /** toggleLive starts or finishes the selected conversation's run; returns whether it now runs. */
  async toggleLive() {
    const on = !daemon.conversations.get(selected)!.meta.active;
    daemon.setRunning(selected, on);
    await frames();
    return on;
  },
  /** setWidth resizes the emulated viewport through the preview host (CDP). */
  setWidth(width: number, height = window.innerHeight) {
    if (!window.__previewHost) {
      throw new Error("preview: setWidth needs scripts/preview.mjs (no host binding)");
    }
    const id = ++hostSeq;
    const done = new Promise<void>((ok) => pendingHost.set(id, ok));
    window.__previewHost(JSON.stringify({ id, op: "viewport", width, height }));
    return done.then(() => frames()).then(() => window.innerWidth);
  },
  _hostDone(id: number) {
    pendingHost.get(id)?.();
    pendingHost.delete(id);
  },
  togglePanelKey() {
    document.dispatchEvent(new KeyboardEvent("keydown", { key: "i", code: "KeyI", metaKey: true, bubbles: true }));
    return frames();
  },
  openPanel,
  open,
  /** switchProfile makes another fixture profile active (host-root scenarios). */
  async switchProfile(id: string) {
    switchProfile(id);
    await quiet();
    await frames();
  },
  stopActivity,
  /** signIn ends the running login: "done" or a failure reason. */
  async signIn(outcome: string) {
    signIn.finish(outcome);
    await sleep(1100);
    await quiet();
    await frames();
  },
  resources(phase: Phase) {
    resources.state.phase = phase;
  },
  connection(state: "connected" | "reconnecting") {
    daemon.connection(state);
    return frames();
  },
};

async function run() {
  if (boardTarget) {
    await quiet();
    await frames(4);
    document.documentElement.dataset.previewReady = "1";
    return;
  }
  await until(() => daemon.calls.done.has(scenario.known ? "KnownHomes" : "Conversations"), scenario.known ? "the known homes" : "the conversation list");
  await quiet();
  if (selected) {
    await select(selected);
  }
  const sectionId = params.get("section") ?? scenario.section;
  if (sectionId) {
    setSection(sectionId);
    await quiet();
  }
  const panel = params.get("panel") ?? scenario.panel;
  if (panel) {
    await openPanel(panel);
    await quiet();
  }
  const file = params.get("memory") ?? scenario.memoryFile;
  if (file) {
    setSection("memory");
    await openMemoryFile(profileStore(profileId), file);
    await quiet();
  }
  for (const name of (params.get("open") ?? scenario.open ?? "").split(",").filter((n) => n && n !== "none")) {
    await open(name);
  }
  if (params.get("boardOpen") === "1") {
    phoneBoardOpen.value = true;
    await quiet();
  }
  scenario.after?.();
  await frames(4);
  document.documentElement.dataset.previewReady = "1";
  const interval = Number(params.get("stream") ?? scenario.interval);
  const appends = Number(params.get("appends") ?? 40);
  if (interval > 0) {
    const timer = setInterval(() => {
      scenario.tick(appended++);
      document.documentElement.dataset.previewAppends = String(appended);
      if (appended >= appends) {
        clearInterval(timer);
      }
    }, interval);
  }
}

run().catch((err) => {
  console.error(String(err));
  document.documentElement.dataset.previewReady = "error";
});
