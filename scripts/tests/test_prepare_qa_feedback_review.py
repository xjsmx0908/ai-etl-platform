import json
import subprocess
import sys
import tempfile
import unittest
from collections import Counter
from pathlib import Path

SCRIPT = Path(__file__).resolve().parents[1] / "prepare-qa-feedback-review.py"


def runner_row(case_id, arm):
    record = {
        "id": "QA-7001",
        "source": "audit",
        "title": "复核记录",
        "text": "答复时间早于发布生效时间。",
        "scope": "west",
        "links": ["REL-1"],
    }
    return {
        "case_id": case_id,
        "arm": arm,
        "trial": 1,
        "report": "请检查复核记录。",
        "as_of": "2026-10-07T20:30:00+08:00",
        "scope": "west",
        "observed_answer": "原回答。",
        "evidence": [record] if arm == "fixed" else [],
        "observed_ids": ["QA-7001"] if arm == "fixed" else [],
        "searches": [],
        "model_calls": 0 if arm == "fixed" else 1,
        "duration_ms": 0,
        "score": {"required_found": int(arm == "fixed")},
        "error": "mock tool failure" if arm == "agent" else "",
    }


def read_jsonl(path):
    return [json.loads(line) for line in path.read_text(encoding="utf-8").splitlines()]


class PrepareQAFeedbackReviewTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name)
        self.source = self.root / "runner.jsonl"
        self.output = self.root / "review"

    def prepare(self, rows):
        self.source.write_text(
            "".join(json.dumps(row) + "\n" for row in rows), encoding="utf-8",
        )
        return subprocess.run(
            [sys.executable, str(SCRIPT), str(self.source), str(self.output), "--trial", "1"],
            check=False, capture_output=True, text=True,
        )

    def test_balances_arms_and_keeps_failed_attempts_blind(self):
        rows = [
            runner_row(f"QR{index}", arm)
            for index in range(4)
            for arm in ("fixed", "agent")
        ]
        rows.append({**runner_row("QR0", "fixed"), "trial": 2})
        result = self.prepare(rows)
        self.assertEqual(result.returncode, 0, result.stderr)
        key_rows = read_jsonl(self.output / "coordinator-key.jsonl")
        key = {row["packet_id"]: row for row in key_rows}
        self.assertEqual(len(key), 8)

        for reviewer in (1, 2):
            folder = self.output / f"reviewer-{reviewer}"
            packets = read_jsonl(folder / "packets.jsonl")
            template = read_jsonl(folder / "decisions-template.jsonl")
            self.assertEqual([row["packet_id"] for row in packets], [row["packet_id"] for row in template])
            assignments = [key[packet["packet_id"]] for packet in packets]
            self.assertEqual(Counter(row["arm"] for row in assignments), {"fixed": 2, "agent": 2})
            self.assertEqual({row["reviewer"] for row in assignments}, {reviewer})
            self.assertEqual({row["case_id"] for row in assignments}, {f"QR{i}" for i in range(4)})
            self.assertTrue(all(row["elapsed_seconds"] is None for row in template))
            for packet, assignment in zip(packets, assignments):
                self.assertEqual(
                    set(packet), {"packet_id", "report", "as_of", "scope", "observed_answer", "evidence"},
                )
                self.assertEqual(packet["as_of"], rows[0]["as_of"])
                if assignment["arm"] == "agent":
                    self.assertEqual(packet["evidence"], [])
                else:
                    self.assertEqual(
                        set(packet["evidence"][0]), {"id", "source", "title", "text", "scope"},
                    )

    def test_rejects_missing_pair_or_mismatched_question(self):
        fixed = runner_row("QR1", "fixed")
        result = self.prepare([fixed])
        self.assertIn("exactly one fixed and one agent row", result.stderr)
        agent = runner_row("QR1", "agent")
        result = self.prepare([fixed, {**agent, "as_of": "2026-10-08T20:30:00+08:00"}])
        self.assertIn("differ in as_of", result.stderr)
        self.assertFalse(self.output.exists())

    def test_rejects_inaccessible_or_unobserved_evidence(self):
        fixed = runner_row("QR1", "fixed")
        agent = runner_row("QR1", "agent")
        fixed["evidence"][0]["restricted"] = True
        result = self.prepare([fixed, agent])
        self.assertIn("is restricted", result.stderr)
        del fixed["evidence"][0]["restricted"]
        fixed["observed_ids"] = ["REL-2"]
        result = self.prepare([fixed, agent])
        self.assertIn("packet evidence does not match observed_ids", result.stderr)
        self.assertFalse(self.output.exists())
