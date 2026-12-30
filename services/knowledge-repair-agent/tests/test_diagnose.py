import asyncio
import json
from dataclasses import replace

import httpx
import pytest
from fastapi.testclient import TestClient

from app.main import MAX_FEEDBACK_REQUEST_BYTES, MAX_REQUEST_BYTES, create_app
from app.settings import Settings


SETTINGS = Settings(
    internal_token="service-secret",
    model="repair-model",
    model_url="https://model.test/v1/chat/completions",
    tool_url="http://query-api/internal/knowledge-repair/tool",
    model_api_key="provider-secret",
)
CASE = {
    "question": "A 型号的告警怎么处理？",
    "space_id": "controlled-space",
    "expected_answer": "A 型号按最新版作业指导书处理。",
    "tool_token": "case-tool-token",
}
AUTH = {"X-Internal-Token": SETTINGS.internal_token}
FEEDBACK_CASE = {
    "question": "A 型号的告警怎么处理？",
    "report": "原回答引用的似乎是 B 型号。",
    "original_answer": "请按 B 型号处理。",
    "evidence": [{
        "evidence_id": "chunk-1",
        "text": "A 型号发生告警时，应先记录故障代码。随后查阅维护章节。",
    }],
}


def _tool(name, **arguments):
    return {"action": "tool", "tool": {"name": name, **arguments}}


def _finish(disposition, evidence_ids):
    return {
        "action": "finish",
        "diagnosis": {
            "disposition": disposition,
            "summary": "已核对问答与发布记录。",
            "recommendation": "请核查涉及的文档版本。",
            "evidence_ids": evidence_ids,
        },
    }


def _completion(decision):
    return httpx.Response(
        200, json={"choices": [{"message": {"content": json.dumps(decision)}, "finish_reason": "stop"}]}
    )


@pytest.mark.parametrize("candidate_found", [True, False])
def test_graph_branches_on_search_results(candidate_found):
    model_calls = []
    tool_calls = []

    def upstream(request):
        body = json.loads(request.content)
        if request.url.host == "model.test":
            assert request.headers["Authorization"] == "Bearer provider-secret"
            assert "thinking" not in body
            assert "case-tool-token" not in request.content.decode()
            state = json.loads(body["messages"][-1]["content"])
            model_calls.append(state)
            observations = state["observations"]
            if not observations:
                return _completion(_tool("search", query="A 型号 告警"))
            if not observations[0]["data"]["registry_matches"]:
                return _completion(_finish("missing_authoritative_source", ["search-1"]))
            if len(observations) == 1:
                document_id = observations[0]["data"]["registry_matches"][0]["doc_id"]
                return _completion(_tool("document", document_id=document_id))
            return _completion(_finish("awaiting_publication", ["document-2"]))
        assert str(request.url) == SETTINGS.tool_url
        assert request.headers["Authorization"] == "Bearer case-tool-token"
        tool_calls.append(body)
        if body["name"] == "search":
            return httpx.Response(200, json={
                "evidence_id": "search-1",
                "data": {"hits": [], "registry_matches": [{"doc_id": "candidate-a"}] if candidate_found else []},
            })
        assert body == {"name": "document", "document_id": "candidate-a"}
        return httpx.Response(200, json={
            "evidence_id": "document-2",
            "data": {"doc_id": "candidate-a", "candidate_release_request_state": "approval_pending"},
        })

    with TestClient(create_app(SETTINGS, httpx.MockTransport(upstream))) as client:
        assert client.get("/health").json() == {"status": "ok"}
        response = client.post("/v1/diagnose", json=CASE, headers=AUTH)

    assert response.status_code == 200, response.text
    expected = "awaiting_publication" if candidate_found else "missing_authoritative_source"
    assert response.json()["disposition"] == expected
    assert len(model_calls) == (3 if candidate_found else 2)
    assert len(tool_calls) == (2 if candidate_found else 1)
    assert [item["name"] for item in response.json()["tool_calls"]] == [item["name"] for item in tool_calls]


