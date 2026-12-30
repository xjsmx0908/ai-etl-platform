import json
from pathlib import Path
import runpy
import unittest


SCRIPT = Path(__file__).resolve().parents[1] / "run-qa-release-audit.py"
AUDIT = runpy.run_path(str(SCRIPT))


class AuditComparisonTest(unittest.TestCase):
    def test_arms_share_seed_and_never_receive_scoring_or_hidden_records(self):
        case = {
            "id": "case",
            "question": "Can LN-12 use the old transport rule?",
            "answer": "Yes, LN-12 can use the old rule.",
            "event": "LN-12 release",
            "as_of": "2026-12-01T10:00:00+08:00",
            "scope": "warehouse",
            "records": [
                {"id": "AUD-1", "title": "LN-12", "source": "audit", "text": "See REL-9."},
                {"id": "POL-1", "title": "LN-12", "source": "policy", "text": "Old rule."},
                {"id": "REL-1", "title": "LN-12", "source": "release", "text": "Training.",
                 "keys": ["LN-12"]},
                {"id": "REL-9", "title": "Current rule", "source": "release", "text": "No."},
                {"id": "REL-8", "title": "LN-12", "source": "release", "text": "Hidden record.",
                 "scope": "finance"},
            ],
            "expected": {"disposition": "incorrect", "required_evidence": ["REL-9"],
                         "rationale": "HOLDOUT LABEL"},
        }

        class Chat:
            def complete(self, prompt, payload, usage):
                encoded = json.dumps(payload)
                self_check.assertNotIn("HOLDOUT LABEL", encoded)
                self_check.assertNotIn("REL-8", encoded)
                usage["requests"] += 1
                if prompt == AUDIT["PLANNER_PROMPT"]:
                    return {"stop": True} if payload["searches"] else {"source": "release", "query": "REL-9"}
                return {"disposition": "incorrect", "citations": ["REL-9"], "reason": "Current rule: No."}

        self_check = self
        rows = AUDIT["run_case"](case, Chat(), AUDIT["ARMS"])
        for row in rows:
            with self.subTest(arm=row["arm"]):
                self.assertEqual(row["seed"], ["AUD-1", "POL-1", "REL-1"])
                self.assertTrue(row["grounded"])
                self.assertNotIn("REL-8", row["observed"])
                self.assertLessEqual(len(row["searches"]), 3)
        self.assertEqual(rows[0]["searches"][0]["found"], "REL-9")
        self.assertEqual([row["usage"]["requests"] for row in rows], [1, 3, 1])

    def test_invalid_agent_citation_fails_judgment(self):
        class Chat:
            def complete(self, *_args):
                return {"disposition": "incorrect", "citations": ["hidden"], "reason": "Unsupported."}

        with self.assertRaisesRegex(ValueError, "outside its packet"):
            AUDIT["judge"](Chat(), {}, [{"id": "visible"}], {})


if __name__ == "__main__":
    unittest.main()
