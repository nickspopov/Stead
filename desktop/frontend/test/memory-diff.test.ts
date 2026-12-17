import { expect, test } from "vitest";
import { diffLines, segments, splitLines } from "../src/memory/diff";

/** apply rebuilds both sides from a diff, so every diff is checked for consistency. */
function sides(lines: ReturnType<typeof diffLines>["lines"]) {
  return {
    before: lines.filter((l) => l.kind !== "add").map((l) => l.text + (l.noEol ? "" : "\n")),
    after: lines.filter((l) => l.kind !== "del").map((l) => l.text + (l.noEol ? "" : "\n")),
  };
}

test("diff: identical, added, removed and empty sides", () => {
  expect(diffLines("a\nb\n", "a\nb\n")).toMatchObject({ added: 0, removed: 0, exact: true });
  expect(diffLines("", "a\nb\n")).toMatchObject({ added: 2, removed: 0 });
  expect(diffLines("a\nb\n", "")).toMatchObject({ added: 0, removed: 2 });
  expect(splitLines("a\n")).toEqual(["a\n"]);
  expect(splitLines("a\n\n")).toEqual(["a\n", "\n"]);
  expect(splitLines("a\nb")).toEqual(["a\n", "b"]);
  expect(splitLines("")).toEqual([]);
});

test("diff: adding or removing the final newline is a change", () => {
  const added = diffLines("line", "line\n");
  expect(added).toMatchObject({ added: 1, removed: 1, exact: true });
  expect(added.lines).toEqual([
    { kind: "del", text: "line", noEol: true, old: 1 },
    { kind: "add", text: "line", new: 1 },
  ]);
  const removed = diffLines("a\nb\n", "a\nb");
  expect(removed.lines.map((l) => `${l.kind}:${l.text}${l.noEol ? "$" : ""}`)).toEqual(["same:a", "del:b", "add:b$"]);
  expect(diffLines("a\nb", "a\nb").lines.at(-1)).toMatchObject({ kind: "same", text: "b", noEol: true });
});

test("diff: minimal edit script with line numbers", () => {
  const d = diffLines("# A\none\ntwo\nthree\n", "# A\none\n2\nthree\nfour\n");
  expect(d.lines.map((l) => `${l.kind[0]}${l.old ?? ""}:${l.new ?? ""} ${l.text}`)).toEqual([
    "s1:1 # A",
    "s2:2 one",
    "d3: two",
    "a:3 2",
    "s4:4 three",
    "a:5 four",
  ]);
  expect(d).toMatchObject({ added: 2, removed: 1, exact: true });
});

test("diff: random edits round-trip and stay minimal against a brute LCS", () => {
  let seed = 7;
  const rnd = (n: number) => ((seed = (seed * 1103515245 + 12345) % 2147483648) % n);
  const lcs = (a: string[], b: string[]) => {
    const t = Array.from({ length: a.length + 1 }, () => new Array<number>(b.length + 1).fill(0));
    for (let i = a.length - 1; i >= 0; i--) for (let j = b.length - 1; j >= 0; j--) t[i][j] = a[i] === b[j] ? t[i + 1][j + 1] + 1 : Math.max(t[i + 1][j], t[i][j + 1]);
    return t[0][0];
  };
  for (let round = 0; round < 200; round++) {
    const a = Array.from({ length: rnd(14) }, () => "abcde"[rnd(5)]);
    const b = Array.from({ length: rnd(14) }, () => "abcde"[rnd(5)]);
    // Half the rounds end without a final newline.
    const ta = a.join("\n") + (round % 2 ? "\n" : "");
    const tb = b.join("\n") + (round % 3 ? "\n" : "");
    const [la, lb] = [splitLines(ta), splitLines(tb)];
    const d = diffLines(ta, tb);
    expect(sides(d.lines)).toEqual({ before: la, after: lb });
    expect(d.added + d.removed).toBe(la.length + lb.length - 2 * lcs(la, lb));
  }
});

test("diff: a change past the edit budget becomes one block replacement", () => {
  const before = Array.from({ length: 400 }, (_, i) => `old ${i}`).join("\n");
  const after = Array.from({ length: 400 }, (_, i) => `new ${i}`).join("\n");
  const d = diffLines(`keep\n${before}\nend\n`, `keep\n${after}\nend\n`, 100);
  expect(d.exact).toBe(false);
  expect(d).toMatchObject({ added: 400, removed: 400 });
  expect(d.lines[0]).toMatchObject({ kind: "same", text: "keep" });
  expect(d.lines[d.lines.length - 1]).toMatchObject({ kind: "same", text: "end" });
});

test("diff: largest memory file diffs quickly", () => {
  // 20,000 characters as 10,000 one-character lines with every fifth changed.
  const a = Array.from({ length: 10_000 }, (_, i) => String(i % 10));
  const b = a.map((l, i) => (i % 5 === 0 ? "x" : l));
  const started = performance.now();
  const d = diffLines(a.join("\n"), b.join("\n"));
  expect(performance.now() - started).toBeLessThan(2000);
  expect(sides(d.lines)).toEqual({ before: splitLines(a.join("\n")), after: splitLines(b.join("\n")) });
});

test("diff: segments keep context around changes and fold long unchanged runs", () => {
  const before = Array.from({ length: 30 }, (_, i) => `l${i}`);
  const after = [...before];
  after[2] = "x";
  after[25] = "y";
  const d = diffLines(before.join("\n"), after.join("\n"));
  const segs = segments(d.lines, 3);
  // 32 lines: l0 l1 -l2 +x l3 … l24 -l25 +y l26 … l29; context 3 keeps 0..6 and 23..29,
  // and the last two unchanged lines cost no more than a separator.
  expect(segs).toEqual([
    { kind: "lines", from: 0, to: 7 },
    { kind: "gap", from: 7, to: 23 },
    { kind: "lines", from: 23, to: 32 },
  ]);
  // An unchanged file is one gap.
  expect(segments(diffLines("a\nb\nc\n", "a\nb\nc\n").lines)).toEqual([{ kind: "gap", from: 0, to: 3 }]);
});
