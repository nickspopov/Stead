import { beforeEach, expect, test } from "vitest";
import { generation } from "../src/bridge/events";
import type { ResidentSettings } from "../src/bridge/types";
import { Resident, ResidentCreate, ResidentDefaults, ResidentHeartbeat, ResidentInspection, ResidentMode, ResidentSave, ResidentSettings as ReadSettings, SubmitResident, ResidentVoicePreview } from "../src/bridge/wails";
import { createWebHost, webGeneration, type WebDeps } from "../src/web/host";

const settings: ResidentSettings = {
  slack: { dm: false, mentions: false },
  autoReply: true,
  prompt: "",
  agreement: false,
  budgetTokens: 120000,
  tailTokens: 24000,
  segmentTokens: 16000,
  foldTokens: 2000,
  foldTargetTokens: 0,
  mergeFanIn: 4,
  instructions: { communication: true, folding: true, recall: true, memory: true, heartbeat: true, selfManagement: true },
  prewarmDailyLimit: 0,
  prewarmMinutes: 0,
  voiceInstructions: "",
};
const resident = { id: "r1", mode: "on", epoch: 2 };
const calls: [string, unknown[]][] = [];

beforeEach(() => {
  generation.value = 3;
  calls.length = 0;
  window.go = {
    main: {
      App: new Proxy(
        {},
        {
          get: (_t, name: string) => async (...args: unknown[]) => (calls.push([name, args]), { generation: 3, profile_id: args[0], data: name === "Resident" ? null : resident }),
        },
      ),
    },
  };
});

test("Resident bindings pass the profile first and their arguments in order", async () => {
  expect(await Resident("p1")).toBeNull();
  await ResidentCreate("p1", "q1", { name: "Resident", provider: "anthropic", model: "m", confirm_on: true, settings });
  await ResidentMode("p1", { id: "r1", epoch: 2, mode: "off", confirm: true });
  await ReadSettings("p1");
  await ResidentDefaults("p1", "anthropic", "m");
  await ResidentSave("p1", { revision: "abc", settings, preview: true });
  await ResidentHeartbeat("p1", { id: "r1", epoch: 2, request_id: "q2", name: "beat", prompt: "check in", interval_seconds: 3600, confirm: true });
  await SubmitResident("p1", "q3", "r1", "hello", "follow_up", ["s1"], 2, "f:7");
  await ResidentInspection("p1");
  await ResidentInspection("p1", 0, 9);
  await ResidentVoicePreview("p1", "r1");
  expect(calls.map(([name, args]) => [name, args.length])).toEqual([
    ["Resident", 1],
    ["ResidentCreate", 3],
    ["ResidentMode", 2],
    ["ResidentSettings", 1],
    ["ResidentDefaults", 3],
    ["ResidentSave", 2],
    ["ResidentHeartbeat", 2],
    ["SubmitResident", 8],
    ["ResidentInspection", 3],
    ["ResidentInspection", 3],
    ["ResidentVoicePreview", 2],
  ]);
  expect(calls[4][1]).toEqual(["p1", "anthropic", "m"]);
  expect(calls[7][1]).toEqual(["p1", "q3", "r1", "hello", "follow_up", ["s1"], 2, "f:7"]);
  expect(calls[8][1]).toEqual(["p1", 0, 0]);
  expect(calls[9][1]).toEqual(["p1", 0, 9]);
});

function web(respond: (url: string, init: RequestInit) => Response) {
  const sent: [string, string, unknown][] = [];
  const fetch = (async (url: string, init: RequestInit) => {
    sent.push([init.method ?? "", url, init.body ? JSON.parse(String(init.body)) : undefined]);
    return respond(url, init);
  }) as unknown as typeof globalThis.fetch;
  return { App: createWebHost({ fetch } as WebDeps).App, sent };
}

test("web Resident answers null only for no_resident", async () => {
  const noResident = { code: "not_found", message: "no Resident", retryable: false, details: { reason: "no_resident" } };
  let { App } = web(() => new Response(JSON.stringify(noResident), { status: 404 }));
  expect(await App.Resident("p 1")).toEqual({ generation: webGeneration, profile_id: "p 1", data: null });
  ({ App } = web(() => new Response(JSON.stringify({ code: "not_found", message: "no profile", retryable: false }), { status: 404 })));
  expect(JSON.parse(String(await App.Resident("p 1").catch((e) => e))).code).toBe("not_found");
});

test("web Resident calls use the contract routes and bodies", async () => {
  const { App, sent } = web(() => new Response(JSON.stringify(resident)));
  const mode = { id: "r1", epoch: 2, mode: "on", confirm: true };
  const save = { revision: "abc", settings, preview: false };
  const beat = { id: "r1", epoch: 2, request_id: "q2", name: "beat", prompt: "check in", interval_seconds: 3600, confirm: true };
  const create = { name: "Resident", provider: "anthropic", model: "m", confirm_on: true, settings };
  await App.Resident("p 1");
  await App.ResidentSettings("p 1");
  await App.ResidentDefaults("p 1", "openai-codex", "gpt 6");
  await App.ResidentMode("p 1", mode);
  await App.ResidentSave("p 1", save);
  await App.ResidentHeartbeat("p 1", beat);
  await App.ResidentCreate("p 1", "q1", create);
  await App.SubmitResident("p 1", "q3", "r/1", "hello", "follow_up", ["s1"], 2, "");
  await App.SubmitResident("p 1", "q4", "r/1", "again", "steer", [], 2, "a:5");
  await App.ResidentInspection("p 1", 0, 0);
  await App.ResidentInspection("p 1", 7, 0);
  await App.ResidentInspection("p 1", 0, 9);
  const P = "/v1/profiles/p%201";
  expect(sent).toEqual([
    ["GET", `${P}/resident`, undefined],
    ["GET", `${P}/resident/settings`, undefined],
    ["GET", `${P}/resident/settings?provider=openai-codex&model=gpt+6`, undefined],
    ["POST", `${P}/resident/mode`, mode],
    ["POST", `${P}/resident/settings`, save],
    ["POST", `${P}/resident/heartbeat`, beat],
    ["POST", `${P}/commands`, { request_id: "q1", type: "resident.create", payload: create }],
    ["POST", `${P}/commands`, { request_id: "q3", type: "input.submit", conversation_id: "r/1", payload: { text: "hello", mode: "follow_up", attachment_ids: ["s1"], resident_epoch: 2 } }],
    ["POST", `${P}/commands`, { request_id: "q4", type: "input.submit", conversation_id: "r/1", payload: { text: "again", mode: "steer", resident_epoch: 2, reply_to: "a:5" } }],
    ["GET", `${P}/resident/inspection`, undefined],
    ["GET", `${P}/resident/inspection?runs_before=7`, undefined],
    ["GET", `${P}/resident/inspection?folds_before=9`, undefined],
  ]);
});
