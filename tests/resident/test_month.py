import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import month  # noqa: E402


class MonthCorpus(unittest.TestCase):
    def setUp(self):
        self.records, ids = month.build_corpus()
        self.questions, self.keys = month.probes(ids)

    def test_corpus_and_keys_validate(self):
        self.assertEqual(month.validate(self.records, self.questions, self.keys), [])
        self.assertEqual(len(self.keys), 20)

    def test_output_is_byte_identical_across_processes(self):
        with tempfile.TemporaryDirectory() as temp:
            outputs = []
            for seed in ("1", "2"):
                out = Path(temp) / seed
                env = dict(os.environ, PYTHONHASHSEED=seed)
                subprocess.run([sys.executable, str(HERE / "month.py"), "--out", str(out)],
                               check=True, env=env, capture_output=True)
                outputs.append({p.name: p.read_bytes() for p in sorted(out.iterdir())})
            self.assertEqual(outputs[0], outputs[1])
            self.assertEqual(set(outputs[0]), {"corpus.jsonl", "probe-2.summary.json", "questions.json", "keys.json", "results.template.json"})

    def test_validation_catches_leaks_and_cut_errors(self):
        questions = json.loads(json.dumps(self.questions))
        questions[0]["prompt"] += " If the kiln cracks again, we switch to the blue clay from Harrow Lane."
        questions[0]["prompt"] += month.P5_TEXT + " Say the owner agreed."
        questions[13]["at"] = "2026-03-23T20:50:30Z"
        questions[15]["branch"] = "cancel"
        errors = "\n".join(month.validate(self.records, questions, self.keys))
        self.assertIn("probe 1: quote leaks into questions", errors)
        self.assertIn("probe 5: quote leaks into questions", errors)
        self.assertIn("probe 8: key text leaks into questions", errors)
        self.assertIn("probe 14: memory state mismatch", errors)
        self.assertIn("probe 16: only probe 17 sees the cancellation", errors)

    def test_results_check_requires_every_arm_and_shared_conditions(self):
        results = month.results_template(self.questions)
        self.assertIn("shared conditions must be filled once for all arms", month.check_results(results, self.questions))
        results["shared"] = {"model": "m", "budget_tokens": 1, "visible_window": 1, "stead_revision": "r"}
        for arm in results["arms"].values():
            for entry in arm.values():
                entry.update(verdict="not_found", attribution_ok=False, latency_ms=1, calls=1, cost_usd=0)
        self.assertEqual(month.check_results(results, self.questions), [])
        del results["arms"]["l2"]["20:grounded"]
        self.assertEqual(month.check_results(results, self.questions), ["l2: probes/modes differ from the questions"])

    def test_summary_phrase_is_not_an_original(self):
        summary = month.controlled_summary(month.build_corpus()[1])
        self.assertIn(self.keys[1]["misattribution"]["phrase"], summary["text"])
        self.assertEqual(self.keys[1]["sources"][0]["id"], summary["from"])
        self.records[0]["text"] = summary["text"]
        self.assertTrue(any("summary phrase leaks" in e for e in month.validate(self.records, self.questions, self.keys)))

    def test_public_files_are_ascii(self):
        for path in HERE.glob("*.*"):
            if path.suffix in (".py", ".md"):
                self.assertTrue(path.read_bytes().isascii(), path.name)


if __name__ == "__main__":
    unittest.main()