def test_agent_can_retry_registry_search_with_exact_model_identifier():
    question = "What action should I take for the XY-230 amber fault?"
    script = iter([
        _tool("search", query="XY-230 amber fault"),
        _tool("search", query="XY-230"),
        _tool("document", document_id="xy-230-manual"),
        _finish("awaiting_publication", ["document-3"]),
    ])
    evidence = iter([
        {"evidence_id": "search-1", "data": {"hits": [], "registry_matches": []}},
        {"evidence_id": "search-2", "data": {"hits": [], "registry_matches": [{"doc_id": "xy-230-manual"}]}},
        {"evidence_id": "document-3", "data": {"doc_id": "xy-230-manual", "candidate_release_request_state": "approval_pending"}},
    ])
    tool_calls = []

    def upstream(request):
        body = json.loads(request.content)
        if request.url.host == "model.test":
            state = json.loads(body["messages"][-1]["content"])
            assert len(state["observations"]) == len(tool_calls)
            return _completion(next(script))
        tool_calls.append(body)
        return httpx.Response(200, json=next(evidence))

    with TestClient(create_app(SETTINGS, httpx.MockTransport(upstream))) as client:
        response = client.post("/v1/diagnose", json={**CASE, "question": question}, headers=AUTH)

    assert response.status_code == 200, response.text
    assert response.json()["disposition"] == "awaiting_publication"
    assert tool_calls == [
        {"name": "search", "query": "XY-230 amber fault"},
        {"name": "search", "query": "XY-230"},
        {"name": "document", "document_id": "xy-230-manual"},
    ]


@pytest.mark.parametrize(
    "changed, cited_doc, status_code",
    [(True, "guide-a", 200), (False, "guide-a", 502), (True, "guide-b", 502)],
)
def test_stale_reference_requires_mismatching_release_pair_for_same_document(changed, cited_doc, status_code):
    script = iter([
        _tool("probe"),
        _tool("document", document_id=cited_doc),
        _finish("stale_reference", ["probe-id", "document-id"]),
    ])

    def upstream(request):
        if request.url.host == "model.test":
            return _completion(next(script))
        tool = json.loads(request.content)
        if tool["name"] == "probe":
            return httpx.Response(200, json={
                "evidence_id": "probe-id",
                "data": {"citations": [{
                    "doc_id": cited_doc, "document_version_id": "version-1", "generation_id": "generation-1",
                }]},
            })
        return httpx.Response(200, json={
            "evidence_id": "document-id",
            "data": {
                "doc_id": "guide-a",
                "published_version_id": "version-2" if changed else "version-1",
                "published_generation_id": "generation-1",
            },
        })

    with TestClient(create_app(SETTINGS, httpx.MockTransport(upstream))) as client:
        response = client.post("/v1/diagnose", json=CASE, headers=AUTH)
    assert response.status_code == status_code
    if status_code == 502:
        assert response.json() == {"detail": "stale_reference_unconfirmed"}


@pytest.mark.parametrize(
    "decisions, error",
    [
        ([_finish("no_issue", ["forged-evidence"])], "invalid_evidence_reference"),
        ([_finish("awaiting_publication", [])], "insufficient_evidence"),
        ([_tool("document", document_id="unknown-doc")], "document_not_observed"),
        ([_tool("publish")], "invalid_model_output"),
        ([_tool("probe"), _tool("probe")], "repeated_tool_request"),
        ([_tool("search", query=f"query-{index}") for index in range(6)], "tool_budget_exhausted"),
    ],
)
def test_graph_rejects_invalid_model_actions(decisions, error):
    script = iter(decisions)
    callbacks = []

    def upstream(request):
        if request.url.host == "model.test":
            return _completion(next(script))
        callbacks.append(request)
        return httpx.Response(200, json={"evidence_id": f"evidence-{len(callbacks)}", "data": {}})

    with TestClient(create_app(SETTINGS, httpx.MockTransport(upstream))) as client:
        response = client.post("/v1/diagnose", json=CASE, headers=AUTH)

    assert response.status_code == 502
    assert response.json() == {"detail": error}
    assert len(callbacks) == len(decisions) - 1


