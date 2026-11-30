// Synthetic transcript content for the preview scenarios: the visual hard
// cases of agent work (long prose, nested lists, tables, code, walls of
// python steps, subagent and host notices) on a made-up web shop project.

import type { Run, Spec } from "./fixture";

export const repo = "/home/owner/projects/shop";

export const ownerLong = `The order totals in the shop are off by a cent again, and only for some carts. Let's fix this properly this time:

1. Totals are computed in two places — the cart page and the checkout API — and they disagree.
2. Discounts are applied before tax in one place and after tax in the other.
3. There is also \`pricing/legacy.py\`, which nobody calls any more but which still has tests.

What I want: one place that computes a total, used by both, with tests for the carts that broke. No new services. If something can be deleted, delete it. Propose a plan first.`;

export const assistantLong = `Short version: the cart page rounds every line, the checkout API rounds only the total, and \`pricing/legacy.py\` is dead code. I propose one \`order_total()\` in \`pricing/total.py\` that both call, with integer cents throughout.

## What I found

- **Cart page** (\`web/cart.ts\`) rounds each line to cents, then sums.
  - Pro: every line on screen adds up to the shown total.
  - Con: rounding errors accumulate over many lines.
- **Checkout API** (\`api/checkout.py\`) sums exact values and rounds once:
  - the total is correct to the cent;
  - but it applies the discount after tax, and the cart page before tax:
    1. a 10% discount on a taxed item gives two different totals;
    2. free-shipping thresholds are checked against different numbers;
    3. the receipt email uses a third copy of the formula.

## Plan

1. Add \`order_total(lines, discount, tax_rate)\` in \`pricing/total.py\`, integer cents, discount before tax.
2. Call it from the checkout API and from a new \`/api/cart/total\` endpoint that the cart page uses.
3. Delete \`pricing/legacy.py\` and its tests.

\`\`\`python
def order_total(lines: list[Line], discount: Decimal, tax_rate: Decimal) -> int:
    """Total in cents: sum of lines, minus the discount, plus tax, rounded once."""
    subtotal = sum(line.unit_cents * line.qty for line in lines)
    discounted = subtotal * (1 - discount)
    return int((discounted * (1 + tax_rate)).quantize(Decimal("1"), ROUND_HALF_EVEN))
\`\`\`

| Place | Rounds | Discount | What we do |
|---|---|---|---|
| Cart page | every line | before tax | call the API |
| Checkout API | once | after tax | use \`order_total\` |
| Receipt email | every line | after tax | use \`order_total\` |
| \`pricing/legacy.py\` | — | — | delete |

If you agree, I'll start with \`order_total\` and tests for the three carts from the bug report.`;

const commands = [
  `r = await bash(f"""cd {REPO} && python -m pytest -q tests/pricing 2>&1 | tail -n 40"""); print(r.exit_code); print(r.output[-4000:])`,
  `files = sorted(p for p in Path(REPO, "pricing").rglob("*.py") if not p.name.startswith("test_")); print("\\n".join(f"{p.relative_to(REPO)}  {p.stat().st_size:>7} B  {sum(1 for _ in p.open())} lines" for p in files))`,
  `src = Path(REPO, "pricing/total.py").read_text(); print(src[src.index("def order_total"):src.index("def order_total") + 1800] if "def order_total" in src else "order_total not found; current functions: " + ", ".join(re.findall(r"^def (\\w+)", src, re.M)))`,
  `edit(path=f"{REPO}/api/checkout.py", old_str="total = round(sum(l.price * l.qty for l in lines) * (1 + tax) - discount, 2)", new_str="total = order_total(lines, discount, tax) / 100")`,
  `r = await bash(f"""cd {REPO} && git diff --stat && git diff api/checkout.py | head -n 120"""); print(r.output)`,
  `hits = [(p.relative_to(REPO), i + 1, line.strip()) for p in Path(REPO).rglob("*.py") for i, line in enumerate(p.read_text().splitlines()) if "round(" in line and "/.venv/" not in str(p)]; print(len(hits)); print("\\n".join(f"{p}:{n}: {l[:160]}" for p, n, l in hits[:40]))`,
  `r = await bash(f"""cd {REPO} && ruff check pricing api && mypy pricing"""); print(r.exit_code, r.output or "clean")`,
  `stead.agents.spawn(name="w-tests", prompt=open(f"{REPO}/notes/test-brief.md").read(), model="anthropic/claude-opus-5-5", thinking="high", memory="none", cache_retention="short")`,
  `rows = sqlite3.connect(f"file:{REPO}/dev.sqlite?mode=ro", uri=True).execute("select id, total_cents, created_at from orders where total_cents % 100 in (1, 99) order by id desc limit 12").fetchall(); print("\\n".join(f"{r[0]:<8} {r[1]:>7}  {r[2]}" for r in rows))`,
  `print(json.dumps(stead.call("memory.search", query="shop pricing"), indent=2, ensure_ascii=False)[:3000])`,
];

