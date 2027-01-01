#!/usr/bin/env python3
"""Verify answer feedback through an isolated Compose deployment."""

import argparse
import json
import os
import runpy
import subprocess
import uuid
from datetime import datetime, timedelta, timezone
from pathlib import Path
from urllib.parse import urlsplit


ROOT = Path(__file__).resolve().parents[1]
release = runpy.run_path(str(ROOT / "scripts" / "release-center-functional-acceptance.py"))
QUOTE = "For model A amber alerts, record the fault code first."
ERROR_QUESTION = "For ALPHAFEEDBACK model A amber alerts, what is the first step? qa-feedback-fixture-original-error"
CORRECT_QUESTION = "What is the first step for an ALPHAFEEDBACK model A amber alert?"
EMPTY_QUESTION = "Which procedure covers an ALPHAFEEDBACK amber alert in this empty space?"
FOLLOW_UP_QUESTION = "Where do I start with ROUTINGORCHID? qa-feedback-fixture-original-error"
FOLLOW_UP_QUOTE = "Isolate chamber ventilation before clearing alarms."
HANDOFF_ISSUE = "Please check whether the model A amber alert procedure applies here."
TERMINAL_STATUSES = {"corrected", "confirmed", "needs_review", "failed"}


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def require_feedback_details(result, question, expected, expires):
    metadata = {"question", "submitted_at", "expires_at"}
    require(result.keys() == expected.keys() | metadata, "feedback result has missing or unexpected fields")
    require(expected == {key: result[key] for key in expected}, "feedback outcome differs from the expected result")
    require(result["question"] == question, "feedback result lost the original question")
    submitted_at = datetime.fromisoformat(result["submitted_at"])
    require(submitted_at <= datetime.now(timezone.utc), "feedback result has an invalid submission time")
    if expires:
        expiry = datetime.fromisoformat(result["expires_at"])
        require(abs(expiry - submitted_at - timedelta(days=30)) < timedelta(minutes=5), "feedback expiry is not approximately 30 days")
    else:
        require(result["expires_at"] is None, "pending manual review unexpectedly expires")


def compose(*args, script=None):
    return subprocess.run(
        ["docker", "compose", *args], cwd=ROOT, input=script, capture_output=True,
        text=True, check=True, timeout=30,
    ).stdout.strip()


def sql(script):
    return compose(
        "exec", "-T", "postgres", "sh", "-c",
        'psql -X -qAt -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB"', script=script,
    )


def verify_isolation(api_url):
    project = os.environ.get("COMPOSE_PROJECT_NAME", "")
    allowed = any(
        project == prefix or project.startswith(prefix + "-")
        for prefix in ("ai-etl-knowledge-repair-test", "ai-etl-release-functional")
    )
    require(allowed, "An isolated repair or release acceptance project is required")
    location = urlsplit(api_url)
    require(
        location.scheme == "http" and location.hostname == "127.0.0.1"
        and location.port and location.netloc == f"127.0.0.1:{location.port}"
        and location.path in ("", "/") and not location.query and not location.fragment,
        "A loopback HTTP URL for the isolated Query API is required",
    )
    require(
        location.netloc in compose("port", "query-api", "8080").splitlines(),
        "API URL does not match the isolated Query API published port",
    )


def create_fixture(runner):
    request = runner.client.request
    suffix = uuid.uuid4().hex[:8]
    password = "fixture-" + uuid.uuid4().hex
    space, empty_space, tenant = (prefix + suffix for prefix in ("qa-feedback-", "qa-feedback-empty-", "qa-feedback-foreign-"))
    runner.ensure_space(space, "QA feedback manual " + suffix)
    runner.ensure_space(empty_space, "QA feedback empty space " + suffix)
    accounts = {}

    for kind, role in (("owner", "user"), ("peer", "user"), ("reader", "readonly"), ("reviewer", "admin"), ("foreign", "admin")):
        username = f"qa-feedback-{kind}-{suffix}"
        account = request(
            "POST", "/v1/users", runner.admin, {"username": username, "password": password, "role": role}, (201,),
        )
        user_id = str(uuid.UUID(account["id"]))
        if kind in ("owner", "peer", "reader"):
            sql(
                "INSERT INTO knowledge_space_members (tenant_id, space_id, user_id, role) "
                f"SELECT tenant_id, unnest(ARRAY['{space}','{empty_space}']), id, 'reader' "
                f"FROM users WHERE id='{user_id}';"
            )
        if kind == "foreign":
            request("POST", "/v1/tenants", runner.admin, {"id": tenant, "name": tenant}, (201,))
            request("PUT", f"/v1/users/{user_id}", runner.admin, {"tenant_id": tenant})
        accounts[kind] = {"id": user_id, "username": username, "password": password, "token": runner.login(username, password)}

    doc_id = "alphafeedback-manual-" + suffix
    content = "ALPHAFEEDBACK model A manual. " + QUOTE
    candidate = publish_manual(runner, accounts["reviewer"]["token"], doc_id, space, content)
    return space, empty_space, accounts, doc_id, candidate


