import { beforeEach, describe, expect, test } from "vitest";
import { adopt, generation, onUpdate } from "../src/bridge/events";
import * as bridge from "../src/bridge/wails";
import type { Envelope } from "../src/bridge/types";
import { isCurrent, profileStore, targets } from "../src/state/profile";

let handlers: ((data: Envelope) => void)[] = [];
let answer: (method: string, args: unknown[]) => Promise<unknown>;

beforeEach(() => {
  generation.value = 0;
  handlers = [];
  window.runtime = { EventsOn: (_name, fn) => (handlers.push(fn), () => {}) };
  window.go = {
    main: {
      App: new Proxy({}, { get: (_t, method: string) => (...args: unknown[]) => answer(method, args) }),
    },
  };
});

const fire = (e: Envelope) => handlers.forEach((fn) => fn(e));

describe("envelope generation filter", () => {
  test("drops envelopes of an older generation and adopts a newer one", () => {
    adopt(2);
    const seen: Envelope[] = [];
    onUpdate((e) => seen.push(e));
    fire({ generation: 1, profile_id: "default", event: { seq: 1, cursor: "x:1", kind: "run.started" } });
    expect(seen).toEqual([]);
    fire({ generation: 2, state: "connected" });
    fire({ generation: 3, state: "connected" });
    expect(seen.map((e) => e.generation)).toEqual([2, 3]);
    expect(generation.value).toBe(3);
  });

  test("a new generation discards every profile store", () => {
    adopt(1);
    const old = profileStore("default");
    old.selected.value = "c1";
    expect(profileStore("default")).toBe(old);
    adopt(2);
    expect(isCurrent(old)).toBe(false);
    const fresh = profileStore("default");
    expect(fresh).not.toBe(old);
    expect(fresh.selected.value).toBeNull();
    expect(targets(old, { generation: 2, state: "connected" })).toBe(false);
  });

  test("an envelope targets only the store of its profile; stream states target every store", () => {
    adopt(1);
    const store = profileStore("default");
    const event = { seq: 1, cursor: "x:1", kind: "run.started" as const };
    expect(targets(store, { generation: 1, profile_id: "default", event })).toBe(true);
    expect(targets(store, { generation: 1, profile_id: "other", event })).toBe(false);
    expect(targets(store, { generation: 1, state: "reconnecting" })).toBe(true);
  });
});

describe("typed calls", () => {
  test("pass the profile first and unwrap the reply", async () => {
    adopt(4);
    const calls: [string, unknown[]][] = [];
    answer = async (method, args) => {
      calls.push([method, args]);
      return { generation: 4, profile_id: method === "Info" ? undefined : "default", data: { ok: method } };
    };
    expect(await bridge.Snapshot("default", "c1", 50)).toEqual({ ok: "Snapshot" });
    expect(await bridge.Submit("default", "r1", "c1", "hi", "steer")).toEqual({ ok: "Submit" });
    expect(await bridge.Info()).toEqual({ ok: "Info" });
    expect(calls).toEqual([
      ["Snapshot", ["default", "c1", 50]],
      ["Submit", ["default", "r1", "c1", "hi", "steer", [], ""]],
      ["Info", []],
    ]);
  });

  test("a reply of another generation or profile is stale", async () => {
    adopt(5);
    answer = async () => ({ generation: 4, profile_id: "default", data: {} });
    await expect(bridge.Jobs("default")).rejects.toSatisfy(bridge.isStale);
    answer = async () => ({ generation: 6, profile_id: "default", data: {} });
    await expect(bridge.Jobs("default")).rejects.toSatisfy(bridge.isStale);
    answer = async () => ({ generation: 5, profile_id: "other", data: {} });
    await expect(bridge.Jobs("default")).rejects.toSatisfy(bridge.isStale);
  });

  test("Go errors keep their code; the Go stale_generation error is stale", async () => {
    adopt(1);
    answer = async () => {
      throw JSON.stringify({ code: "stale_target", message: "run finished", retryable: false });
    };
    await expect(bridge.Stop("default", "r", "c1", "run-A")).rejects.toMatchObject({ code: "stale_target", message: "run finished" });
    answer = async () => {
      throw JSON.stringify({ code: "stale_generation", message: "reconnected", retryable: false });
    };
    await expect(bridge.Kernel("default", "c1")).rejects.toSatisfy(bridge.isStale);
    answer = async () => {
      throw "plain failure";
    };
    await expect(bridge.Kernel("default", "c1")).rejects.toMatchObject({ code: "unknown", message: "plain failure" });
  });
});
