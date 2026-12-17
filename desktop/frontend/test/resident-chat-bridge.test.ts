import { beforeEach, expect, test } from "vitest";
import { generation } from "../src/bridge/events";
import { Chat, isStale } from "../src/bridge/wails";
import { createWebHost, webGeneration, type WebDeps } from "../src/web/host";

const page = { conversation_id: "r1", items: [], has_more: false, local_reply: { message_id: 0, action_seq: 0 } };
let reply: unknown;

beforeEach(() => {
  generation.value = 2;
  window.go = { main: { App: new Proxy({}, { get: () => async () => reply }) } };
});

test("Chat unwraps a current reply and rejects one from another generation or profile", async () => {
  reply = { generation: 2, profile_id: "p1", data: page };
  expect(await Chat("p1", "r1", "", 0)).toEqual(page);
  for (const stale of [{ generation: 1, profile_id: "p1", data: page }, { generation: 2, profile_id: "p2", data: page }]) {
    reply = stale;
    expect(isStale(await Chat("p1", "r1", "", 0).catch((e) => e))).toBe(true);
  }
});

test("web Chat reads the profile-scoped chat route with the opaque cursor", async () => {
  const urls: string[] = [];
  const fetch = (async (url: string) => (urls.push(url), new Response(JSON.stringify(page)))) as unknown as typeof globalThis.fetch;
  const { App } = createWebHost({ fetch } as WebDeps);
  expect(await App.Chat("p 1", "r/1", "", 0)).toEqual({ generation: webGeneration, profile_id: "p 1", data: page });
  await App.Chat("p 1", "r/1", "k:9&x", 20);
  await App.ChatAround("p 1", "r/1", "m:12", 50);
  await App.ChatAfter("p 1", "r/1", "k:9", 50);
  expect(urls).toEqual([
    "/v1/profiles/p%201/conversations/r%2F1/chat",
    "/v1/profiles/p%201/conversations/r%2F1/chat?before=k%3A9%26x&limit=20",
    "/v1/profiles/p%201/conversations/r%2F1/chat?around=m%3A12&limit=50",
    "/v1/profiles/p%201/conversations/r%2F1/chat?after=k%3A9&limit=50",
  ]);
});
