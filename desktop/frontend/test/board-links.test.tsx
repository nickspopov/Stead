// Board external links: URL validation, unforgeable MessageChannel bridge,
// Desktop OpenBoardURL dispatch, Web trusted host link bar, error-recovery
// rebind, and sandbox/CSP/script parity.
import { options, render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { boardSandbox } from "../src/board/document";
import { BoardFrame } from "../src/board/frame";
import { boardLinkHost, displayBoardLink, parseExternalBoardURL } from "../src/board/link";
import { adopt } from "../src/bridge/events";
import { boardEnvelope } from "../src/board/state";
import { announcement } from "../src/shell/state";

type Handler = (...args: unknown[]) => Promise<unknown>;
let app: Record<string, ReturnType<typeof vi.fn<Handler>>>;
let root: HTMLElement;
let generationNo = 300;
const reply = (data: unknown) => Promise.resolve({ generation: generationNo, profile_id: "default", data: structuredClone(data) });
const sampleBoard = { scope: "conversation", title: "Links", html: '<p><a href="https://example.com">Example</a></p>', revision: 3, state: {} };

let prevActivation: PropertyDescriptor | undefined;
let prevClipboard: PropertyDescriptor | undefined;

beforeEach(() => {
  generationNo += 1;
  adopt(generationNo);
  boardLinkHost.mode = "desktop";
  announcement.value = "";
  prevActivation = Object.getOwnPropertyDescriptor(navigator, "userActivation");
  prevClipboard = Object.getOwnPropertyDescriptor(navigator, "clipboard");
  app = {
    Board: vi.fn<Handler>(() => reply(sampleBoard)),
    BoardData: vi.fn<Handler>(() => reply({ version: "", sources: {} })),
    SetBoardState: vi.fn<Handler>(() => reply({})),
    BoardAction: vi.fn<Handler>(() => reply({ status: "accepted" })),
    OpenURL: vi.fn<Handler>(() => Promise.resolve(true)),
    OpenBoardURL: vi.fn<Handler>(() => Promise.resolve(true)),
  };
  window.go = { main: { App: app as unknown as Record<string, Handler> } };
  root = document.createElement("div");
  document.body.append(root);
});

afterEach(() => {
  vi.useRealTimers();
  render(null, root);
  root.remove();
  boardLinkHost.mode = "desktop";
  if (prevActivation) Object.defineProperty(navigator, "userActivation", prevActivation);
  else delete (navigator as unknown as Record<string, unknown>).userActivation;
  if (prevClipboard) Object.defineProperty(navigator, "clipboard", prevClipboard);
  else delete (navigator as unknown as Record<string, unknown>).clipboard;
  vi.restoreAllMocks();
});

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(() => Promise.resolve());
};

const mount = async (vnode: Parameters<typeof render>[0]) => {
  const prev = options.debounceRendering;
  options.debounceRendering = (f) => f();
  try {
    await act(() => render(vnode, root));
    await flush();
  } finally {
    options.debounceRendering = prev;
  }
};

function setUserActive(active: boolean) {
  Object.defineProperty(navigator, "userActivation", { value: { isActive: active }, configurable: true });
}

function attachFrameAndHandshake(frame: HTMLIFrameElement): { port: MessagePort; sent: unknown[] } {
  const sent: unknown[] = [];
  let capturedPort: MessagePort | null = null;
  const fakeWindow = {
    postMessage: (data: unknown, _target: string, transfer?: Transferable[]) => {
      sent.push(data);
      if (transfer && transfer[0] instanceof MessagePort) {
        capturedPort = transfer[0];
      }
    },
  };
  Object.defineProperty(frame, "contentWindow", { value: fakeWindow, configurable: true });
  window.dispatchEvent(new MessageEvent("message", { data: { steadBoard: 1, type: "ready" }, source: fakeWindow as unknown as Window }));
  if (!capturedPort) throw new Error("expected render handshake to transfer a MessagePort");
  return { port: capturedPort, sent };
}