def publish_manual(runner, reviewer, doc_id, space, content):
    runner.client.upload(runner.admin, doc_id, space, content)
    runner.wait(lambda: runner.task_done(runner.admin, doc_id), "feedback manual ingestion")
    candidate, _ = runner.review_for(runner.admin, doc_id)
    require(candidate["state"] == "approval_pending", f"unexpected release state {candidate['state']}")
    path = f"/v1/release-center/requests/{candidate['request_id']}/decision"
    decision = runner.client.request("POST", path, reviewer, {"decision": "approved"})
    require(decision["request"]["state"] == "published", "fixture manual was not published")
    return candidate["candidate"]


def ask(request, token, space, question):
    original = request(
        "POST", "/v1/query", token, {"question": question, "knowledge_space_id": space, "track_feedback": True},
    )
    answer_id = str(uuid.UUID(original["feedback_id"]))
    return original, answer_id, f"/v1/qa-feedback/{answer_id}"


def finish(runner, path, token, expected):
    def completed():
        result = runner.client.request("GET", path, token)
        return result if result["status"] in TERMINAL_STATUSES else None

    result = runner.wait(completed, expected + " feedback")
    require(result["status"] == expected, f"expected {expected} feedback, got {result['status']}")
    return result


def require_citation(result, doc_id, candidate, quote=QUOTE):
    correction = result.get("correction") or {}
    citations = correction.get("citations") or []
    require(correction.get("answer") == quote, "result must cite the exact manual instruction")
    require(len(citations) == 1, "result must include one citation")
    source = citations[0]
    require(
        source.get("doc_id") == doc_id and source.get("content") == quote
        and source.get("document_version_id") == candidate["document_version_id"]
        and source.get("generation_id") == candidate["generation_id"],
        "citation differs from the current approved release",
    )


def send_feedback(request, path, token, note=None):
    body = {} if note is None else {"note": note}
    return request("POST", path, token, body, (200, 202))


def get_case(runner, space, question, answer_id):
    request = runner.client.request
    linked = sql(f"SELECT repair_id FROM knowledge_repair_feedback WHERE answer_id='{answer_id}';")
    case_id = str(uuid.UUID(linked))
    path = f"/v1/knowledge-repairs/{case_id}"
    case = request("GET", path, runner.admin)
    require(case["space_id"] == space and case["question"] == question, "feedback was linked to the wrong case")
    return case, path


def triage(runner, path, case, action, note, **target):
    return runner.client.request("POST", path + "/triage", runner.admin, {
        "case_updated_at": case["updated_at"], "action": action, "note": note, **target,
    })


def resolve_feedback(runner, path, case, feedback_path, owner):
    request = runner.client.request
    waiting = triage(runner, path, case, "awaiting_source", "Ask the source owner whether this space has an approved procedure.")
    request("POST", path + "/close", runner.admin, {
        "triage_id": waiting["triage"]["id"], "reason": "The source owner has not responded.",
    }, (409,))
    require_feedback_details(request("GET", feedback_path, owner), EMPTY_QUESTION, {
        "status": "needs_review", "review_queued": True,
    }, expires=False)
    decided = triage(runner, path, waiting, "no_change", "The source owner confirmed there is no approved procedure in this space.")
    reason = "There is no approved procedure in this space. The original response correctly withheld an answer."
    closed = request("POST", path + "/close", runner.admin, {"triage_id": decided["triage"]["id"], "reason": reason})
    require(closed["status"] == "closed", "a valid refusal did not close without a publication")
    require_feedback_details(request("GET", feedback_path, owner), EMPTY_QUESTION, {
        "status": "resolved", "resolution": {"outcome": "no_change", "reason": reason},
    }, expires=True)


