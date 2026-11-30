// ui-lint (spec §4.1 rules of use, §10 W1): src/ui/tokens.css is the only file
// with colour, px and font literals; every other stylesheet (the primitives in
// base.css, the per-surface files in src/ui/ and any feature CSS) uses tokens.
// Controls use Tooltip instead of native title=, and icons are never text glyphs.
// test/ui-lint.allow.json lists today's offenders per file and rule; a file
// may never exceed its entry, and the entries are emptied by later items.
// UI_LINT_UPDATE=1 lowers entries to the current counts (never raises them).
import { expect, test } from "vitest";

type FS = {
  readFileSync(path: string, encoding: "utf8"): string;
  writeFileSync(path: string, data: string): void;
  existsSync(path: string): boolean;
  readdirSync(path: string, opts: { recursive: true }): string[];
};
const fsModule = "node:fs";
const fs = (await import(fsModule)) as FS;
const env = (globalThis as { process?: { env: Record<string, string | undefined> } }).process?.env ?? {};

export type Rule = "colour" | "px" | "font" | "title" | "glyph";
type Counts = Partial<Record<Rule, number>>;

/**
 * Hairlines are geometry, not design decisions: 1 px borders (spec §4.1 "Borders 1 px"), the .5 px shadow
 * outline and the 1.5 px spinner ring. They are the only px literals allowed outside tokens.css.
 */
const hairlines = new Set(["1px", ".5px", "0.5px", "1.5px"]);
/** A font declaration may only name a type token, a font family token or inherit. */
const tokenFont = /^\s*(?:var\(--(?:t|font)-[a-z]+\)|inherit)\s*$/;