test("parseExternalBoardURL enforces raw controls, userinfo, and percent-encoding expansion", () => {
  expect(parseExternalBoardURL("https://example.com/path?a=1#b")).toBe("https://example.com/path?a=1#b");
  expect(parseExternalBoardURL("  HTTPS://EXAMPLE.COM/x  ")).toBe("https://example.com/x");
  expect(parseExternalBoardURL("https://example.com/@user?email=a@b")).toBe("https://example.com/@user?email=a@b");
  expect(parseExternalBoardURL("http://127.0.0.1:8080/dest")).toBe("http://127.0.0.1:8080/dest");

  for (const bad of [
    "",
    "   ",
    null,
    42,
    "/relative/path",
    "page.html",
    "#section",
    "//evil.example/path",
    "file:///etc/passwd",
    "javascript:alert(1)",
    "data:text/html,<h1>x</h1>",
    "mailto:user@example.com",
    "stead://open/1",
    "http://",
    "http:example.com",
    "\thttps://example.com/\n",
    "https://example.com/\r",
    "https://example.com/\nfoo",
    "ht\ttp://example.com/",
    "https://@example.com/",
    "https://user:pass@example.com/",
    "https://localhost@evil.example/",
    "https://user@example.com/path",
    "https://example.com/" + "a".repeat(4100),
    "https://example.com/" + "é".repeat(700),
  ]) {
    expect(parseExternalBoardURL(bad)).toBeNull();
  }

  expect(displayBoardLink("https://EXAMPLE.COM:8443/a/b?c=1")).toEqual({ host: "example.com:8443", rest: "/a/b?c=1" });
  expect(displayBoardLink("https://example.com/")).toEqual({ host: "example.com", rest: "" });
});

test("Desktop mode routes validated board links through OpenBoardURL only from the transferred MessagePort with active focus", async () => {
  let now = 1000;
  vi.spyOn(Date, "now").mockImplementation(() => now);

  await mount(<BoardFrame profileId="default" scope="c1" empty="none" />);
  const frame = root.querySelector("iframe")!;
  expect(frame.getAttribute("sandbox")).toBe(boardSandbox);
  expect(boardSandbox).toBe("allow-scripts");

  const { port } = attachFrameAndHandshake(frame);

  // Forged window.postMessage is ignored even with active userActivation and frame focus.
  setUserActive(true);
  frame.focus();
  window.dispatchEvent(
    new MessageEvent("message", {
      data: { steadBoard: 1, type: "open-link", url: "https://evil.example/forged" },
      source: frame.contentWindow,
    }),
  );
  await flush();
  expect(app.OpenBoardURL).not.toHaveBeenCalled();
  expect(app.OpenURL).not.toHaveBeenCalled();

  // MessagePort without user activation is ignored.
  setUserActive(false);
  port.postMessage({ steadBoard: 1, type: "open-link", url: "https://example.com/no-activation" });
  await new Promise((r) => setTimeout(r, 20));
  expect(app.OpenBoardURL).not.toHaveBeenCalled();

  // Invalid URLs are ignored and do not burn the cooldown.
  setUserActive(true);
  frame.focus();
  port.postMessage({ steadBoard: 1, type: "open-link", url: "file:///etc/passwd" });
  port.postMessage({ steadBoard: 1, type: "open-link", url: "\thttps://example.com/\n" });
  port.postMessage({ steadBoard: 1, type: "open-link", url: "https://@example.com/" });
  await new Promise((r) => setTimeout(r, 20));
  expect(app.OpenBoardURL).not.toHaveBeenCalled();

  // Validated external and loopback URLs both go through OpenBoardURL (never OpenURL).
  setUserActive(true);
  frame.focus();
  port.postMessage({ steadBoard: 1, type: "open-link", url: "https://example.com/docs" });
  await new Promise((r) => setTimeout(r, 20));
  await flush();
  expect(app.OpenBoardURL).toHaveBeenCalledTimes(1);
  expect(app.OpenBoardURL).toHaveBeenCalledWith("https://example.com/docs");
  expect(app.OpenURL).not.toHaveBeenCalled();

  now += 500;
  setUserActive(true);
  frame.focus();
  port.postMessage({ steadBoard: 1, type: "open-link", url: "http://[::ffff:127.0.0.1]:8080/local" });
  await new Promise((r) => setTimeout(r, 20));
  await flush();
  expect(app.OpenBoardURL).toHaveBeenCalledTimes(2);
  expect(app.OpenBoardURL).toHaveBeenLastCalledWith("http://[::ffff:7f00:1]:8080/local");
  expect(root.querySelector(".board-link-bar")).toBeNull();
});

