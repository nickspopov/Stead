// FE-3 Markdown renderer: raw HTML, script, javascript:/data: links and remote
// images are inert; links open only through OpenURL; code blocks highlight a
// fixed language set and Copy gives the original source.
import { h, render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { maxHighlightBytes, renderMarkdown } from "../src/markdown/render";
import { Markdown } from "../src/transcript/rows";

let root: HTMLElement;
let openURL: ReturnType<typeof vi.fn>;
let clipboard: string[];

beforeEach(() => {
  openURL = vi.fn(() => Promise.resolve(true));
  window.go = { main: { App: { OpenURL: openURL } as never } };
  clipboard = [];
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText: (t: string) => (clipboard.push(t), Promise.resolve()) } });
  root = document.createElement("div");
  document.body.appendChild(root);
});

afterEach(() => {
  render(null, root);
  root.remove();
});

function dom(html: string): HTMLElement {
  const el = document.createElement("div");
  el.innerHTML = html;
  return el;
}

test("script, raw HTML and event handlers are inert text", () => {
  const out = dom(renderMarkdown('<script>alert(1)</script>\n\nhi <b onclick="x()">bold</b> <img src=x onerror="alert(2)">').html);
  expect(out.querySelector("script, b, img, [onclick], [onerror]")).toBeNull();
  expect(out.textContent).toContain("<script>alert(1)</script>");
  expect(out.textContent).toContain('<b onclick="x()">bold</b>');
});

test("javascript:, data: and local links render as text, http/https/mailto as links", () => {
  const out = dom(
    renderMarkdown("[a](javascript:alert(1)) [b](JAVASCRIPT:alert(1)) [c](data:text/html,<script>x</script>) [d](/etc/passwd) [e](file:///etc/hosts) [f](https://example.com/x) [g](mailto:o@example.com) <javascript:alert(3)>").html,
  );
  const hrefs = [...out.querySelectorAll("a")].map((a) => a.getAttribute("href"));
  expect(hrefs).toEqual(["https://example.com/x", "mailto:o@example.com"]);
  expect(out.innerHTML).not.toMatch(/href="(javascript|data|file)/i);
});

test("remote images are never fetched", () => {
  const out = dom(renderMarkdown("![chart](https://example.com/a.png) ![](data:image/png;base64,AAAA)").html);
  expect(out.querySelector("img")).toBeNull();
  expect(out.querySelectorAll(".img-blocked")).toHaveLength(1);
  expect(out.textContent).toContain("Remote image blocked: chart");
  expect(out.textContent).toContain("![](data:image/png;base64,AAAA)"); // a data: source fails validateLink and stays text
});

test("GFM tables, strikethrough and task lists", () => {
  const out = dom(renderMarkdown("| a | b |\n|---|---|\n| 1 | 2 |\n\n~~old~~\n\n- [ ] todo\n- [x] done\n- plain").html);
  expect(out.querySelectorAll("table td")).toHaveLength(2);
  expect(out.querySelector("s")?.textContent).toBe("old");
  const boxes = [...out.querySelectorAll<HTMLInputElement>("li input[type=checkbox]")];
  expect(boxes.map((b) => [b.disabled, b.checked])).toEqual([
    [true, false],
    [true, true],
  ]);
  expect(out.querySelectorAll("li")[2].textContent).toBe("plain");
});

test("code blocks: language label, highlight for known languages, plain otherwise and above 64 KiB", () => {
  const out = dom(renderMarkdown("```go\nfunc main() {}\n```\n\n```brainfuck\n+++\n```").html);
  const blocks = out.querySelectorAll(".code-block");
  expect(blocks[0].querySelector(".code-lang")?.textContent).toBe("go");
  expect(blocks[0].querySelector(".hljs-keyword")).not.toBeNull();
  expect(blocks[1].querySelector("[class^=hljs-]")).toBeNull();
  const big = "x = 1\n".repeat(maxHighlightBytes / 6 + 10);
  expect(dom(renderMarkdown("```python\n" + big + "```").html).querySelector(".hljs-number")).toBeNull();
});

test("a link click opens only http/https through OpenURL", async () => {
  await act(() => render(h(Markdown, { text: "[site](https://example.com/p?q=1) [mail](mailto:o@example.com) [bad](javascript:alert(1))" }), root));
  const links = root.querySelectorAll("a");
  expect(links).toHaveLength(2);
  await act(() => (links[0] as HTMLElement).click());
  await act(() => (links[1] as HTMLElement).click());
  expect(openURL.mock.calls).toEqual([["https://example.com/p?q=1"]]);
});

test("Copy on a code block copies the original source, Wrap toggles wrapping", async () => {
  const source = 'if a < b && c > "d" {\n\treturn `<b>&amp;</b>`\n}\n';
  await act(() => render(h(Markdown, { text: "```go\n" + source + "```" }), root));
  const block = root.querySelector(".code-block")!;
  expect(block.querySelector("code")!.innerHTML).not.toBe(source);
  await act(() => (block.querySelector('[data-action="copy"]') as HTMLElement).click());
  expect(clipboard).toEqual([source]);
  await act(() => (block.querySelector('[data-action="wrap"]') as HTMLElement).click());
  expect(block.classList.contains("wrap")).toBe(true);
});
