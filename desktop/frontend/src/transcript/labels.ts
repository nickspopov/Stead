// Step verb labels (spec §5.2): what a python_repl cell literally does, read
// from fixed code patterns only — never an inferred intention. Unknown cells
// fall back to "python" and their first meaningful line.

export interface StepLabel {
  verb: string;
  object: string;
}

/** homeRelative shows /Users/<name>/… and /home/<name>/… as ~/…. */
export function homeRelative(path: string): string {
  return path.replace(/^\/(?:Users|home)\/[^/]+(?=\/|$)/, "~");
}

const str = String.raw`[rbfuRBFU]{0,2}("{3}|'{3}|"|')([\s\S]*?)\1`;
const firstArg = (fn: string) => new RegExp(String.raw`(?:^|[^\w.])${fn}\(\s*` + str);
const kwarg = (name: string) => new RegExp(String.raw`\b${name}\s*=\s*` + str);

const bashCall = new RegExp(String.raw`^(?:[\w, ]+=\s*)?(?:await\s+)?bash\(\s*(?:command\s*=\s*)?` + str);
const readCall = new RegExp(String.raw`\b(?:open|Path)\(\s*${str}\s*\)\.(?:read|read_text|read_bytes)\(`);
const readExpr = /\b(?:open|Path)\(\s*([^()]+?)\s*\)\.(?:read|read_text|read_bytes)\(/;
const writeOpen = new RegExp(String.raw`\bopen\(\s*${str}\s*,\s*["'][wax]b?\+?["']`);
const writeText = new RegExp(String.raw`\bPath\(\s*${str}\s*\)\.write_(?:text|bytes)\(`);
const editCall = /(?:^|[^\w.])edit\(/;
const spawnCall = /\bagents\.spawn\(/;
const sendCall = /\bagents\.send\(/;
const sendArg = new RegExp(String.raw`\bagents\.send\(\s*` + str);
const memoryWrite = /\bmemory\.(write|delete|move|commit)\(/;
const steadCall = new RegExp(String.raw`\bstead\.a?call\(\s*` + str);
const imageCall = new RegExp(String.raw`(?:^|[^\w.])attach_image\(\s*(?:path\s*=\s*)?` + str);

const meaningful = (line: string) => line.trim() !== "" && !/^\s*#/.test(line);
const isImport = (line: string) => /^\s*(?:import\s|from\s+\S+\s+import\s)/.test(line);
const literal = /^\s*[\w, ]+\s*=\s*(?:[rbfu]{0,2}(?:"[^"]*"|'[^']*')|-?[\d.]+|True|False|None|\[\]|\{\}|\(\))\s*(?:#.*)?$/;

/** commandLine is the first non-empty line of a shell script, without a leading `cd DIR &&`. */
function commandLine(script: string): string {
  const line = script.split("\n").find((l) => l.trim() !== "")?.trim() ?? "";
  return line.replace(/^cd\s+\S+\s*&&\s*/, "");
}

/** pathExpr shows Path(A, "b", "c") arguments as A/b/c, without quotes. */
const pathExpr = (args: string) =>
  args
    .split(",")
    .map((a) => a.trim().replace(/^[rbfu]{0,2}(["'])(.*)\1$/, "$2"))
    .join("/");

const base = (p: string) => p.replace(/\/+$/, "").split("/").pop() ?? p;

/** stepLabel answers the verb and object of a python_repl cell. */
export function stepLabel(code: string): StepLabel {
  const lines = code.split("\n").filter((l) => meaningful(l) && !isImport(l));
  if (!lines.length) {
    return { verb: "python", object: code.split("\n").some(meaningful) ? "setup" : "" };
  }
  const line = lines[0].trim();
  // The first statement, with the lines below it for calls whose arguments continue.
  const from = code.slice(code.indexOf(lines[0])).trimStart();
  let m = bashCall.exec(from);
  if (m) {
    return { verb: "bash", object: commandLine(m[2]) };
  }
  if (spawnCall.test(line)) {
    const name = kwarg("name").exec(from)?.[2] ?? "";
    const model = kwarg("model").exec(from)?.[2];
    return { verb: "Spawn", object: [name, model?.split("/").pop()].filter(Boolean).join(" · ") };
  }
  if (sendCall.test(line)) {
    return { verb: "Message", object: (sendArg.exec(from) ?? kwarg("name").exec(from))?.[2] ?? "" };
  }
  if ((m = memoryWrite.exec(line))) {
    const path = (kwarg("path").exec(from) ?? firstArg(String.raw`memory\.` + m[1]).exec(from))?.[2] ?? "";
    return { verb: "Memory", object: [m[1], path].filter(Boolean).join(" ") };
  }
  if ((m = steadCall.exec(line))) {
    if (m[2].startsWith("memory.")) {
      return { verb: "Memory", object: [m[2].slice(7), kwarg("path").exec(from)?.[2]].filter(Boolean).join(" ") };
    }
    return { verb: "call", object: m[2] };
  }
  if (editCall.test(line)) {
    return { verb: "Edit", object: homeRelative((kwarg("path").exec(from) ?? firstArg("edit").exec(from))?.[2] ?? "") };
  }
  if ((m = writeOpen.exec(line) ?? writeText.exec(line))) {
    return { verb: "Write", object: homeRelative(m[2]) };
  }
  if ((m = imageCall.exec(line))) {
    return { verb: "Image", object: base(m[2]) };
  }
  if ((m = readCall.exec(line))) {
    return { verb: "Read", object: homeRelative(m[2]) };
  }
  if ((m = readExpr.exec(line))) {
    return { verb: "Read", object: homeRelative(pathExpr(m[1])) };
  }
  if (lines.every((l) => literal.test(l))) {
    return { verb: "python", object: "setup" };
  }
  return { verb: "python", object: line };
}
