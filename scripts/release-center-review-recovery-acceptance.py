#!/usr/bin/env python3
"""Verify the release coordinator retries an interrupted candidate review."""

from __future__ import annotations

import argparse
import importlib.util
import json
import os
import sys
import time
import uuid
from datetime import datetime, timezone
from pathlib import Path


ROOT = Path(__file__).resolve().parents[1]
FUNCTIONAL_DRIVER = ROOT / "scripts" / "release-center-functional-acceptance.py"
spec = importlib.util.spec_from_file_location("release_center_functional_acceptance", FUNCTIONAL_DRIVER)
if spec is None or spec.loader is None:
    raise RuntimeError("unable to load release-center HTTP client")
functional = importlib.util.module_from_spec(spec)
sys.modules[spec.name] = functional
spec.loader.exec_module(functional)

AcceptanceError = functional.AcceptanceError
sanitize = functional.sanitize


def wait_for(fn, description: str, timeout: int):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        result = fn()
        if result:
            return result
        time.sleep(1)
    raise AcceptanceError(f"timed out waiting for {description}")


def run(api_url: str, report_path: Path, timeout: int) -> None:
    started_at = datetime.now(timezone.utc)
    runner = functional.Runner(api_url, report_path, timeout)
    client = runner.client
    runner.admin = runner.login(os.environ["BOOTSTRAP_ADMIN_USERNAME"], os.environ["BOOTSTRAP_ADMIN_PASSWORD"])
    space = "release-center-review-recovery"
    runner.ensure_space(space, "Review Recovery")
    document_id = "rc-review-recovery-" + uuid.uuid4().hex[:10]
    client.upload(
        runner.admin, document_id, space,
        "Review recovery acceptance document. release-acceptance-recovery-hold",
        owner="Review Recovery Acceptance",
    )
    wait_for(lambda: runner.task_done(runner.admin, document_id), "recovery ingestion", timeout)
    wait_for(lambda: functional.classification_waiting("recovery"), "first model classification", timeout)

    def candidate_requests():
        items = client.request("GET", "/v1/release-center/requests", runner.admin).get("items", [])
        return [item for item in items if item.get("document_id") == document_id]

    if candidate_requests():
        raise AcceptanceError("release request exists before classification completes")
    functional.compose("kill", "query-api")
    functional.release_classification("recovery")
    functional.compose("start", "query-api")

    def api_ready():
        try:
            return client.request("GET", "/healthz")
        except AcceptanceError:
            return False

    wait_for(api_ready, "query-api healthz", 90)

    request, detail = runner.review_for(runner.admin, document_id)
    review = detail["review"]
    if (request["state"], review["status"], review["recommendation"]) != ("approval_pending", "completed", "publish"):
        raise AcceptanceError(f"recovered review did not reach approval_pending/completed/publish: {sanitize(detail)}")
    if len(candidate_requests()) != 1:
        raise AcceptanceError("recovery produced multiple requests for the candidate")
    runner.assert_review_binding(request, review)
    payload = sanitize(
        {
            "schema_version": "1.0",
            "suite": "release-center-review-recovery-acceptance",
            "status": "passed",
            "started_at": started_at.isoformat(),
            "finished_at": datetime.now(timezone.utc).isoformat(),
            "environment": {
                "observation_seam": "public HTTP",
                "fault": ["kill query-api", "start query-api"],
                "model_backend": "deterministic",
            },
            "scenario": {
                "document_id": document_id,
                "request_id": request["request_id"],
                "review_id": review["review_id"],
                "request_state": request["state"],
                "review_status": review["status"],
                "review_recommendation": review["recommendation"],
                "no_request_before_fault": True,
                "request_count_after_recovery": 1,
                "exact_candidate_bound": True,
            },
        }
    )
    report_path.parent.mkdir(parents=True, exist_ok=True)
    report_path.write_text(json.dumps(payload, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--api-url", required=True)
    parser.add_argument("--report", type=Path, required=True)
    parser.add_argument("--timeout", type=int, default=300)
    args = parser.parse_args()
    try:
        run(args.api_url, args.report, args.timeout)
    except Exception as exc:
        print(f"[release-center-review-recovery] FAIL: {sanitize(str(exc))}", file=sys.stderr)
        return 1
    print(f"[release-center-review-recovery] PASS: report={args.report}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
