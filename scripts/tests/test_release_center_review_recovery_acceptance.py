import importlib.util
import sys
import unittest
from pathlib import Path


ROOT = Path(__file__).resolve().parents[2]


def load_driver():
    path = ROOT / "scripts" / "release-center-review-recovery-acceptance.py"
    spec = importlib.util.spec_from_file_location("release_center_review_recovery_acceptance", path)
    module = importlib.util.module_from_spec(spec)
    assert spec.loader is not None
    sys.modules[spec.name] = module
    spec.loader.exec_module(module)
    return module


class ReleaseCenterReviewRecoveryAcceptanceTests(unittest.TestCase):
    def test_driver_restarts_api_and_checks_one_exact_candidate_request(self):
        source = (ROOT / "scripts" / "release-center-review-recovery-acceptance.py").read_text(encoding="utf-8")
        for expected in (
            "query-api",
            '"kill"',
            "approval_pending",
            "assert_review_binding",
            "schema_version",
            "release-acceptance-recovery-hold",
            "request_count_after_recovery",
            "exact_candidate_bound",
        ):
            self.assertIn(expected, source)

    def test_report_sanitizes_credentials_and_records_recovery_evidence(self):
        driver = load_driver()
        sanitized = driver.sanitize(
            {
                "token": "secret",
                "scenario": {
                    "request_count_after_recovery": 1,
                    "exact_candidate_bound": True,
                },
            }
        )
        self.assertNotIn("token", sanitized)
        self.assertEqual(sanitized["scenario"]["request_count_after_recovery"], 1)

    def test_shell_uses_isolated_stack_and_release_model_hold(self):
        source = (ROOT / "scripts" / "release-center-review-recovery-acceptance.sh").read_text(encoding="utf-8")
        for expected in (
            "COMPOSE_PROJECT_NAME",
            "AGENT_PLANNER_TYPE=auto",
            "release-model",
            "docker-compose.release-center-acceptance.yml",
            "release-center-review-recovery-acceptance.py",
            "GOVERNANCE_REPORT_DIR",
            "docker compose down -v --remove-orphans",
        ):
            self.assertIn(expected, source)
        gitignore = (ROOT / ".gitignore").read_text(encoding="utf-8")
        self.assertIn("/artifacts/release-center-review-recovery-acceptance/", gitignore)


if __name__ == "__main__":
    unittest.main()