def test_request_auth_and_limits_do_not_call_upstream():
    def unexpected(request):
        pytest.fail(f"Unexpected request to {request.url.host}")

    with TestClient(create_app(SETTINGS, httpx.MockTransport(unexpected))) as client:
        assert client.post("/v1/diagnose", json=CASE).status_code == 401
        assert client.post("/v1/diagnose", json=CASE, headers={"X-Internal-Token": "wrong"}).status_code == 401
        assert client.post("/v1/diagnose", json={**CASE, "question": " "}, headers=AUTH).status_code == 422
        response = client.post("/v1/diagnose", json={**CASE, "url": "https://other.test"}, headers=AUTH)
        assert response.status_code == 422
        assert "case-tool-token" not in response.text
        response = client.post(
            "/v1/diagnose", content=b" " * (MAX_REQUEST_BYTES + 1),
            headers={**AUTH, "Content-Type": "application/json"},
        )
        assert response.status_code == 413


@pytest.mark.parametrize("disposition", ["confirms", "corrects", "needs_review"])
def test_feedback_diagnosis_uses_verified_quotes(disposition):
    quote = "A 型号发生告警时，应先记录故障代码。"
    citations = [{"evidence_id": "chunk-1", "quote": quote}] if disposition != "needs_review" else []
    result = {
        "disposition": disposition,
        "summary": "核对型号和维护章节。",
        "citations": citations,
    }
    requests = []

    def upstream(request):
        assert str(request.url) == SETTINGS.model_url
        assert request.headers["Authorization"] == "Bearer provider-secret"
        body = json.loads(request.content)
        assert json.loads(body["messages"][-1]["content"]) == {**FEEDBACK_CASE, "remaining_searches": 0}
        assert body["response_format"] == {"type": "json_object"}
        requests.append(request)
        return _completion(result)

    with TestClient(create_app(SETTINGS, httpx.MockTransport(upstream))) as client:
        response = client.post("/v1/diagnose-feedback", json=FEEDBACK_CASE, headers=AUTH)
    assert response.status_code == 200, response.text
    assert response.json() == {
        **result,
        "corrected_answer": quote if disposition == "corrects" else "",
        "follow_up_query": "",
    }
    assert len(requests) == 1


@pytest.mark.parametrize(
    ("citations", "reason"),
    [
        ([{"evidence_id": "forged", "quote": "应先记录故障代码。"}], "invalid_evidence_reference"),
        ([{"evidence_id": "chunk-1", "quote": "应先清除故障代码。"}], "invalid_evidence_reference"),
        ([{"evidence_id": "chunk-1", "quote": " "}], "invalid_evidence_reference"),
        ([{"evidence_id": "chunk-1", "quote": "应先记录故障代码。"}] * 2, "invalid_evidence_reference"),
        ([], "insufficient_evidence"),
    ],
)
def test_feedback_rejects_unsupported_conclusions(citations, reason):
    def upstream(_request):
        return _completion({"disposition": "corrects", "summary": "核对型号。", "citations": citations})

    with TestClient(create_app(SETTINGS, httpx.MockTransport(upstream))) as client:
        response = client.post("/v1/diagnose-feedback", json=FEEDBACK_CASE, headers=AUTH)
    assert response.status_code == 502
    assert response.json() == {"detail": reason}


def test_feedback_without_evidence_goes_to_review_without_a_model_call():
    def unexpected(_request):
        pytest.fail("No upstream call should be made without evidence")

    case = {**FEEDBACK_CASE, "report": "", "original_answer": "答" * 11000, "evidence": []}
    with TestClient(create_app(SETTINGS, httpx.MockTransport(unexpected))) as client:
        response = client.post("/v1/diagnose-feedback", json=case, headers=AUTH)
    assert response.status_code == 200, response.text
    result = response.json()
    assert result["disposition"] == "needs_review"
    assert result["summary"]
    assert result["corrected_answer"] == ""
    assert result["citations"] == []
    assert result["follow_up_query"] == ""


