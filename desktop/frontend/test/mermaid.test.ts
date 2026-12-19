// FE-4 Mermaid sandbox: the iframe is sandboxed with allow-scripts only,
// replies count only from that iframe with the posted nonce, the height is
// clamped, and an oversize source is never posted.
import { h, render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { renderMarkdown } from "../src/markdown/render";
import { installMermaid, MermaidCard, maxSourceBytes } from "../src/markdown/mermaid";

const fsModule = "node:fs";
const { readFileSync } = (await import(fsModule)) as { readFileSync(path: string, encoding: "utf8"): string };

let root: HTMLElement;

beforeEach(() => {
  root = document.createElement("div");
  document.body.appendChild(root);
});

afterEach(() => {
  render(null, root);
  root.remove();
});

function mount(source: string) {
  act(() => render(h(MermaidCard, { source }), root));
  const frame = root.querySelector("iframe");
  const posted: { nonce: string; source: string }[] = [];
  if (frame) {
    vi.spyOn(frame.contentWindow!, "postMessage").mockImplementation((m: unknown) => void posted.push(m as never));
    act(() => void frame.dispatchEvent(new Event("load")));
  }
  return { frame, posted };
}

function reply(source: Window | null, data: unknown) {
  act(() => void window.dispatchEvent(new MessageEvent("message", { source, data })));
}

test("the iframe has sandbox=allow-scripts only and loads mermaid.html", () => {
  const { frame, posted } = mount("graph TD; A-->B");
  expect(frame!.getAttribute("sandbox")).toBe("allow-scripts");
  expect(frame!.getAttribute("src")).toBe("./mermaid.html");
  expect(posted).toHaveLength(1);
  expect(posted[0].source).toBe("graph TD; A-->B");
  expect(posted[0].nonce).toMatch(/^[0-9a-f]{32}$/);
});

test("replies without the nonce or from another source are ignored; height is clamped", () => {
  const { frame, posted } = mount("graph TD; A-->B");
  const nonce = posted[0].nonce;
  reply(frame!.contentWindow, { nonce: "wrong", height: 300 });
  reply(frame!.contentWindow, { height: 300 });
  reply(window, { nonce, height: 300 });
  reply(null, { nonce, error: "boom" });
  expect(frame!.style.height).toBe("150px");
  expect(root.querySelector(".error")).toBeNull();

  reply(frame!.contentWindow, { nonce, height: 300 });
  expect(frame!.style.height).toBe("300px");
  reply(frame!.contentWindow, { nonce, height: 99999 });
  expect(frame!.style.height).toBe("2000px");
  reply(frame!.contentWindow, { nonce, height: 1 });
  expect(frame!.style.height).toBe("40px");
});

test("an error reply shows the source and a one-line error", () => {
  const { frame, posted } = mount("graph TD; A--");
  reply(frame!.contentWindow, { nonce: posted[0].nonce, error: "Parse error on line 1:\n...A--\n----^" });
  expect(root.querySelector(".error")!.textContent).toBe("Parse error on line 1:");
  expect(root.querySelector("pre code")!.textContent).toBe("graph TD; A--");
  expect(frame!.style.display).toBe("none");
});

test("an oversize source is not posted and shows as source", () => {
  const { frame } = mount("graph TD;\n" + "A-->B\n".repeat(maxSourceBytes / 6 + 1));
  expect(frame).toBeNull();
  expect(root.querySelector(".error")!.textContent).toContain("larger than 50 KB");
  expect(root.querySelector("pre code")!.textContent!.length).toBeGreaterThan(maxSourceBytes);
});

test("installMermaid upgrades rendered fences and unmounts replaced cards", async () => {
  const dispose = installMermaid(root);
  const md = document.createElement("div");
  md.className = "md";
  root.appendChild(md);
  md.innerHTML = renderMarkdown("Text\n\n```mermaid\ngraph TD; A-->B & C\n```\n\n```js\nx()\n```").html;
  await new Promise((r) => setTimeout(r, 0));
  expect(md.querySelector('.code-block[data-lang="mermaid"]')).toBeNull();
  expect(md.querySelector(".mermaid-card iframe")).not.toBeNull();
  expect(md.querySelector('.code-block[data-lang="js"]')).not.toBeNull();
  act(() => (md.querySelector(".mermaid-card .code-btn[aria-pressed='false']") as HTMLElement).click());
  expect(md.querySelector(".mermaid-card pre code")!.textContent).toBe("graph TD; A-->B & C\n");

  md.innerHTML = "<p>replaced</p>";
  await new Promise((r) => setTimeout(r, 0));
  expect(md.querySelector(".mermaid-card")).toBeNull();
  dispose();
});

test("mermaid.html allows the app scheme for its module scripts", () => {
  // The sandboxed page has an opaque origin; WKWebView matches 'self' to nothing for wails://.
  const page = readFileSync("mermaid.html", "utf8"); // npm test runs in desktop/frontend
  const csp = /Content-Security-Policy" content="([^"]+)"/.exec(page)![1];
  expect(csp.split(";").map((d) => d.trim()).find((d) => d.startsWith("script-src"))).toBe("script-src 'self' wails://wails/assets/");
});
