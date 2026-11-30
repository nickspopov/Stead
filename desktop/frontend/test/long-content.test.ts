// W3b long content (spec §4.5, §5.6): paths break only after "/", long URLs
// are middle-truncated with the full href kept, tables and code scroll in their
// own box, code above 60vh offers "Show all", media boxes reserve 16:10.
import { expect, test } from "vitest";
import { installMermaid } from "../src/markdown/mermaid";
import { breakPaths, codeClampLines, middle, renderMarkdown } from "../src/markdown/render";
import { boxStyle } from "../src/media/thumbnail";

function dom(html: string): HTMLElement {
  const el = document.createElement("div");
  el.innerHTML = html;
  return el;
}

test("a long path splits into segments that each end after a slash; short tokens stay text", () => {
  const out = dom(breakPaths("see /home/sam/projects/stead/rows.tsx and a/b"));
  expect([...out.querySelectorAll(".pseg")].map((s) => s.textContent)).toEqual(["/", "home/", "sam/", "projects/", "stead/", "rows.tsx"]);
  expect(out.textContent).toBe("see /home/sam/projects/stead/rows.tsx and a/b");
  expect(breakPaths("<a&b>")).toBe("&#60;a&#38;b&#62;");
});

test("prose and long inline code use path segments; short inline code stays one line", () => {
  const out = dom(renderMarkdown("file ~/projects/stead/desktop/frontend/src/x.ts, `short/code` and `" + "segment/".repeat(6) + "tail.go`").html);
  expect([...out.querySelectorAll("p > .pseg")].map((s) => s.textContent)).toEqual(["~/", "projects/", "stead/", "desktop/", "frontend/", "src/", "x.ts,"]);
  const codes = out.querySelectorAll("code");
  expect(codes[0].className).toBe("mono");
  expect(codes[1].className).toBe("mono long");
  expect(codes[1].querySelectorAll(".pseg")).toHaveLength(7);
});

test("a bare URL becomes a link; its text is middle-truncated at 60 chars and the href and title stay whole", () => {
  const url = "https://github.com/nickspopov/stead/actions/runs/1234567890/job/9876543210?query=" + "x".repeat(80);
  const a = dom(renderMarkdown("URL: " + url).html).querySelector("a")!;
  expect(a.getAttribute("href")).toBe(url);
  expect(a.getAttribute("title")).toBe(url);
  expect(a.textContent).toBe(middle(url));
  expect(a.textContent!.length).toBe(60);
  expect(dom(renderMarkdown("example.com and [text](https://example.com/" + "y".repeat(70) + ")").html).querySelectorAll("a[title]")).toHaveLength(0);
});

test("tables get their own scroll box", () => {
  const out = dom(renderMarkdown("| a | b |\n|---|---|\n| 1 | 2 |").html);
  expect(out.querySelector(".table-wrap > table th")?.textContent).toBe("a");
});

test("a fence longer than the clamp offers Show all N lines, which lifts the clamp", () => {
  const n = codeClampLines + 5;
  const root = document.createElement("div");
  document.body.appendChild(root);
  const off = installMermaid(root);
  root.innerHTML = renderMarkdown("```text\n" + "line\n".repeat(n) + "```\n\n```go\nx\n```").html;
  const [long, short] = root.querySelectorAll(".code-block");
  const all = long.querySelector<HTMLButtonElement>("button[data-expand]")!;
  expect(all.textContent).toBe(`Show all ${n} lines`);
  expect(short.querySelector("[data-expand]")).toBeNull();
  all.click();
  expect(long.classList.contains("all")).toBe(true);
  off();
  root.remove();
});

test("media boxes take their natural ratio once known and keep the 16:10 default before", () => {
  expect(boxStyle(0, 0)).toBeUndefined();
  expect(boxStyle(1600, 900)).toEqual({ "--ar": "1600 / 900", "--nw": "1600px" });
});
