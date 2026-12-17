// Line diff of two memory file versions (Myers, O((N+M)·D)) for History.
// Memory files are at most 20,000 characters, so inputs are small, but the
// work is bounded anyway: common head and tail are trimmed first, and past
// maxEdits the remaining middle is shown as one removed and one added block
// (exact: false) instead of searching further.

export type LineKind = "same" | "add" | "del";

export interface DiffLine {
  kind: LineKind;
  text: string;
  /** The line ends the file without a final newline. */
  noEol?: boolean;
  /** 1-based line number in the previous version (same, del). */
  old?: number;
  /** 1-based line number in this version (same, add). */
  new?: number;
}

export interface Diff {
  lines: DiffLine[];
  added: number;
  removed: number;
  /** false when the edit budget ran out and the middle is a block replacement. */
  exact: boolean;
}

export const maxEdits = 1500;

/**
 * splitLines splits text into lines that keep their "\n", so a last line
 * without a final newline differs from the same line with one: adding or
 * removing the final newline is a change, as in Git.
 */
export function splitLines(text: string): string[] {
  return text.match(/[^\n]*\n|[^\n]+$/g) ?? [];
}

const line = (kind: LineKind, raw: string, old?: number, now?: number): DiffLine => ({
  kind,
  text: raw.endsWith("\n") ? raw.slice(0, -1) : raw,
  ...(raw.endsWith("\n") ? {} : { noEol: true }),
  ...(old !== undefined ? { old } : {}),
  ...(now !== undefined ? { new: now } : {}),
});

export function diffLines(before: string, after: string, budget = maxEdits): Diff {
  const a = splitLines(before);
  const b = splitLines(after);
  let head = 0;
  while (head < a.length && head < b.length && a[head] === b[head]) head++;
  let tail = 0;
  while (tail < a.length - head && tail < b.length - head && a[a.length - 1 - tail] === b[b.length - 1 - tail]) tail++;
  const midA = a.slice(head, a.length - tail);
  const midB = b.slice(head, b.length - tail);
  const ops = middle(midA, midB, budget);
  const lines: DiffLine[] = [];
  let i = 0;
  let j = 0;
  const same = (n: number) => {
    for (let k = 0; k < n; k++) {
      lines.push(line("same", a[i], i + 1, j + 1));
      i++;
      j++;
    }
  };
  same(head);
  let added = 0;
  let removed = 0;
  for (const op of ops ?? blockOps(midA.length, midB.length)) {
    if (op === "=") same(1);
    else if (op === "-") {
      lines.push(line("del", a[i], i + 1));
      i++;
      removed++;
    } else {
      lines.push(line("add", b[j], undefined, j + 1));
      j++;
      added++;
    }
  }
  same(tail);
  return { lines, added, removed, exact: ops !== null };
}

type Op = "=" | "-" | "+";

function blockOps(n: number, m: number): Op[] {
  return [...Array<Op>(n).fill("-"), ...Array<Op>(m).fill("+")];
}

/** middle returns the shortest edit script of a to b, or null when it needs more than budget edits. */
function middle(a: string[], b: string[], budget: number): Op[] | null {
  const n = a.length;
  const m = b.length;
  if (n === 0 || m === 0) return blockOps(n, m);
  // Compare small integers instead of strings.
  const ids = new Map<string, number>();
  const id = (s: string) => {
    let v = ids.get(s);
    if (v === undefined) ids.set(s, (v = ids.size));
    return v;
  };
  const x = Int32Array.from(a, id);
  const y = Int32Array.from(b, id);
  const max = Math.min(n + m, budget);
  const offset = max + 1;
  const v = new Int32Array(2 * max + 3);
  // trace[d] holds v[-d..d] before step d, so memory grows with D², not (N+M)·D.
  const trace: Int32Array[] = [];
  for (let d = 0; d <= max; d++) {
    trace.push(v.slice(offset - d, offset + d + 1));
    for (let k = -d; k <= d; k += 2) {
      let px = k === -d || (k !== d && v[offset + k - 1] < v[offset + k + 1]) ? v[offset + k + 1] : v[offset + k - 1] + 1;
      let py = px - k;
      while (px < n && py < m && x[px] === y[py]) {
        px++;
        py++;
      }
      v[offset + k] = px;
      if (px >= n && py >= m) return backtrack(trace, n, m, d);
    }
  }
  return null;
}

function backtrack(trace: Int32Array[], n: number, m: number, last: number): Op[] {
  const ops: Op[] = [];
  let px = n;
  let py = m;
  for (let d = last; d > 0; d--) {
    const v = trace[d]; // v[-d..d] before step d, i.e. the furthest points after step d-1
    const at = (k: number) => v[k + d];
    const k = px - py;
    const prevK = k === -d || (k !== d && at(k - 1) < at(k + 1)) ? k + 1 : k - 1;
    const prevX = at(prevK);
    const prevY = prevX - prevK;
    while (px > prevX && py > prevY) {
      ops.push("=");
      px--;
      py--;
    }
    ops.push(px === prevX ? "+" : "-");
    px = prevX;
    py = prevY;
  }
  while (px > 0 && py > 0) {
    ops.push("=");
    px--;
    py--;
  }
  return ops.reverse();
}

export type Segment = { kind: "lines"; from: number; to: number } | { kind: "gap"; from: number; to: number };

/** segments groups diff lines into changed regions with context lines around them and gaps of unchanged lines between. */
export function segments(lines: DiffLine[], context = 3): Segment[] {
  const keep = new Uint8Array(lines.length);
  lines.forEach((l, i) => {
    if (l.kind !== "same") {
      for (let k = Math.max(0, i - context); k <= Math.min(lines.length - 1, i + context); k++) keep[k] = 1;
    }
  });
  const out: Segment[] = [];
  let i = 0;
  while (i < lines.length) {
    const start = i;
    const kept = keep[i];
    while (i < lines.length && keep[i] === kept) i++;
    // A gap of one or two lines costs as much room as its separator: show it.
    if (!kept && i - start <= 2) {
      out.push({ kind: "lines", from: start, to: i });
    } else {
      out.push({ kind: kept ? "lines" : "gap", from: start, to: i });
    }
  }
  // Merge neighbouring line runs.
  return out.reduce<Segment[]>((acc, s) => {
    const prev = acc[acc.length - 1];
    if (prev && prev.kind === "lines" && s.kind === "lines") prev.to = s.to;
    else acc.push({ ...s });
    return acc;
  }, []);
}