def test_feedback_can_request_a_follow_up_even_without_evidence():
    case = {**FEEDBACK_CASE, "remaining_searches": 1, "evidence": []}
    decision = {
        "disposition": "needs_review",
        "summary": "补查 A 型号告警条款。",
        "citations": [],
        "follow_up_query": " A 型号告警条款 ",
    }

    def upstream(request):
        messages = json.loads(request.content)["messages"]
        assert json.loads(messages[-1]["content"]) == case
        return _completion(decision)

    with TestClient(create_app(SETTINGS, httpx.MockTransport(upstream))) as client:
        response = client.post("/v1/diagnose-feedback", json=case, headers=AUTH)
    assert response.status_code == 200, response.text
    assert response.json() == {**decision, "corrected_answer": "", "follow_up_query": "A 型号告警条款"}


@pytest.mark.parametrize(
    ("budget", "overrides", "reason"),
    [
        (0, {}, "invalid_follow_up_query"),
        (1, {"disposition": "corrects"}, "invalid_follow_up_query"),
        (1, {"citations": [{"evidence_id": "chunk-1", "quote": "应先记录故障代码。"}]}, "invalid_follow_up_query"),
        (1, {"follow_up_query": " \t "}, "invalid_follow_up_query"),
        (1, {"follow_up_query": "a  型号的告警怎么处理？"}, "invalid_follow_up_query"),
        (1, {"follow_up_query": "甲" * 301}, "invalid_model_output"),
    ],
)
def test_feedback_rejects_invalid_follow_up(budget, overrides, reason):
    def upstream(_request):
        return _completion({
            "disposition": "needs_review",
            "summary": "补查 A 型号告警条款。",
            "citations": [],
            "follow_up_query": "A 型号告警条款",
            **overrides,
        })

    case = {**FEEDBACK_CASE, "remaining_searches": budget}
    with TestClient(create_app(SETTINGS, httpx.MockTransport(upstream))) as client:
        response = client.post("/v1/diagnose-feedback", json=case, headers=AUTH)
    assert response.status_code == 502
    assert response.json() == {"detail": reason}


def test_feedback_final_review_can_use_ten_evidence_items():
    evidence = [
        {"evidence_id": f"chunk-{index}", "text": "本段对应其他型号。"} for index in range(9)
    ]
    quote = "A 型号发生告警时，应先记录故障代码。"
    evidence.append({"evidence_id": "chunk-9", "text": quote})
    case = {**FEEDBACK_CASE, "remaining_searches": 0, "evidence": evidence}
    decision = {
        "disposition": "corrects",
        "summary": "核对 A 型号告警条款。",
        "citations": [{"evidence_id": "chunk-9", "quote": quote}],
    }

    def upstream(request):
        messages = json.loads(request.content)["messages"]
        assert json.loads(messages[-1]["content"]) == case
        return _completion(decision)

    with TestClient(create_app(SETTINGS, httpx.MockTransport(upstream))) as client:
        response = client.post("/v1/diagnose-feedback", json=case, headers=AUTH)
    assert response.status_code == 200, response.text
    assert response.json() == {**decision, "corrected_answer": quote, "follow_up_query": ""}


def test_feedback_input_is_authenticated_and_bounded():
    def unexpected(_request):
        pytest.fail("Invalid requests must not reach the model")

    endpoint = "/v1/diagnose-feedback"
    evidence = FEEDBACK_CASE["evidence"]
    with TestClient(create_app(SETTINGS, httpx.MockTransport(unexpected))) as client:
        assert client.post(endpoint, json=FEEDBACK_CASE).status_code == 401
        invalid_cases = [
            {**FEEDBACK_CASE, "report": "a" * 2001},
            {**FEEDBACK_CASE, "original_answer": "a" * 12001},
            {**FEEDBACK_CASE, "evidence": [*evidence, *evidence]},
            {**FEEDBACK_CASE, "evidence": [{"evidence_id": str(index), "text": "a"} for index in range(11)]},
            {**FEEDBACK_CASE, "evidence": [{"evidence_id": "long", "text": "a" * 3001}]},
            {**FEEDBACK_CASE, "remaining_searches": -1},
            {**FEEDBACK_CASE, "remaining_searches": 2},
            {**FEEDBACK_CASE, "remaining_searches": True},
            {**FEEDBACK_CASE, "remaining_searches": "1"},
            {**FEEDBACK_CASE, "tool_token": "unexpected"},
        ]
        for case in invalid_cases:
            assert client.post(endpoint, json=case, headers=AUTH).status_code == 422
        response = client.post(
            endpoint, content=b" " * (MAX_FEEDBACK_REQUEST_BYTES + 1),
            headers={**AUTH, "Content-Type": "application/json"},
        )
        assert response.status_code == 413


