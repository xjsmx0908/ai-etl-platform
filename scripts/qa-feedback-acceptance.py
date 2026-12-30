#!/usr/bin/env python3
"""Verify answer feedback through an isolated Compose deployment."""

import argparse
import json
import os
import runpy
import subprocess
import uuid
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
TERMINAL_STATUSES = {"corrected", "confirmed", "needs_review", "failed"}


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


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

    for kind, role in (("owner", "user"), ("peer", "user"), ("reviewer", "admin"), ("foreign", "admin")):
        username = f"qa-feedback-{kind}-{suffix}"
        account = request(
            "POST", "/v1/users", runner.admin, {"username": username, "password": password, "role": role}, (201,),
        )
        user_id = str(uuid.UUID(account["id"]))
        if kind in ("owner", "peer"):
            sql(
                "INSERT INTO knowledge_space_members (tenant_id, space_id, user_id, role) "
                f"SELECT tenant_id, unnest(ARRAY['{space}','{empty_space}']), id, 'reader' "
                f"FROM users WHERE id='{user_id}';"
            )
        if kind == "foreign":
            request("POST", "/v1/tenants", runner.admin, {"id": tenant, "name": tenant}, (201,))
            request("PUT", f"/v1/users/{user_id}", runner.admin, {"tenant_id": tenant})
        accounts[kind] = {"username": username, "password": password, "token": runner.login(username, password)}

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
    send_feedback(request, review_path, owner)
    send_feedback(request, review_path, owner)
    review = finish(runner, review_path, owner, "needs_review")
    require(review == {"status": "needs_review", "review_queued": True}, "manual review is missing queue status or leaked internal details")
    require(send_feedback(request, review_path, owner) == review, "duplicate changed the completed review")
    cases_path = "/v1/knowledge-repairs"
    cases = request("GET", f"{cases_path}?space_id={empty_space}", runner.admin)
    require(len(cases) == 1 and cases[0]["question"] == EMPTY_QUESTION, "expected one manual case for empty feedback")
    case_id = str(uuid.UUID(cases[0]["id"]))
    linked = sql(f"SELECT repair_id FROM knowledge_repair_feedback WHERE answer_id='{review_id}';")
    require(linked == case_id, "manual case is not linked to its feedback")
    request("GET", f"{cases_path}/{case_id}", owner, expected=(403,))
    request("GET", f"{cases_path}/{case_id}", foreign, expected=(404,))

    _, failure_id, failure_path = ask(request, owner, space, CORRECT_QUESTION)
    send_feedback(request, failure_path, owner, "qa-feedback-fixture-failure")
    failed = finish(runner, failure_path, owner, "failed")
    require(failed == {"status": "failed"}, "backend error must not disclose details or suggest a correction")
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
            "failed": failure_id, "corrected_after_follow_up": follow_up_id,
        },
        "manual_case_id": case_id, "document_id": doc_id, "failure_attempts": attempts,
        "duplicate_submission_idempotent": True, "authentication_and_owner_isolation": True,
        "tenant_isolation": True, "exact_release_citation": True, "manual_review_queue_status": True,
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