/** lintCSS counts colour literals, px literals other than hairlines, and font declarations that are not tokens. */
export function lintCSS(css: string): Counts {
  const out: Counts = {};
  const add = (r: Rule, n = 1) => n && (out[r] = (out[r] ?? 0) + n);
  const text = css.replace(/\/\*[\s\S]*?\*\//g, "");
  for (const block of text.matchAll(/\{([^{}]*)\}/g)) {
    for (const decl of block[1].split(";")) {
      const at = decl.indexOf(":");
      if (at < 0) {
        continue;
      }
      const prop = decl.slice(0, at).trim().toLowerCase();
      const value = decl.slice(at + 1);
      if (/^font(-size|-family)?$/.test(prop) && !tokenFont.test(value)) {
        add("font");
      }
      add("colour", (value.match(/#[0-9a-f]{3,8}\b|\b(?:rgba?|hsla?)\(/gi) ?? []).length);
      add("px", (value.match(/(?<![\w-])-?\d*\.?\d+px\b/g) ?? []).filter((px) => !hairlines.has(px.replace(/^-/, ""))).length);
    }
  }
  return out;
}

const interactiveTags = new Set(["button", "a", "input", "select", "textarea", "summary", "label", "option", "Button", "IconButton", "Chip"]);
const glyphs = /[▸▾✓✕●◐↻⤢⏰]/g;

/** openingTags yields the source of each JSX opening tag (`<name …>`). */
function* openingTags(src: string): Generator<{ name: string; attrs: string }> {
  const start = /<([A-Za-z][\w.]*)/g;
  for (let m = start.exec(src); m; m = start.exec(src)) {
    let depth = 0;
    let quote = "";
    let i = start.lastIndex;
    for (; i < src.length; i++) {
      const c = src[i];
      if (quote) {
        if (c === "\\") i++;
        else if (c === quote) quote = "";
      } else if (c === '"' || c === "'" || c === "`") quote = c;
      else if (c === "{") depth++;
      else if (c === "}") depth--;
      else if (c === ">" && depth === 0) break;
      else if (c === "<" && depth === 0) break;
    }
    yield { name: m[1], attrs: src.slice(start.lastIndex, i) };
  }
}

/** lintTSX counts native title= on interactive elements and text glyph icons. */
export function lintTSX(src: string): Counts {
  const out: Counts = {};
  for (const tag of openingTags(src)) {
    const interactive = interactiveTags.has(tag.name) || /\bonClick=|role="button"|\btabIndex=/.test(tag.attrs);
    if (interactive && /(?<![\w-])title=/.test(tag.attrs)) {
      out.title = (out.title ?? 0) + 1;
    }
  }
  const g = (src.replace(/\/\/.*$|\/\*[\s\S]*?\*\//gm, "").match(glyphs) ?? []).length;
  if (g) {
    out.glyph = g;
  }
  return out;
}

function scan(): { found: Record<string, Counts>; sheets: number } {
  const out: Record<string, Counts> = {};
  let sheets = 0;
  for (const rel of fs.readdirSync("src", { recursive: true }).sort()) {
    const file = `src/${rel.replaceAll("\\", "/")}`;
    if (file === "src/ui/tokens.css" || !/\.(css|tsx?)$/.test(file)) {
      continue;
    }
    const src = fs.readFileSync(file, "utf8");
    sheets += file.endsWith(".css") ? 1 : 0;
    const counts = file.endsWith(".css") ? lintCSS(src) : lintTSX(src);
    if (Object.keys(counts).length) {
      out[file] = counts;
    }
  }
  return { found: out, sheets };
}

const allowPath = "test/ui-lint.allow.json";

test("the lint catches each rule", () => {
  expect(lintCSS(".a{color:#fff;background:rgba(0,0,0,.1);width:12px;font:600 13px/1 x;gap:var(--s2)}")).toEqual({ colour: 2, px: 2, font: 1 });
  expect(lintCSS(".a{display:grid;grid-template-columns:var(--sidebar-w) minmax(0,1fr);padding:var(--s2) 0}")).toEqual({});
  expect(lintCSS(".a{font:var(--t-head);font-size:12px;border-top:1px solid var(--line);margin:-1px;font-family:var(--font-mono)}")).toEqual({ font: 1, px: 1 });
  expect(lintTSX(`<button title="x" onClick={() => a > b}>✓</button><span title="ok">a</span><div tabIndex={0} title={t} />`)).toEqual({ title: 2, glyph: 1 });
  expect(lintTSX(`<Sheet title="Settings" onClose={close}>`)).toEqual({});
});

test("no source file exceeds its ui-lint allowance", () => {
  const { found, sheets } = scan();
  expect(sheets, "every stylesheet but tokens.css is linted (base.css and the 12 per-surface files)").toBeGreaterThanOrEqual(13);
  const allow: Record<string, Counts> = fs.existsSync(allowPath) ? JSON.parse(fs.readFileSync(allowPath, "utf8")) : {};
  if (env.UI_LINT_UPDATE) {
    const next: Record<string, Counts> = {};
    for (const [file, counts] of Object.entries(found)) {
      const entry: Counts = {};
      for (const [rule, n] of Object.entries(counts) as [Rule, number][]) {
        const m = fs.existsSync(allowPath) ? Math.min(n, allow[file]?.[rule] ?? 0) : n;
        if (m) entry[rule] = m;
      }
      if (Object.keys(entry).length) next[file] = entry;
    }
    fs.writeFileSync(allowPath, JSON.stringify(next, null, 2) + "\n");
    Object.assign(allow, next);
  }
  const over: string[] = [];
  let stale = 0;
  for (const file of new Set([...Object.keys(found), ...Object.keys(allow)])) {
    for (const rule of ["colour", "px", "font", "title", "glyph"] as Rule[]) {
      const n = found[file]?.[rule] ?? 0;
      const max = allow[file]?.[rule] ?? 0;
      if (n > max) over.push(`${file}: ${rule} ${n} > allowed ${max}`);
      if (n < max) stale++;
    }
  }
  if (stale) {
    console.log(`ui-lint: ${stale} allow-list entries are above the current count; lower them with UI_LINT_UPDATE=1`);
  }
  expect(over, "use tokens from src/ui/tokens.css and the primitives (Tooltip instead of title=, Icon instead of glyphs)").toEqual([]);
});
