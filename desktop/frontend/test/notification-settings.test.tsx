import { render } from "preact";
import { act } from "preact/test-utils";
import { expect, test, vi } from "vitest";
import { NotificationSettings } from "../src/notifications/settings";

const flush = () => act(async () => { await Promise.resolve(); });
const box = (root: HTMLElement) => root.querySelector<HTMLInputElement>("#notification-previews")!;

test("only Enable asks; cancelling even after reopening wins over a late permission", async () => {
  const root = document.createElement("div");
  const off = { enabled: false, status: "off", previews: true };
  let allow!: (value: unknown) => void;
  const prompt = new Promise((resolve) => { allow = resolve; });
  const change = vi.fn(async (enable: unknown) => enable ? prompt : off);
  window.go = { main: { App: { NotificationStatus: async () => off, SetNotifications: change } } };
  const click = () => act(async () => { root.querySelector("button")!.click(); });
  await act(async () => render(<NotificationSettings />, root));
  await flush();
  expect(change).not.toHaveBeenCalled();
  await click();
  expect(change).toHaveBeenCalledWith(true);
  render(null, root);
  await act(async () => render(<NotificationSettings />, root));
  expect(root.textContent).toContain("Cancel");
  expect(box(root).disabled).toBe(true);
  await click();
  expect(change).toHaveBeenLastCalledWith(false);
  await act(async () => allow({ enabled: true, status: "authorized", previews: true }));
  expect(root.textContent).toContain("Enable");
  change.mockResolvedValueOnce({ enabled: false, status: "denied", previews: true });
  await click();
  expect(root.textContent).toContain("Blocked by macOS");
  expect(root.querySelector("button")!.disabled).toBe(true);
  act(() => render(null, root)); // its listener must go before the environment does
});

test("previews are a disclosed choice before Enable, and an existing user can opt in", async () => {
  const root = document.body.appendChild(document.createElement("div"));
  let saved = { enabled: false, status: "off", previews: true };
  const previews = vi.fn(async (on: unknown) => (saved = { ...saved, previews: !!on }));
  const enable = vi.fn(async (on: unknown) => (saved = { ...saved, enabled: !!on, status: on ? "authorized" : "off" }));
  window.go = { main: { App: { NotificationStatus: async () => saved, SetNotifications: enable, SetNotificationPreviews: previews } } };
  await act(async () => render(<NotificationSettings />, root));
  await flush();
  expect(box(root).checked).toBe(true);
  expect(root.textContent).toContain("Conversation titles, short reply text and reminder text, also of Background conversations, are sent to macOS");
  await act(async () => { box(root).click(); });
  expect(previews).toHaveBeenLastCalledWith(false);
  expect(enable).not.toHaveBeenCalled();
  expect(root.textContent).toContain("only the agent name");
  await act(async () => { root.querySelector("button")!.click(); });
  expect(enable).toHaveBeenLastCalledWith(true);
  expect(box(root).checked).toBe(false);
  await act(async () => { box(root).click(); });
  expect(previews).toHaveBeenLastCalledWith(true);
  expect(box(root).checked).toBe(true);
  act(() => render(null, root));
  root.remove();
});