const outputs = [
  "0\n........................................ [100%]\n41 passed in 1.84s",
  "pricing/__init__.py       120 B  4 lines\npricing/discounts.py     2311 B  88 lines\npricing/legacy.py     4093 B  151 lines\npricing/tax.py     1350 B  52 lines\npricing/total.py     1012 B  40 lines",
  "order_total not found; current functions: line_total, apply_discount, add_tax",
  "",
  " api/checkout.py          |  6 +++---\n tests/pricing/test_total.py | 58 ++++++++++++++++++++++++++++++++++++++++++++++++++++++++++\n 2 files changed, 61 insertions(+), 3 deletions(-)",
  "4\napi/checkout.py:41: total = round(sum(l.price * l.qty for l in lines) * (1 + tax) - discount, 2)\nweb/email/receipt.py:18: line = round(item.price * item.qty, 2)\npricing/legacy.py:77: return round(value, 2)",
  "0 clean",
  "{'admission': 'accepted', 'name': 'w-tests', 'model': 'anthropic/claude-opus-5-5'}",
  "10412      4399  2026-11-28 10:02:11\n10398      1201  2026-11-27 18:45:09\n10377      2599  2026-11-27 09:13:40",
  '{\n  "matches": [\n    {"path": "projects/shop.md", "line": "Prices are integer cents; round once, half-even."}\n  ]\n}',
];

/** steps makes n python steps with long one-line code and realistic outputs. */
export function steps(n: number, offset = 0): Spec[] {
  return Array.from({ length: n }, (_, i) => {
    const k = (i + offset) % commands.length;
    const spec: Spec = { t: "step", code: commands[k], stdout: outputs[k], ms: 180 + ((i * 731) % 9000) };
    if (k === 6 && i % 3 === 2) {
      return { ...spec, stdout: "", error: "Traceback (most recent call last):\n  File \"<python_repl>\", line 1, in <module>\nTypeError: 'types.SimpleNamespace' object is not subscriptable" };
    }
    return spec;
  });
}

const bashDone = (command: string, exit: number, output: string) =>
  `[bash-done]\n${JSON.stringify({ id: "08597cf0148e07e6140569e2f57884d9", command, exit_code: exit, status: "completed", output })}`;

export const hostBashDone: Spec = {
  t: "host",
  event: "bash-done",
  text: bashDone(`cd ${repo} && python -m pytest -q 2>&1 | tail -n 60`, 0, "........................................ [ 52%]\n.................................... [100%]\n77 passed in 6.02s"),
};

export const subagentDone: Spec = {
  t: "subagent",
  name: "w-tests",
  id: "c-child-w-tests",
  status: "completed",
  text: `Outcome: total tests added, all green.\n\n- \`tests/pricing/test_total.py\`: the three carts from the bug report, empty cart, 100% discount, 400 lines.\n- \`python -m pytest -q tests/pricing\` → exit 0 (1.9 s).\n- Assumption: a negative quantity is rejected, not treated as a refund.\n\nReport: \`notes/w-tests.md\`.`,
};

export const subagentUpdate: Spec = {
  t: "subagent",
  name: "reviewer-with-a-rather-long-name",
  id: "c-child-reviewer",
  status: "running",
  update: true,
  text: "Progress: read 14 of 22 files; one possible BLOCKING finding in web/email/receipt.py:18 (still rounds every line).",
};

export const childMessage: Spec = {
  t: "agent",
  relation: "child",
  name: "w-tests",
  text: "Question before I continue: should a cart with a negative quantity be rejected or treated as a refund? Default: rejected with a validation error, so nothing silently changes the total. Reply only if you want refunds.",
};

export const heartbeat: Spec = {
  t: "job",
  job_kind: "heartbeat",
  name: "inbox-check",
  text: "[heartbeat inbox-check]\nCheck the owner's unread Slack DMs and the CI status of the open PRs; post only if something needs a decision.",
};

export const longRun: Run[] = [
  { id: "run-01", status: "completed", rows: [{ t: "owner", text: ownerLong }, { t: "assistant", text: assistantLong }] },
  {
    id: "run-02",
    status: "completed",
    rows: [
      { t: "owner", text: "ok, go ahead, start with order_total" },
      ...steps(12),
      hostBashDone,
      ...steps(8, 12),
      subagentDone,
      childMessage,
      ...steps(10, 20),
      {
        t: "assistant",
        text: `Done: both the cart page and the checkout API use \`order_total\`, \`pricing/legacy.py\` is deleted.\n\n| Check | Command | Exit |\n|---|---|---|\n| unit | \`python -m pytest -q tests/pricing\` | 0 |\n| lint | \`ruff check pricing api\` | 0 |\n| types | \`mypy pricing\` | 0 |\n\nOpen question: \`web/email/receipt.py:18\` still rounds every line — the receipt template belongs to the email service, so I did not touch it.`,
      },
    ],
  },
  { id: "run-03", status: "interrupted", rows: [heartbeat, ...steps(2, 8), { t: "assistant", text: "No new DMs, CI is green on both PRs. Not posting anything." }] },
  {
    id: "run-04",
    status: "completed",
    rows: [
      {
        t: "owner",
        via: "slack",
        text: "What about the review? Also: on the order page the header shows the full path /home/owner/projects/shop/web/templates/orders and it overlaps the buttons on the right, take a look too",
      },
      subagentUpdate,
      ...steps(3, 4),
      {
        t: "assistant",
        text: "Review in progress: `reviewer` has read 14 of 22 files, one possible BLOCKING in `web/email/receipt.py:18`.\n\nAbout the header: the path renders in full in `.crumb` without `text-overflow`, and `.page-title` has no `min-width: 0`, so the flex item does not shrink:\n\n```css\n.page-title { min-width: 0; }\n.page-title .crumb { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }\n```\n\nThat is in `web/static/layout.css`; I will fix it together with the rest of the order page layout.",
      },
    ],
  },
  { id: "run-05", status: "completed", rows: [{ t: "owner", text: "👍" }, { t: "assistant", text: "Got it." }] },
];

