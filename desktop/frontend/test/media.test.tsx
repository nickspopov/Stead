// FE-7 media: thumbnails and the lightbox, artifact cards (one video at a
// time, pause on profile switch, 410 → "Artifact unavailable"), attachment
// chips from paste, drop and the dialog, and the submit wrapper.
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { adopt, generation } from "../src/bridge/events";
import { installMedia } from "../src/media";
import { AttachButton, AttachTray, readyIDs, submitWithAttachments, trays } from "../src/media/attachments";
import { fileKind, openViewer, TextViewer } from "../src/media/file";
import { lightbox } from "../src/media/lightbox";
import { ArtifactCards, Thumbnail } from "../src/media/thumbnail";
import { activeProfileId, profileStore } from "../src/state/profile";
import * as receipts from "../src/composer/receipts";
import { Attachments, StepRow, type Artifact } from "../src/transcript/step";

const Attach = () => (
  <>
    <AttachButton profileId="default" conversationId={conv} />
    <AttachTray profileId="default" conversationId={conv} />
  </>
);

type Handler = (...args: unknown[]) => Promise<unknown>;
let app: Record<string, ReturnType<typeof vi.fn<Handler>>>;
let listeners: Record<string, (data: any) => void>;
let root: HTMLElement;
let uninstall: () => void;
let gen = 10;

const conv = "c0ffee00000000000000000000000001";
const reply = (data: unknown, profile = "default") => Promise.resolve({ generation: generation.value, profile_id: profile, data });
const flush = () => act(async () => { for (let i = 0; i < 5; i++) await new Promise((r) => setTimeout(r, 0)); });

const video = (id: number, extra: Partial<Artifact> = {}): Artifact => ({ id, name: `screen-${id}.mp4`, mime: "video/mp4", bytes: 2_200_000, created_at: "2026-11-26T10:00:00Z", ...extra });

beforeEach(() => {
  gen++;
  adopt(gen);
  listeners = {};
  app = {
    StageClipboardFile: vi.fn<Handler>((_p, _c, _name, mime) => reply({ id: "s-paste", name: "Pasted image", mime, bytes: 3, inline: true })),
    StageDropped: vi.fn<Handler>((_p, _c, paths) => reply((paths as string[]).map((p, i) => ({ id: `s-drop-${i}`, name: p.split("/").pop(), mime: "image/png", bytes: 10, inline: true })))),
    ChooseAttachments: vi.fn<Handler>(() => reply([{ id: "s-a", name: "a.png", mime: "image/png", bytes: 2048, inline: true }])),
    Submit: vi.fn<Handler>((_p, rid, c) => reply({ request_id: rid, command_id: "x", type: "input.submit", conversation_id: c, status: "accepted" })),
    RevealArtifact: vi.fn<Handler>(() => Promise.resolve(null)),
    OpenFile: vi.fn<Handler>(() => Promise.resolve(null)),
    RevealFile: vi.fn<Handler>(() => Promise.resolve(null)),
    RemoveAttachment: vi.fn<Handler>(() => Promise.resolve(null)),
  };
  window.go = { main: { App: app as unknown as Record<string, Handler> } };
  window.runtime = {
    EventsOn: (name: string, cb: (data: any) => void) => {
      listeners[name] = cb;
      return () => delete listeners[name];
    },
  };
  activeProfileId.value = "default";
  profileStore("default").selected.value = conv;
  trays.value = {};
  vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(function (this: HTMLMediaElement) {
    this.dispatchEvent(new Event("pause"));
  });
  root = document.createElement("div");
  document.body.appendChild(root);
  uninstall = installMedia();
});

