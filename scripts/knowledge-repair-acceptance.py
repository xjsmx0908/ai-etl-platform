#!/usr/bin/env python3
"""Exercise a managed-space repair through an isolated Compose deployment."""

import argparse
import json
import os
import runpy
import subprocess
import time
import urllib.request
import uuid
from pathlib import Path
from urllib.parse import urlsplit


release = runpy.run_path(str(Path(__file__).with_name("release-center-functional-acceptance.py")))


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def accept(api_url, report, fixture):
    project = os.environ.get("COMPOSE_PROJECT_NAME", "")
    prefix = "ai-etl-knowledge-repair-test"
    require(project == prefix or project.startswith(prefix + "-"), "An isolated repair test project is required")
    location = urlsplit(api_url)
    require(
        location.scheme == "http" and location.hostname == "127.0.0.1"
        and location.port and location.netloc == f"127.0.0.1:{location.port}"
        and location.path in ("", "/") and not location.query and not location.fragment,
        "A loopback HTTP URL for the isolated Query API is required",
    )
    published_ports = subprocess.check_output(
        ["docker", "compose", "port", "query-api", "8080"], text=True, timeout=20,
    ).splitlines()
    require(location.netloc in published_ports, "API URL does not match the isolated Query API published port")
    runner = release["Runner"](api_url, report, 160)
    request = runner.client.request
    suffix = uuid.uuid4().hex[:8]
    runner.admin = runner.login(os.environ["BOOTSTRAP_ADMIN_USERNAME"], os.environ["BOOTSTRAP_ADMIN_PASSWORD"])
    fixture_password = "fixture-" + uuid.uuid4().hex
    review_name = "repair-reviewer-" + suffix
    foreign_name = "repair-foreign-" + suffix
    foreign_tenant = "repair-foreign-" + suffix
    request("POST", "/v1/users", runner.admin, {"username": review_name, "password": fixture_password, "role": "admin"}, (201,))
    request("POST", "/v1/tenants", runner.admin, {"id": foreign_tenant, "name": foreign_tenant}, (201,))
    foreign = request("POST", "/v1/users", runner.admin, {"username": foreign_name, "password": fixture_password, "role": "admin"}, (201,))
    request("PUT", f"/v1/users/{foreign['id']}", runner.admin, {"tenant_id": foreign_tenant})
    runner.foreign = runner.login(foreign_name, fixture_password)
    runner.reviewer = runner.login(review_name, fixture_password)
    space = "repair-" + suffix
    doc_id = "alphapumpa-manual-" + suffix
    member = "repair-reader-" + suffix
    public_reader = "repair-public-reader-" + suffix
    member_password = "fixture-" + uuid.uuid4().hex
    question = "What action should I take for the ALPHAPUMPA amber fault on model A?"
    expected = "Isolate power and wait fifteen minutes."
    runner.ensure_space(space, "Pump manuals " + suffix)
    user = request("POST", "/v1/users", runner.admin, {"username": member, "password": member_password, "role": "user"}, (201,))
    public_user = request("POST", "/v1/users", runner.admin, {"username": public_reader, "password": fixture_password, "role": "readonly"}, (201,))
    user_id, public_user_id = (str(uuid.UUID(account["id"])) for account in (user, public_user))
    sql = (
        "INSERT INTO knowledge_space_members (tenant_id, space_id, user_id, role) "
        f"SELECT tenant_id, '{space}', id, 'reader' FROM users WHERE id IN ('{user_id}', '{public_user_id}');"
    )
    subprocess.run(
        ["docker", "compose", "exec", "-T", "postgres", "sh", "-c", 'psql -q -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB"'],
        input=sql, text=True, check=True, timeout=20,
    )
    member_token = runner.login(member, member_password)
    runner.client.upload(runner.admin, doc_id, space, "Model A technical manual. ALPHAPUMPA amber fault: " + expected)
    runner.wait(lambda: runner.task_done(runner.admin, doc_id), "repair candidate ingestion")
    pending, _ = runner.review_for(runner.admin, doc_id)
    require(pending["state"] == "approval_pending", "repair candidate must be awaiting approval")
    base = "/v1/knowledge-repairs"
    body = {"space_id": space, "question": question, "expected_answer": expected}
    case = request("POST", base, runner.admin, body, (201,))
    path = f"{base}/{case['id']}"
    request("GET", path, expected=(401,))
    request("GET", path, runner.foreign, expected=(404,))
    request("GET", path, member_token, expected=(403,))
    request("POST", "/internal/knowledge-repair/tool", body={"name": "probe"}, expected=(401,))
    request("POST", path + "/close", runner.admin, {}, (400,))
    request("POST", path + "/close", runner.admin, {
        "triage_id": str(uuid.uuid4()), "verification_id": str(uuid.uuid4()), "reason": "Validated the original incident.",
    }, (409,))
    agent_service = ["knowledge-repair-agent"]
    subprocess.run(["docker", "compose", "stop", *agent_service], check=True, timeout=30, stdout=subprocess.DEVNULL)
    try:
        failed = request("POST", path + "/diagnose", runner.admin, {})
        require(failed["status"] == "diagnosis_failed" and failed.get("error"), "unavailable Agent must persist a retryable failure")
        require(request("GET", path, runner.admin)["status"] == "diagnosis_failed", "diagnosis failure did not persist")
    finally:
        subprocess.run(["docker", "compose", "start", "--wait", "--wait-timeout", "30", *agent_service], check=True, timeout=40)
    started = time.monotonic()
    # The shared Client's default deadline is for release operations. Diagnosis
    # has a longer bounded deadline and uses the same HTTP response contract.
    http_request = urllib.request.Request(
        api_url.rstrip("/") + path + "/diagnose", data=b"{}",
        headers={"Authorization": "Bearer " + runner.admin, "Content-Type": "application/json"}, method="POST",
    )
    with urllib.request.urlopen(http_request, timeout=60) as response:
        diagnosed = json.load(response)
    diagnose_seconds = round(time.monotonic() - started, 2)
    require(diagnosed["status"] == "diagnosed", f"diagnosis failed: {diagnosed.get('error')}")
    diagnosis = diagnosed["diagnosis"]
    require(diagnosis["disposition"] == "awaiting_publication", f"expected awaiting_publication, got {diagnosis['disposition']}")
    require(0 < len(diagnosis["tool_calls"]) <= 5, "expected bounded tool calls")
    require(set(diagnosis["evidence_ids"]) <= {item["id"] for item in diagnosed["evidence"]}, "evidence references must exist")
    require(request("GET", path, runner.admin)["diagnosis"] == diagnosis, "diagnosis evidence did not persist")

    triage_body = {
        "case_updated_at": diagnosed["updated_at"], "action": "publication", "release_request_id": pending["request_id"],
        "note": "The authoritative model A manual has arrived and is awaiting approval.",
    }
    triaged = request("POST", path + "/triage", runner.admin, triage_body)
    require(triaged["triage"]["release_request_id"] == pending["request_id"], "the pending release was not bound to the case")
    request("POST", path + "/triage", runner.admin, {**triage_body, "note": "This stale update must fail."}, (409,))
    verify_body = {"triage_id": triaged["triage"]["id"], "username": member, "expected_answer": expected}
    request("POST", path + "/verify", runner.admin, verify_body, (409,))
    decision_path = f"/v1/release-center/requests/{pending['request_id']}/decision"
    decision = request("POST", decision_path, runner.reviewer, {"decision": "approved"})
    require(decision["request"]["state"] == "published", "existing release approval did not publish the candidate")
    outsider = "repair-outsider-" + suffix
    request("POST", "/v1/users", runner.admin, {"username": outsider, "password": fixture_password, "role": "user"}, (201,))
    request("POST", path + "/verify", runner.admin, {**verify_body, "username": outsider}, (403,))
    request("POST", path + "/verify", runner.admin, {**verify_body, "username": public_reader}, (409,))
    verified = request("POST", path + "/verify", runner.admin, verify_body)
    require(verified["status"] == "verified", f"member verification failed: {verified.get('error')}")
    verification = verified["verification"]
    require(expected.lower() in verification["answer"].lower(), "fixture answer differs from expected reference")
    require(any(
        citation["doc_id"] == doc_id
        and citation["document_version_id"] == pending["candidate"]["document_version_id"]
        and citation["generation_id"] == pending["candidate"]["generation_id"]
        for citation in verification["citations"]
    ), "member citation differs from the approved version and generation")
    request("POST", path + "/diagnose", runner.admin, {}, (409,))
    require(request("GET", path, runner.admin)["verification"] == verification, "diagnosis changed a verified repair")
    runner.client.upload(runner.admin, doc_id, space, "Updated model A technical manual. ALPHAPUMPA amber fault: " + expected)
    runner.wait(lambda: runner.task_done(runner.admin, doc_id), "replacement ingestion")

    def replacement_request():
        items = request("GET", "/v1/release-center/requests", runner.admin).get("items", [])
        return next((item for item in items if item.get("document_id") == doc_id
                     and item["request_id"] != pending["request_id"] and item["state"] == "approval_pending"), None)

    replacement = runner.wait(replacement_request, "replacement review")
    require(replacement["candidate"]["generation_id"] != pending["candidate"]["generation_id"], "replacement generation must differ")
    replacement_id = replacement["request_id"]
    decision = request("POST", f"/v1/release-center/requests/{replacement_id}/decision", runner.reviewer, {"decision": "approved"})
    require(decision["request"]["state"] == "published", "replacement did not publish")
    close_body = {
        "triage_id": verify_body["triage_id"], "verification_id": verification["id"],
        "reason": "Confirmed the published instruction against the original question.",
    }
    request("POST", path + "/close", runner.admin, close_body, (409,))
    request("POST", path + "/verify", runner.admin, verify_body, (409,))
    current = request("GET", path, runner.admin)
    revised_triage = request("POST", path + "/triage", runner.admin, {
        **triage_body, "case_updated_at": current["updated_at"], "release_request_id": replacement_id,
        "note": "Approval superseded the first version. Recheck against the current version of the same manual.",
    })
    replacement_body = {**verify_body, "triage_id": revised_triage["triage"]["id"]}
    request("POST", path + "/close", runner.admin, close_body, (409,))
    previous = request("POST", path + "/verify", runner.admin, replacement_body)
    reverified = request("POST", path + "/verify", runner.admin, replacement_body)
    require(reverified["status"] == "verified" and expected.lower() in reverified["verification"]["answer"].lower(), "replacement did not pass member verification")
    close_body["triage_id"] = replacement_body["triage_id"]
    request("POST", path + "/close", runner.admin, {**close_body, "verification_id": previous["verification"]["id"]}, (409,))
    close_body["verification_id"] = reverified["verification"]["id"]
    closed = request("POST", path + "/close", runner.admin, close_body)
    require(closed["status"] == "closed", "admin confirmation did not close the case")
    require(closed["resolution"] == {"outcome": "corrected", "reason": close_body["reason"]}, "closure did not preserve the resolution")
    require(request("POST", path + "/close", runner.admin, close_body)["status"] == "closed", "close retry is not idempotent")
    request("POST", path + "/close", runner.admin, {**close_body, "reason": "Different conclusion."}, (409,))
    result = {
        "case_id": case["id"], "space_id": space, "diagnose_seconds": diagnose_seconds,
        "disposition": diagnosis["disposition"], "tools": [call["name"] for call in diagnosis["tool_calls"]],
        "release_request_id": replacement_id, "final_status": closed["status"],
        "exact_member_citation": True, "approval_gate": True, "cross_tenant_isolation": True,
        "member_without_access_denied": True, "unauthenticated_callback_denied": True,
        "agent_failure_retryable": True, "superseded_verification_rejected": True,
        "verified_diagnosis_rejected": True, "stale_confirmation_for_same_release_rejected": True,
        "triage_binds_approval_candidate": True, "stale_triage_rejected": True, "closed_resolution_immutable": True,
    }
    report.parent.mkdir(parents=True, exist_ok=True)
    report.write_text(json.dumps(result, indent=2) + "\n", encoding="utf-8")
    if fixture:
        fixture.write_text(json.dumps({**result, "member": member, "question": question, "expected_answer": expected}) + "\n", encoding="utf-8")
    print(json.dumps(result))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--api-url", default="http://127.0.0.1:8087")
    parser.add_argument("--report", type=Path, required=True)
    parser.add_argument("--fixture", type=Path)
    args = parser.parse_args()
    accept(args.api_url, args.report, args.fixture)


if __name__ == "__main__":
    main()