/** liveSpecs cycles what a long run keeps appending when the scenario streams. */
export const liveSpecs: Spec[] = [
  { t: "assistant", text: "Checking again after the fix: running the `tests/pricing` suite." },
  ...steps(3, 0),
  hostBashDone,
  { t: "owner", text: "and while you are at it, check why the admin report shows the old totals too" },
  ...steps(2, 5),
];

/** Pathological long content: long path, long URL, wide table, a 4 KiB line, multilingual prose. */
const longPath = `${repo}/web/templates/orders/very-long-directory-name/order-summary.html`;
const longUrl = `https://ci.example.com/shop/actions/runs/1234567890/job/9876543210?pr=412&check_suite_focus=true&query=${"reading-anchor-".repeat(8)}end#step:7:118`;
const wideTable = `| ${Array.from({ length: 14 }, (_, i) => `Column ${i + 1} header`).join(" | ")} |\n|${" --- |".repeat(14)}\n${Array.from({ length: 4 }, (_, r) => `| ${Array.from({ length: 14 }, (_, i) => `value-${r}-${i}-${"x".repeat(i % 5)}`).join(" | ")} |`).join("\n")}`;
const kibLine = "0123456789abcdef".repeat(256);

export const longContent: Run[] = [
  {
    id: "run-lc-1",
    status: "completed",
    rows: [
      { t: "owner", text: `Check the file ${longPath} and the link ${longUrl} — why does the browser wrap the line in the middle of a path segment?` },
      ...steps(2, 1),
      {
        t: "assistant",
        text: `Path in prose: ${longPath} — it must wrap only after a slash.\n\nURL: ${longUrl}\n\nPath inside a sentence: the file \`${longPath}\` sits next to \`layout.css\`, and the long word-without-spaces-${"very".repeat(12)} must wrap cleanly.\n\nWide table:\n\n${wideTable}\n\n\`\`\`text\n${kibLine}\n\`\`\``,
      },
      { t: "step", code: `print(open("${longPath}").read()[:200])`, stdout: kibLine, ms: 40 },
      { t: "owner", text: `Short reply: ok. Short reply in English with a long inline token \`${"segment/".repeat(10)}tail.py\`.` },
      { t: "assistant", text: "Done." },
    ],
  },
];

/** Subagent notices exactly as internal/tasks/runtime.go writes them: host label, preamble, then the result. */
export const subagentNotices: Spec[] = [
  {
    t: "subagent",
    name: "fix-checkout",
    id: "c-child-fix",
    status: "completed",
    text:
      '[subagent-done fix-checkout]\n\nSubagent "fix-checkout" (93457ab38b05a28dcc41d5a591ecd828) completed.\nResult:\n' +
      "Both issues are fixed in owned files; report `notes/fix-checkout.md`.\n\n" +
      "**Issue 1 — coupon applied twice.** Root cause `api/checkout.py:58` re-applied the discount on retry. Fix: idempotency key per checkout.\n\n" +
      "**Issue 2 — shipping threshold.** Root cause `pricing/shipping.py:21`: compared the pre-discount subtotal.\n\n" +
      "| check | exit |\n|---|---|\n| `ruff check .` | 0 |\n| `python -m pytest -q` | 0 |\n| e2e ×6 | 0 |\n\n" +
      Array.from({ length: 14 }, (_, i) => `- detail line ${i + 1}: evidence in \`/tmp/checkout-${i + 1}.json\``).join("\n"),
  },
  { t: "subagent", name: "w-short", id: "c-child-short", status: "completed", text: '[subagent-done w-short]\n\nSubagent "w-short" (c-child-short) completed.\nResult:\nDone, nothing to change.' },
  { t: "subagent", name: "w-broken", id: "c-child-broken", status: "failed", text: '[subagent-done w-broken]\n\nSubagent "w-broken" (c-child-broken) failed.\nResult:\n\nError: provider overloaded (529)' },
];
