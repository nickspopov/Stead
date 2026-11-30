// Step verb labels (spec §5.2): a fixture table of real python_repl cells
// (from Stead sessions and the preview content) → verb · object.
import { expect, test } from "vitest";
import { homeRelative, stepLabel } from "../src/transcript/labels";

const cells: { code: string; verb: string; object: string }[] = [
 {
  "code": "r=await bash(f\"cd {R}desktop/frontend && ls src/transcript src/ui src/panel test && wc -l src/transcript/* && git status --short | head -80\")\nprint(r.output)",
  "verb": "bash",
  "object": "ls src/transcript src/ui src/panel test && wc -l src/transcript/* && git status --short | head -80"
 },
 {
  "code": "print(open('/home/owner/.stead/audits/v11-assignments/W3.md').read())",
  "verb": "Read",
  "object": "~/.stead/audits/v11-assignments/W3.md"
 },
 {
  "code": "R='/home/owner/projects/stead/'\nspec=open(R+'notes/desktop-spec.md').read()\nprint(len(spec)); print(spec[:30000])",
  "verb": "python",
  "object": "R='/home/owner/projects/stead/'"
 },
 {
  "code": "print(spec[30000:67040])",
  "verb": "python",
  "object": "print(spec[30000:67040])"
 },
 {
  "code": "attach_image(R+'notes/mock-final/5-narrow-1000-dark.png')",
  "verb": "python",
  "object": "attach_image(R+'notes/mock-final/5-narrow-1000-dark.png')"
 },
 {
  "code": "attach_image('/tmp/w3/lr1.png')",
  "verb": "Image",
  "object": "lr1.png"
 },
 {
  "code": "import os\nos.makedirs('/tmp/w3',exist_ok=True)\nr=await bash(f\"cd {FE} && node scripts/preview.mjs shot --scenario long-run --out /tmp/w3/base.png; echo EXIT $?\")\nprint(r.output[-2000:])",
  "verb": "python",
  "object": "os.makedirs('/tmp/w3',exist_ok=True)"
 },
 {
  "code": "r = await bash(f\"\"\"cd {REPO} && GOTOOLCHAIN=local {GO} test -race -count=1 ./internal/memory/ 2>&1 | tail -n 40\"\"\"); print(r.exit_code)",
  "verb": "bash",
  "object": "GOTOOLCHAIN=local {GO} test -race -count=1 ./internal/memory/ 2>&1 | tail -n 40"
 },
 {
  "code": "await bash(\"\"\"\ngo vet ./...\n\"\"\")",
  "verb": "bash",
  "object": "go vet ./..."
 },
 {
  "code": "h = bash('npm test')",
  "verb": "bash",
  "object": "npm test"
 },
 {
  "code": "bash(f'ls {d}')",
  "verb": "bash",
  "object": "ls {d}"
 },
 {
  "code": "src = Path(REPO, \"internal/memory/index.go\").read_text(); print(src[:1800])",
  "verb": "Read",
  "object": "REPO/internal/memory/index.go"
 },
 {
  "code": "text = Path(\"/home/sam/notes/todo.md\").read_text()",
  "verb": "Read",
  "object": "~/notes/todo.md"
 },
 {
  "code": "data = open(f\"{HOME}/state/config.json\").read()",
  "verb": "Read",
  "object": "{HOME}/state/config.json"
 },
 {
  "code": "cfg = json.loads(open(path).read())",
  "verb": "Read",
  "object": "path"
 },
 {
  "code": "edit(path=f\"{REPO}/internal/memory/index.go\", old_str=\"func Index(\", new_str=\"func BuildIndex(\")",
  "verb": "Edit",
  "object": "{REPO}/internal/memory/index.go"
 },
 {
  "code": "edit(path='/home/owner/projects/stead/notes/w3.md', old_str='a', new_str='b')",
  "verb": "Edit",
  "object": "~/projects/stead/notes/w3.md"
 },
 {
  "code": "edit(\n    path=FE + 'src/transcript/rows.tsx',\n    old_str='x',\n    new_str='y',\n)",
  "verb": "Edit",
  "object": ""
 },
 {
  "code": "with open('/tmp/w3/report.md', 'w') as f:\n    f.write(report)",
  "verb": "Write",
  "object": "/tmp/w3/report.md"
 },
 {
  "code": "open('/tmp/out.txt', 'w').write(data)",
  "verb": "Write",
  "object": "/tmp/out.txt"
 },
 {
  "code": "Path('/home/sam/projects/x/README.md').write_text(doc)",
  "verb": "Write",
  "object": "~/projects/x/README.md"
 },
 {
  "code": "stead.agents.spawn(name=\"w-tests\", prompt=open(f\"{REPO}/notes/assign-w-tests.md\").read(), model=\"anthropic/claude-opus-5-5\", thinking=\"high\")",
  "verb": "Spawn",
  "object": "w-tests · claude-opus-5-5"
 },
 {
  "code": "await stead.agents.spawn(\n    name=\"designer-fable\",\n    prompt=brief,\n    model=\"anthropic/claude-fable-5-2\",\n)",
  "verb": "Spawn",
  "object": "designer-fable · claude-fable-5-2"
 },
 {
  "code": "stead.agents.spawn(name=\"worker\", prompt=task)",
  "verb": "Spawn",
  "object": "worker"
 },
 {
  "code": "stead.agents.send(\"w-tests\", \"Skip files without frontmatter.\")",
  "verb": "Message",
  "object": "w-tests"
 },
 {
  "code": "await stead.agents.send(name=\"designer-astra\", text=addendum)",
  "verb": "Message",
  "object": "designer-astra"
 },
 {
  "code": "print(json.dumps(stead.call(\"memory.status\"), indent=2, ensure_ascii=False)[:3000])",
  "verb": "Memory",
  "object": "status"
 },
 {
  "code": "stead.call(\"memory.write\", path=\"owner.md\", text=body)",
  "verb": "Memory",
  "object": "write owner.md"
 },
 {
  "code": "res = stead.call(\"runtime.info\")",
  "verb": "call",
  "object": "runtime.info"
 },
 {
  "code": "info = await stead.acall(\"agents.list\")",
  "verb": "call",
  "object": "agents.list"
 },
 {
  "code": "stead.call(\"skills.read\", name=\"stead-dev-test\")",
  "verb": "call",
  "object": "skills.read"
 },
 {
  "code": "memory.write(\"deferred/streaming.md\", text)",
  "verb": "Memory",
  "object": "write deferred/streaming.md"
 },
 {
  "code": "memory.commit(message=\"notes\")",
  "verb": "Memory",
  "object": "commit"
 },
 {
  "code": "import json, re\nfrom pathlib import Path",
  "verb": "python",
  "object": "setup"
 },
 {
  "code": "REPO = '/home/owner/projects/stead'\nGO = '/opt/go/bin/go'\nN = 3",
  "verb": "python",
  "object": "setup"
 },
 {
  "code": "# just a comment\n",
  "verb": "python",
  "object": ""
 },
 {
  "code": "",
  "verb": "python",
  "object": ""
 },
 {
  "code": "files = sorted(p for p in Path(REPO, \"internal/memory\").rglob(\"*.go\"))",
  "verb": "python",
  "object": "files = sorted(p for p in Path(REPO, \"internal/memory\").rglob(\"*.go\"))"
 },
 {
  "code": "rows = sqlite3.connect(f\"file:{HOME}/state/history.sqlite?mode=ro\", uri=True).execute(q).fetchall()",
  "verb": "python",
  "object": "rows = sqlite3.connect(f\"file:{HOME}/state/history.sqlite?mode=ro\", uri=True).execute(q).fetchall()"
 },
 {
  "code": "for f in ['src/a.tsx','src/b.tsx']:\n    print(open(FE+f).read())",
  "verb": "python",
  "object": "for f in ['src/a.tsx','src/b.tsx']:"
 },
 {
  "code": "print(open(FE+'src/transcript/rows.tsx').read())",
  "verb": "Read",
  "object": "FE+'src/transcript/rows.tsx'"
 },
 {
  "code": "import os\nos.remove(FE+'src/transcript/separators.tsx')",
  "verb": "python",
  "object": "os.remove(FE+'src/transcript/separators.tsx')"
 },
 {
  "code": "r = await bash(\"\"\"cd /home/owner/projects/stead && git diff --stat\"\"\")",
  "verb": "bash",
  "object": "git diff --stat"
 },
 {
  "code": "attach_image(path=\"/tmp/shots/now-dark.png\")",
  "verb": "Image",
  "object": "now-dark.png"
 }
];

test("the fixture table has at least 40 cells", () => {
  expect(cells.length).toBeGreaterThanOrEqual(40);
});

test.each(cells.map((c, i) => [i, c] as const))("cell %i", (_i, c) => {
  expect(stepLabel(c.code)).toEqual({ verb: c.verb, object: c.object });
});

test("home-relative paths", () => {
  expect(homeRelative("/home/sam/a/b")).toBe("~/a/b");
  expect(homeRelative("/home/sam")).toBe("~");
  expect(homeRelative("/tmp/x")).toBe("/tmp/x");
});
