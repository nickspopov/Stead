// Contrast targets of spec §4.1, recomputed from src/ui/tokens.css (sRGB
// relative luminance, WCAG 2 contrast ratio), both themes.
import { expect, test } from "vitest";

// Vitest stubs CSS imports, so the file is read from disk. The module name is a
// variable because the project carries no Node type declarations.
const fsModule = "node:fs";
const { readFileSync } = (await import(fsModule)) as { readFileSync(path: string, encoding: "utf8"): string };
const css = readFileSync("src/ui/tokens.css", "utf8"); // npm test runs in desktop/frontend

type RGBA = [number, number, number, number];
type Theme = "light" | "dark";
const themes: Theme[] = ["light", "dark"];

function parseColor(value: string): RGBA {
  const hex = /^#([0-9a-f]{6})$/i.exec(value);
  if (hex) {
    const n = parseInt(hex[1], 16);
    return [(n >> 16) & 255, (n >> 8) & 255, n & 255, 1];
  }
  const rgba = /^rgba\(([\d.]+),\s*([\d.]+),\s*([\d.]+),\s*([\d.]+)\)$/.exec(value);
  if (!rgba) {
    throw new Error(`unparsed colour ${value}`);
  }
  return [Number(rgba[1]), Number(rgba[2]), Number(rgba[3]), Number(rgba[4])];
}

function tokens(): Record<string, Record<Theme, RGBA>> {
  const out: Record<string, Record<Theme, RGBA>> = {};
  for (const m of css.matchAll(/(--[\w-]+):\s*light-dark\(((?:[^(),]|\([^)]*\))+),\s*((?:[^(),]|\([^)]*\))+)\);/g)) {
    out[m[1]] = { light: parseColor(m[2].trim()), dark: parseColor(m[3].trim()) };
  }
  const white = /--on-accent:\s*(#[0-9a-f]{6});/i.exec(css)!;
  out["--on-accent"] = { light: parseColor(white[1]), dark: parseColor(white[1]) };
  return out;
}

const over = (fg: RGBA, bg: RGBA): RGBA => [0, 1, 2].map((i) => fg[i] * fg[3] + bg[i] * (1 - fg[3])).concat(1) as RGBA;

function luminance([r, g, b]: RGBA): number {
  const lin = (c: number) => (c / 255 <= 0.04045 ? c / 255 / 12.92 : ((c / 255 + 0.055) / 1.055) ** 2.4);
  return 0.2126 * lin(r) + 0.7152 * lin(g) + 0.0722 * lin(b);
}

function contrast(a: RGBA, b: RGBA): number {
  const [hi, lo] = [luminance(a), luminance(b)].sort((x, y) => y - x);
  return (hi + 0.05) / (lo + 0.05);
}

const t = tokens();
const surfaces = ["--bg-canvas", "--bg-chrome", "--bg-raised"];
// §4.1 targets: text ≥ 12, text-2 ≥ 5, text-3 ≥ 3.5; signal colours carry state as text (WCAG AA 4.5).
const targets: Record<string, number> = { "--text": 12, "--text-2": 5, "--text-3": 3.5, "--accent": 4.5, "--ok": 4.5, "--warn": 4.5, "--err": 4.5 };

test("text levels and signal colours reach the §4.1 targets on canvas, chrome and raised", () => {
  const table: Record<string, string> = {};
  for (const [token, min] of Object.entries(targets)) {
    const worst = themes.map((theme) => Math.min(...surfaces.map((s) => contrast(t[token][theme], t[s][theme]))));
    table[token] = worst.map((v) => v.toFixed(2)).join(" / ");
    worst.forEach((v, i) => expect(v, `${token} (${themes[i]}) ${table[token]}`).toBeGreaterThanOrEqual(min));
  }
  console.log("contrast (worst of canvas/chrome/raised, light / dark)", table);
});

test("primary button label and selected rows stay readable", () => {
  for (const theme of themes) {
    expect(contrast(t["--on-accent"][theme], t["--accent-solid"][theme]), theme).toBeGreaterThanOrEqual(4.5);
    for (const s of ["--bg-canvas", "--bg-chrome"]) {
      const selected = over(t["--fill-active"][theme], t[s][theme]);
      for (const token of ["--text", "--text-2"]) {
        expect(contrast(t[token][theme], selected), `${token} on selected ${s} (${theme})`).toBeGreaterThanOrEqual(4.5);
      }
    }
  }
});
