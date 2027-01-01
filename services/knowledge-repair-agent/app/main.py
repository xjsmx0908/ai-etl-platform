import asyncio
import hmac
import logging
from collections.abc import AsyncIterator
from contextlib import asynccontextmanager
from typing import Annotated, TypeVar

import httpx
from fastapi import FastAPI, Header, HTTPException, Request
from pydantic import ValidationError
from starlette.requests import ClientDisconnect

from .agent import AgentFailure, RepairAgent
from .schemas import (
    DiagnosisRequest,
    DiagnosisResponse,
    FeedbackDiagnosisRequest,
    FeedbackDiagnosisResponse,
    StrictModel,
)
from .settings import Settings

MAX_REQUEST_BYTES = 32 * 1024
MAX_FEEDBACK_REQUEST_BYTES = 256 * 1024
RequestSchema = TypeVar("RequestSchema", bound=StrictModel)
logger = logging.getLogger(__name__)


async def _read_request(
    request: Request, schema: type[RequestSchema], max_bytes: int
) -> RequestSchema:
    if request.headers.get("content-type", "").partition(";")[0].lower() != "application/json":
        raise HTTPException(status_code=415, detail="json_required")
    body = bytearray()
    try:
        async for chunk in request.stream():
            if len(body) + len(chunk) > max_bytes:
                raise HTTPException(status_code=413, detail="request_too_large")
            body.extend(chunk)
    except ClientDisconnect:
        raise HTTPException(status_code=400, detail="request_disconnected") from None
    try:
        return schema.model_validate_json(body)
    except ValidationError:
        raise HTTPException(status_code=422, detail="invalid_diagnosis_request") from None


@asynccontextmanager
async def _diagnosis_slot(request: Request, token: str | None) -> AsyncIterator[None]:
    config: Settings = request.app.state.config
    if not hmac.compare_digest((token or "").encode(), config.internal_token.encode()):
        raise HTTPException(status_code=401, detail="unauthorized")
    slots: asyncio.Semaphore = request.app.state.slots
    if slots.locked():
        raise HTTPException(status_code=503, detail="diagnosis_busy", headers={"Retry-After": "5"})
    try:
        async with slots, asyncio.timeout(config.timeout_seconds):
            yield
    except TimeoutError:
        logger.warning("Knowledge repair diagnosis failed: diagnosis_timeout")
        raise HTTPException(status_code=504, detail="diagnosis_timeout") from None
    except AgentFailure as exc:
        logger.warning("Knowledge repair diagnosis failed: %s", exc.code)
        status = 504 if exc.code == "diagnosis_timeout" else 502
        raise HTTPException(status_code=status, detail=exc.code) from None


def create_app(
    settings: Settings | None = None, transport: httpx.AsyncBaseTransport | None = None
) -> FastAPI:
    @asynccontextmanager
    async def lifespan(application: FastAPI):
        config = settings or Settings.from_env()
        async with httpx.AsyncClient(
            timeout=httpx.Timeout(config.timeout_seconds, connect=min(5, config.timeout_seconds)),
            transport=transport,
            trust_env=False,
        ) as client:
            application.state.config = config
            application.state.agent = RepairAgent(config, client)
            application.state.slots = asyncio.Semaphore(config.max_concurrent_runs)
            yield

    app = FastAPI(lifespan=lifespan, docs_url=None, redoc_url=None, openapi_url=None)

    @app.get("/health")
    async def health() -> dict[str, str]:
        return {"status": "ok"}

    @app.post("/v1/diagnose", response_model=DiagnosisResponse)
    async def diagnose(
        request: Request,
        token: Annotated[str | None, Header(alias="X-Internal-Token")] = None,
    ) -> DiagnosisResponse:
        async with _diagnosis_slot(request, token):
            diagnosis_request = await _read_request(request, DiagnosisRequest, MAX_REQUEST_BYTES)
            return await request.app.state.agent.run(diagnosis_request)

    @app.post("/v1/diagnose-feedback", response_model=FeedbackDiagnosisResponse)
    async def diagnose_feedback(
        request: Request,
        token: Annotated[str | None, Header(alias="X-Internal-Token")] = None,
    ) -> FeedbackDiagnosisResponse:
        async with _diagnosis_slot(request, token):
            diagnosis_request = await _read_request(
                request, FeedbackDiagnosisRequest, MAX_FEEDBACK_REQUEST_BYTES
            )
            evidence = diagnosis_request.evidence
            if len({item.evidence_id for item in evidence}) != len(evidence):
                raise HTTPException(status_code=422, detail="invalid_diagnosis_request")
            return await request.app.state.agent.diagnose_feedback(diagnosis_request)

    return app


app = create_app()