def accept(api_url, report, timeout, browser_fixture):
    verify_isolation(api_url)
    runner = release["Runner"](api_url, report, timeout)
    request = runner.client.request
    runner.admin = runner.login(os.environ["BOOTSTRAP_ADMIN_USERNAME"], os.environ["BOOTSTRAP_ADMIN_PASSWORD"])
    space, empty_space, accounts, doc_id, candidate = create_fixture(runner)
    owner, peer, foreign = (accounts[role]["token"] for role in ("owner", "peer", "foreign"))
    if browser_fixture:
        payload = {
            "accounts": {
                role: {key: account[key] for key in ("username", "password")}
                for role, account in accounts.items()
            },
            "fixture": {
                "spaceID": space, "emptySpaceID": empty_space, "question": ERROR_QUESTION,
                "correctQuestion": CORRECT_QUESTION, "emptyQuestion": EMPTY_QUESTION, "expectedAnswer": QUOTE,
            },
        }
        descriptor = os.open(browser_fixture, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        with os.fdopen(descriptor, "w", encoding="utf-8") as output:
            output.write(json.dumps(payload, indent=2) + "\n")

    original, correct_id, correct_path = ask(request, owner, space, ERROR_QUESTION)
    require("model B" in original["answer"], "fixture original does not contain the intended wrong-model answer")
    require(any(item["doc_id"] == doc_id for item in original["citations"]), "original citation does not resolve to the fixture manual")
    for method, body in (("GET", None), ("POST", {})):
        request(method, correct_path, body=body, expected=(401,))
        request(method, correct_path, peer, body, (404,))
        request(method, correct_path, foreign, body, (404,))
    request("GET", correct_path, owner, expected=(404,))
    send_feedback(request, correct_path, owner, "qa-feedback-fixture-correct")
    send_feedback(request, correct_path, owner, "duplicate cannot replace the first note")
    corrected = finish(runner, correct_path, owner, "corrected")
    require_citation(corrected, doc_id, candidate)
    require(send_feedback(request, correct_path, owner) == corrected, "duplicate changed the completed correction")
    for token in (peer, foreign):
        request("GET", correct_path, token, expected=(404,))
        request("POST", correct_path, token, {}, (404,))

    original, confirm_id, confirm_path = ask(request, owner, space, CORRECT_QUESTION)
    require(QUOTE in original["answer"], "fixture original must contain the correct manual instruction")
    send_feedback(request, confirm_path, owner, "qa-feedback-fixture-confirm")
    require_citation(finish(runner, confirm_path, owner, "confirmed"), doc_id, candidate)

    original, review_id, review_path = ask(request, owner, empty_space, EMPTY_QUESTION)
    require(not original["citations"], "empty fixture unexpectedly returned a citation")
    send_feedback(request, review_path, owner, HANDOFF_ISSUE)
    send_feedback(request, review_path, owner)
    review = finish(runner, review_path, owner, "needs_review")
    require_feedback_details(review, EMPTY_QUESTION, {"status": "needs_review", "review_queued": True}, expires=False)
    require(send_feedback(request, review_path, owner) == review, "duplicate changed the completed review")
    cases_path = "/v1/knowledge-repairs"
    cases = request("GET", f"{cases_path}?space_id={empty_space}&status=active", runner.admin)
    require(len(cases) == 1 and cases[0]["question"] == EMPTY_QUESTION, "expected one manual case for empty feedback")
    case, path = get_case(runner, empty_space, EMPTY_QUESTION, review_id)
    case_id = case["id"]
    require(cases[0]["id"] == case_id, "active listing did not contain the linked case")
    require(case["feedback_origin"]["issue"] == HANDOFF_ISSUE, "the user's question was lost during handoff")
    require(case["feedback_origin"].get("diagnosis"), "the original findings were not saved with the handoff")
    request("GET", path, owner, expected=(403,))
    request("GET", path, foreign, expected=(404,))

    resolve_feedback(runner, path, case, review_path, owner)
    require(not request("GET", f"{cases_path}?space_id={empty_space}&status=active", runner.admin), "closed work still appears among active work")
    closed_cases = request("GET", f"{cases_path}?space_id={empty_space}&status=closed", runner.admin)
    require([item["id"] for item in closed_cases] == [case_id], "closed case is missing from the closed list")
    require(not request("GET", f"{cases_path}?space_id={empty_space}&status=closed&offset=1", runner.admin), "case pagination repeated a closed record")
    history_path = "/v1/qa-feedback"
    request("GET", history_path, expected=(401,))
    require(not request("GET", history_path, peer)["items"], "one user can see another user's feedback history")
    require(not request("GET", history_path, foreign)["items"], "feedback history is visible across tenants")
    history = {item["id"]: item for item in request("GET", history_path, owner)["items"]}
    require(history[review_id]["question"] == EMPTY_QUESTION and history[review_id]["status"] == "resolved", "feedback history did not retain the resolved question")
    owner_id = accounts["owner"]["id"]
    sql(f"DELETE FROM knowledge_space_members WHERE space_id='{empty_space}' AND user_id='{owner_id}';")
    try:
        request("GET", review_path, owner, expected=(403,))
        require(review_id not in {item["id"] for item in request("GET", history_path, owner)["items"]}, "revoked user still sees feedback history for this space")
    finally:
        sql("INSERT INTO knowledge_space_members (tenant_id, space_id, user_id, role) "
            f"SELECT tenant_id, '{empty_space}', id, 'reader' FROM users WHERE id='{owner_id}';")

    reader = accounts["reader"]
    original, restricted_id, restricted_path = ask(request, reader["token"], space, CORRECT_QUESTION)
    require(not original["citations"], "readonly fixture unexpectedly sees an internal document")
    send_feedback(request, restricted_path, reader["token"], HANDOFF_ISSUE)
    finish(runner, restricted_path, reader["token"], "needs_review")
    restricted, admin_path = get_case(runner, space, CORRECT_QUESTION, restricted_id)
    require(restricted["feedback_origin"]["role"] == "readonly", "handoff lost the original role ceiling")
    release_path = "/v1/release-center/requests"
    requests = request("GET", release_path, runner.admin)["items"]
    release_id = next(item["request_id"] for item in requests if item["document_id"] == doc_id and item["state"] == "published")
    linked = triage(runner, admin_path, restricted, "publication", "The manual includes the procedure, but requires internal access.", release_request_id=release_id)
    verify_body = {"triage_id": linked["triage"]["id"], "expected_answer": QUOTE}
    request("POST", admin_path + "/verify", runner.admin, {**verify_body, "username": accounts["owner"]["username"]}, (400, 409))
    request("PUT", f"/v1/users/{reader['id']}", runner.admin, {"role": "user"})
    try:
        promoted_token = runner.login(reader["username"], reader["password"])
        current = request("POST", "/v1/query", promoted_token, {"question": CORRECT_QUESTION, "knowledge_space_id": space})
        require(any(item["doc_id"] == doc_id for item in current["citations"]), "role promotion fixture did not expand live query access")
        request("POST", admin_path + "/verify", runner.admin, verify_body, (403, 409))
    finally:
        request("PUT", f"/v1/users/{reader['id']}", runner.admin, {"role": "readonly"})

    _, failure_id, failure_path = ask(request, owner, space, CORRECT_QUESTION)
    send_feedback(request, failure_path, owner, "qa-feedback-fixture-failure")
    failed = finish(runner, failure_path, owner, "needs_review")
    require_feedback_details(failed, CORRECT_QUESTION, {"status": "needs_review", "review_queued": True}, expires=False)
    require(send_feedback(request, failure_path, owner) == failed, "failed feedback status is not idempotent")
    attempts = int(sql(f"SELECT attempts FROM knowledge_repair_feedback WHERE answer_id='{failure_id}';"))
    require(attempts > 1, "the model backend failure was not retried")

    reviewer = accounts["reviewer"]["token"]
    routing_id = doc_id + "-routing"
    supplement_id = doc_id + "-checklist"
    publish_manual(runner, reviewer, routing_id, space, "ROUTINGORCHID routes through checklist CHECKLISTJUNIPER.")
    supplement = publish_manual(runner, reviewer, supplement_id, space, "CHECKLISTJUNIPER. " + FOLLOW_UP_QUOTE)
    original, follow_up_id, follow_up_path = ask(request, owner, space, FOLLOW_UP_QUESTION)
    original_documents = {citation["doc_id"] for citation in original["citations"]}
    require(routing_id in original_documents and supplement_id not in original_documents, "original must cite the routing note without the checklist")
    send_feedback(request, follow_up_path, owner, "qa-feedback-fixture-follow-up")
    checked = finish(runner, follow_up_path, owner, "corrected")
    require_citation(checked, supplement_id, supplement, FOLLOW_UP_QUOTE)
    report.parent.mkdir(parents=True, exist_ok=True)
    result = {
        "outcomes": {
            "corrected": correct_id, "confirmed": confirm_id, "needs_review": review_id,
            "agent_failure_handed_off": failure_id, "corrected_after_follow_up": follow_up_id,
        },
        "manual_case_id": case_id, "document_id": doc_id, "failure_attempts": attempts,
        "duplicate_submission_idempotent": True, "authentication_and_owner_isolation": True,
        "tenant_isolation": True, "exact_release_citation": True, "manual_review_queue_status": True,
        "handoff_issue_preserved": True, "awaiting_source_cannot_close": True, "no_change_closure_delivered": True,
        "case_list_filters_and_offset": True, "history_obeys_current_access": True, "original_feedback_role_caps_verification": True,
    }
    report.write_text(json.dumps(result, indent=2) + "\n", encoding="utf-8")
    print(json.dumps(result))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--api-url", required=True)
    parser.add_argument("--report", type=Path, required=True)
    parser.add_argument("--timeout", type=int, default=120)
    parser.add_argument("--browser-fixture", type=Path)
    args = parser.parse_args()
    accept(args.api_url, args.report, args.timeout, args.browser_fixture)


if __name__ == "__main__":
    main()