test("Web mode shows trusted host link bar and clears stale bar/port on error recovery, navigation, and load reset", async () => {
  boardLinkHost.mode = "web";
  let now = 1000;
  vi.spyOn(Date, "now").mockImplementation(() => now);
  const writeText = vi.fn(() => Promise.resolve());
  Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });

  await mount(<BoardFrame profileId="default" scope="c1" empty="none" />);
  const frame = root.querySelector("iframe")!;
  const { port } = attachFrameAndHandshake(frame);

  setUserActive(true);
  frame.focus();
  port.postMessage({ steadBoard: 1, type: "open-link", url: "https://example.com/mobile?tab=1" });
  await new Promise((r) => setTimeout(r, 20));
  await flush();

  expect(app.OpenBoardURL).not.toHaveBeenCalled();
  const bar = root.querySelector(".board-link-bar") as HTMLElement | null;
  expect(bar).not.toBeNull();
  expect(bar!.querySelector(".board-link-host")?.textContent).toBe("example.com");
  expect(bar!.querySelector(".board-link-path")?.textContent).toBe("/mobile?tab=1");
  expect(bar!.querySelector(".board-link-url")?.getAttribute("title")).toBe("https://example.com/mobile?tab=1");
  const openAnchor = bar!.querySelector("a.board-link-open") as HTMLAnchorElement | null;
  expect(openAnchor).not.toBeNull();
  expect(openAnchor!.getAttribute("href")).toBe("https://example.com/mobile?tab=1");
  expect(openAnchor!.getAttribute("target")).toBe("_blank");
  expect(openAnchor!.getAttribute("rel")).toBe("noopener noreferrer");
  expect(openAnchor!.getAttribute("referrerpolicy")).toBe("no-referrer");

  // Copy button copies URL; missing clipboard announces unavailability.
  (bar!.querySelector("button.board-link-copy") as HTMLButtonElement).click();
  await flush();
  expect(writeText).toHaveBeenCalledWith("https://example.com/mobile?tab=1");

  Object.defineProperty(navigator, "clipboard", { value: undefined, configurable: true });
  (bar!.querySelector("button.board-link-copy") as HTMLButtonElement).click();
  await flush();
  expect(announcement.value).toBe("Clipboard unavailable");

  // A failed refresh leaves the shown board and its bar.
  app.Board.mockImplementationOnce(() => Promise.reject(new Error("daemon unavailable")));
  boardEnvelope({ generation: generationNo, event: { seq: 1, cursor: "0", profile_id: "default", conversation_id: "c1", kind: "board.changed", payload: { scope: "conversation" } } });
  await flush();
  expect(root.querySelector("iframe")).toBe(frame);
  expect(root.querySelector(".board-link-bar")).not.toBeNull();

  // A board that is gone takes its iframe and bar with it and closes the old port.
  app.Board.mockImplementationOnce(() => Promise.reject(JSON.stringify({ code: "not_found", message: "board not found", retryable: false })));
  boardEnvelope({ generation: generationNo, event: { seq: 1, cursor: "1", profile_id: "default", conversation_id: "c1", kind: "board.changed", payload: { scope: "conversation" } } });
  await flush();
  expect(root.querySelector("iframe")).toBeNull();
  expect(root.querySelector(".board-link-bar")).toBeNull();

  // Late message on closed old port is ignored.
  now += 500;
  setUserActive(true);
  port.postMessage({ steadBoard: 1, type: "open-link", url: "https://example.com/late" });
  await new Promise((r) => setTimeout(r, 20));
  await flush();
  expect(root.querySelector(".board-link-bar")).toBeNull();

  // Same-revision recovery rebinds a fresh iframe and accepts a new ready -> render handshake.
  boardEnvelope({ generation: generationNo, event: { seq: 2, cursor: "2", profile_id: "default", conversation_id: "c1", kind: "board.changed", payload: { scope: "conversation" } } });
  await flush();
  const recovered = root.querySelector("iframe")!;
  expect(recovered).not.toBeNull();
  const { port: newPort, sent } = attachFrameAndHandshake(recovered);
  expect(sent.some((m) => (m as { type?: string }).type === "render")).toBe(true);

  // 3rd load event (unexpected frame navigation) tears down the bar and port.
  now += 500;
  setUserActive(true);
  recovered.focus();
  newPort.postMessage({ steadBoard: 1, type: "open-link", url: "http://127.0.0.1:9000/y" });
  await new Promise((r) => setTimeout(r, 20));
  await flush();
  expect(root.querySelector(".board-link-bar")).not.toBeNull();

  recovered.dispatchEvent(new Event("load"));
  recovered.dispatchEvent(new Event("load"));
  recovered.dispatchEvent(new Event("load"));
  await flush();
  expect(root.querySelector(".board-link-bar")).toBeNull();
});

test("board.html, preview/board.html, and dist/board.html preserve CSP, referrer, and identical loader script", async () => {
  const fsModule = "node:fs";
  const { readFileSync } = (await import(fsModule)) as { readFileSync(path: string, encoding: "utf8"): string };
  const expectedCSP = "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data: blob:; media-src blob:; form-action 'none'; base-uri 'none'";
  const scripts: string[] = [];
  for (const file of ["board.html", "preview/board.html", "dist/board.html"]) {
    const html = readFileSync(file, "utf8");
    expect(html).toContain(expectedCSP);
    expect(html).toContain('<meta name="referrer" content="no-referrer">');
    expect(html).toContain("webkit.messageHandlers");
    expect(html).not.toContain("allow-popups");
    expect(html).not.toContain("allow-top-navigation");
    const m = /<script>([\s\S]*?)<\/script>/.exec(html);
    expect(m).not.toBeNull();
    scripts.push(m![1]);
  }
  expect(scripts[0]).toBe(scripts[1]);
  expect(scripts[0]).toBe(scripts[2]);
});
