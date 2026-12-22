import { execFile } from "node:child_process";
import { existsSync, readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";
import assert from "node:assert/strict";

const provider = dirname(dirname(fileURLToPath(import.meta.url)));
const builder = join(provider, "..", "scripts", "build-release");

// Follows every static, literal dynamic and require import from the two entry points. pi-ai loads its OAuth
// modules by a computed name, so they are entry points too. argv: starting files; prints package names.
const walk = `
import { existsSync, readFileSync, realpathSync } from "node:fs";
import { createRequire, isBuiltin } from "node:module";
import { fileURLToPath, pathToFileURL } from "node:url";
const queue = process.argv.slice(1).map((path) => realpathSync(path)), seen = new Set(), packages = new Set();
while (queue.length) {
  const file = queue.pop();
  if (seen.has(file)) continue;
  seen.add(file);
  const inside = file.split("/node_modules/").at(-1).split("/");
  if (file.includes("/node_modules/")) packages.add(inside.slice(0, inside[0][0] === "@" ? 2 : 1).join("/"));
  if (!/\\.[cm]?js$/.test(file)) continue;
  const text = readFileSync(file, "utf8").replace(/\\/\\*[\\s\\S]*?\\*\\//g, "").replace(/^\\s*\\/\\/.*$/gm, "");
  const add = (pattern, resolve) => {
    for (const [, name] of text.matchAll(pattern)) {
      if (isBuiltin(name)) continue;
      let found;
      try { found = resolve(name); } catch { continue; }
      if (existsSync(found)) queue.push(realpathSync(found));
    }
  };
  const module = (name) => fileURLToPath(import.meta.resolve(name, pathToFileURL(file)));
  add(/\\bfrom\\s*["']([^"'\\n]+)["']/g, module);
  add(/\\bimport\\s*\\(?\\s*["']([^"'\\n]+)["']/g, module);
  add(/\\brequire\\s*\\(\\s*["']([^"'\\n]+)["']/g, (name) => createRequire(file).resolve(name));
}
console.log(JSON.stringify([...packages].sort()));
`;

test("the release archive packs every npm package that the bridge can import", { skip: !existsSync(builder) }, async () => {
  const oauth = join(provider, "node_modules/@earendil-works/pi-ai/dist/auth/oauth");
  const start = [join(provider, "bridge.mjs"), join(provider, "login.mjs"), ...["anthropic.js", "openai-codex.js", "kimi-coding.js"].map((name) => join(oauth, name))];
  const { stdout } = await promisify(execFile)(process.execPath,
    ["--experimental-import-meta-resolve", "--no-warnings", "--input-type=module", "-e", walk, ...start]);
  const imported = JSON.parse(stdout);
  assert.ok(imported.includes("@earendil-works/pi-ai"));
  const packed = readFileSync(builder, "utf8").match(/^PACKAGES = \[([\s\S]*?)\]/m)[1].match(/"[^"]+"/g).map((name) => name.slice(1, -1));
  assert.deepEqual(imported.filter((name) => !packed.includes(name)), [], "add these to PACKAGES in scripts/build-release");
});