def test_deadline_covers_model_and_graph(caplog):
    async def upstream(_request):
        await asyncio.sleep(1)
        pytest.fail("Deadline failed to cancel the model request")

    settings = replace(SETTINGS, timeout_seconds=0.05)
    with TestClient(create_app(settings, httpx.MockTransport(upstream))) as client:
        response = client.post("/v1/diagnose", json=CASE, headers=AUTH)
    assert response.status_code == 504
    assert response.json() == {"detail": "diagnosis_timeout"}
    assert "diagnosis_timeout" in caplog.text


@pytest.mark.parametrize("failing_host", ["model.test", "query-api"])
def test_dependency_failure_is_explicit_and_redacted(failing_host, caplog):
    def upstream(request):
        if request.url.host == failing_host:
            return httpx.Response(503, text="provider-secret case-tool-token")
        return _completion(_tool("probe"))

    with TestClient(create_app(SETTINGS, httpx.MockTransport(upstream))) as client:
        response = client.post("/v1/diagnose", json=CASE, headers=AUTH)
    assert response.status_code == 502
    error = "model_unavailable" if failing_host == "model.test" else "evidence_unavailable"
    assert response.json() == {"detail": error}
    assert "provider-secret" not in caplog.text
    assert "case-tool-token" not in caplog.text


def test_auth_uses_secret_files_and_preserves_completion_url(monkeypatch, tmp_path):
    credentials = {
        "KNOWLEDGE_REPAIR_TOKEN": "file-token",
        "KNOWLEDGE_REPAIR_MODEL_API_KEY": "file-model-key",
    }
    for variable, value in credentials.items():
        path = tmp_path / variable
        path.write_text(value + "\n", encoding="utf-8")
        monkeypatch.setenv(variable, "fallback")
        monkeypatch.setenv(f"{variable}_FILE", str(path))
    monkeypatch.setenv("KNOWLEDGE_REPAIR_MODEL", SETTINGS.model)
    monkeypatch.setenv("KNOWLEDGE_REPAIR_MODEL_BASE_URL", SETTINGS.model_url)
    monkeypatch.setenv("KNOWLEDGE_REPAIR_QUERY_API_URL", "http://query-api/")

    config = Settings.from_env()
    assert config.internal_token == credentials["KNOWLEDGE_REPAIR_TOKEN"]
    assert config.model_api_key == credentials["KNOWLEDGE_REPAIR_MODEL_API_KEY"]
    assert config.model_url == SETTINGS.model_url
    assert config.tool_url == SETTINGS.tool_url


def test_thinking_disabled_is_forwarded_when_configured(monkeypatch):
    monkeypatch.setenv("KNOWLEDGE_REPAIR_TOKEN", SETTINGS.internal_token)
    monkeypatch.setenv("KNOWLEDGE_REPAIR_MODEL", SETTINGS.model)
    monkeypatch.setenv("KNOWLEDGE_REPAIR_MODEL_BASE_URL", SETTINGS.model_url)
    monkeypatch.setenv("KNOWLEDGE_REPAIR_QUERY_API_URL", "http://query-api")
    monkeypatch.setenv("KNOWLEDGE_REPAIR_MODEL_DISABLE_THINKING", "true")

    def upstream(request):
        assert json.loads(request.content)["thinking"] == {"type": "disabled"}
        return _completion(_finish("inconclusive", []))

    with TestClient(create_app(Settings.from_env(), httpx.MockTransport(upstream))) as client:
        assert client.post("/v1/diagnose", json=CASE, headers=AUTH).status_code == 200