afterEach(() => {
  render(null, root);
  root.remove();
  uninstall();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

test("thumbnails use the generation-scoped media URL and open the lightbox; Esc returns focus", async () => {
  render(
    <div>
      <Thumbnail profileId="default" conversationId={conv} messageId={105} attachment={{ index: 0, kind: "image", mime: "image/png", bytes: 1234 }} label="Image 1" />
      <Thumbnail profileId="default" conversationId={conv} messageId={105} attachment={{ index: 1, kind: "image", mime: "image/jpeg", bytes: 99 }} label="Image 2" />
    </div>,
    root,
  );
  const imgs = root.querySelectorAll<HTMLImageElement>(".media-thumb img");
  expect(imgs[0].getAttribute("src")).toBe(`/media/${gen}/default/conversations/${conv}/messages/105/attachments/0`);
  const thumb = root.querySelectorAll<HTMLButtonElement>(".media-thumb")[1];
  thumb.focus();
  await act(() => thumb.click());
  const dialog = document.querySelector<HTMLElement>(".lightbox")!;
  expect(document.querySelector(".lightbox-meta")!.textContent).toBe("Image 2JPEG · 99 B");
  expect(dialog.textContent).toContain("2 of 2");
  expect(document.querySelector<HTMLButtonElement>('[aria-label="Next"]')!.disabled).toBe(true);
  await act(() => (document.querySelector<HTMLButtonElement>('[aria-label="Previous"]')!.click()));
  expect(document.querySelector(".lightbox-meta")!.textContent).toContain("Image 1");
  await act(() => void dialog.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
  expect(document.querySelector(".lightbox")).toBeNull();
  expect(document.activeElement).toBe(thumb);
});

test("one video plays at a time", async () => {
  await act(() => render(<ArtifactCards profileId="default" artifacts={[video(1), video(2)]} />, root));
  const [a, b] = Array.from(root.querySelectorAll("video"));
  expect(a.autoplay).toBe(false);
  expect(a.getAttribute("preload")).toBe("metadata");
  expect(a.getAttribute("src")).toBe(`/media/${gen}/default/artifacts/1`);
  expect(root.textContent).toContain("Artifact · playback only");
  const pause = HTMLMediaElement.prototype.pause as unknown as ReturnType<typeof vi.fn>;
  a.dispatchEvent(new Event("play"));
  expect(pause.mock.contexts).toEqual([b]);
  b.dispatchEvent(new Event("play"));
  expect(pause.mock.contexts).toEqual([b, a]);
});

test("a profile switch pauses playback", async () => {
  await act(() => render(<ArtifactCards profileId="default" artifacts={[video(1)]} />, root));
  const v = root.querySelector("video")!;
  const pause = HTMLMediaElement.prototype.pause as unknown as ReturnType<typeof vi.fn>;
  expect(pause).not.toHaveBeenCalled();
  activeProfileId.value = "work";
  expect(pause.mock.contexts).toEqual([v]);
});

test("410 shows Artifact unavailable; another failure offers Show in Finder", async () => {
  const fetchMock = vi.fn((url: string, _init?: RequestInit) => Promise.resolve({ status: url.endsWith("/1") ? 410 : 200 }));
  vi.stubGlobal("fetch", fetchMock);
  render(<ArtifactCards profileId="default" artifacts={[video(1), video(2), video(3, { evicted: true })]} />, root);
  const [a, b] = Array.from(root.querySelectorAll("video"));
  expect(root.querySelectorAll("video").length).toBe(2);
  a.dispatchEvent(new Event("error"));
  b.dispatchEvent(new Event("error"));
  await flush();
  expect(fetchMock.mock.calls[0][1]).toEqual({ headers: { Range: "bytes=0-0" } });
  const cards = root.querySelectorAll(".artifact-card");
  expect(cards[0].textContent).toContain("Artifact unavailable");
  expect(cards[2].textContent).toContain("Artifact unavailable");
  expect(cards[1].textContent).toContain("This video cannot play here");
  await act(() => (cards[1].querySelector("button")! as HTMLButtonElement).click());
  expect(app.RevealArtifact).toHaveBeenCalledWith("default", 2);
});

function StepRowless() {
  return (
    <Attachments
      profileId="default"
      conversationId={conv}
      messageId={105}
      items={[
        { index: 0, kind: "file", mime: "application/pdf", bytes: 100, name: "first.pdf" },
        { index: 1, kind: "file", mime: "application/pdf", bytes: 200, name: "second.pdf" },
      ]}
    />
  );
}

function composer() {
  render(
    <div class="composer">
      <textarea />
      <Attach />
    </div>,
    root,
  );
  return root.querySelector("textarea")!;
}

test("a paste of an image plus a text flavor creates one chip and inserts no text", async () => {
  const area = composer();
  const file = new File([new Uint8Array([1, 2, 3])], "image.png", { type: "image/png" });
  const paste = new Event("paste", { bubbles: true, cancelable: true });
  Object.defineProperty(paste, "clipboardData", {
    value: {
      items: [
        { kind: "string", type: "text/plain", getAsFile: () => null },
        { kind: "file", type: "image/png", getAsFile: () => file },
      ],
    },
  });
  area.dispatchEvent(paste);
  expect(paste.defaultPrevented).toBe(true);
  await flush();
  expect(app.StageClipboardFile).toHaveBeenCalledTimes(1);
  expect(app.StageClipboardFile).toHaveBeenCalledWith("default", conv, "image.png", "image/png", "AQID");
  const chips = root.querySelectorAll(".attach-chip");
  expect(chips.length).toBe(1);
  expect(chips[0].querySelector("img")!.alt).toBe("Pasted image");
  expect(chips[0].querySelector(".attach-open")!.getAttribute("aria-label")).toBe("Open Pasted image");
  expect(chips[0].querySelector(".attach-remove")!.getAttribute("aria-label")).toBe("Remove Pasted image");
  expect(area.value).toBe("");
});

test("a text-only paste is left to the textarea", async () => {
  const area = composer();
  const paste = new Event("paste", { bubbles: true, cancelable: true });
  Object.defineProperty(paste, "clipboardData", { value: { items: [{ kind: "string", type: "text/plain", getAsFile: () => null }] } });
  area.dispatchEvent(paste);
  expect(paste.defaultPrevented).toBe(false);
  expect(app.StageClipboardFile).not.toHaveBeenCalled();
});

test("dropped paths are staged for the selected conversation; the cap is eight", async () => {
  composer();
  const paths = Array.from({ length: 8 }, (_, i) => `/tmp/${i}.png`);
  await act(() => listeners["stead:drop"](paths));
  await flush();
  expect(app.StageDropped).toHaveBeenCalledWith("default", conv, paths);
  expect(root.querySelectorAll(".attach-tray .attach-chip.ready img").length).toBe(8);
  expect(root.querySelector<HTMLButtonElement>(".attach-button")!.disabled).toBe(true);
  await act(() => listeners["stead:drop"](["/tmp/c.png"]));
  expect(app.StageDropped).toHaveBeenCalledTimes(1);
  expect(root.querySelector(".attach-error")!.textContent).toBe("At most 8 files per message.");
});

test("an image past the 10 MB total is left out with a clear message", async () => {
  app.StageDropped.mockImplementationOnce((_p, _c, paths) =>
    reply((paths as string[]).map((p, i) => ({ id: `s-big-${i}`, name: p.split("/").pop(), mime: "image/png", bytes: 4 << 20, inline: true }))),
  );
  composer();
  await act(() => listeners["stead:drop"](["/tmp/a.png", "/tmp/b.png", "/tmp/c.png"]));
  await flush();
  expect(root.querySelectorAll(".attach-chip.ready").length).toBe(2);
  expect(root.querySelector(".attach-error")!.textContent).toBe("Images exceed 10 MB in total per message.");
});

test("transcript and composer lightboxes never step into each other's images", async () => {
  render(
    <div>
      <Thumbnail profileId="default" conversationId={conv} messageId={105} attachment={{ index: 0, kind: "image", mime: "image/png", bytes: 1234 }} label="Sent 1" />
      <Thumbnail profileId="default" conversationId={conv} messageId={105} attachment={{ index: 1, kind: "image", mime: "image/png", bytes: 99 }} label="Sent 2" />
      <div class="composer">
        <Attach />
      </div>
    </div>,
    root,
  );
  await act(() => listeners["stead:drop"](["/tmp/a.png"]));
  await flush();
  await act(() => root.querySelector<HTMLButtonElement>(".media-thumb")!.click());
  expect(lightbox.value!.items.map((i) => i.label)).toEqual(["Sent 1", "Sent 2"]);
  await act(() => root.querySelector<HTMLButtonElement>(".attach-open")!.click());
  expect(lightbox.value!.items.map((i) => i.label)).toEqual(["a.png"]);
  lightbox.value = null;
});

test("a composer thumbnail opens the lightbox over the composer images only", async () => {
  composer();
  await act(() => listeners["stead:drop"](["/tmp/a.png", "/tmp/b.png"]));
  await flush();
  const open = root.querySelectorAll<HTMLButtonElement>(".attach-open");
  expect(open[1].querySelector("img")!.getAttribute("src")).toMatch(/\/conversations\/.+\/attachments\/s-drop-1$/);
  await act(() => open[1].click());
  expect(lightbox.value!.items.map((i) => i.label)).toEqual(["a.png", "b.png"]);
  expect(lightbox.value!.index).toBe(1);
  lightbox.value = null;
});

const unknownOutcome = () => app.Submit.mockRejectedValueOnce(JSON.stringify({ code: "unavailable", message: "offline", retryable: true }));
const withTray = (newID: () => string) =>
  receipts.create(newID, async () => {}, { storage: localStorage, profileId: "default", attachments: (c) => readyIDs("default", c) });
// reload drops the in-memory tray and composer, keeping only localStorage.
const reload = () => {
  trays.value = {};
  return withTray(() => "unused");
};

test("send snapshots the ready ids as follow_up, retries them unchanged and clears the chips", async () => {
  localStorage.clear();
  composer();
  await act(() => root.querySelector<HTMLButtonElement>(".attach-button")!.click());
  await flush();
  expect(root.querySelectorAll(".attach-chip.ready").length).toBe(1);
  const c = withTray(() => "req-1");
  const submit = submitWithAttachments("default");
  unknownOutcome();
  expect(await receipts.send(c, conv, "steer", submit, "", true)).toMatchObject({ keep: true });
  expect(app.Submit).toHaveBeenLastCalledWith("default", "req-1", conv, "", "follow_up", ["s-a"], "");
  expect(root.querySelectorAll(".attach-chip").length).toBe(1);
  await act(async () => void (await receipts.retry(c, conv, receipts.pendingFor(c, conv)!.requestID, 0, submit)));
  expect(app.Submit).toHaveBeenLastCalledWith("default", "req-1", conv, "", "follow_up", ["s-a"], "");
  expect(root.querySelectorAll(".attach-chip").length).toBe(0);
  const plain = withTray(() => "req-2");
  await receipts.send(plain, conv, "steer", submit, "plain");
  expect(app.Submit).toHaveBeenLastCalledWith("default", "req-2", conv, "plain", "steer", [], "");
});

test("review B1: retry after reload re-sends the persisted attachment ids", async () => {
  localStorage.clear();
  render(<Attach />, root);
  await act(() => root.querySelector<HTMLButtonElement>(".attach-button")!.click());
  await flush();
  unknownOutcome();
  const c = withTray(() => "reload-request");
  receipts.setDraft(c, conv, "look at this");
  await receipts.send(c, conv, "follow_up", submitWithAttachments("default"));
  const first = app.Submit.mock.calls.at(-1)!;
  await receipts.retry(reload(), conv, receipts.pendingFor(reload(), conv)!.requestID, 0, submitWithAttachments("default"));
  const second = app.Submit.mock.calls.at(-1)!;
  expect(first[5]).toEqual(["s-a"]);
  expect(second).toEqual(first);
});

test("review B1: an attachment-only input sent as steer during a run survives a reload as follow_up", async () => {
  localStorage.clear();
  render(<Attach />, root);
  await act(() => root.querySelector<HTMLButtonElement>(".attach-button")!.click());
  await flush();
  unknownOutcome();
  const c = withTray(() => "req-only");
  await receipts.send(c, conv, "steer", submitWithAttachments("default"), undefined, true);
  const restored = reload();
  expect(receipts.pendingFor(restored, conv)).toEqual({ requestID: "req-only", text: "", mode: "follow_up", attachments: ["s-a"] });
  await receipts.retry(restored, conv, receipts.pendingFor(restored, conv)!.requestID, 0, submitWithAttachments("default"));
  expect(app.Submit.mock.calls.map((call) => call.slice(1))).toEqual([
    ["req-only", conv, "", "follow_up", ["s-a"], ""],
    ["req-only", conv, "", "follow_up", ["s-a"], ""],
  ]);
});

test("a Resident input with attachments goes to SubmitResident as follow_up with its epoch, also when retried after a reload", async () => {
  localStorage.clear();
  app.SubmitResident = vi.fn<Handler>((_p, rid, c) => reply({ request_id: rid, command_id: "x", type: "input.submit", conversation_id: c, status: "accepted" }));
  app.SubmitResident.mockRejectedValueOnce(JSON.stringify({ code: "unavailable", message: "offline", retryable: true }));
  render(<Attach />, root);
  await act(() => root.querySelector<HTMLButtonElement>(".attach-button")!.click());
  await flush();
  const c = withTray(() => "req-r");
  await receipts.send(c, conv, "steer", submitWithAttachments("default"), "see", false, 3);
  await receipts.retry(reload(), conv, receipts.pendingFor(reload(), conv)!.requestID, 0, submitWithAttachments("default"));
  expect(app.SubmitResident.mock.calls).toEqual([
    ["default", "req-r", conv, "see", "follow_up", ["s-a"], 3, ""],
    ["default", "req-r", conv, "see", "follow_up", ["s-a"], 3, ""],
  ]);
  expect(app.Submit).not.toHaveBeenCalled();
});

test("artifact cards render after a collapsed step", async () => {
  const step = { call_id: "call_9", tool_name: "python_repl", code: { text: "stead.artifacts.publish('/tmp/s.mp4')", bytes: 36 }, status: "ok", result_message_id: 9, artifacts: [video(7)] };
  await act(() => render(<StepRow callId={8} step={step as any} profileId="default" conversationId={conv} />, root));
  expect(root.querySelector(".step-card")).toBeNull();
  expect(root.querySelector(".artifact-card video")!.getAttribute("src")).toBe(`/media/${gen}/default/artifacts/7`);
});

test("whitespace-only text is sent only when the caller allows it", async () => {
  const c = receipts.create(() => "req-e");
  const submit = vi.fn<receipts.SubmitFn>((rid, cid) => Promise.resolve({ request_id: rid, command_id: "x", type: "input.submit", conversation_id: cid, status: "accepted" }));
  expect(receipts.send(c, conv, "follow_up", submit)).toBeNull();
  await receipts.send(c, conv, "follow_up", submit, undefined, true);
  expect(submit).toHaveBeenCalledWith("req-e", conv, "", "follow_up", [], 0, "");
});

test("non-image files get tiles in the tray, count toward eight but not toward the image bytes", async () => {
  app.StageDropped.mockImplementationOnce(() =>
    reply([
      { id: "s-v", name: "clip.mp4", mime: "video/mp4", bytes: 50 << 20, path: "/a/s-v-clip.mp4" },
      { id: "s-p", name: "spec.pdf", mime: "application/pdf", bytes: 30 << 20, path: "/a/s-p-spec.pdf" },
      { id: "s-t", name: "main.ts", mime: "text/plain", bytes: 120, path: "/a/s-t-main.ts" },
      { id: "s-z", name: "dump.zip", mime: "application/zip", bytes: 90 << 20, path: "/a/s-z-dump.zip" },
    ]),
  );
  composer();
  await act(() => listeners["stead:drop"](["/x/clip.mp4", "/x/spec.pdf", "/x/main.ts", "/x/dump.zip"]));
  await flush();
  expect(root.querySelector(".attach-error")).toBeNull();
  expect(root.querySelectorAll(".attach-chip.file").length).toBe(4);
  expect(root.querySelector(".attach-chip.video .file-video video")!.getAttribute("src")).toContain("/attachments/s-v#t=0.1");
  expect(root.querySelector('.file-card[data-kind="pdf"] .file-badge')!.textContent).toBe("PDF");
  expect(root.querySelector('.file-card[data-kind="text"] .file-badge')!.textContent).toBe("TS");
  await act(() => root.querySelector<HTMLButtonElement>('.file-card[data-kind="pdf"] .file-main')!.click());
  expect(app.OpenFile).toHaveBeenCalledWith("default", conv, "s-p", 0, 0);
  await act(() => root.querySelector<HTMLButtonElement>('.file-card[data-kind="other"] [aria-label="Reveal in Finder"]')!.click());
  expect(app.RevealFile).toHaveBeenCalledWith("default", conv, "s-z", 0, 0);
  expect(root.querySelectorAll(".attach-chip .attach-remove").length).toBe(4);
  await act(() => root.querySelector<HTMLButtonElement>('.attach-chip.other .attach-remove')!.click());
  expect(app.RemoveAttachment).toHaveBeenCalledWith("default", conv, "s-z");
  expect(root.querySelectorAll(".attach-chip.file").length).toBe(3);
});

test("a text file opens the read-only viewer on its first 200 KB", async () => {
  const fetched: RequestInit[] = [];
  vi.stubGlobal("fetch", vi.fn((_url: string, init: RequestInit) => {
    fetched.push(init);
    return Promise.resolve(new Response("const x: number = 1;", { status: 206 }));
  }));
  const host = document.createElement("div");
  document.body.appendChild(host);
  render(<TextViewer />, host);
  const file = { profileId: "default", conversationId: conv, name: "main.ts", mime: "text/plain", bytes: 300 << 10, ref: { stagedId: "s-t" }, src: "/media/x" };
  await act(() => openViewer(file, null));
  await flush();
  expect((fetched[0].headers as Record<string, string>).Range).toBe("bytes=0-204799");
  expect(host.querySelector(".file-viewer-code")!.textContent).toBe("const x: number = 1;");
  expect(host.querySelector(".file-viewer-code .hljs-keyword")).not.toBeNull();
  expect(host.querySelector(".lightbox-meta")!.textContent).toContain("first");
  render(null, host);
  host.remove();
  vi.unstubAllGlobals();
});

test("fileKind sorts by MIME and extension", () => {
  expect(fileKind("a.png", "image/png")).toBe("image");
  expect(fileKind("a.heic", "image/heic")).toBe("other");
  expect(fileKind("a.mov", "video/quicktime")).toBe("video");
  expect(fileKind("a.pdf", "application/pdf")).toBe("pdf");
  expect(fileKind("a.ts", "video/mp2t")).toBe("video");
  expect(fileKind("a.ts", "application/octet-stream")).toBe("text");
  expect(fileKind("Dockerfile", "application/octet-stream")).toBe("text");
  expect(fileKind("a.zip", "application/zip")).toBe("other");
});

test("a sent file renders its tile from the row attachment after reload", async () => {
  const host = document.createElement("div");
  document.body.appendChild(host);
  render(<Thumbnail profileId="default" conversationId={conv} messageId={105} attachment={{ index: 1, kind: "file", mime: "application/zip", bytes: 2048, name: "dump.zip" }} label="File 2" />, host);
  expect(host.querySelector(".file-name")!.textContent).toBe("dump.zip");
  await act(() => host.querySelector<HTMLButtonElement>(".file-main")!.click());
  expect(app.OpenFile).toHaveBeenCalledWith("default", conv, "", 105, 1);
  render(null, host);
  host.remove();
});

test("two sent PDFs render two cards with their own names and sizes", () => {
  const host = document.createElement("div");
  document.body.appendChild(host);
  render(
    <StepRowless />,
    host,
  );
  const cards = Array.from(host.querySelectorAll(".file-card"));
  expect(cards.map((c) => c.querySelector(".file-name")!.textContent)).toEqual(["first.pdf", "second.pdf"]);
  expect(cards.map((c) => c.querySelector(".file-size")!.textContent)).toEqual(["100 B", "200 B"]);
  render(null, host);
  host.remove();
});

test("a pasted file over 5 MB is refused before it is read", async () => {
  const area = composer();
  const file = new File([new Uint8Array(1)], "huge.mov", { type: "video/quicktime" });
  Object.defineProperty(file, "size", { value: (5 << 20) + 1 });
  const read = vi.spyOn(file, "arrayBuffer");
  const paste = new Event("paste", { bubbles: true, cancelable: true });
  Object.defineProperty(paste, "clipboardData", { value: { items: [{ kind: "file", type: "video/quicktime", getAsFile: () => file }] } });
  area.dispatchEvent(paste);
  await flush();
  expect(read).not.toHaveBeenCalled();
  expect(app.StageClipboardFile).not.toHaveBeenCalled();
  expect(root.querySelector(".attach-error")!.textContent).toContain("Pasted files are limited to 5 MB");
});

test("an image that is not inline shows a file card, is never loaded and does not count toward 10 MB", async () => {
  app.StageDropped.mockImplementationOnce(() =>
    reply([
      { id: "s-huge", name: "huge.png", mime: "Image/PNG", bytes: 40 << 20 },
      { id: "s-b1", name: "broken-1.png", mime: "image/png", bytes: 4 << 20 },
      { id: "s-b2", name: "broken-2.png", mime: "image/png", bytes: 4 << 20 },
    ]),
  );
  composer();
  await act(() => listeners["stead:drop"](["/x/huge.png", "/x/broken-1.png", "/x/broken-2.png"]));
  await flush();
  expect(root.querySelector(".attach-error")).toBeNull();
  expect(root.querySelectorAll(".attach-tray img").length).toBe(0);
  expect(root.querySelectorAll('.attach-chip.other .file-card[data-kind="other"]').length).toBe(3);
  expect(root.querySelector(".attach-chip.other .file-badge")!.textContent).toBe("PNG");
});
